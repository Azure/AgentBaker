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

	// Custom cloud and AzureStack bypass IMDS.
	assert.Equal(t, "akscustom", resolveAzEnvironment(t.Context(), config{IsCustomCloud: true, TargetEnvironment: "akscustom", Location: "usnatwest"}, imdsOK.URL))
	assert.Equal(t, "AzureStackCloud", resolveAzEnvironment(t.Context(), config{TargetEnvironment: "AzureStackCloud"}, imdsOK.URL))
	assert.False(t, imdsHit)

	// IMDS wins when available.
	assert.Equal(t, "AzureUSGovernmentCloud", resolveAzEnvironment(t.Context(), config{TargetEnvironment: "AzurePublicCloud", Location: "usnatwest"}, imdsOK.URL))
	assert.True(t, imdsHit)

	// IMDS failure falls back to sovereign Location prefixes before TargetEnvironment.
	for _, tc := range [][2]string{
		{"usnatwest", "USNatCloud"}, {"US Nat East", "USNatCloud"}, {"ussecwest", "USSecCloud"},
		{"bleufrancecentral", "AzureBleuCloud"}, {"deloscloudcentral", "AzureGermanyCloud"},
		{"singaporecentral", "AzureSingaporeCloud"}, {"westus2", "AzurePublicCloud"},
	} {
		assert.Equal(t, tc[1], resolveAzEnvironment(t.Context(), config{Location: tc[0], TargetEnvironment: "AzurePublicCloud"}, imdsFail.URL))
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
		"https://packages.microsoft.com", "https://mirror.azk8s.cn",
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

func TestBuildAndWriteEvent(t *testing.T) {
	start := time.Date(2026, 4, 20, 12, 34, 56, 123000000, time.UTC)
	end := start.Add(250 * time.Millisecond)

	parent := t.TempDir()
	eventsDir := filepath.Join(parent, "events")
	ev := buildEvent("AZUREPUBLICCLOUD", probeResult{checked: []string{"https://mcr.microsoft.com"}}, start, end)
	written, err := writeEvent(eventsDir, ev)
	require.NoError(t, err)
	assert.Regexp(t, `^[0-9]+\.json$`, filepath.Base(written))

	parentEntries, _ := os.ReadDir(parent)
	require.Len(t, parentEntries, 1, "no stray temp files left in parent dir")
	if runtime.GOOS != "windows" {
		info, _ := os.Stat(written)
		assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
	}

	rawBytes, err := os.ReadFile(written)
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(rawBytes, &raw))
	assert.Equal(t, "AKS.CSE.egressCheck", raw["TaskName"])
	assert.Equal(t, "1.23", raw["Version"])
	assert.Zero(t, raw["EventPid"])
	assert.Zero(t, raw["EventTid"])
	assert.Equal(t, "Informational", raw["EventLevel"])
	assert.NotContains(t, raw["Message"], "| startTime=")

	blockedPath, err := writeEvent(eventsDir, buildEvent("AZUREPUBLICCLOUD", probeResult{checked: []string{"https://mcr.microsoft.com"}, blocked: []string{"https://mcr.microsoft.com: timeout"}}, start, end))
	require.NoError(t, err)
	blockedBytes, err := os.ReadFile(blockedPath)
	require.NoError(t, err)
	var blockedEv guestAgentEvent
	require.NoError(t, json.Unmarshal(blockedBytes, &blockedEv))
	assert.Equal(t, "Error", blockedEv.EventLevel)
	var msg eventMessage
	require.NoError(t, json.Unmarshal([]byte(blockedEv.Message), &msg))
	assert.Equal(t, []string{"https://mcr.microsoft.com"}, msg.Checked)
	assert.Equal(t, []string{"https://mcr.microsoft.com: timeout"}, msg.Blocked)
	assert.False(t, msg.Skipped)
	//nolint:testifylint // byte-exact compact JSON wire format
	assert.Equal(t, `{"AzEnvironment":"USNATCLOUD","Checked":[],"Blocked":[],"Skipped":true,"Incomplete":[],"SchemaVersion":1}`,
		buildEvent("USNATCLOUD", probeResult{}, start, end).Message)

	// Relative "." resolves to distinct parent; root dir rejected; read-only parent fails without staging inside eventsDir.
	t.Chdir(eventsDir)
	dotPath, err := writeEvent(".", ev)
	require.NoError(t, err)
	assert.True(t, filepath.IsAbs(dotPath))
	_, err = writeEvent(filepath.VolumeName(parent)+string(filepath.Separator), ev)
	require.ErrorContains(t, err, "has no distinct parent directory")

	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		roParent := t.TempDir()
		roEvents := filepath.Join(roParent, "events")
		require.NoError(t, os.MkdirAll(roEvents, 0o755))
		require.NoError(t, os.Chmod(roParent, 0o555))
		t.Cleanup(func() { _ = os.Chmod(roParent, 0o755) })
		_, err = writeEvent(roEvents, ev)
		require.Error(t, err)
		entries, _ := os.ReadDir(roEvents)
		assert.Empty(t, entries)
	}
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
	assert.NotPanics(t, func() { nilCheck.Run(t.Context()) })
	assert.Nil(t, prepare("", "", "", ""))
	assert.Nil(t, prepare(filepath.Join(t.TempDir(), "missing.json"), "", "", ""))
	assert.Nil(t, prepare("", filepath.Join(t.TempDir(), "missing.sh"), "", ""))
	nonRegDir := t.TempDir()
	assert.Nil(t, prepare(nonRegDir, "", "", ""))
	assert.Nil(t, prepare("", nonRegDir, "", ""))
	if runtime.GOOS != "windows" {
		fifoPath := filepath.Join(nonRegDir, "input.fifo")
		require.NoError(t, exec.CommandContext(t.Context(), "mkfifo", fifoPath).Run())
		assert.Nil(t, prepare(fifoPath, "", "", ""))
		assert.Nil(t, prepare("", fifoPath, "", ""))
	}

	// NBC command parsing extracts all 10 typed fields, ignores secrets, and wins over provision-config.
	dir := t.TempDir()
	marker := filepath.Join(dir, "provision.complete")
	nbcPath := filepath.Join(dir, "nbc-cmd.sh")
	nbcContent := `TLS_BOOTSTRAP_TOKEN="secret" MCR_REPOSITORY_BASE="mcr.azure.cn/" OUTBOUND_COMMAND="nc -vz mcr.azure.cn 443" ` +
		`BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER="acr.io" PRE_PROVISION_ONLY="true" TARGET_ENVIRONMENT="AzureChinaCloud" ` +
		`IS_CUSTOM_CLOUD="true" LOCATION='chinaeast2' HTTP_PROXY_URLS="http://p:8080" HTTPS_PROXY_URLS="http://p:8443" ` +
		`NO_PROXY_URLS="127.0.0.1,localhost" /bin/true`
	require.NoError(t, os.WriteFile(nbcPath, []byte(nbcContent), 0o600))
	cfgPath := filepath.Join(dir, "aksnodeconfig.json")
	require.NoError(t, os.WriteFile(cfgPath, []byte(`{invalid`), 0o600))

	check := prepare(cfgPath, nbcPath, marker, filepath.Join(dir, "ev"))
	require.NotNil(t, check)
	assert.Equal(t, config{
		MCRRepositoryBase:                       "mcr.azure.cn/",
		OutboundCommand:                         "nc -vz mcr.azure.cn 443",
		BootstrapProfileContainerRegistryServer: "acr.io",
		PreProvisionOnly:                        true,
		TargetEnvironment:                       "AzureChinaCloud",
		IsCustomCloud:                           true,
		Location:                                "chinaeast2",
		HTTPProxy:                               "http://p:8080",
		HTTPSProxy:                              "http://p:8443",
		NoProxy:                                 "127.0.0.1,localhost",
		AlreadyComplete:                         false,
	}, check.cfg)

	// Prepare respects platform gating (nil on non-Linux, non-nil on Linux).
	if runtime.GOOS != "linux" {
		assert.Nil(t, Prepare("", nbcPath, marker, filepath.Join(dir, "ev")))
	} else {
		assert.NotNil(t, Prepare("", nbcPath, marker, filepath.Join(dir, "ev")))
	}

	// Unquoted values, adjacent KEY=VALUE without space, and non-assignment uppercase tokens in NBC command.
	edgeCfg := parseConfigFromNBCCmdContent(`FOO BAR="baz" LOCATION=westus2TARGET_ENVIRONMENT=AzurePublicCloud OUTBOUND_COMMAND=nc`)
	assert.Equal(t, "westus2", edgeCfg.Location)
	assert.Equal(t, "AzurePublicCloud", edgeCfg.TargetEnvironment)
	assert.Equal(t, "nc", edgeCfg.OutboundCommand)

	// Pre-existing provision.complete sets AlreadyComplete=true.
	require.NoError(t, os.WriteFile(marker, nil, 0o600))
	checkDone := prepare("", nbcPath, marker, filepath.Join(dir, "ev"))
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
		c := prepare(p, "", "", "")
		require.NotNil(t, c, tc.loc)
		assert.Equal(t, tc.wantEnv, c.cfg.TargetEnvironment, tc.loc)
		assert.Equal(t, tc.wantMCR, c.cfg.MCRRepositoryBase, tc.loc)
		assert.Equal(t, tc.wantCustom, c.cfg.IsCustomCloud, tc.loc)
		assert.Equal(t, tc.wantPreProv, c.cfg.PreProvisionOnly, tc.loc)
	}

	// Malformed provision-config returns nil (fail-open).
	assert.Nil(t, prepare(cfgPath, "", "", ""))

	// Synchronous Run: writes event even after input file is deleted and parent ctx is canceled; recovers panics; skips when gated.
	imdsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"azEnvironment":"USNatCloud"}`))
	}))
	defer imdsSrv.Close()

	runNBC := filepath.Join(dir, "run-nbc.sh")
	require.NoError(t, os.WriteFile(runNBC, []byte(`OUTBOUND_COMMAND="nc -vz mcr.microsoft.com 443" /bin/true`), 0o600))
	runEvents := filepath.Join(dir, "run-events")
	prepared := prepare("", runNBC, filepath.Join(dir, "no-marker"), runEvents)
	require.NotNil(t, prepared)
	prepared.imdsURL = imdsSrv.URL
	require.NoError(t, os.Remove(runNBC))

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	prepared.Run(canceledCtx)
	entries, err := os.ReadDir(runEvents)
	require.NoError(t, err)
	require.Len(t, entries, 1)

	// Panic recovery is fail-open (context.WithoutCancel(nil) panics inside Run).
	assert.NotPanics(t, func() {
		//nolint:staticcheck // SA1012: intentionally passing nil context to trigger panic recovery in Run.
		(&Check{}).Run(nil)
	})

	// Skipped check writes no event directory.
	skipEv := filepath.Join(dir, "skip-ev")
	(&Check{cfg: config{OutboundCommand: "x", PreProvisionOnly: true}, eventsDir: skipEv, imdsURL: imdsSrv.URL}).Run(t.Context())
	assert.NoDirExists(t, skipEv)
}

func TestParseNBCCmdProxyVars(t *testing.T) {
	for _, k := range []string{"http_proxy", "HTTP_PROXY", "https_proxy", "HTTPS_PROXY", "no_proxy", "NO_PROXY"} {
		t.Setenv(k, "")
	}

	// Legacy literal PROXY_VARS fills HTTP/HTTPS/NO_PROXY and prefers lowercase over uppercase.
	legacy := parseConfigFromNBCCmdContent(
		`PROXY_VARS='export HTTP_PROXY="http://upper:8080"; export http_proxy="http://proxy:8080"; ` +
			`export HTTPS_PROXY="https://proxy:8443"; export NO_PROXY="localhost,127.0.0.1";'`,
	)
	assert.Equal(t, "http://proxy:8080", legacy.HTTPProxy)
	assert.Equal(t, "https://proxy:8443", legacy.HTTPSProxy)
	assert.Equal(t, "localhost,127.0.0.1", legacy.NoProxy)
	eff := effectiveProxyConfig(legacy)
	assert.Equal(t, "http://proxy:8080", eff.HTTPProxy)
	assert.Equal(t, "https://proxy:8443", eff.HTTPSProxy)
	assert.Equal(t, "localhost,127.0.0.1", eff.NoProxy)

	// Modern shell-reference PROXY_VARS containing '$' is ignored.
	modern := parseConfigFromNBCCmdContent(
		`PROXY_VARS='if [ -n "${HTTP_PROXY_URLS}" ]; then export HTTP_PROXY="${HTTP_PROXY_URLS}"; ` +
			`export HTTPS_PROXY="${HTTPS_PROXY_URLS}"; export NO_PROXY="${NO_PROXY_URLS}"; fi'`,
	)
	assert.Empty(t, modern.HTTPProxy)
	assert.Empty(t, modern.HTTPSProxy)
	assert.Empty(t, modern.NoProxy)

	// Explicit *_PROXY_URLS take precedence over PROXY_VARS.
	explicit := parseConfigFromNBCCmdContent(
		`HTTP_PROXY_URLS="http://explicit:8080" HTTPS_PROXY_URLS="https://explicit:8443" NO_PROXY_URLS="10.0.0.0/8" ` +
			`PROXY_VARS='export http_proxy="http://legacy:8080"; export https_proxy="https://legacy:8443"; export no_proxy="localhost";'`,
	)
	assert.Equal(t, "http://explicit:8080", explicit.HTTPProxy)
	assert.Equal(t, "https://explicit:8443", explicit.HTTPSProxy)
	assert.Equal(t, "10.0.0.0/8", explicit.NoProxy)
}
