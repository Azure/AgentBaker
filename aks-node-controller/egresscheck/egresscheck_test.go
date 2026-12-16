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
	"testing"
	"time"

	"github.com/Azure/agentbaker/aks-node-controller/helpers"
	"github.com/Azure/agentbaker/aks-node-controller/imds"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveAzEnvironmentAndEndpointPlan(t *testing.T) {
	imdsHit := false
	imdsOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		imdsHit = true
		assert.Equal(t, "true", r.Header.Get("Metadata"))
		_, _ = w.Write([]byte(`{"azEnvironment":"AzureUSGovernmentCloud"}`))
	}))
	defer imdsOK.Close()

	imdsFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }))
	defer imdsFail.Close()
	metadata := imds.Client{BaseURL: imdsOK.URL}

	// Custom cloud and AzureStack bypass IMDS.
	assert.Equal(t, "akscustom", resolveAzEnvironment(t.Context(), config{TargetEnvironment: "akscustom", Location: "usnatwest"}, metadata))
	assert.Equal(t, "AzureStackCloud", resolveAzEnvironment(t.Context(), config{TargetEnvironment: "AzureStackCloud"}, metadata))
	assert.False(t, imdsHit)

	// IMDS wins when available.
	assert.Equal(t, "AzureUSGovernmentCloud", resolveAzEnvironment(t.Context(), config{TargetEnvironment: "AzurePublicCloud", Location: "usnatwest"}, metadata))
	assert.True(t, imdsHit)

	// IMDS failure falls back to sovereign Location prefixes before TargetEnvironment.
	metadata.BaseURL = imdsFail.URL
	for _, tc := range [][2]string{
		{"usnatwest", "USNatCloud"}, {"ussecwest", "USSecCloud"},
		{"bleufrancecentral", "AzureBleuCloud"}, {"deloscloudcentral", "AzureGermanyCloud"},
		{"singaporecentral", "AzureSingaporeCloud"}, {"westus2", "AzurePublicCloud"},
	} {
		assert.Equal(t, tc[1], resolveAzEnvironment(t.Context(), config{Location: tc[0], TargetEnvironment: "AzurePublicCloud"}, metadata))
	}

	// Cloud endpoint plans and MCR_REPOSITORY_BASE normalization.
	plan := buildEndpointPlan("AzurePublicCloud", "")
	assert.Equal(t, []string{
		"https://mcr-0001.mcr-msedge.net", "https://mcr.microsoft.com",
		"https://login.microsoftonline.com", "https://management.azure.com",
		"https://packages.microsoft.com", "https://packages.aks.azure.com/acs-mirror/healthz",
	}, plan.urls)
	assert.Equal(t, mcrPublicHost, plan.mcrBase)

	custom := buildEndpointPlan("AzureCloud", "HTTPS://Custom.MCR.Example.COM///")
	assert.Equal(t, "custom.mcr.example.com", custom.mcrBase)
	assert.NotContains(t, custom.urls, mcrCDNAliasURL)
	assert.Contains(t, custom.urls, "https://custom.mcr.example.com")

	assert.Equal(t, []string{
		"https://mcr.microsoft.com", "https://login.microsoftonline.us", "https://management.usgovcloudapi.net",
		"https://packages.microsoft.com", "https://packages.aks.azure.com/acs-mirror/healthz",
	}, buildEndpointPlan("AzureUSGovernmentCloud", "").urls)

	china := buildEndpointPlan("AzureChinaCloud", "mcr.azure.cn/")
	assert.Equal(t, "mcr.azure.cn", china.mcrBase)
	assert.Equal(t, []string{
		"https://mcr.azure.cn", "https://login.chinacloudapi.cn", "https://management.chinacloudapi.cn",
		"https://packages.microsoft.com", "https://packages.aks.azure.com/acs-mirror/healthz",
	}, china.urls)

	assert.Equal(t, []string{
		"https://mcr.microsoft.com", "https://login.microsoftonline.de", "https://management.microsoftazure.de",
		"https://packages.microsoft.com", "https://packages.aks.azure.com/acs-mirror/healthz",
	}, buildEndpointPlan("AzureGermanCloud", "").urls)

	for _, env := range []string{"", "USNatCloud", "USSecCloud", "AzureBleuCloud", "akscustom"} {
		unknown := buildEndpointPlan(env, "")
		assert.Empty(t, unknown.urls)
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
	// Skip gates.
	assert.Empty(t, config{OutboundCommand: "x"}.skipReason())
	assert.Equal(t, "pre_provision_only", config{OutboundCommand: "x", PreProvisionOnly: true}.skipReason())
	assert.Equal(t, "provision_already_complete", config{OutboundCommand: "x", AlreadyComplete: true}.skipReason())
	assert.Equal(t, "empty_outbound_command", config{}.skipReason())
	assert.Equal(t, "bootstrap_profile_registry", config{OutboundCommand: "x", BootstrapProfileContainerRegistryServer: "acr.io"}.skipReason())

	// Nil receiver, missing inputs, and non-regular files (directories, FIFOs) are fail-open no-ops without blocking.
	var nilCheck *Check
	assert.NotPanics(t, func() { nilCheck.Run(t.Context(), nil) })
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
	assert.Equal(t, config{
		MCRRepositoryBase: "mcr.microsoft.eaglex.ic.gov/",
		OutboundCommand:   "curl",
		TargetEnvironment: "AzurePublicCloud",
		Location:          "usnateast",
		HTTPProxy:         "http://p:8080",
		HTTPSProxy:        "http://p:8443",
		NoProxy:           "127.0.0.1,localhost",
	}, check.cfg)

	// Prepare respects platform gating (nil on non-Linux, non-nil on Linux).
	if runtime.GOOS != "linux" {
		assert.Nil(t, Prepare(cfgPath, marker))
	} else {
		assert.NotNil(t, Prepare(cfgPath, marker))
	}

	// Pre-existing provision.complete sets AlreadyComplete=true.
	require.NoError(t, os.WriteFile(marker, nil, 0o600))
	checkDone := prepare(cfgPath, marker)
	require.NotNil(t, checkDone)
	assert.True(t, checkDone.cfg.AlreadyComplete)

	// ProvisionConfig extraction across clouds and proxy settings.
	for _, tc := range []struct {
		loc, extra, wantEnv, wantMCR string
		wantCustom, wantPreProv      bool
	}{
		{"westus2", `"outbound_command":"nc -vz mcr.microsoft.com 443","bootstrap_profile_container_registry_server":"acr.io","pre_provision_only":true,"http_proxy_config":{"http_proxy":"http://p:8080","https_proxy":"http://p:8443","no_proxy_entries":["127.0.0.1","localhost"]}`, "AzurePublicCloud", "mcr.microsoft.com/", false, true},
		{"chinaeast2", `"outbound_command":"nc -vz mcr.azure.cn 443"`, "AzureChinaCloud", "mcr.azure.cn/", false, false},
		{"usgovvirginia", `"outbound_command":"nc -vz mcr.microsoft.com 443"`, "AzureUSGovernmentCloud", "mcr.microsoft.com/", false, false},
		{"germanycentral", `"outbound_command":"nc -vz mcr.microsoft.com 443"`, "AzureGermanCloud", "mcr.microsoft.com/", false, false},
		{"usnatwest", `"outbound_command":"nc -vz x 443"`, "AzurePublicCloud", "mcr.microsoft.eaglex.ic.gov/", false, false},
		{"ussecwest", `"outbound_command":"nc -vz x 443"`, "AzurePublicCloud", "mcr.microsoft.scloud/", false, false},
		{"bleufrancecentral", `"outbound_command":"nc -vz x 443"`, "AzurePublicCloud", "mcr.sovcloud-azure.fr/", false, false},
		{"deloscloudcentral", `"outbound_command":"nc -vz x 443"`, "AzurePublicCloud", "mcr.sovcloud-azure.de/", false, false},
		{"westus2", `"custom_cloud_config":{"custom_cloud_env_name":"akscustom"},"outbound_command":"nc -vz mcr.microsoft.com 443"`, "akscustom", "mcr.microsoft.com/", true, false},
	} {
		p := filepath.Join(t.TempDir(), "aksnodeconfig.json")
		input := `{"auth_config":{"subscription_id":"sub"},"api_server_config":{"api_server_name":"api"},"cluster_config":{"resource_group":"rg","location":"` + tc.loc + `","cluster_network_config":{"vnet_name":"vnet","route_table":"rt"}},"version":"v1",` + tc.extra + `}`
		require.NoError(t, os.WriteFile(p, []byte(input), 0o600))
		c := prepare(p, "")
		require.NotNil(t, c, tc.loc)
		assert.Equal(t, tc.wantEnv, c.cfg.TargetEnvironment, tc.loc)
		assert.Equal(t, tc.wantMCR, c.cfg.MCRRepositoryBase, tc.loc)
		assert.Equal(t, tc.wantCustom, c.cfg.TargetEnvironment == "akscustom", tc.loc)
		assert.Equal(t, tc.wantPreProv, c.cfg.PreProvisionOnly, tc.loc)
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

	// Skipped check writes no event directory.
	skipEv := filepath.Join(dir, "skip-ev")
	(&Check{cfg: config{OutboundCommand: "x", PreProvisionOnly: true}}).Run(t.Context(), helpers.NewEventLogger(skipEv))
	assert.NoDirExists(t, skipEv)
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
		cfg:      config{OutboundCommand: "curl", Location: "usnateast"},
		metadata: imds.Client{BaseURL: imdsSrv.URL},
	}
	eventDir := filepath.Join(t.TempDir(), "events")
	check.Run(ctx, helpers.NewEventLogger(eventDir))
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	assert.NoDirExists(t, eventDir)
}
