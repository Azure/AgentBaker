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
	if runtime.GOOS == "windows" {
		t.Skip("uses Unix shell commands")
	}
	cases := []struct {
		name, tail, wantExit string
		dryRun, preComplete  bool
		emptyCfgDir, missing bool
		wantCalled, wantInl  bool
	}{
		{"exit 0 detached before cleanup", "true", "0", false, false, false, false, true, false},
		{"alreadyComplete captured pre-CSE", "true", "0", false, true, false, false, true, false},
		{"exit 50 runs inline", "exit 50", "50", false, false, false, false, true, true},
		{"empty platform dir skips", "true", "0", false, false, true, false, false, false},
		{"dryRun skips", "true", "-1", true, false, false, false, false, false},
		{"exit 240 validation error skips", "", "240", false, false, false, true, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orig := osCfg
			t.Cleanup(func() { osCfg = orig })
			marker := filepath.Join(t.TempDir(), "provision.complete")
			cfgDir := filepath.Join(t.TempDir(), "egress-config")
			if tc.emptyCfgDir {
				cfgDir = ""
			}
			osCfg.ProvisionCompleteFilePath, osCfg.EgressCheckConfigDir = marker, cfgDir
			if tc.preComplete {
				require.NoError(t, os.WriteFile(marker, nil, 0o600))
			}

			nbcPath := filepath.Join(t.TempDir(), "nbc-cmd.sh")
			if !tc.missing {
				content := `TARGET_ENVIRONMENT="AzurePublicCloud" LOCATION="westus2" OUTBOUND_COMMAND="nc -vz mcr.microsoft.com 443" HTTP_PROXY_URLS="http://p:8080" ` + tc.tail + "\n"
				require.NoError(t, os.WriteFile(nbcPath, []byte(content), 0o600))
			}

			tt := NewTestApp(t, TestAppConfig{RunFunc: cmdRunner})
			var called, fileAtLaunch bool
			var gotCfg egresscheck.Config
			var gotOpts egresscheck.LaunchOptions
			tt.App.launchEgressCheck = func(_ context.Context, cfg egresscheck.Config, opts egresscheck.LaunchOptions) error {
				called, gotCfg, gotOpts = true, cfg, opts
				_, sErr := os.Stat(nbcPath)
				fileAtLaunch = sErr == nil
				return nil
			}

			res, _ := tt.App.runProvision(t.Context(), ProvisionFlags{NBCCmd: nbcPath}, tc.dryRun)
			assert.Equal(t, tc.wantExit, res.ExitCode)
			assert.Equal(t, tc.wantCalled, called)
			if tc.wantCalled {
				assert.True(t, fileAtLaunch, "must run before removeProvisioningInputs")
				assert.Equal(t, tc.wantInl, gotOpts.Inline)
				assert.Equal(t, tc.preComplete, gotCfg.AlreadyComplete)
				assert.Equal(t, "http://p:8080", gotCfg.HTTPProxy)
				if tc.wantExit == "0" {
					assert.NoFileExists(t, nbcPath)
				}
			}
		})
	}

	t.Run("launcher panic is fail-open", func(t *testing.T) {
		orig := osCfg
		t.Cleanup(func() { osCfg = orig })
		osCfg.EgressCheckConfigDir = t.TempDir()
		nbcPath := filepath.Join(t.TempDir(), "nbc.sh")
		require.NoError(t, os.WriteFile(nbcPath, []byte(`OUTBOUND_COMMAND="x" true`), 0o600))
		tt := NewTestApp(t, TestAppConfig{RunFunc: cmdRunner})
		tt.App.launchEgressCheck = func(context.Context, egresscheck.Config, egresscheck.LaunchOptions) error { panic("boom") }
		res, err := tt.App.runProvision(t.Context(), ProvisionFlags{NBCCmd: nbcPath}, false)
		require.NoError(t, err)
		assert.Equal(t, "0", res.ExitCode)
	})
}

func TestEgressCheckBuildProvisionCmdParityAndCLI(t *testing.T) {
	// ProvisionConfig typed extraction matches parser.BuildCSECmd across clouds even when parent env sets OUTBOUND_COMMAND.
	for _, tc := range []struct{ loc, outbound, extra, wantEnv, wantMCR string }{
		{"westus2", "nc -vz mcr.microsoft.com 443", `"outbound_command":"nc -vz mcr.microsoft.com 443","bootstrap_profile_container_registry_server":"acr.io","pre_provision_only":true,"http_proxy_config":{"http_proxy":"http://p:8080","https_proxy":"http://p:8443","no_proxy_entries":["127.0.0.1","localhost"]}`, "AzurePublicCloud", "mcr.microsoft.com/"},
		{"chinaeast2", "nc -vz mcr.azure.cn 443", `"outbound_command":"nc -vz mcr.azure.cn 443"`, "AzureChinaCloud", "mcr.azure.cn/"},
		{"usgovvirginia", "nc -vz mcr.microsoft.com 443", `"outbound_command":"nc -vz mcr.microsoft.com 443"`, "AzureUSGovernmentCloud", "mcr.microsoft.com/"},
		{"westus2", "nc -vz mcr.microsoft.com 443", `"custom_cloud_config":{"custom_cloud_env_name":"akscustom"},"outbound_command":"nc -vz mcr.microsoft.com 443"`, "akscustom", "mcr.microsoft.com/"},
	} {
		t.Setenv("OUTBOUND_COMMAND", tc.outbound)
		cfgPath := filepath.Join(t.TempDir(), "aksnodeconfig.json")
		input := `{"auth_config":{"subscription_id":"sub"},"api_server_config":{"api_server_name":"api"},"cluster_config":{"resource_group":"rg","location":"` + tc.loc + `","cluster_network_config":{"vnet_name":"vnet","route_table":"rt"}},"version":"v1",` + tc.extra + `}`
		require.NoError(t, os.WriteFile(cfgPath, []byte(input), 0o600))
		cmd, cfg, err := NewTestApp(t, TestAppConfig{}).App.buildProvisionCmd(t.Context(), ProvisionFlags{ProvisionConfig: cfgPath})
		require.NoError(t, err)
		require.NotNil(t, cfg)
		assert.Equal(t, configFromCSEEnv(envSliceToMap(cmd.Env)), *cfg)
		assert.Equal(t, tc.wantEnv, cfg.TargetEnvironment)
		assert.Equal(t, tc.wantMCR, cfg.MCRRepositoryBase)
	}

	// CLI subcommand: supported platform runs & deletes config; unsupported platform skips without touching config.
	orig := osCfg
	t.Cleanup(func() { osCfg = orig })
	dir := t.TempDir()
	osCfg.EgressCheckConfigDir = dir
	cfgPath := filepath.Join(dir, "cfg.json")
	require.NoError(t, os.WriteFile(cfgPath, []byte(`{"outboundCommand":"x","preProvisionOnly":true}`), 0o600))
	assert.Equal(t, 0, NewTestApp(t, TestAppConfig{}).App.Run(t.Context(), []string{"aks-node-controller", "egress-check", "--config-file", cfgPath, "--delete-config", "--events-dir", filepath.Join(dir, "ev"), "extra"}))
	assert.NoFileExists(t, cfgPath)

	osCfg.EgressCheckConfigDir = ""
	require.NoError(t, os.WriteFile(cfgPath, []byte(`{"outboundCommand":"x"}`), 0o600))
	assert.Equal(t, 0, NewTestApp(t, TestAppConfig{}).App.Run(t.Context(), []string{"aks-node-controller", "egress-check", "--config-file", cfgPath, "--delete-config", "--events-dir", filepath.Join(dir, "ev2")}))
	assert.FileExists(t, cfgPath)
	assert.NoDirExists(t, filepath.Join(dir, "ev2"))
}
