// Package egresscheck probes cloud egress endpoints after node provisioning
// and records the result as a WALinuxAgent telemetry event.
package egresscheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/Azure/agentbaker/aks-node-controller/common"
	"github.com/Azure/agentbaker/aks-node-controller/helpers"
)

const (
	mcrCDNAliasHost  = "mcr-0001.mcr-msedge.net"
	mcrCDNAliasURL   = "https://" + mcrCDNAliasHost
	mcrPublicHost    = "mcr.microsoft.com"
	imdsMaxBodyBytes = 64 * 1024
)

// Config carries pre-cleanup provisioning inputs needed by egress-check.
type Config struct {
	MCRRepositoryBase                       string `json:"mcrRepositoryBase,omitempty"`
	OutboundCommand                         string `json:"outboundCommand,omitempty"`
	BootstrapProfileContainerRegistryServer string `json:"bootstrapProfileContainerRegistryServer,omitempty"`
	PreProvisionOnly                        bool   `json:"preProvisionOnly,omitempty"`
	TargetEnvironment                       string `json:"targetEnvironment,omitempty"`
	IsCustomCloud                           bool   `json:"isCustomCloud,omitempty"`
	Location                                string `json:"location,omitempty"`
	HTTPProxy                               string `json:"httpProxy,omitempty"`
	HTTPSProxy                              string `json:"httpsProxy,omitempty"`
	NoProxy                                 string `json:"noProxy,omitempty"`
	ProxyResolved                           bool   `json:"proxyResolved,omitempty"`
	AlreadyComplete                         bool   `json:"alreadyComplete,omitempty"`
}

// Options configures a fail-open egress-check run.
type Options struct {
	ConfigFile, EventsDir string
	DeleteConfig          bool
	imdsURL               string
	now                   func() time.Time
}

type endpointPlan struct {
	azEnvironment, mcrBase string
	urls                   []string
}

type cloudEndpointSpec struct {
	defaultMCR, loginURL, mgmtURL string
	includeCDN                    bool
	tailURLs                      []string
}

var (
	defaultTailURLs = []string{"https://packages.microsoft.com", "https://packages.aks.azure.com/acs-mirror/healthz"}
	publicCloudSpec = cloudEndpointSpec{mcrPublicHost, "https://login.microsoftonline.com", "https://management.azure.com", true, defaultTailURLs}
	usGovCloudSpec  = cloudEndpointSpec{mcrPublicHost, "https://login.microsoftonline.us", "https://management.usgovcloudapi.net", false, defaultTailURLs}
	cloudSpecs      = map[string]cloudEndpointSpec{
		"AZURECLOUD": publicCloudSpec,
		strings.ToUpper(helpers.DefaultCloudName):       publicCloudSpec,
		"AZUREUSGOVERNMENT":                             usGovCloudSpec,
		strings.ToUpper(helpers.AzureUSGovernmentCloud): usGovCloudSpec,
		strings.ToUpper(helpers.AzureChinaCloud): {
			"mcr.azure.cn", "https://login.chinacloudapi.cn", "https://management.chinacloudapi.cn", false,
			[]string{"https://packages.microsoft.com", "https://mirror.azk8s.cn"},
		},
		strings.ToUpper(helpers.AzureGermanCloud): {
			mcrPublicHost, "https://login.microsoftonline.de", "https://management.microsoftazure.de", false, defaultTailURLs,
		},
	}
	sovereignPrefixes = [][2]string{
		{"usnat", "USNatCloud"}, {"ussec", "USSecCloud"}, {"bleu", "AzureBleuCloud"},
		{"delos", "AzureGermanyCloud"}, {"singapore", "AzureSingaporeCloud"},
	}
)

func (c Config) skipReason() string {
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

// Run executes egress-check fail-open so CLI exit always stays 0.
func Run(ctx context.Context, opts Options) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("egress-check panicked (fail-open)", "panic", r)
		}
	}()
	slog.Info("aks-node-controller egress-check started")
	if opts.ConfigFile == "" {
		slog.Warn("egress-check skipped: --config-file is required (fail-open)")
		return
	}
	cfg, err := loadConfig(opts.ConfigFile, opts.DeleteConfig)
	if err != nil {
		slog.Warn("egress-check could not load config (fail-open)", "path", opts.ConfigFile, "error", err)
		return
	}
	runConfig(ctx, cfg, opts)
}

func runConfig(ctx context.Context, cfg Config, opts Options) {
	nowFn := opts.now
	if nowFn == nil {
		nowFn = time.Now
	}
	startTime := nowFn()
	if reason := cfg.skipReason(); reason != "" {
		slog.Info("egress-check skipped", "reason", reason)
		return
	}
	plan := buildEndpointPlan(resolveAzEnvironment(ctx, cfg, opts.imdsURL), cfg.MCRRepositoryBase)
	result := (&prober{proxy: effectiveProxyConfig(cfg)}).run(ctx, plan)
	if opts.EventsDir == "" {
		slog.Warn("egress-check skipped writing telemetry event: empty events-dir")
		return
	}
	eventPath, err := writeEvent(opts.EventsDir, buildEvent(plan.azEnvironment, result, startTime, nowFn()))
	if err != nil {
		slog.Warn("egress-check failed to record telemetry event (fail-open)", "path", opts.EventsDir, "error", err)
		return
	}
	slog.Info("egress-check completed", "azEnvironment", plan.azEnvironment,
		"checked", len(result.checked), "blocked", len(result.blocked), "incomplete", len(result.incomplete), "path", eventPath)
}

func loadConfig(path string, deleteAfterRead bool) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read egress-check config %s: %w", path, err)
	}
	if deleteAfterRead {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("egress-check failed to remove config handoff file", "path", path, "error", err)
		}
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("decode egress-check config %s: %w", path, err)
	}
	return cfg, nil
}

func resolveAzEnvironment(ctx context.Context, cfg Config, imdsURL string) string {
	if cfg.IsCustomCloud || strings.EqualFold(cfg.TargetEnvironment, helpers.AzureStackCloud) ||
		strings.EqualFold(cfg.TargetEnvironment, helpers.AksCustomCloudName) {
		return strings.TrimSpace(cfg.TargetEnvironment)
	}
	if imdsURL == "" {
		imdsURL = common.IMDSInstanceComputeURL
	}
	var doc struct {
		AzEnvironment string `json:"azEnvironment"`
	}
	if err := common.GetIMDSJSON(ctx, imdsURL, imdsMaxBodyBytes, &doc); err != nil {
		slog.Info("egress-check IMDS azEnvironment lookup failed; using fallback", "error", err)
	} else if azEnv := strings.TrimSpace(doc.AzEnvironment); azEnv != "" {
		return azEnv
	}
	normalized := strings.ToLower(strings.Join(strings.Fields(cfg.Location), ""))
	for _, p := range sovereignPrefixes {
		if strings.HasPrefix(normalized, p[0]) {
			return p[1]
		}
	}
	return strings.TrimSpace(cfg.TargetEnvironment)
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
	plan.urls = append(plan.urls, "https://"+mcrBase, spec.loginURL, spec.mgmtURL)
	plan.urls = append(plan.urls, spec.tailURLs...)
	return plan
}
