package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Azure/agentbaker/aks-node-controller/internal/egresscheck"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunProvisionEgressCheckHook(t *testing.T) {
	writeNBCScript := func(t *testing.T, dir, tail string) string {
		t.Helper()
		p := filepath.Join(dir, "nbc-cmd.sh")
		content := `TARGET_ENVIRONMENT="AzurePublicCloud" LOCATION="westus2" OUTBOUND_COMMAND="nc -vz mcr.microsoft.com 443" MCR_REPOSITORY_BASE="mcr.microsoft.com/" HTTP_PROXY_URLS="http://p:8080" ` + tail + "\n"
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
		return p
	}
	isolateOSCfg := func(t *testing.T) (marker string, cfgDir string) {
		t.Helper()
		origCfg := osCfg
		t.Cleanup(func() { osCfg = origCfg })
		marker = filepath.Join(t.TempDir(), "provision.complete")
		cfgDir = filepath.Join(t.TempDir(), "egress-config")
		osCfg.ProvisionCompleteFilePath = marker
		osCfg.EgressCheckConfigDir = cfgDir
		return marker, cfgDir
	}

	t.Run("invoked before removeProvisioningInputs on exitCode 0", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("uses Unix shell commands")
		}
		_, cfgDir := isolateOSCfg(t)
		nbcPath := writeNBCScript(t, t.TempDir(), "true")

		tt := NewTestApp(t, TestAppConfig{RunFunc: cmdRunner})

		var called, fileExistedAtLaunch bool
		var gotCfg egresscheck.Config
		var gotOpts egresscheck.LaunchOptions
		tt.App.launchEgressCheck = func(_ context.Context, cfg egresscheck.Config, opts egresscheck.LaunchOptions) error {
			called = true
			_, statErr := os.Stat(nbcPath)
			fileExistedAtLaunch = statErr == nil
			gotCfg = cfg
			gotOpts = opts
			return nil
		}

		res, err := tt.App.runProvision(t.Context(), ProvisionFlags{NBCCmd: nbcPath}, false)
		require.NoError(t, err)
		assert.Equal(t, "0", res.ExitCode)
		assert.True(t, called, "launchEgressCheck must run on exitCode 0")
		assert.True(t, fileExistedAtLaunch, "launchEgressCheck must run BEFORE removeProvisioningInputs")
		assert.False(t, gotCfg.AlreadyComplete)
		assert.Equal(t, "AzurePublicCloud", gotCfg.TargetEnvironment)
		assert.Equal(t, "westus2", gotCfg.Location)
		assert.Equal(t, "http://p:8080", gotCfg.HTTPProxy)
		assert.Equal(t, cfgDir, gotOpts.ConfigDir)
		assert.Equal(t, osCfg.EventsDirPath, gotOpts.EventsDir)
		assert.False(t, gotOpts.Inline, "successful CSE must launch detached, not inline")
		assert.NoFileExists(t, nbcPath, "removeProvisioningInputs must still delete nbc-cmd after launch")
	})

	t.Run("passes alreadyComplete true when provision.complete marker exists", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("uses Unix shell commands")
		}
		marker, _ := isolateOSCfg(t)
		require.NoError(t, os.WriteFile(marker, nil, 0o600))

		nbcPath := writeNBCScript(t, t.TempDir(), "true")
		tt := NewTestApp(t, TestAppConfig{RunFunc: cmdRunner})

		var called, gotAlreadyComplete bool
		tt.App.launchEgressCheck = func(_ context.Context, cfg egresscheck.Config, _ egresscheck.LaunchOptions) error {
			called = true
			gotAlreadyComplete = cfg.AlreadyComplete
			return nil
		}

		res, err := tt.App.runProvision(t.Context(), ProvisionFlags{NBCCmd: nbcPath}, false)
		require.NoError(t, err)
		assert.Equal(t, "0", res.ExitCode)
		assert.True(t, called)
		assert.True(t, gotAlreadyComplete, "alreadyComplete must be true when provision.complete exists")
	})

	t.Run("invoked inline on ERR_OUTBOUND_CONN_FAIL (exitCode 50)", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("uses Unix shell commands")
		}
		isolateOSCfg(t)
		nbcPath := writeNBCScript(t, t.TempDir(), "exit 50")

		tt := NewTestApp(t, TestAppConfig{RunFunc: cmdRunner})

		var called bool
		var gotCfg egresscheck.Config
		var gotOpts egresscheck.LaunchOptions
		tt.App.launchEgressCheck = func(_ context.Context, cfg egresscheck.Config, opts egresscheck.LaunchOptions) error {
			called = true
			gotCfg = cfg
			gotOpts = opts
			return nil
		}

		res, err := tt.App.runProvision(t.Context(), ProvisionFlags{NBCCmd: nbcPath}, false)
		require.Error(t, err)
		assert.Equal(t, "50", res.ExitCode)
		assert.True(t, called, "launchEgressCheck must run on non-zero CSE exit (e.g. exit 50)")
		assert.True(t, gotOpts.Inline, "non-zero CSE exit must run egress-check inline before failure reporting")
		assert.Equal(t, "nc -vz mcr.microsoft.com 443", gotCfg.OutboundCommand)
	})

	t.Run("skipped when EgressCheckConfigDir is empty (unsupported platform)", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("uses Unix shell commands")
		}
		isolateOSCfg(t)
		osCfg.EgressCheckConfigDir = ""
		nbcPath := writeNBCScript(t, t.TempDir(), "true")

		tt := NewTestApp(t, TestAppConfig{RunFunc: cmdRunner})
		var called bool
		tt.App.launchEgressCheck = func(context.Context, egresscheck.Config, egresscheck.LaunchOptions) error {
			called = true
			return nil
		}

		res, err := tt.App.runProvision(t.Context(), ProvisionFlags{NBCCmd: nbcPath}, false)
		require.NoError(t, err)
		assert.Equal(t, "0", res.ExitCode)
		assert.False(t, called, "launchEgressCheck must NOT run when platform gate is empty")
	})

	t.Run("skipped on dryRun", func(t *testing.T) {
		isolateOSCfg(t)
		nbcPath := writeNBCScript(t, t.TempDir(), "true")

		tt := NewTestApp(t, TestAppConfig{})
		var called bool
		tt.App.launchEgressCheck = func(context.Context, egresscheck.Config, egresscheck.LaunchOptions) error {
			called = true
			return nil
		}

		_, err := tt.App.runProvision(t.Context(), ProvisionFlags{NBCCmd: nbcPath}, true)
		require.NoError(t, err)
		assert.False(t, called, "launchEgressCheck must NOT run on dryRun")
	})

	t.Run("skipped on pre-CSE validation failure (exitCode 240)", func(t *testing.T) {
		isolateOSCfg(t)
		missingPath := filepath.Join(t.TempDir(), "does-not-exist-nbc.sh")

		tt := NewTestApp(t, TestAppConfig{})
		var called bool
		tt.App.launchEgressCheck = func(context.Context, egresscheck.Config, egresscheck.LaunchOptions) error {
			called = true
			return nil
		}

		res, err := tt.App.runProvision(t.Context(), ProvisionFlags{NBCCmd: missingPath}, false)
		require.Error(t, err)
		assert.Equal(t, "240", res.ExitCode)
		assert.False(t, called, "launchEgressCheck must NOT run when Provision fails pre-CSE with exitCode 240")
	})

	t.Run("panic in launcher is recovered and never alters provisionResult or provisionErr", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("uses Unix shell commands")
		}
		isolateOSCfg(t)
		nbcPath := writeNBCScript(t, t.TempDir(), "true")

		tt := NewTestApp(t, TestAppConfig{RunFunc: cmdRunner})
		tt.App.launchEgressCheck = func(context.Context, egresscheck.Config, egresscheck.LaunchOptions) error {
			panic("launcher exploded")
		}

		res, err := tt.App.runProvision(t.Context(), ProvisionFlags{NBCCmd: nbcPath}, false)
		require.NoError(t, err)
		assert.Equal(t, "0", res.ExitCode)
	})
}

func TestBuildProvisionCmdEgressCheckEnv(t *testing.T) {
	t.Run("from NBCCmd", func(t *testing.T) {
		dir := t.TempDir()
		nbcPath := filepath.Join(dir, "nbc.sh")
		require.NoError(t, os.WriteFile(nbcPath, []byte(
			`TARGET_ENVIRONMENT="AzureUSGovernmentCloud" LOCATION="usgovvirginia" OUTBOUND_COMMAND="nc -vz mcr.microsoft.com 443" MCR_REPOSITORY_BASE="mcr.microsoft.com/" HTTP_PROXY_URLS="http://p:8080" HTTPS_PROXY_URLS="http://u:p@proxy:8443" NO_PROXY_URLS="localhost,127.0.0.1" PRE_PROVISION_ONLY="false" IS_CUSTOM_CLOUD="false" echo done`,
		), 0o600))

		tt := NewTestApp(t, TestAppConfig{})
		_, cfg, err := tt.App.buildProvisionCmd(t.Context(), ProvisionFlags{NBCCmd: nbcPath})
		require.NoError(t, err)
		require.NotNil(t, cfg)
		assert.Equal(t, "AzureUSGovernmentCloud", cfg.TargetEnvironment)
		assert.Equal(t, "usgovvirginia", cfg.Location)
		assert.Equal(t, "nc -vz mcr.microsoft.com 443", cfg.OutboundCommand)
		assert.Equal(t, "mcr.microsoft.com/", cfg.MCRRepositoryBase)
		assert.Equal(t, "http://p:8080", cfg.HTTPProxy)
		assert.Equal(t, "http://u:p@proxy:8443", cfg.HTTPSProxy)
		assert.Equal(t, "localhost,127.0.0.1", cfg.NoProxy)
		assert.False(t, cfg.AlreadyComplete)
	})

	t.Run("from ProvisionConfig JSON matches parser BuildCSECmd and preserves parent-matching vars", func(t *testing.T) {
		// Regression test: an inherited parent OUTBOUND_COMMAND with the same value must not
		// be stripped from the egress-check config, and every field derived from the typed
		// protobuf config must exactly match parser.BuildCSECmd's CSE environment.
		cases := []struct {
			name        string
			location    string
			outboundCmd string
			extra       string
			wantEnv     string
			wantMCR     string
		}{
			{
				name:        "public cloud with proxy and bootstrap registry",
				location:    "westus2",
				outboundCmd: "nc -vz mcr.microsoft.com 443",
				extra: `"outbound_command":"nc -vz mcr.microsoft.com 443",
					"bootstrap_profile_container_registry_server":"myacr.azurecr.io",
					"pre_provision_only":true,
					"http_proxy_config":{"http_proxy":"http://p:8080","https_proxy":"http://p:8443","no_proxy_entries":["127.0.0.1","localhost"]}`,
				wantEnv: "AzurePublicCloud",
				wantMCR: "mcr.microsoft.com/",
			},
			{
				name:        "china cloud",
				location:    "chinaeast2",
				outboundCmd: "nc -vz mcr.azure.cn 443",
				extra:       `"outbound_command":"nc -vz mcr.azure.cn 443"`,
				wantEnv:     "AzureChinaCloud",
				wantMCR:     "mcr.azure.cn/",
			},
			{
				name:        "usgov cloud",
				location:    "usgovvirginia",
				outboundCmd: "nc -vz mcr.microsoft.com 443",
				extra:       `"outbound_command":"nc -vz mcr.microsoft.com 443"`,
				wantEnv:     "AzureUSGovernmentCloud",
				wantMCR:     "mcr.microsoft.com/",
			},
			{
				name:        "custom cloud",
				location:    "westus2",
				outboundCmd: "nc -vz mcr.microsoft.com 443",
				extra: `"custom_cloud_config":{"custom_cloud_env_name":"akscustom"},
					"outbound_command":"nc -vz mcr.microsoft.com 443"`,
				wantEnv: "akscustom",
				wantMCR: "mcr.microsoft.com/",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("OUTBOUND_COMMAND", tc.outboundCmd)

				dir := t.TempDir()
				cfgPath := filepath.Join(dir, "aksnodeconfig.json")
				input := `{"auth_config":{"subscription_id":"sub"},"api_server_config":{"api_server_name":"api"},` +
					`"cluster_config":{"resource_group":"rg","location":"` + tc.location + `","cluster_network_config":{"vnet_name":"vnet","route_table":"rt"}},` +
					`"version":"v1",` + tc.extra + `}`
				require.NoError(t, os.WriteFile(cfgPath, []byte(input), 0o600))

				tt := NewTestApp(t, TestAppConfig{})
				cmd, cfg, err := tt.App.buildProvisionCmd(t.Context(), ProvisionFlags{ProvisionConfig: cfgPath})
				require.NoError(t, err)
				require.NotNil(t, cfg)

				// Verify exact parity with the CSE env emitted by parser.BuildCSECmd.
				fromEnv := configFromCSEEnv(envSliceToMap(cmd.Env))
				assert.Equal(t, fromEnv, *cfg)
				assert.Equal(t, tc.wantEnv, cfg.TargetEnvironment)
				assert.Equal(t, tc.wantMCR, cfg.MCRRepositoryBase)
				assert.Equal(t, tc.outboundCmd, cfg.OutboundCommand)
				assert.False(t, cfg.AlreadyComplete)
			})
		}
	})
}

func TestEgressCheckCLISubcommandFailOpen(t *testing.T) {
	t.Run("runs on supported platform and deletes config", func(t *testing.T) {
		origCfg := osCfg
		t.Cleanup(func() { osCfg = origCfg })
		dir := t.TempDir()
		osCfg.EgressCheckConfigDir = dir
		cfgPath := filepath.Join(dir, "cfg.json")
		require.NoError(t, os.WriteFile(cfgPath, []byte(`{"outboundCommand":"x","preProvisionOnly":true}`), 0o600))

		tt := NewTestApp(t, TestAppConfig{})
		code := tt.App.Run(t.Context(), []string{
			"aks-node-controller",
			"egress-check",
			"--config-file", cfgPath,
			"--delete-config",
			"--events-dir", filepath.Join(dir, "events"),
			"unexpected-extra-arg",
		})
		assert.Equal(t, 0, code)
		assert.NoFileExists(t, cfgPath)
	})

	t.Run("skips cleanly when EgressCheckConfigDir is empty", func(t *testing.T) {
		origCfg := osCfg
		t.Cleanup(func() { osCfg = origCfg })
		osCfg.EgressCheckConfigDir = ""

		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "cfg.json")
		eventsDir := filepath.Join(dir, "events")
		require.NoError(t, os.WriteFile(cfgPath, []byte(`{"outboundCommand":"x"}`), 0o600))

		tt := NewTestApp(t, TestAppConfig{})
		code := tt.App.Run(t.Context(), []string{
			"aks-node-controller",
			"egress-check",
			"--config-file", cfgPath,
			"--delete-config",
			"--events-dir", eventsDir,
		})
		assert.Equal(t, 0, code)
		assert.FileExists(t, cfgPath, "skipped platform must not read or delete config")
		assert.NoDirExists(t, eventsDir, "skipped platform must not write telemetry events")
	})
}
