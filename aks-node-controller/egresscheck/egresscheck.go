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
	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"
	"github.com/Azure/agentbaker/aks-node-controller/pkg/nodeconfigutils"
	"golang.org/x/net/http/httpproxy"
)

const (
	defaultRunTimeout = 15 * time.Second
	mcrCDNAliasHost   = "mcr-0001.mcr-msedge.net"
	mcrCDNAliasURL    = "https://" + mcrCDNAliasHost
	mcrPublicHost     = "mcr.microsoft.com"
)

// Check retains only the settings needed after provisioning removes AKSNodeConfig.
type Check struct {
	mcrHost           string
	targetEnvironment string
	location          string
	proxy             httpproxy.Config
	metadata          imds.Client
}

type endpointPlan struct {
	azEnvironment, mcrBase string
	urls                   []string
}

type cloudEndpointSpec struct {
	loginURL, mgmtURL string
	includeCDN        bool
}

var (
	publicCloudSpec = cloudEndpointSpec{"https://login.microsoftonline.com", "https://management.azure.com", true}
	usGovCloudSpec  = cloudEndpointSpec{"https://login.microsoftonline.us", "https://management.usgovcloudapi.net", false}
	cloudSpecs      = map[string]cloudEndpointSpec{
		"AZURECLOUD": publicCloudSpec,
		strings.ToUpper(helpers.DefaultCloudName):       publicCloudSpec,
		"AZUREUSGOVERNMENT":                             usGovCloudSpec,
		strings.ToUpper(helpers.AzureUSGovernmentCloud): usGovCloudSpec,
		strings.ToUpper(helpers.AzureChinaCloud): {
			"https://login.chinacloudapi.cn", "https://management.chinacloudapi.cn", false,
		},
		strings.ToUpper(helpers.AzureGermanCloud): {
			"https://login.microsoftonline.de", "https://management.microsoftazure.de", false,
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
	if provisionCompletePath != "" {
		if _, err := os.Stat(provisionCompletePath); err == nil {
			slog.Info("egress-check skipped", "reason", "provision_already_complete")
			return nil
		}
	}
	cfg, err := loadProvisionConfig(provisionConfigPath)
	if err != nil {
		slog.Warn("egress-check could not load provisioning input (fail-open)", "error", err)
		return nil
	}
	switch {
	case cfg.GetPreProvisionOnly():
		slog.Info("egress-check skipped", "reason", "pre_provision_only")
		return nil
	case strings.TrimSpace(cfg.GetOutboundCommand()) == "":
		slog.Info("egress-check skipped", "reason", "empty_outbound_command")
		return nil
	case strings.TrimSpace(cfg.GetBootstrapProfileContainerRegistryServer()) != "":
		slog.Info("egress-check skipped", "reason", "bootstrap_profile_registry")
		return nil
	}
	proxy := cfg.GetHttpProxyConfig()
	return &Check{
		mcrHost:           strings.TrimSuffix(parser.GetMCRRepositoryBase(cfg), "/"),
		targetEnvironment: parser.GetTargetEnvironment(cfg),
		location:          parser.GetCloudLocation(cfg),
		proxy: httpproxy.Config{
			HTTPProxy:  proxy.GetHttpProxy(),
			HTTPSProxy: proxy.GetHttpsProxy(),
			NoProxy:    strings.Join(proxy.GetNoProxyEntries(), ","),
		},
	}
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
	startTime := time.Now()
	plan := buildEndpointPlan(c.resolveAzEnvironment(runCtx), c.mcrHost)
	result := (&prober{proxy: c.proxy}).run(runCtx, plan)
	// Canceled requests are not evidence of blocked endpoints.
	if err := runCtx.Err(); err != nil {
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

func loadProvisionConfig(path string) (*aksnodeconfigv1.Configuration, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read provision config %s: %w", path, err)
	}
	v1Cfg, err := nodeconfigutils.UnmarshalConfigurationV1(data)
	if err != nil {
		return nil, fmt.Errorf("decode provision config %s: %w", path, err)
	}
	if err := nodeconfigutils.Validate(v1Cfg); err != nil {
		return nil, fmt.Errorf("validate provision config %s: %w", path, err)
	}
	return v1Cfg, nil
}

func (c *Check) resolveAzEnvironment(ctx context.Context) string {
	if c.targetEnvironment == helpers.AksCustomCloudName || c.targetEnvironment == helpers.AzureStackCloud {
		return c.targetEnvironment
	}
	if compute, err := c.metadata.GetCompute(ctx); err != nil {
		slog.Info("egress-check IMDS azEnvironment lookup failed; using fallback", "error", err)
	} else if azEnv := strings.TrimSpace(compute.AzEnvironment); azEnv != "" {
		return azEnv
	}
	for _, p := range sovereignPrefixes {
		if strings.HasPrefix(c.location, p[0]) {
			return p[1]
		}
	}
	return c.targetEnvironment
}

func buildEndpointPlan(azEnvironment, mcrHost string) endpointPlan {
	env := strings.ToUpper(strings.TrimSpace(azEnvironment))
	plan := endpointPlan{azEnvironment: env}
	spec, ok := cloudSpecs[env]
	if !ok {
		return plan
	}
	plan.mcrBase = mcrHost
	if spec.includeCDN && mcrHost == mcrPublicHost {
		plan.urls = append(plan.urls, mcrCDNAliasURL)
	}
	plan.urls = append(plan.urls, "https://"+mcrHost, spec.loginURL, spec.mgmtURL,
		"https://packages.microsoft.com", "https://packages.aks.azure.com/acs-mirror/healthz")
	return plan
}
