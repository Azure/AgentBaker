// Package egresscheck probes cloud egress endpoints after node provisioning
// and records the result as a WALinuxAgent telemetry event.
package egresscheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Azure/agentbaker/aks-node-controller/common"
	"github.com/Azure/agentbaker/aks-node-controller/helpers"
)

const (
	defaultIMDSComputeURL = "http://169.254.169.254/metadata/instance/compute?api-version=2025-04-07&format=json"

	// mcrCDNAliasHost is the public MCR CDN alias probed with mcr.microsoft.com Host and SNI.
	mcrCDNAliasHost = "mcr-0001.mcr-msedge.net"
	mcrCDNAliasURL  = "https://" + mcrCDNAliasHost
	mcrPublicHost   = "mcr.microsoft.com"

	imdsDialTimeout           = 1 * time.Second
	imdsTLSHandshakeTimeout   = 1 * time.Second
	imdsResponseHeaderTimeout = 1 * time.Second
	imdsFetchTimeout          = 2 * time.Second
	imdsMaxBodyBytes          = 64 * 1024
)

// Config carries the pre-cleanup provisioning inputs needed by egress-check.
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

// Options configures a single fail-open execution of egress-check.
type Options struct {
	ConfigFile   string
	DeleteConfig bool
	EventsDir    string

	// imdsURL and now override defaults in unit tests.
	imdsURL string
	now     func() time.Time
}

// endpointPlan describes the endpoints to probe for a resolved Azure cloud.
type endpointPlan struct {
	azEnvironment string
	mcrBase       string
	urls          []string
	probeMCRData  bool
}

type cloudEndpointSpec struct {
	canonicalEnv string
	defaultMCR   string
	includeCDN   bool
	extraMCR     []string
	loginURL     string
	mgmtURL      string
	tailURLs     []string
	probeMCRData bool
}

var (
	defaultTailURLs = []string{
		"https://packages.microsoft.com",
		"https://packages.aks.azure.com/acs-mirror/healthz",
	}

	publicCloudSpec = cloudEndpointSpec{
		defaultMCR:   mcrPublicHost,
		includeCDN:   true,
		loginURL:     "https://login.microsoftonline.com",
		mgmtURL:      "https://management.azure.com",
		tailURLs:     defaultTailURLs,
		probeMCRData: true,
	}
	usGovCloudSpec = cloudEndpointSpec{
		defaultMCR:   mcrPublicHost,
		loginURL:     "https://login.microsoftonline.us",
		mgmtURL:      "https://management.usgovcloudapi.net",
		tailURLs:     defaultTailURLs,
		probeMCRData: true,
	}
	chinaCloudSpec = cloudEndpointSpec{
		defaultMCR: "mcr.azure.cn",
		extraMCR:   []string{"https://mcr.azk8s.cn"},
		loginURL:   "https://login.chinacloudapi.cn",
		mgmtURL:    "https://management.chinacloudapi.cn",
		tailURLs: []string{
			"https://packages.microsoft.com",
			"https://mirror.azk8s.cn",
		},
		probeMCRData: true,
	}
	germanCloudSpec = cloudEndpointSpec{
		defaultMCR:   mcrPublicHost,
		loginURL:     "https://login.microsoftonline.de",
		mgmtURL:      "https://management.microsoftazure.de",
		tailURLs:     defaultTailURLs,
		probeMCRData: true,
	}

	cloudEndpointSpecs = map[string]cloudEndpointSpec{
		"AZURECLOUD": withCanonicalEnv(publicCloudSpec, "AZURECLOUD"),
		strings.ToUpper(helpers.DefaultCloudName):       withCanonicalEnv(publicCloudSpec, "AZUREPUBLICCLOUD"),
		"AZUREUSGOVERNMENT":                             withCanonicalEnv(usGovCloudSpec, "AZUREUSGOVERNMENT"),
		strings.ToUpper(helpers.AzureUSGovernmentCloud): withCanonicalEnv(usGovCloudSpec, "AZUREUSGOVERNMENTCLOUD"),
		strings.ToUpper(helpers.AzureChinaCloud):        withCanonicalEnv(chinaCloudSpec, "AZURECHINACLOUD"),
		strings.ToUpper(helpers.AzureGermanCloud):       withCanonicalEnv(germanCloudSpec, "AZUREGERMANCLOUD"),
	}
)

func withCanonicalEnv(spec cloudEndpointSpec, canonicalEnv string) cloudEndpointSpec {
	spec.canonicalEnv = canonicalEnv
	return spec
}

// skipReason returns a non-empty reason when egress telemetry should be skipped.
// Matches cse_start.sh gating: skip during pre-provision bake, reruns after
// provision.complete existed, empty OutboundCommand, or bootstrap-profile clusters.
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

// Run executes the egress check fail-open: it recovers panics and logs any error
// so `aks-node-controller egress-check` always exits 0.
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

	azEnv := resolveAzEnvironment(ctx, cfg, opts.imdsURL)
	plan := buildEndpointPlan(azEnv, cfg.MCRRepositoryBase)

	p := &prober{
		proxy: effectiveProxyConfig(cfg),
	}

	result := p.run(ctx, plan)
	endTime := nowFn()

	event := buildEvent(plan.azEnvironment, result, startTime, endTime)

	if opts.EventsDir == "" {
		slog.Warn("egress-check skipped writing telemetry event: empty events-dir")
		return
	}

	eventPath, err := writeEvent(opts.EventsDir, event)
	if err != nil {
		slog.Warn("egress-check failed to record telemetry event (fail-open)", "path", opts.EventsDir, "error", err)
		return
	}

	slog.Info("egress-check completed",
		"azEnvironment", plan.azEnvironment,
		"checked", len(result.checked),
		"blocked", len(result.blocked),
		"incomplete", len(result.incomplete),
		"path", eventPath,
	)
}

// loadConfig reads a JSON Config from path. When deleteAfterRead is true, path is
// unlinked immediately after reading so proxy credentials never linger on disk.
func loadConfig(path string, deleteAfterRead bool) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read egress-check config %s: %w", path, err)
	}
	if deleteAfterRead {
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			slog.Warn("egress-check failed to remove config handoff file", "path", path, "error", removeErr)
		}
	}
	var cfg Config
	if err = json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("decode egress-check config %s: %w", path, err)
	}
	return cfg, nil
}

// resolveAzEnvironment resolves the Azure cloud environment matching cse_start.sh:
//  1. Custom clouds always use TargetEnvironment (never IMDS).
//  2. Otherwise query IMDS compute.azEnvironment (link-local, never proxied).
//  3. If IMDS is unavailable or empty, map sovereign Location prefixes before falling back
//     to TargetEnvironment (because parser defaults them to AzurePublicCloud).
func resolveAzEnvironment(ctx context.Context, cfg Config, imdsURL string) string {
	if cfg.IsCustomCloud ||
		strings.EqualFold(cfg.TargetEnvironment, helpers.AzureStackCloud) ||
		strings.EqualFold(cfg.TargetEnvironment, helpers.AksCustomCloudName) {
		return strings.TrimSpace(cfg.TargetEnvironment)
	}
	azEnv, err := fetchIMDSAzEnvironment(ctx, imdsURL)
	if err == nil && azEnv != "" {
		return azEnv
	}
	if err != nil {
		slog.Info("egress-check IMDS azEnvironment lookup failed; using fallback", "error", err)
	}
	if sovereign := sovereignCloudFromLocation(cfg.Location); sovereign != "" {
		return sovereign
	}
	return strings.TrimSpace(cfg.TargetEnvironment)
}

func fetchIMDSAzEnvironment(ctx context.Context, imdsURL string) (string, error) {
	if imdsURL == "" {
		imdsURL = defaultIMDSComputeURL
	}
	transport := common.NewBaseTransport(common.HTTPTransportOptions{
		DialTimeout:           imdsDialTimeout,
		TLSHandshakeTimeout:   imdsTLSHandshakeTimeout,
		ResponseHeaderTimeout: imdsResponseHeaderTimeout,
	})
	defer transport.CloseIdleConnections()

	reqCtx, cancel := context.WithTimeout(ctx, imdsFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, imdsURL, nil)
	if err != nil {
		return "", fmt.Errorf("build IMDS request: %w", err)
	}
	req.Header.Set("Metadata", "true")

	resp, err := transport.RoundTrip(req)
	if err != nil {
		return "", fmt.Errorf("fetch IMDS compute metadata: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("IMDS returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, imdsMaxBodyBytes))
	if err != nil {
		return "", fmt.Errorf("read IMDS response: %w", err)
	}

	var doc struct {
		AzEnvironment string `json:"azEnvironment"`
	}
	if err = json.Unmarshal(body, &doc); err != nil {
		return "", fmt.Errorf("decode IMDS response: %w", err)
	}
	return strings.TrimSpace(doc.AzEnvironment), nil
}

func sovereignCloudFromLocation(location string) string {
	normalized := strings.ToLower(strings.Join(strings.Fields(location), ""))
	switch {
	case strings.HasPrefix(normalized, "usnat"):
		return "USNatCloud"
	case strings.HasPrefix(normalized, "ussec"):
		return "USSecCloud"
	case strings.HasPrefix(normalized, "bleu"):
		return "AzureBleuCloud"
	case strings.HasPrefix(normalized, "delos"):
		return "AzureGermanyCloud"
	case strings.HasPrefix(normalized, "singapore"):
		return "AzureSingaporeCloud"
	default:
		return ""
	}
}

// normalizeMCRRepositoryBase strips any leading http:// or https:// scheme, trims
// trailing slashes, and lowercases the configured MCR base host.
func normalizeMCRRepositoryBase(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	return strings.TrimRight(s, "/")
}

// buildEndpointPlan returns the cloud-specific endpoint probe plan matching cse_helpers.sh.
// Unknown or empty cloud names yield an empty URL list so telemetry records Skipped: true.
func buildEndpointPlan(azEnvironment, mcrRepositoryBase string) endpointPlan {
	env := strings.ToUpper(strings.TrimSpace(azEnvironment))
	plan := endpointPlan{azEnvironment: env}

	spec, ok := cloudEndpointSpecs[env]
	if !ok {
		return plan
	}
	plan.azEnvironment = spec.canonicalEnv

	mcrBase := normalizeMCRRepositoryBase(mcrRepositoryBase)
	if mcrBase == "" {
		mcrBase = spec.defaultMCR
	}
	plan.mcrBase = mcrBase
	plan.probeMCRData = spec.probeMCRData

	if spec.includeCDN && mcrBase == mcrPublicHost {
		plan.urls = append(plan.urls, mcrCDNAliasURL)
	}
	plan.urls = append(plan.urls, "https://"+mcrBase)
	plan.urls = append(plan.urls, spec.extraMCR...)
	plan.urls = append(plan.urls, spec.loginURL, spec.mgmtURL)
	plan.urls = append(plan.urls, spec.tailURLs...)
	return plan
}
