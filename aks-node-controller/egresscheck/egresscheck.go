// Package egresscheck probes cloud egress endpoints after node provisioning
// and records the result as a WALinuxAgent telemetry event.
package egresscheck

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/Azure/agentbaker/aks-node-controller/helpers"
	"github.com/Azure/agentbaker/aks-node-controller/imds"
	"github.com/Azure/agentbaker/aks-node-controller/parser"
	"github.com/Azure/agentbaker/aks-node-controller/pkg/nodeconfigutils"
)

const (
	defaultRunTimeout = 15 * time.Second
	mcrCDNAliasHost   = "mcr-0001.mcr-msedge.net"
	mcrCDNAliasURL    = "https://" + mcrCDNAliasHost
	mcrPublicHost     = "mcr.microsoft.com"
)

// config carries the pre-cleanup provisioning inputs needed by egresscheck.
type config struct {
	MCRRepositoryBase                       string
	OutboundCommand                         string
	BootstrapProfileContainerRegistryServer string
	PreProvisionOnly                        bool
	TargetEnvironment                       string
	Location                                string
	HTTPProxy                               string
	HTTPSProxy                              string
	NoProxy                                 string
	AlreadyComplete                         bool
}

// Check holds pre-loaded in-memory egress-check inputs ready to run after
// provisioning finishes and input files have been cleaned up.
type Check struct {
	cfg      config
	metadata imds.Client
}

type endpointPlan struct {
	azEnvironment, mcrBase string
	urls                   []string
}

type cloudEndpointSpec struct {
	defaultMCR, loginURL, mgmtURL string
	includeCDN                    bool
}

var (
	publicCloudSpec = cloudEndpointSpec{mcrPublicHost, "https://login.microsoftonline.com", "https://management.azure.com", true}
	usGovCloudSpec  = cloudEndpointSpec{mcrPublicHost, "https://login.microsoftonline.us", "https://management.usgovcloudapi.net", false}
	cloudSpecs      = map[string]cloudEndpointSpec{
		"AZURECLOUD": publicCloudSpec,
		strings.ToUpper(helpers.DefaultCloudName):       publicCloudSpec,
		"AZUREUSGOVERNMENT":                             usGovCloudSpec,
		strings.ToUpper(helpers.AzureUSGovernmentCloud): usGovCloudSpec,
		strings.ToUpper(helpers.AzureChinaCloud): {
			"mcr.azure.cn", "https://login.chinacloudapi.cn", "https://management.chinacloudapi.cn", false,
		},
		strings.ToUpper(helpers.AzureGermanCloud): {
			mcrPublicHost, "https://login.microsoftonline.de", "https://management.microsoftazure.de", false,
		},
	}
	// Unrecognized sovereign clouds intentionally map to their own AzEnvironment with
	// no cloudSpecs entry so buildEndpointPlan yields Skipped: true instead of falsely
	// probing public mcr.microsoft.com when IMDS is unreachable.
	sovereignPrefixes = [][2]string{
		{"usnat", "USNatCloud"}, {"ussec", "USSecCloud"}, {"bleu", "AzureBleuCloud"},
		{"delos", "AzureGermanyCloud"}, {"singapore", "AzureSingaporeCloud"},
	}
)

// Prepare snapshots AKSNodeConfig before provisioning removes it. NBC-only nodes
// skip the diagnostic rather than depending on the rendered shell command.
func Prepare(provisionConfigPath, provisionCompletePath string) *Check {
	if runtime.GOOS != "linux" {
		return nil
	}
	return prepare(provisionConfigPath, provisionCompletePath)
}

func prepare(provisionConfigPath, provisionCompletePath string) (check *Check) {
	if provisionConfigPath == "" {
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			slog.Error("panic recovered while preparing egress-check (fail-open)", "panic", r)
			check = nil
		}
	}()
	cfg, err := loadConfigFromProvisionConfig(provisionConfigPath)
	if err != nil {
		slog.Warn("egress-check could not load provisioning input (fail-open)", "error", err)
		return nil
	}
	if provisionCompletePath != "" {
		_, statErr := os.Stat(provisionCompletePath)
		cfg.AlreadyComplete = statErr == nil
	}
	return &Check{cfg: cfg}
}

// Run executes the prepared egress check synchronously with a bounded timeout.
// It is fail-open and safe to call on a nil receiver.
func (c *Check) Run(ctx context.Context, logger *helpers.EventLogger) {
	if c == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			slog.Error("egress-check panicked (fail-open)", "panic", r)
		}
	}()
	runCtx, cancel := context.WithTimeout(ctx, defaultRunTimeout)
	defer cancel()
	c.run(runCtx, logger)
}

func (c *Check) run(ctx context.Context, logger *helpers.EventLogger) {
	startTime := time.Now()
	if reason := c.cfg.skipReason(); reason != "" {
		slog.Info("egress-check skipped", "reason", reason)
		return
	}
	plan := buildEndpointPlan(resolveAzEnvironment(ctx, c.cfg, c.metadata), c.cfg.MCRRepositoryBase)
	result := (&prober{proxy: effectiveProxyConfig(c.cfg)}).run(ctx, plan)
	// Canceled requests are not evidence of blocked endpoints.
	if err := ctx.Err(); err != nil {
		slog.Info("egress-check stopped", "error", err)
		return
	}
	eventPath, err := logger.WriteEvent(buildEvent(plan.azEnvironment, result, startTime, time.Now()))
	if err != nil {
		slog.Warn("egress-check failed to record telemetry event (fail-open)", "error", err)
		return
	}
	slog.Info("egress-check completed", "azEnvironment", plan.azEnvironment,
		"checked", len(result.checked), "blocked", len(result.blocked), "incomplete", len(result.incomplete), "path", eventPath)
}

func (c config) skipReason() string {
	switch {
	case c.PreProvisionOnly:
		return "pre_provision_only"
	case c.AlreadyComplete:
		return "provision_already_complete"
	case strings.TrimSpace(c.OutboundCommand) == "":
		return "empty_outbound_command"
	case strings.TrimSpace(c.BootstrapProfileContainerRegistryServer) != "":
		return "bootstrap_profile_registry"
	default:
		return ""
	}
}

func loadConfigFromProvisionConfig(path string) (config, error) {
	info, err := os.Stat(path)
	if err != nil {
		return config{}, err
	}
	if !info.Mode().IsRegular() {
		return config{}, fmt.Errorf("%s must be a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return config{}, fmt.Errorf("read provision config %s: %w", path, err)
	}
	v1Cfg, err := nodeconfigutils.UnmarshalConfigurationV1(data)
	if err != nil {
		return config{}, fmt.Errorf("decode provision config %s: %w", path, err)
	}
	if err := nodeconfigutils.Validate(v1Cfg); err != nil {
		return config{}, fmt.Errorf("validate provision config %s: %w", path, err)
	}
	proxy := v1Cfg.GetHttpProxyConfig()
	return config{
		MCRRepositoryBase:                       parser.GetMCRRepositoryBase(v1Cfg),
		OutboundCommand:                         v1Cfg.GetOutboundCommand(),
		BootstrapProfileContainerRegistryServer: v1Cfg.GetBootstrapProfileContainerRegistryServer(),
		PreProvisionOnly:                        v1Cfg.GetPreProvisionOnly(),
		TargetEnvironment:                       parser.GetTargetEnvironment(v1Cfg),
		Location:                                parser.GetCloudLocation(v1Cfg),
		HTTPProxy:                               proxy.GetHttpProxy(),
		HTTPSProxy:                              proxy.GetHttpsProxy(),
		NoProxy:                                 strings.Join(proxy.GetNoProxyEntries(), ","),
	}, nil
}

func resolveAzEnvironment(ctx context.Context, cfg config, metadata imds.Client) string {
	if cfg.TargetEnvironment == helpers.AksCustomCloudName || cfg.TargetEnvironment == helpers.AzureStackCloud {
		return cfg.TargetEnvironment
	}
	if compute, err := metadata.GetCompute(ctx); err != nil {
		slog.Info("egress-check IMDS azEnvironment lookup failed; using fallback", "error", err)
	} else if azEnv := strings.TrimSpace(compute.AzEnvironment); azEnv != "" {
		return azEnv
	}
	for _, p := range sovereignPrefixes {
		if strings.HasPrefix(cfg.Location, p[0]) {
			return p[1]
		}
	}
	return cfg.TargetEnvironment
}

func buildEndpointPlan(azEnvironment, mcrRepositoryBase string) endpointPlan {
	env := strings.ToUpper(strings.TrimSpace(azEnvironment))
	plan := endpointPlan{azEnvironment: env}
	spec, ok := cloudSpecs[env]
	if !ok {
		return plan
	}
	mcrBase := strings.ToLower(strings.TrimSpace(mcrRepositoryBase))
	mcrBase = strings.TrimRight(strings.TrimPrefix(strings.TrimPrefix(mcrBase, "https://"), "http://"), "/")
	if mcrBase == "" {
		mcrBase = spec.defaultMCR
	}
	plan.mcrBase = mcrBase
	if spec.includeCDN && mcrBase == mcrPublicHost {
		plan.urls = append(plan.urls, mcrCDNAliasURL)
	}
	plan.urls = append(plan.urls, "https://"+mcrBase, spec.loginURL, spec.mgmtURL,
		"https://packages.microsoft.com", "https://packages.aks.azure.com/acs-mirror/healthz")
	return plan
}
