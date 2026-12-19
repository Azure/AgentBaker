package egresscheck

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/agentbaker/aks-node-controller/helpers"
	"github.com/Azure/agentbaker/aks-node-controller/imds"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/http/httpproxy"
)

func TestResolveAzEnvironmentAndEndpointPlan(t *testing.T) {
	var imdsHit atomic.Bool
	imdsOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		imdsHit.Store(true)
		assert.Equal(t, "true", r.Header.Get("Metadata"))
		_, _ = w.Write([]byte(`{"azEnvironment":"AzureUSGovernmentCloud"}`))
	}))
	defer imdsOK.Close()

	imdsFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }))
	defer imdsFail.Close()
	check := Check{metadata: imds.Client{BaseURL: imdsOK.URL}, fallbackEnvironment: "USNatCloud"}

	// Custom cloud bypasses IMDS.
	check.targetEnvironment = helpers.AksCustomCloudName
	assert.Equal(t, helpers.AksCustomCloudName, check.resolveAzEnvironment(t.Context()))
	assert.False(t, imdsHit.Load())

	// IMDS wins when available.
	check.targetEnvironment = "AzurePublicCloud"
	assert.Equal(t, "AzureUSGovernmentCloud", check.resolveAzEnvironment(t.Context()))
	assert.True(t, imdsHit.Load())

	// IMDS failure falls back to the snapshot taken in Prepare.
	check.metadata.BaseURL = imdsFail.URL
	assert.Equal(t, "USNatCloud", check.resolveAzEnvironment(t.Context()))

	direct := proxyFunc(httpproxy.Config{})
	plan := buildEndpointPlan("AzurePublicCloud", mcrPublicHost, direct)
	assert.Equal(t, []string{
		"https://mcr-0001.mcr-msedge.net", "https://mcr.microsoft.com",
		"https://login.microsoftonline.com", "https://management.azure.com",
		"https://packages.microsoft.com", "https://packages.aks.azure.com/acs-mirror/healthz",
	}, plan.urls())
	assert.Equal(t, mcrPublicHost, plan.mcrBase)
	assert.Equal(t, plan.urls(), buildEndpointPlan(" AzureCloud ", mcrPublicHost, direct).urls())

	custom := buildEndpointPlan("AzureCloud", "mcr.sovcloud-azure.fr", direct)
	assert.Equal(t, "mcr.sovcloud-azure.fr", custom.mcrBase)
	assert.NotContains(t, custom.urls(), mcrCDNAliasURL)
	assert.Contains(t, custom.urls(), "https://mcr.sovcloud-azure.fr")

	gov := buildEndpointPlan("AzureUSGovernmentCloud", mcrPublicHost, direct)
	assert.Equal(t, []string{
		"https://mcr.microsoft.com", "https://login.microsoftonline.us", "https://management.usgovcloudapi.net",
		"https://packages.microsoft.com", "https://packages.aks.azure.com/acs-mirror/healthz",
	}, gov.urls())
	assert.Equal(t, gov.urls(), buildEndpointPlan("azureusgovernment", mcrPublicHost, direct).urls())

	china := buildEndpointPlan("AzureChinaCloud", "mcr.azure.cn", direct)
	assert.Equal(t, "mcr.azure.cn", china.mcrBase)
	assert.Equal(t, []string{
		"https://mcr.azure.cn", "https://login.chinacloudapi.cn", "https://management.chinacloudapi.cn",
		"https://packages.microsoft.com", "https://packages.aks.azure.com/acs-mirror/healthz",
	}, china.urls())

	// A proxy that carries MCR traffic removes the CDN alias from the plan, and the alias carries the MCR host override.
	proxied := proxyFunc(httpproxy.Config{HTTPSProxy: "http://p:8080"})
	assert.Equal(t, []target{{mcrCDNAliasURL, mcrPublicHost}, {url: "https://mcr.microsoft.com"}}, plan.targets[:2])
	assert.NotContains(t, buildEndpointPlan("AzurePublicCloud", mcrPublicHost, proxied).urls(), mcrCDNAliasURL)
	bypassed := proxyFunc(httpproxy.Config{HTTPSProxy: "http://p:8080", NoProxy: mcrCDNAliasHost + "," + mcrPublicHost})
	assert.Contains(t, buildEndpointPlan("AzurePublicCloud", mcrPublicHost, bypassed).urls(), mcrCDNAliasURL)

	for _, env := range []string{"", "USNatCloud", "USSecCloud", "AzureBleuCloud", "AzureGermanyCloud", "AzureGermanCloud", "akscustom"} {
		unknown := buildEndpointPlan(env, mcrPublicHost, direct)
		assert.Empty(t, unknown.urls())
		assert.Empty(t, unknown.mcrBase)
	}
}

func TestBuildEvent(t *testing.T) {
	start := time.Date(2026, 4, 20, 12, 34, 56, 123000000, time.UTC)
	end := start.Add(250 * time.Millisecond)

	ev := buildEvent("AZUREPUBLICCLOUD", probeResult{checked: []string{"https://mcr.microsoft.com"}}, start, end)
	assert.Equal(t, "AKS.CSE.egressCheck", ev.TaskName)
	assert.Equal(t, "Informational", ev.EventLevel)
	assert.NotContains(t, ev.Message, "| startTime=")

	blockedEv := buildEvent("AZUREPUBLICCLOUD", probeResult{checked: []string{"https://mcr.microsoft.com"}, blocked: []string{"https://mcr.microsoft.com: timeout"}}, start, end)
	assert.Equal(t, "Error", blockedEv.EventLevel)
	var msg eventMessage
	require.NoError(t, json.Unmarshal([]byte(blockedEv.Message), &msg))
	assert.Equal(t, []string{"https://mcr.microsoft.com"}, msg.Checked)
	assert.Equal(t, []string{"https://mcr.microsoft.com: timeout"}, msg.Blocked)
	assert.False(t, msg.Skipped)
	//nolint:testifylint // byte-exact compact JSON wire format
	assert.Equal(t, `{"AzEnvironment":"USNATCLOUD","Checked":[],"Blocked":[],"Skipped":true,"Incomplete":[],"SchemaVersion":1}`,
		buildEvent("USNATCLOUD", probeResult{}, start, end).Message)
}

func TestPrepareAndRun(t *testing.T) {
	// Missing inputs and non-regular files (directories, FIFOs) are fail-open no-ops without blocking.
	assert.Nil(t, prepare("", ""))
	assert.Nil(t, prepare(filepath.Join(t.TempDir(), "missing.json"), ""))
	nonRegDir := t.TempDir()
	assert.Nil(t, prepare(nonRegDir, ""))
	if runtime.GOOS != "windows" {
		fifoPath := filepath.Join(nonRegDir, "input.fifo")
		require.NoError(t, exec.CommandContext(t.Context(), "mkfifo", fifoPath).Run())
		assert.Nil(t, prepare(fifoPath, ""))
	}

	dir := t.TempDir()
	marker := filepath.Join(dir, "provision.complete")
	cfgPath := filepath.Join(dir, "aksnodeconfig.json")
	for _, invalid := range []string{`{invalid`, `{"version":"v1","outbound_command":"curl"}`} {
		require.NoError(t, os.WriteFile(cfgPath, []byte(invalid), 0o600))
		assert.Nil(t, prepare(cfgPath, marker))
	}
	const input = `{
		"version":"v1",
		"auth_config":{"subscription_id":"sub"},
		"api_server_config":{"api_server_name":"api"},
		"cluster_config":{"resource_group":"rg","location":"US Nat East","cluster_network_config":{"vnet_name":"vnet","route_table":"rt"}},
		"outbound_command":"curl",
		"http_proxy_config":{"http_proxy":"http://p:8080","https_proxy":"http://p:8443","no_proxy_entries":["127.0.0.1","localhost"]}
	}`
	require.NoError(t, os.WriteFile(cfgPath, []byte(input), 0o600))
	check := prepare(cfgPath, marker)
	require.NotNil(t, check)
	assert.Equal(t, "USNatCloud", check.fallbackEnvironment)
	assert.Equal(t, httpproxy.Config{
		HTTPSProxy: "http://p:8443",
		NoProxy:    "127.0.0.1,localhost",
	}, check.proxy)

	// Prepare respects platform gating (nil on non-Linux, non-nil on Linux).
	if runtime.GOOS != "linux" {
		assert.Nil(t, Prepare(cfgPath, marker, false))
	} else {
		assert.NotNil(t, Prepare(cfgPath, marker, false))
	}
	assert.Nil(t, Prepare(cfgPath, marker, true))

	// Do not schedule a check for a node that has already provisioned.
	require.NoError(t, os.WriteFile(marker, nil, 0o600))
	assert.Nil(t, prepare(cfgPath, marker))

	// Missing proxy fields must stay empty even when ANC inherits proxy settings.
	t.Setenv("HTTP_PROXY", "http://env-http:8080")
	t.Setenv("https_proxy", "http://env-https:8443")
	t.Setenv("NO_PROXY", "*")
	for _, tc := range []struct {
		loc, extra, wantEnv, wantMCR, wantFallback string
	}{
		{"westus2", `"outbound_command":"curl","pre_provision_only":true`, "", "", ""},
		{"westus2", `"outbound_command":"  "`, "", "", ""},
		{"westus2", `"outbound_command":"curl","bootstrap_profile_container_registry_server":"acr.io"`, "", "", ""},
		{"westus2", `"outbound_command":"curl"`, "AzurePublicCloud", "mcr.microsoft.com", "AzurePublicCloud"},
		{"chinaeast2", `"outbound_command":"curl"`, "AzureChinaCloud", "mcr.azure.cn", "AzureChinaCloud"},
		{"usgovvirginia", `"outbound_command":"curl"`, "AzureUSGovernmentCloud", "mcr.microsoft.com", "AzureUSGovernmentCloud"},
		{"germanycentral", `"outbound_command":"curl"`, "AzureGermanCloud", "mcr.microsoft.com", "AzureGermanCloud"},
		{"usnatwest", `"outbound_command":"curl"`, "AzurePublicCloud", "mcr.microsoft.eaglex.ic.gov", "USNatCloud"},
		{"ussecwest", `"outbound_command":"curl"`, "AzurePublicCloud", "mcr.microsoft.scloud", "USSecCloud"},
		{"bleufrancecentral", `"outbound_command":"curl"`, "AzurePublicCloud", "mcr.sovcloud-azure.fr", "AzureBleuCloud"},
		{"deloscloudcentral", `"outbound_command":"curl"`, "AzurePublicCloud", "mcr.sovcloud-azure.de", "AzureGermanyCloud"},
		{"singaporecentral", `"outbound_command":"curl"`, "AzurePublicCloud", "mcr.microsoft.com", "AzureSingaporeCloud"},
		{"westus2", `"custom_cloud_config":{"custom_cloud_env_name":"akscustom"},"outbound_command":"curl"`, "akscustom", "mcr.microsoft.com", "akscustom"},
	} {
		p := filepath.Join(t.TempDir(), "aksnodeconfig.json")
		input := `{"auth_config":{"subscription_id":"sub"},"api_server_config":{"api_server_name":"api"},"cluster_config":{"resource_group":"rg","location":"` + tc.loc + `","cluster_network_config":{"vnet_name":"vnet","route_table":"rt"}},"version":"v1",` + tc.extra + `}`
		require.NoError(t, os.WriteFile(p, []byte(input), 0o600))
		c := prepare(p, "")
		if tc.wantEnv == "" {
			assert.Nil(t, c, tc.extra)
			continue
		}
		require.NotNil(t, c, tc.loc)
		assert.Equal(t, tc.wantEnv, c.targetEnvironment, tc.loc)
		assert.Equal(t, tc.wantMCR, c.mcrHost, tc.loc)
		assert.Equal(t, tc.wantFallback, c.fallbackEnvironment, tc.loc)
		assert.Empty(t, c.proxy, tc.loc)
	}

	// Run uses the snapshot even after provisioning deletes the input file.
	imdsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"azEnvironment":"USNatCloud"}`))
	}))
	defer imdsSrv.Close()

	check.metadata.BaseURL = imdsSrv.URL
	require.NoError(t, os.Remove(cfgPath))

	logger := helpers.NewEventLogger(filepath.Join(dir, "events"))
	check.Run(t.Context(), logger)
	events := logger.Events()
	require.Len(t, events, 1)
	assert.Equal(t, "AKS.CSE.egressCheck", events[0].TaskName)
	assert.Equal(t, "1.23", events[0].Version)
	assert.JSONEq(t, `{"AzEnvironment":"USNATCLOUD","Checked":[],"Blocked":[],"Skipped":true,"Incomplete":[],"SchemaVersion":1}`, events[0].Message)

	// Panic recovery is fail-open.
	assert.NotPanics(t, func() {
		//nolint:staticcheck // SA1012: intentionally passing nil context to trigger panic recovery in Run.
		(&Check{}).Run(nil, logger)
	})
}

func TestRunRespectsParentCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	imdsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	}))
	defer imdsSrv.Close()

	check := &Check{
		metadata: imds.Client{BaseURL: imdsSrv.URL},
	}
	eventDir := filepath.Join(t.TempDir(), "events")
	check.Run(ctx, helpers.NewEventLogger(eventDir))
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	assert.NoDirExists(t, eventDir)
}
