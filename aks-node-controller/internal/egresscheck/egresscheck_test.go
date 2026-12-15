package egresscheck

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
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
	assert.Equal(t, "akscustom", resolveAzEnvironment(t.Context(), Config{IsCustomCloud: true, TargetEnvironment: "akscustom", Location: "usnatwest"}, imdsOK.URL))
	assert.Equal(t, "AzureStackCloud", resolveAzEnvironment(t.Context(), Config{TargetEnvironment: "AzureStackCloud"}, imdsOK.URL))
	assert.False(t, imdsHit)

	// IMDS wins when available.
	assert.Equal(t, "AzureUSGovernmentCloud", resolveAzEnvironment(t.Context(), Config{TargetEnvironment: "AzurePublicCloud", Location: "usnatwest"}, imdsOK.URL))
	assert.True(t, imdsHit)

	// IMDS failure falls back to sovereign Location prefixes before TargetEnvironment.
	for _, tc := range [][2]string{
		{"usnatwest", "USNatCloud"}, {"US Nat East", "USNatCloud"}, {"ussecwest", "USSecCloud"},
		{"bleufrancecentral", "AzureBleuCloud"}, {"deloscloudcentral", "AzureGermanyCloud"},
		{"singaporecentral", "AzureSingaporeCloud"}, {"westus2", "AzurePublicCloud"},
	} {
		assert.Equal(t, tc[1], resolveAzEnvironment(t.Context(), Config{Location: tc[0], TargetEnvironment: "AzurePublicCloud"}, imdsFail.URL))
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

func TestRunSkipGatesAndLaunchDetached(t *testing.T) {
	// Skip gates.
	assert.Empty(t, Config{OutboundCommand: "x"}.skipReason())
	assert.Equal(t, "pre_provision_only", Config{OutboundCommand: "x", PreProvisionOnly: true}.skipReason())
	assert.Equal(t, "provision_already_complete", Config{OutboundCommand: "x", AlreadyComplete: true}.skipReason())
	assert.Equal(t, "empty_outbound_command", Config{}.skipReason())
	assert.Equal(t, "bootstrap_profile_registry", Config{OutboundCommand: "x", BootstrapProfileContainerRegistryServer: "acr.io"}.skipReason())

	imdsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"azEnvironment":"USNatCloud"}`))
	}))
	defer imdsSrv.Close()

	// Run: missing config fail-open, delete-config on skip and malformed JSON, preserve directory on read error, panic recovery, baseline write.
	dir := t.TempDir()
	Run(t.Context(), Options{EventsDir: filepath.Join(dir, "none")})
	assert.NoDirExists(t, filepath.Join(dir, "none"))

	skipCfg := filepath.Join(dir, "skip.json")
	require.NoError(t, os.WriteFile(skipCfg, []byte(`{"outboundCommand":"x","preProvisionOnly":true}`), 0o600))
	Run(t.Context(), Options{ConfigFile: skipCfg, DeleteConfig: true, EventsDir: filepath.Join(dir, "skip-ev")})
	assert.NoFileExists(t, skipCfg)
	assert.NoDirExists(t, filepath.Join(dir, "skip-ev"))

	emptyDir := filepath.Join(dir, "empty-dir")
	require.NoError(t, os.Mkdir(emptyDir, 0o700))
	_, err := loadConfig(emptyDir, true)
	require.Error(t, err)
	assert.DirExists(t, emptyDir)

	badJSON := filepath.Join(dir, "bad.json")
	require.NoError(t, os.WriteFile(badJSON, []byte(`{bad`), 0o600))
	_, err = loadConfig(badJSON, true)
	require.Error(t, err)
	assert.NoFileExists(t, badJSON)

	goodCfg := filepath.Join(dir, "good.json")
	require.NoError(t, os.WriteFile(goodCfg, []byte(`{"outboundCommand":"x"}`), 0o600))
	assert.NotPanics(t, func() {
		Run(t.Context(), Options{ConfigFile: goodCfg, EventsDir: filepath.Join(dir, "p"), now: func() time.Time { panic("boom") }})
	})
	runEvents := filepath.Join(dir, "run-events")
	Run(t.Context(), Options{ConfigFile: goodCfg, EventsDir: runEvents, imdsURL: imdsSrv.URL})
	assert.FileExists(t, goodCfg)
	entries, _ := os.ReadDir(runEvents)
	require.Len(t, entries, 1)

	// LaunchDetached: Inline skips systemd-run and configDir; failed systemd-run deletes handoff and falls back inline even on canceled ctx.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()

	inlineEvents := filepath.Join(dir, "inline-ev")
	require.NoError(t, LaunchDetached(canceledCtx, Config{OutboundCommand: "x"}, LaunchOptions{
		ConfigDir: filepath.Join(dir, "never-created"), EventsDir: inlineEvents, Inline: true, imdsURL: imdsSrv.URL,
	}))
	assert.NoDirExists(t, filepath.Join(dir, "never-created"))
	entries, _ = os.ReadDir(inlineEvents)
	require.Len(t, entries, 1)

	fbCfgDir, fbEvents := filepath.Join(dir, "fb-cfg"), filepath.Join(dir, "fb-ev")
	require.NoError(t, LaunchDetached(canceledCtx, Config{OutboundCommand: "x", HTTPSProxy: "http://u:SECRET@p:8080"}, LaunchOptions{
		ConfigDir: fbCfgDir, EventsDir: fbEvents, systemdRunPath: filepath.Join(dir, "missing"), imdsURL: imdsSrv.URL,
	}))
	entries, _ = os.ReadDir(fbCfgDir)
	assert.Empty(t, entries)
	entries, _ = os.ReadDir(fbEvents)
	require.Len(t, entries, 1)

	// LaunchDetached via systemd-run snapshots parent proxy env with ProxyResolved=true and omits --events-dir.
	if runtime.GOOS != "windows" {
		t.Setenv("http_proxy", "")
		t.Setenv("https_proxy", "")
		t.Setenv("no_proxy", "")
		t.Setenv("HTTP_PROXY", "http://env-http:8080")
		t.Setenv("HTTPS_PROXY", "http://env-https:8443")
		t.Setenv("NO_PROXY", "127.0.0.1,localhost")
		sdDir := t.TempDir()
		argsOut := filepath.Join(sdDir, "args")
		stub := filepath.Join(sdDir, "systemd-run")
		require.NoError(t, os.WriteFile(stub, []byte("#!/bin/sh\necho \"$@\" > "+argsOut+"\n"), 0o700))

		require.NoError(t, LaunchDetached(canceledCtx, Config{OutboundCommand: "x", HTTPProxy: "http://explicit:8080"}, LaunchOptions{
			ConfigDir: sdDir, EventsDir: filepath.Join(sdDir, "ev"), systemdRunPath: stub,
		}))
		argsRaw, _ := os.ReadFile(argsOut)
		assert.NotContains(t, string(argsRaw), "--events-dir")
		matches, _ := filepath.Glob(filepath.Join(sdDir, "egress-check-*.json"))
		require.Len(t, matches, 1)
		got, loadErr := loadConfig(matches[0], false)
		require.NoError(t, loadErr)
		assert.Equal(t, "http://explicit:8080", got.HTTPProxy)
		assert.Equal(t, "http://env-https:8443", got.HTTPSProxy)
		assert.Equal(t, "127.0.0.1,localhost", got.NoProxy)
		assert.True(t, got.ProxyResolved)
	}
}
