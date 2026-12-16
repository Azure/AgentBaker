// Package egresscheck probes cloud egress endpoints after node provisioning
// and records the result as a WALinuxAgent telemetry event.
package egresscheck

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/Azure/agentbaker/aks-node-controller/common"
	"github.com/Azure/agentbaker/aks-node-controller/helpers"
	"github.com/Azure/agentbaker/aks-node-controller/pkg/nodeconfigutils"
)

const (
	defaultRunTimeout = 15 * time.Second
	mcrCDNAliasHost   = "mcr-0001.mcr-msedge.net"
	mcrCDNAliasURL    = "https://" + mcrCDNAliasHost
	mcrPublicHost     = "mcr.microsoft.com"

	imdsInstanceComputeURL    = "http://169.254.169.254/metadata/instance/compute?api-version=2025-04-07&format=json"
	imdsDialTimeout           = 1 * time.Second
	imdsResponseHeaderTimeout = 1 * time.Second
	imdsFetchTimeout          = 2 * time.Second
	imdsMaxBodyBytes          = 64 * 1024
)

// config carries the pre-cleanup provisioning inputs needed by egresscheck.
type config struct {
	MCRRepositoryBase                       string
	OutboundCommand                         string
	BootstrapProfileContainerRegistryServer string
	PreProvisionOnly                        bool
	TargetEnvironment                       string
	IsCustomCloud                           bool
	Location                                string
	HTTPProxy                               string
	HTTPSProxy                              string
	NoProxy                                 string
	AlreadyComplete                         bool
}

// Check holds pre-loaded in-memory egress-check inputs ready to run after
// provisioning finishes and input files have been cleaned up.
type Check struct {
	cfg       config
	eventsDir string
	imdsURL   string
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
	// Unrecognized sovereign clouds intentionally map to their own AzEnvironment with
	// no cloudSpecs entry so buildEndpointPlan yields Skipped: true instead of falsely
	// probing public mcr.microsoft.com when IMDS is unreachable.
	sovereignPrefixes = [][2]string{
		{"usnat", "USNatCloud"}, {"ussec", "USSecCloud"}, {"bleu", "AzureBleuCloud"},
		{"delos", "AzureGermanyCloud"}, {"singapore", "AzureSingaporeCloud"},
	}
)

// Prepare loads the egress-check settings from the active provisioning input file into memory
// before provisioning executes and cleans up the input files. Returns nil on non-Linux
// platforms or if no valid input can be loaded (fail-open).
func Prepare(provisionConfigPath, nbcCmdPath, provisionCompletePath, eventsDir string) *Check {
	if runtime.GOOS != "linux" {
		return nil
	}
	return prepare(provisionConfigPath, nbcCmdPath, provisionCompletePath, eventsDir)
}

func prepare(provisionConfigPath, nbcCmdPath, provisionCompletePath, eventsDir string) (check *Check) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("panic recovered while preparing egress-check (fail-open)", "panic", r)
			check = nil
		}
	}()
	var (
		cfg config
		err error
	)
	switch {
	case nbcCmdPath != "":
		cfg, err = loadConfigFromNBCCmd(nbcCmdPath)
	case provisionConfigPath != "":
		cfg, err = loadConfigFromProvisionConfig(provisionConfigPath)
	default:
		return nil
	}
	if err != nil {
		slog.Warn("egress-check could not load provisioning input (fail-open)", "error", err)
		return nil
	}
	if provisionCompletePath != "" {
		_, statErr := os.Stat(provisionCompletePath)
		cfg.AlreadyComplete = statErr == nil
	}
	return &Check{cfg: cfg, eventsDir: eventsDir}
}

// Run executes the prepared egress check synchronously with a bounded timeout.
// It is fail-open and safe to call on a nil receiver.
func (c *Check) Run(ctx context.Context) {
	if c == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			slog.Error("egress-check panicked (fail-open)", "panic", r)
		}
	}()
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultRunTimeout)
	defer cancel()
	c.run(runCtx)
}

func (c *Check) run(ctx context.Context) {
	startTime := time.Now()
	if reason := c.cfg.skipReason(); reason != "" {
		slog.Info("egress-check skipped", "reason", reason)
		return
	}
	plan := buildEndpointPlan(resolveAzEnvironment(ctx, c.cfg, c.imdsURL), c.cfg.MCRRepositoryBase)
	result := (&prober{proxy: effectiveProxyConfig(c.cfg)}).run(ctx, plan)
	if c.eventsDir == "" {
		slog.Warn("egress-check skipped writing telemetry event: empty events-dir")
		return
	}
	eventPath, err := writeEvent(c.eventsDir, buildEvent(plan.azEnvironment, result, startTime, time.Now()))
	if err != nil {
		slog.Warn("egress-check failed to record telemetry event (fail-open)", "path", c.eventsDir, "error", err)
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

func normalizeLocation(loc string) string {
	return strings.ToLower(strings.Join(strings.Fields(loc), ""))
}

func readRegularFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", path)
	}
	return os.ReadFile(path)
}

func loadConfigFromProvisionConfig(path string) (config, error) {
	data, err := readRegularFile(path)
	if err != nil {
		return config{}, fmt.Errorf("read provision config %s: %w", path, err)
	}
	v1Cfg, err := nodeconfigutils.UnmarshalConfigurationV1(data)
	if err != nil {
		return config{}, fmt.Errorf("decode provision config %s: %w", path, err)
	}
	loc := v1Cfg.GetClusterConfig().GetLocation()
	normLoc := normalizeLocation(loc)
	isCustomCloud := strings.EqualFold(v1Cfg.GetCustomCloudConfig().GetCustomCloudEnvName(), helpers.AksCustomCloudName)
	return config{
		MCRRepositoryBase:                       deriveMCRRepositoryBase(normLoc),
		OutboundCommand:                         v1Cfg.GetOutboundCommand(),
		BootstrapProfileContainerRegistryServer: v1Cfg.GetBootstrapProfileContainerRegistryServer(),
		PreProvisionOnly:                        v1Cfg.GetPreProvisionOnly(),
		TargetEnvironment:                       deriveTargetEnvironment(normLoc, isCustomCloud),
		IsCustomCloud:                           isCustomCloud,
		Location:                                loc,
		HTTPProxy:                               v1Cfg.GetHttpProxyConfig().GetHttpProxy(),
		HTTPSProxy:                              v1Cfg.GetHttpProxyConfig().GetHttpsProxy(),
		NoProxy:                                 strings.Join(v1Cfg.GetHttpProxyConfig().GetNoProxyEntries(), ","),
	}, nil
}

func deriveMCRRepositoryBase(normLoc string) string {
	switch {
	case strings.HasPrefix(normLoc, "china"):
		return "mcr.azure.cn/"
	case strings.HasPrefix(normLoc, "usnat"):
		return "mcr.microsoft.eaglex.ic.gov/"
	case strings.HasPrefix(normLoc, "ussec"):
		return "mcr.microsoft.scloud/"
	case strings.HasPrefix(normLoc, "bleu"):
		return "mcr.sovcloud-azure.fr/"
	case strings.HasPrefix(normLoc, "deloscloud"):
		return "mcr.sovcloud-azure.de/"
	default:
		return "mcr.microsoft.com/"
	}
}

func deriveTargetEnvironment(normLoc string, isCustomCloud bool) string {
	if isCustomCloud {
		return helpers.AksCustomCloudName
	}
	switch {
	case strings.HasPrefix(normLoc, "china"):
		return helpers.AzureChinaCloud
	case normLoc == "germanynortheast" || normLoc == "germanycentral":
		return helpers.AzureGermanCloud
	case strings.HasPrefix(normLoc, "usgov") || strings.HasPrefix(normLoc, "usdod"):
		return helpers.AzureUSGovernmentCloud
	default:
		return helpers.DefaultCloudName
	}
}

func loadConfigFromNBCCmd(path string) (config, error) {
	data, err := readRegularFile(path)
	if err != nil {
		return config{}, fmt.Errorf("read nbc-cmd %s: %w", path, err)
	}
	return parseConfigFromNBCCmdContent(string(data)), nil
}

// parseConfigFromNBCCmdContent scans an NBC bash one-liner and extracts only the
// non-sensitive egress-check assignments directly into typed config fields.
// Intentionally self-contained inside egresscheck (rather than shared with app.go)
// so deleting egresscheck/ removes this diagnostic cleanly without touching other packages.
func parseConfigFromNBCCmdContent(content string) config {
	var (
		cfg       config
		proxyVars string
	)
	parseShellAssignments(content, false, func(key, val string) {
		switch key {
		case "MCR_REPOSITORY_BASE":
			cfg.MCRRepositoryBase = val
		case "OUTBOUND_COMMAND":
			cfg.OutboundCommand = val
		case "BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER":
			cfg.BootstrapProfileContainerRegistryServer = val
		case "PRE_PROVISION_ONLY":
			cfg.PreProvisionOnly = strings.EqualFold(val, "true")
		case "TARGET_ENVIRONMENT":
			cfg.TargetEnvironment = val
		case "IS_CUSTOM_CLOUD":
			cfg.IsCustomCloud = strings.EqualFold(val, "true")
		case "LOCATION":
			cfg.Location = val
		case "HTTP_PROXY_URLS":
			cfg.HTTPProxy = val
		case "HTTPS_PROXY_URLS":
			cfg.HTTPSProxy = val
		case "NO_PROXY_URLS":
			cfg.NoProxy = val
		case "PROXY_VARS":
			proxyVars = val
		}
	})
	if proxyVars != "" {
		applyProxyVars(&cfg, proxyVars)
	}
	return cfg
}

func applyProxyVars(cfg *config, proxyVars string) {
	var lowerHTTP, upperHTTP, lowerHTTPS, upperHTTPS, lowerNo, upperNo string
	parseShellAssignments(proxyVars, true, func(key, val string) {
		if strings.ContainsRune(val, '$') {
			return
		}
		switch key {
		case "http_proxy":
			lowerHTTP = val
		case "HTTP_PROXY":
			upperHTTP = val
		case "https_proxy":
			lowerHTTPS = val
		case "HTTPS_PROXY":
			upperHTTPS = val
		case "no_proxy":
			lowerNo = val
		case "NO_PROXY":
			upperNo = val
		}
	})
	cfg.HTTPProxy = cmp.Or(cfg.HTTPProxy, lowerHTTP, upperHTTP)
	cfg.HTTPSProxy = cmp.Or(cfg.HTTPSProxy, lowerHTTPS, upperHTTPS)
	cfg.NoProxy = cmp.Or(cfg.NoProxy, lowerNo, upperNo)
}

func parseShellAssignments(content string, allowLower bool, onAssign func(key, val string)) {
	for i, n := 0, len(content); i < n; {
		for i < n && isShellDelim(content[i]) {
			i++
		}
		if i >= n {
			break
		}
		keyStart := i
		if !isShellKeyStart(content[i], allowLower) {
			i = skipShellToken(content, i)
			continue
		}
		for i < n && isShellKeyChar(content[i], allowLower) {
			i++
		}
		if i >= n || content[i] != '=' {
			i = skipShellToken(content, i)
			continue
		}
		key := content[keyStart:i]
		i++ // skip '='
		var val string
		val, i = parseShellValue(content, i, !allowLower)
		onAssign(key, val)
	}
}

func parseShellValue(content string, i int, splitAdjacent bool) (string, int) {
	n := len(content)
	var b strings.Builder
	for i < n {
		switch {
		case content[i] == '"', content[i] == '\'':
			q := content[i]
			i++
			for i < n && content[i] != q {
				b.WriteByte(content[i])
				i++
			}
			if i < n {
				i++
			}
		case isShellDelim(content[i]):
			return b.String(), i
		default:
			if splitAdjacent && looksLikeEnvAssignment(content, i) {
				return b.String(), i
			}
			b.WriteByte(content[i])
			i++
		}
	}
	return b.String(), i
}

func skipShellToken(content string, i int) int {
	for n := len(content); i < n && !isShellDelim(content[i]); {
		if q := content[i]; q == '"' || q == '\'' {
			i++
			for i < n && content[i] != q {
				i++
			}
		}
		if i < n {
			i++
		}
	}
	return i
}

func looksLikeEnvAssignment(content string, i int) bool {
	n := len(content)
	if i >= n || !isShellKeyStart(content[i], false) {
		return false
	}
	j := i + 1
	for j < n && isShellKeyChar(content[j], false) {
		j++
	}
	return j < n && content[j] == '='
}

func isShellDelim(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == ';' }

func isShellKeyStart(c byte, allowLower bool) bool {
	return (c >= 'A' && c <= 'Z') || (allowLower && c >= 'a' && c <= 'z') || c == '_'
}

func isShellKeyChar(c byte, allowLower bool) bool {
	return isShellKeyStart(c, allowLower) || (c >= '0' && c <= '9')
}

func resolveAzEnvironment(ctx context.Context, cfg config, imdsURL string) string {
	if cfg.IsCustomCloud || strings.EqualFold(cfg.TargetEnvironment, helpers.AzureStackCloud) ||
		strings.EqualFold(cfg.TargetEnvironment, helpers.AksCustomCloudName) {
		return strings.TrimSpace(cfg.TargetEnvironment)
	}
	if imdsURL == "" {
		imdsURL = imdsInstanceComputeURL
	}
	if azEnv, err := fetchIMDSAzEnvironment(ctx, imdsURL); err != nil {
		slog.Info("egress-check IMDS azEnvironment lookup failed; using fallback", "error", err)
	} else if azEnv != "" {
		return azEnv
	}
	normalized := normalizeLocation(cfg.Location)
	for _, p := range sovereignPrefixes {
		if strings.HasPrefix(normalized, p[0]) {
			return p[1]
		}
	}
	return strings.TrimSpace(cfg.TargetEnvironment)
}

func fetchIMDSAzEnvironment(ctx context.Context, imdsURL string) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, imdsFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, imdsURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Metadata", "true")
	tr := common.NewBaseTransport(common.HTTPTransportOptions{
		DialTimeout:           imdsDialTimeout,
		ResponseHeaderTimeout: imdsResponseHeaderTimeout,
	})
	defer tr.CloseIdleConnections()
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("imds returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, imdsMaxBodyBytes))
	if err != nil {
		return "", err
	}
	var doc struct {
		AzEnvironment string `json:"azEnvironment"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", err
	}
	return strings.TrimSpace(doc.AzEnvironment), nil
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
