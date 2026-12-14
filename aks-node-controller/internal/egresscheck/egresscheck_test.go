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

func TestConfigSkipReason(t *testing.T) {
	base := Config{OutboundCommand: "nc -vz mcr.microsoft.com 443"}
	assert.Empty(t, base.skipReason())

	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{"PreProvisionOnly", Config{OutboundCommand: "x", PreProvisionOnly: true}, "pre_provision_only"},
		{"AlreadyComplete", Config{OutboundCommand: "x", AlreadyComplete: true}, "provision_already_complete"},
		{"EmptyOutboundCommand", Config{}, "empty_outbound_command"},
		{"BootstrapProfileRegistry", Config{OutboundCommand: "x", BootstrapProfileContainerRegistryServer: "myacr.azurecr.io"}, "bootstrap_profile_registry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.cfg.skipReason())
		})
	}
}

func TestResolveAzEnvironment(t *testing.T) {
	t.Run("custom cloud ignores IMDS and returns TargetEnvironment", func(t *testing.T) {
		imdsCalled := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			imdsCalled = true
			_, _ = w.Write([]byte(`{"azEnvironment":"AzurePublicCloud"}`))
		}))
		defer srv.Close()

		got := resolveAzEnvironment(t.Context(), Config{
			IsCustomCloud:     true,
			TargetEnvironment: "akscustom",
			Location:          "usnatwest",
		}, srv.URL)
		assert.Equal(t, "akscustom", got)
		assert.False(t, imdsCalled, "custom clouds must not call IMDS")
	})

	t.Run("AzureStackCloud TargetEnvironment ignores IMDS", func(t *testing.T) {
		imdsCalled := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			imdsCalled = true
			_, _ = w.Write([]byte(`{"azEnvironment":"AzurePublicCloud"}`))
		}))
		defer srv.Close()

		got := resolveAzEnvironment(t.Context(), Config{
			TargetEnvironment: "AzureStackCloud",
		}, srv.URL)
		assert.Equal(t, "AzureStackCloud", got)
		assert.False(t, imdsCalled)
	})

	t.Run("IMDS compute.azEnvironment wins over Location and TargetEnvironment", func(t *testing.T) {
		var gotHeader string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotHeader = r.Header.Get("Metadata")
			_, _ = w.Write([]byte(`{"azEnvironment":"AzureUSGovernmentCloud"}`))
		}))
		defer srv.Close()

		got := resolveAzEnvironment(t.Context(), Config{
			TargetEnvironment: "AzurePublicCloud",
			Location:          "usnatwest",
		}, srv.URL)
		assert.Equal(t, "true", gotHeader)
		assert.Equal(t, "AzureUSGovernmentCloud", got)
	})

	t.Run("IMDS failure falls back to sovereign Location prefixes before TargetEnvironment", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		sovereignCases := []struct {
			location string
			want     string
		}{
			{"usnatwest", "USNatCloud"},
			{"US Nat East", "USNatCloud"},
			{"ussecwest", "USSecCloud"},
			{"bleufrancecentral", "AzureBleuCloud"},
			{"deloscloudcentral", "AzureGermanyCloud"},
			{"singaporecentral", "AzureSingaporeCloud"},
			{"westus2", "AzurePublicCloud"},
		}
		for _, tc := range sovereignCases {
			t.Run(tc.location, func(t *testing.T) {
				got := resolveAzEnvironment(t.Context(), Config{
					Location:          tc.location,
					TargetEnvironment: "AzurePublicCloud",
				}, srv.URL)
				assert.Equal(t, tc.want, got)
			})
		}
	})
}

func TestBuildEndpointPlan(t *testing.T) {
	t.Run("AzurePublicCloud default includes CDN alias and MCR data", func(t *testing.T) {
		plan := buildEndpointPlan("AzurePublicCloud", "")
		assert.Equal(t, "AZUREPUBLICCLOUD", plan.azEnvironment)
		assert.Equal(t, "mcr.microsoft.com", plan.mcrBase)
		assert.True(t, plan.probeMCRData)
		assert.Equal(t, []string{
			"https://mcr-0001.mcr-msedge.net",
			"https://mcr.microsoft.com",
			"https://login.microsoftonline.com",
			"https://management.azure.com",
			"https://packages.microsoft.com",
			"https://packages.aks.azure.com/acs-mirror/healthz",
		}, plan.urls)
	})

	t.Run("AzureCloud alias matches AzurePublicCloud", func(t *testing.T) {
		plan := buildEndpointPlan("AzureCloud", "MCR.MICROSOFT.COM/")
		assert.Equal(t, "AZURECLOUD", plan.azEnvironment)
		assert.Equal(t, "mcr.microsoft.com", plan.mcrBase)
		assert.Contains(t, plan.urls, mcrCDNAliasURL)
		assert.True(t, plan.probeMCRData)
	})

	t.Run("custom MCR_REPOSITORY_BASE normalizes trailing slash and suppresses CDN alias", func(t *testing.T) {
		plan := buildEndpointPlan("AzurePublicCloud", "Custom.MCR.Example.COM/")
		assert.Equal(t, "custom.mcr.example.com", plan.mcrBase)
		assert.NotContains(t, plan.urls, mcrCDNAliasURL)
		assert.Contains(t, plan.urls, "https://custom.mcr.example.com")
		assert.True(t, plan.probeMCRData)
	})

	t.Run("AzureUSGovernmentCloud", func(t *testing.T) {
		plan := buildEndpointPlan("AzureUSGovernmentCloud", "")
		assert.Equal(t, "AZUREUSGOVERNMENTCLOUD", plan.azEnvironment)
		assert.Equal(t, "mcr.microsoft.com", plan.mcrBase)
		assert.True(t, plan.probeMCRData)
		assert.Equal(t, []string{
			"https://mcr.microsoft.com",
			"https://login.microsoftonline.us",
			"https://management.usgovcloudapi.net",
			"https://packages.microsoft.com",
			"https://packages.aks.azure.com/acs-mirror/healthz",
		}, plan.urls)
	})

	t.Run("AzureChinaCloud has no duplicate mcr.azure.cn and enables MCR data discovery", func(t *testing.T) {
		plan := buildEndpointPlan("AzureChinaCloud", "mcr.azure.cn/")
		assert.Equal(t, "AZURECHINACLOUD", plan.azEnvironment)
		assert.Equal(t, "mcr.azure.cn", plan.mcrBase)
		assert.True(t, plan.probeMCRData)
		assert.Equal(t, []string{
			"https://mcr.azure.cn",
			"https://mcr.azk8s.cn",
			"https://login.chinacloudapi.cn",
			"https://management.chinacloudapi.cn",
			"https://packages.microsoft.com",
			"https://mirror.azk8s.cn",
		}, plan.urls)
	})

	t.Run("AzureGermanCloud", func(t *testing.T) {
		plan := buildEndpointPlan("AzureGermanCloud", "")
		assert.Equal(t, "AZUREGERMANCLOUD", plan.azEnvironment)
		assert.True(t, plan.probeMCRData)
		assert.Equal(t, []string{
			"https://mcr.microsoft.com",
			"https://login.microsoftonline.de",
			"https://management.microsoftazure.de",
			"https://packages.microsoft.com",
			"https://packages.aks.azure.com/acs-mirror/healthz",
		}, plan.urls)
	})

	t.Run("unknown and empty clouds yield empty plan", func(t *testing.T) {
		for _, env := range []string{"", "USNatCloud", "USSecCloud", "AzureBleuCloud", "akscustom"} {
			plan := buildEndpointPlan(env, "")
			assert.Empty(t, plan.urls, "env=%s", env)
			assert.False(t, plan.probeMCRData, "env=%s", env)
		}
	})
}

func TestNormalizeMCRRepositoryBase(t *testing.T) {
	assert.Equal(t, "mcr.microsoft.com", normalizeMCRRepositoryBase("https://mcr.microsoft.com/"))
	assert.Equal(t, "custom.mcr.example.com", normalizeMCRRepositoryBase("HTTPS://custom.mcr.example.com/"))
	assert.Equal(t, "custom.mcr.example.com", normalizeMCRRepositoryBase("http://Custom.MCR.Example.COM///"))
}

func TestBuildAndWriteEventContract(t *testing.T) {
	start := time.Date(2026, 4, 20, 12, 34, 56, 123000000, time.UTC)
	end := start.Add(250 * time.Millisecond)

	t.Run("informational event schema and atomic digits-only write", func(t *testing.T) {
		parentDir := t.TempDir()
		eventsDir := filepath.Join(parentDir, "events")

		ev := buildEvent("AZUREPUBLICCLOUD", probeResult{
			checked: []string{"https://mcr.microsoft.com"},
		}, start, end)

		writtenPath, err := writeEvent(eventsDir, ev)
		require.NoError(t, err)

		// Verify digits-only basename and no stray temp files in eventsDir or parentDir.
		base := filepath.Base(writtenPath)
		assert.Regexp(t, `^[0-9]+\.json$`, base)

		entries, err := os.ReadDir(eventsDir)
		require.NoError(t, err)
		require.Len(t, entries, 1)

		parentEntries, err := os.ReadDir(parentDir)
		require.NoError(t, err)
		require.Len(t, parentEntries, 1, "no stray temp files left in parent dir")

		if runtime.GOOS != "windows" {
			info, statErr := os.Stat(writtenPath)
			require.NoError(t, statErr)
			assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
		}

		rawBytes, err := os.ReadFile(writtenPath)
		require.NoError(t, err)

		// Verify raw JSON types (EventPid/EventTid are JSON integers, not strings).
		var rawMap map[string]any
		require.NoError(t, json.Unmarshal(rawBytes, &rawMap))
		assert.Equal(t, "2026-04-20 12:34:56.123", rawMap["Timestamp"])
		assert.Equal(t, "2026-04-20 12:34:56.373", rawMap["OperationId"])
		assert.Equal(t, "AKS.CSE.egressCheck", rawMap["TaskName"])
		assert.Equal(t, "1.23", rawMap["Version"])
		assert.Zero(t, rawMap["EventPid"])
		assert.Zero(t, rawMap["EventTid"])
		assert.Equal(t, "Informational", rawMap["EventLevel"])

		msgStr, ok := rawMap["Message"].(string)
		require.True(t, ok)
		assert.NotContains(t, msgStr, "| startTime=")
		assert.Contains(t, msgStr, `"Blocked":[]`)
		assert.Contains(t, msgStr, `"Incomplete":[]`)

		var msg eventMessage
		require.NoError(t, json.Unmarshal([]byte(msgStr), &msg))
		assert.Equal(t, "AZUREPUBLICCLOUD", msg.AzEnvironment)
		assert.Equal(t, []string{"https://mcr.microsoft.com"}, msg.Checked)
		assert.Empty(t, msg.Blocked)
		assert.Empty(t, msg.Incomplete)
		assert.False(t, msg.Skipped)
		assert.Equal(t, 1, msg.SchemaVersion)
	})

	t.Run("blocked endpoints set EventLevel Error", func(t *testing.T) {
		ev := buildEvent("AZUREPUBLICCLOUD", probeResult{
			checked: []string{"https://mcr.microsoft.com"},
			blocked: []string{"https://mcr.microsoft.com: timeout"},
		}, start, end)
		assert.Equal(t, "Error", ev.EventLevel)
		assert.Equal(t, defaultTaskName, ev.TaskName)
	})

	t.Run("empty Checked sets Skipped true and marshals arrays as []", func(t *testing.T) {
		ev := buildEvent("USNATCLOUD", probeResult{}, start, end)
		assert.Equal(t, "Informational", ev.EventLevel)
		//nolint:testifylint // byte-exact compact JSON wire format
		assert.Equal(t,
			`{"AzEnvironment":"USNATCLOUD","Checked":[],"Blocked":[],"Skipped":true,"Incomplete":[],"SchemaVersion":1}`,
			ev.Message,
		)
	})

	t.Run("writeEvent fails instead of staging temp file inside eventsDir when parent is read-only", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("requires non-root Unix permissions")
		}
		parentDir := t.TempDir()
		eventsDir := filepath.Join(parentDir, "events")
		require.NoError(t, os.MkdirAll(eventsDir, 0o755))
		require.NoError(t, os.Chmod(parentDir, 0o555))
		t.Cleanup(func() { _ = os.Chmod(parentDir, 0o755) })

		ev := buildEvent("USNATCLOUD", probeResult{}, start, end)

		_, err := writeEvent(eventsDir, ev)
		require.Error(t, err)
		entries, readErr := os.ReadDir(eventsDir)
		require.NoError(t, readErr)
		assert.Empty(t, entries, "must never stage temp files inside eventsDir")
	})

	t.Run("writeEvent resolves relative dot path and stages in distinct parent directory", func(t *testing.T) {
		parentDir := t.TempDir()
		eventsDir := filepath.Join(parentDir, "events")
		require.NoError(t, os.MkdirAll(eventsDir, 0o755))
		t.Chdir(eventsDir)

		ev := buildEvent("AZUREPUBLICCLOUD", probeResult{
			checked: []string{"https://mcr.microsoft.com"},
		}, start, end)

		writtenPath, err := writeEvent(".", ev)
		require.NoError(t, err)
		assert.True(t, filepath.IsAbs(writtenPath))
		assert.Regexp(t, `^[0-9]+\.json$`, filepath.Base(writtenPath))

		wantEventsDir, err := filepath.EvalSymlinks(eventsDir)
		require.NoError(t, err)
		gotDir, err := filepath.EvalSymlinks(filepath.Dir(writtenPath))
		require.NoError(t, err)
		assert.Equal(t, wantEventsDir, gotDir)

		// Verify parent directory is distinct from eventsDir and has no stray temp files.
		parentEntries, err := os.ReadDir(parentDir)
		require.NoError(t, err)
		require.Len(t, parentEntries, 1)
		assert.Equal(t, "events", parentEntries[0].Name())

		// Verify root directory with no distinct parent is rejected.
		rootDir := filepath.VolumeName(parentDir) + string(filepath.Separator)
		_, err = writeEvent(rootDir, ev)
		require.ErrorContains(t, err, "has no distinct parent directory")
	})
}

func TestRunSkipGatesDeleteConfigAndPanicRecovery(t *testing.T) {
	t.Run("missing config-file is fail-open and writes no event", func(t *testing.T) {
		eventsDir := filepath.Join(t.TempDir(), "events")
		Run(t.Context(), Options{EventsDir: eventsDir})
		assert.NoDirExists(t, eventsDir)
	})

	t.Run("delete-config unlinks file even when skipped", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "handoff.json")
		data, err := json.Marshal(Config{PreProvisionOnly: true, OutboundCommand: "x"})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(cfgPath, data, 0o600))

		eventsDir := filepath.Join(dir, "events")
		Run(t.Context(), Options{
			ConfigFile:   cfgPath,
			DeleteConfig: true,
			EventsDir:    eventsDir,
		})
		assert.NoFileExists(t, cfgPath)
		assert.NoDirExists(t, eventsDir)
	})

	t.Run("end-to-end Run writes event for unknown cloud and preserves config when DeleteConfig is false", func(t *testing.T) {
		dir := t.TempDir()
		eventsDir := filepath.Join(dir, "events")
		imdsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"azEnvironment":"USNatCloud"}`))
		}))
		defer imdsSrv.Close()

		cfgPath := filepath.Join(dir, "cfg.json")
		b, err := json.Marshal(Config{OutboundCommand: "x"})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(cfgPath, b, 0o600))

		Run(t.Context(), Options{
			ConfigFile:   cfgPath,
			DeleteConfig: false,
			EventsDir:    eventsDir,
			imdsURL:      imdsSrv.URL,
		})
		assert.FileExists(t, cfgPath)
		entries, err := os.ReadDir(eventsDir)
		require.NoError(t, err)
		require.Len(t, entries, 1)
	})

	t.Run("delete-config preserves empty directory on read error and deletes malformed JSON", func(t *testing.T) {
		emptyDir := filepath.Join(t.TempDir(), "empty-dir")
		require.NoError(t, os.Mkdir(emptyDir, 0o700))

		_, err := loadConfig(emptyDir, true)
		require.Error(t, err)
		assert.DirExists(t, emptyDir, "empty directory must not be removed when os.ReadFile fails")

		malformedPath := filepath.Join(t.TempDir(), "malformed.json")
		require.NoError(t, os.WriteFile(malformedPath, []byte(`{not-json`), 0o600))

		_, err = loadConfig(malformedPath, true)
		require.Error(t, err)
		assert.NoFileExists(t, malformedPath, "malformed JSON handoff file must still be deleted")
	})

	t.Run("panic recovery stays fail-open", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "cfg.json")
		require.NoError(t, os.WriteFile(cfgPath, []byte(`{"outboundCommand":"x"}`), 0o600))

		assert.NotPanics(t, func() {
			Run(t.Context(), Options{
				ConfigFile:   cfgPath,
				DeleteConfig: true,
				EventsDir:    filepath.Join(dir, "events"),
				now: func() time.Time {
					panic("simulated panic")
				},
			})
		})
	})
}

func TestLaunchDetachedInlineFallbackWhenSystemdRunFails(t *testing.T) {
	dir := t.TempDir()
	configDir := filepath.Join(dir, "config")
	eventsDir := filepath.Join(dir, "events")
	imdsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"azEnvironment":"USNatCloud"}`))
	}))
	defer imdsSrv.Close()

	// Point systemdRunPath to a nonexistent binary to force the inline fallback path,
	// and pass an already-canceled parent ctx (simulating non-zero CSE exit / teardown).
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := LaunchDetached(ctx, Config{
		OutboundCommand: "x",
		HTTPSProxy:      "http://user:SECRET@proxy:8080",
	}, LaunchOptions{
		ConfigDir:      configDir,
		EventsDir:      eventsDir,
		systemdRunPath: filepath.Join(dir, "does-not-exist-systemd-run"),
		imdsURL:        imdsSrv.URL,
	})
	require.NoError(t, err)

	// No handoff file containing proxy credentials may remain in ConfigDir.
	cfgEntries, readErr := os.ReadDir(configDir)
	require.NoError(t, readErr)
	assert.Empty(t, cfgEntries, "temp config file containing proxy secrets must be deleted before inline fallback")

	// Inline fallback must have completed synchronously and emitted the event before returning.
	eventEntries, readErr := os.ReadDir(eventsDir)
	require.NoError(t, readErr)
	require.Len(t, eventEntries, 1, "inline fallback must write WALinuxAgent event before returning")
}

func TestLaunchDetachedInlineSkipsSystemdRunAndHandoffFile(t *testing.T) {
	dir := t.TempDir()
	configDir := filepath.Join(dir, "config")
	eventsDir := filepath.Join(dir, "events")
	marker := filepath.Join(dir, "systemd-run-called")

	imdsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"azEnvironment":"USNatCloud"}`))
	}))
	defer imdsSrv.Close()

	fakeSystemdRun := filepath.Join(dir, "fake-systemd-run")
	if runtime.GOOS != "windows" {
		script := "#!/bin/sh\necho called > " + marker + "\n"
		require.NoError(t, os.WriteFile(fakeSystemdRun, []byte(script), 0o700))
	}

	err := LaunchDetached(t.Context(), Config{
		OutboundCommand: "x",
		HTTPSProxy:      "http://user:SECRET@proxy:8080",
	}, LaunchOptions{
		ConfigDir:      configDir,
		EventsDir:      eventsDir,
		Inline:         true,
		systemdRunPath: fakeSystemdRun,
		imdsURL:        imdsSrv.URL,
	})
	require.NoError(t, err)

	assert.NoFileExists(t, marker, "Inline: true must never invoke systemd-run")
	assert.NoDirExists(t, configDir, "Inline: true must never create configDir or handoff file")

	eventEntries, readErr := os.ReadDir(eventsDir)
	require.NoError(t, readErr)
	require.Len(t, eventEntries, 1, "Inline: true must write WALinuxAgent event synchronously before returning")
}

func TestLaunchDetachedSystemdRunWithCanceledContext(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script systemd-run stub requires Unix")
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	fakeSystemdRun := filepath.Join(dir, "fake-systemd-run")
	script := "#!/bin/sh\necho \"$@\" > " + marker + "\n"
	require.NoError(t, os.WriteFile(fakeSystemdRun, []byte(script), 0o700))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := LaunchDetached(ctx, Config{OutboundCommand: "x"}, LaunchOptions{
		ConfigDir:      dir,
		EventsDir:      filepath.Join(dir, "events"),
		systemdRunPath: fakeSystemdRun,
	})
	require.NoError(t, err)
	argsRaw, readErr := os.ReadFile(marker)
	require.NoError(t, readErr)
	assert.NotContains(t, string(argsRaw), "--events-dir", "detached systemd-run child must not forward --events-dir")
}

func TestLaunchDetachedInheritsParentProxyEnvIntoHandoff(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script systemd-run stub requires Unix")
	}
	t.Setenv("http_proxy", "")
	t.Setenv("HTTP_PROXY", "http://env-http:8080")
	t.Setenv("https_proxy", "")
	t.Setenv("HTTPS_PROXY", "http://env-https:8443")
	t.Setenv("no_proxy", "")
	t.Setenv("NO_PROXY", "127.0.0.1,localhost")

	dir := t.TempDir()
	fakeSystemdRun := filepath.Join(dir, "fake-systemd-run")
	require.NoError(t, os.WriteFile(fakeSystemdRun, []byte("#!/bin/sh\nexit 0\n"), 0o700))

	err := LaunchDetached(t.Context(), Config{
		OutboundCommand: "x",
		HTTPProxy:       "http://explicit-http:8080",
	}, LaunchOptions{
		ConfigDir:      dir,
		systemdRunPath: fakeSystemdRun,
	})
	require.NoError(t, err)

	matches, globErr := filepath.Glob(filepath.Join(dir, "egress-check-*.json"))
	require.NoError(t, globErr)
	require.Len(t, matches, 1)

	got, loadErr := loadConfig(matches[0], false)
	require.NoError(t, loadErr)
	assert.Equal(t, "http://explicit-http:8080", got.HTTPProxy, "explicit config proxy must win over parent env")
	assert.Equal(t, "http://env-https:8443", got.HTTPSProxy, "empty HTTPSProxy must inherit parent HTTPS_PROXY")
	assert.Equal(t, "127.0.0.1,localhost", got.NoProxy, "empty NoProxy must inherit parent NO_PROXY")
	assert.True(t, got.ProxyResolved, "handoff config must mark proxy settings as resolved")
}
