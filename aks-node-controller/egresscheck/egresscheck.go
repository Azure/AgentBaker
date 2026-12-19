// Package egresscheck probes cloud egress endpoints after node provisioning
// and records the result as a WALinuxAgent telemetry event.
package egresscheck

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/Azure/agentbaker/aks-node-controller/helpers"
	"github.com/Azure/agentbaker/aks-node-controller/imds"
	"github.com/Azure/agentbaker/aks-node-controller/parser"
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
	// fallbackEnvironment is used when IMDS is unavailable. Sovereign regions must not
	// fall back to public endpoints, so it comes from the shared location table.
	fallbackEnvironment string
	proxy               httpproxy.Config
	metadata            imds.Client
}

// target is one HEAD request. hostOverride sets Host and SNI for the MCR CDN alias.
type target struct{ url, hostOverride string }

type endpointPlan struct {
	azEnvironment, mcrBase string
	targets                []target
}

func (p endpointPlan) urls() []string {
	urls := make([]string, len(p.targets))
	for i, t := range p.targets {
		urls[i] = t.url
	}
	return urls
}

// Prepare snapshots AKSNodeConfig before provisioning removes it. NBC-only nodes
// skip the diagnostic rather than depending on the rendered shell command.
// Dry runs and non-Linux hosts never schedule a check.
func Prepare(provisionConfigPath, provisionCompletePath string, dryRun bool) *Check {
	if dryRun || runtime.GOOS != "linux" {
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
	cfg, err := nodeconfigutils.LoadValidatedConfigurationV1(provisionConfigPath)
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
	targetEnvironment := parser.GetTargetEnvironment(cfg)
	fallbackEnvironment, _, _ := helpers.LookupSovereignLocation(parser.GetCloudLocation(cfg))
	return &Check{
		mcrHost:             strings.TrimSuffix(parser.GetMCRRepositoryBase(cfg), "/"),
		targetEnvironment:   targetEnvironment,
		fallbackEnvironment: cmp.Or(fallbackEnvironment, targetEnvironment),
		proxy: httpproxy.Config{
			HTTPSProxy: proxy.GetHttpsProxy(),
			NoProxy:    strings.Join(proxy.GetNoProxyEntries(), ","),
		},
	}
}

// Run executes the prepared egress check synchronously with a bounded timeout.
// It is fail-open.
func (c *Check) Run(ctx context.Context, logger *helpers.EventLogger) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("egress-check panicked (fail-open)", "panic", r)
		}
	}()
	runCtx, cancel := context.WithTimeout(ctx, defaultRunTimeout)
	defer cancel()
	startTime := time.Now()
	proxyFn := proxyFunc(c.proxy)
	plan := buildEndpointPlan(c.resolveAzEnvironment(runCtx), c.mcrHost, proxyFn)
	result := (&prober{proxyFn: proxyFn}).run(runCtx, plan)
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

func (c *Check) resolveAzEnvironment(ctx context.Context) string {
	if c.targetEnvironment == helpers.AksCustomCloudName {
		return c.targetEnvironment
	}
	if compute, err := c.metadata.GetCompute(ctx); err != nil {
		slog.Info("egress-check IMDS azEnvironment lookup failed; using fallback", "error", err)
	} else if azEnv := strings.TrimSpace(compute.AzEnvironment); azEnv != "" {
		return azEnv
	}
	return c.fallbackEnvironment
}

// buildEndpointPlan owns routing policy. The CDN alias is public-cloud only and is skipped
// when a proxy would carry it, because CONNECT must target the real registry host.
func buildEndpointPlan(azEnvironment, mcrHost string, proxyFn func(*http.Request) (*url.URL, error)) endpointPlan {
	plan := endpointPlan{azEnvironment: strings.ToUpper(strings.TrimSpace(azEnvironment))}
	var public bool
	var login, resourceManager string
	switch plan.azEnvironment {
	case strings.ToUpper(helpers.DefaultCloudName), "AZURECLOUD":
		public, login, resourceManager = true, "https://login.microsoftonline.com", "https://management.azure.com"
	case strings.ToUpper(helpers.AzureUSGovernmentCloud), "AZUREUSGOVERNMENT":
		login, resourceManager = "https://login.microsoftonline.us", "https://management.usgovcloudapi.net"
	case strings.ToUpper(helpers.AzureChinaCloud):
		login, resourceManager = "https://login.chinacloudapi.cn", "https://management.chinacloudapi.cn"
	default:
		return plan
	}
	plan.mcrBase = mcrHost
	if public && mcrHost == mcrPublicHost && !usesProxy(proxyFn, mcrCDNAliasHost, mcrPublicHost) {
		plan.targets = append(plan.targets, target{mcrCDNAliasURL, mcrPublicHost})
	}
	for _, u := range []string{"https://" + mcrHost, login, resourceManager,
		"https://packages.microsoft.com", "https://packages.aks.azure.com/acs-mirror/healthz"} {
		plan.targets = append(plan.targets, target{url: u})
	}
	return plan
}
