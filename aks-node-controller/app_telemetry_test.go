package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestApp_ProvisionBootstrapTelemetry(t *testing.T) {
	dateCommand, timeoutCommand := "date", "timeout"
	if runtime.GOOS == "darwin" {
		dateCommand, timeoutCommand = "gdate", "gtimeout"
	}
	tools := make(map[string]string)
	for name, command := range map[string]string{"date": dateCommand, "timeout": timeoutCommand, "jq": "jq"} {
		path, err := exec.LookPath(command)
		if err != nil {
			t.Skipf("CSE wrapper integration requires %s: %v", command, err)
		}
		tools[name] = path
	}
	wrapper, err := os.ReadFile("../parts/linux/cloud-init/artifacts/cse_start.sh")
	require.NoError(t, err)

	for _, tc := range []struct {
		name, mode, inheritedMode, wantMode string
		nbc, compare                        bool
		removeNBC, staleOverrides           bool
		exitCode                            int
	}{
		{name: "phase3 success", mode: "phase3", inheritedMode: "stale", wantMode: "phase3"},
		{name: "phase3 failure", mode: "phase3", inheritedMode: "stale", wantMode: "phase3", exitCode: 7},
		{name: "NBC success clears phase3", nbc: true, inheritedMode: "phase3", wantMode: "nbc_cse_cmd"},
		{name: "NBC failure clears phase3", nbc: true, inheritedMode: "phase3", wantMode: "nbc_cse_cmd", exitCode: 7},
		{name: "NBC without artifact overrides stale phase1", nbc: true, removeNBC: true, staleOverrides: true, inheritedMode: "phase3", wantMode: "nbc_cse_cmd"},
		{name: "comparison clears phase3", mode: "phase3", nbc: true, compare: true, inheritedMode: "phase3", wantMode: "nbc_cse_cmd"},
		{name: "original config-only clears phase3", inheritedMode: "phase3", wantMode: "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			containers := filepath.Join(root, "opt/azure/containers")
			logs := filepath.Join(root, "var/log/azure")
			bin := filepath.Join(root, "bin")
			for _, dir := range []string{containers, logs, bin} {
				require.NoError(t, os.MkdirAll(dir, 0o700))
			}
			for name, path := range tools {
				require.NoError(t, os.Symlink(path, filepath.Join(bin, name)))
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("AKS_SCRIPTLESS_MODE", tc.inheritedMode)
			t.Setenv("TEST_NODE_ROOT", root)
			t.Setenv("INIT_AKS_CLOUD_FILEPATH", filepath.Join(containers, "init-aks-cloud.sh"))

			// Stub node services, not the generated bootstrap or its telemetry marker.
			stubs := filepath.Join(root, "node-services.sh")
			require.NoError(t, os.WriteFile(stubs, []byte(`
systemctl() {
    case "$*" in
        *KernelTimestamp*) echo 'KernelTimestamp=2026-01-01 00:00:00 UTC';;
        *ExecMainStartTimestamp*) echo 'ExecMainStartTimestamp=2026-01-01 00:00:00 UTC';;
    esac
}
journalctl() { echo 'Jan 01 00:00:00 NodeReady'; }
systemd-analyze() { :; }
`), 0o600))
			t.Setenv("BASH_ENV", stubs)
			sandbox := strings.NewReplacer(
				"/opt/azure/containers", containers,
				"/var/log/azure", logs,
				"/run/aks", filepath.Join(root, "run/aks"),
			)
			require.NoError(t, os.WriteFile(filepath.Join(containers, "provision_start.sh"),
				[]byte(sandbox.Replace(string(wrapper))), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(containers, "provision.sh"),
				fmt.Appendf(nil, "#!/bin/bash\nexit %d\n", tc.exitCode), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(containers, "aks-log-collector.sh"),
				[]byte("#!/bin/sh\nexit 0\n"), 0o700))
			if tc.staleOverrides {
				require.NoError(t, os.WriteFile(filepath.Join(containers, "scriptless-cse-overrides.txt"), nil, 0o600))
			}

			config, readErr := os.ReadFile("parser/testdata/test_aksnodeconfig.json")
			require.NoError(t, readErr)
			if tc.mode != "" {
				config = bytes.Replace(config, []byte("{"), fmt.Appendf(nil, `{"provisioning_mode":%q,`, tc.mode), 1)
			}
			configPath := filepath.Join(root, "config.json")
			require.NoError(t, os.WriteFile(configPath, config, 0o600))
			flags := ProvisionFlags{ProvisionConfig: configPath}
			app := NewTestApp(t, TestAppConfig{RunFunc: func(cmd *exec.Cmd) error {
				// Redirect only node paths; execute the real generated nested shells.
				for i, arg := range cmd.Args {
					if !strings.Contains(arg, root) {
						cmd.Args[i] = sandbox.Replace(arg)
					}
				}
				for i, env := range cmd.Env {
					if !strings.Contains(env, root) {
						cmd.Env[i] = sandbox.Replace(env)
					}
				}
				return cmdRunner(cmd)
			}})
			if tc.nbc {
				generated, _, buildErr := buildCmdFromProvisionConfig(t.Context(), configPath, app.App.getGPUComponentsFilePath())
				require.NoError(t, buildErr)
				flags.NBCCmd = filepath.Join(containers, "aks-node-controller-nbc-cmd.sh")
				script := "export PROVISION_OUTPUT=\"$TEST_NODE_ROOT/var/log/azure/cluster-provision-cse-output.log\" PRE_PROVISION_ONLY=false\n" +
					sandbox.Replace(generated.Args[2]) + "\n"
				if tc.removeNBC {
					script = "rm -f -- \"$0\"\n" + script
				}
				require.NoError(t, os.WriteFile(flags.NBCCmd, []byte(script), 0o600))
				if !tc.compare {
					flags.ProvisionConfig = ""
				}
			}

			result, provisionErr := app.App.Provision(t.Context(), flags)
			if tc.exitCode == 0 {
				require.NoError(t, provisionErr)
			} else {
				require.Error(t, provisionErr)
			}
			require.Equal(t, strconv.Itoa(tc.exitCode), result.ExitCode)
			events, globErr := filepath.Glob(filepath.Join(logs, "Microsoft.Azure.Extensions.CustomScript/events/*.json"))
			require.NoError(t, globErr)
			require.Len(t, events, 1)
			data, eventErr := os.ReadFile(events[0])
			require.NoError(t, eventErr)
			var event struct {
				TaskName string `json:"TaskName"`
				Message  string `json:"Message"`
			}
			require.NoError(t, json.Unmarshal(data, &event))
			require.Equal(t, "AKS.CSE.cse_start", event.TaskName)
			var message struct {
				ScriptlessMode string `json:"ScriptlessMode"`
				ExitCode       string `json:"ExitCode"`
			}
			require.NoError(t, json.Unmarshal([]byte(event.Message), &message))
			require.Equal(t, tc.wantMode, message.ScriptlessMode)
			require.Equal(t, result.ExitCode, message.ExitCode)
		})
	}
}
