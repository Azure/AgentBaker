package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/agentbaker/aks-node-controller/helpers"
	"github.com/Azure/agentbaker/aks-node-controller/pkg/nodeconfigutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requiredProvisionFields satisfies nodeconfigutils.Validate's required-field checks.
const requiredProvisionFields = `"auth_config":{"subscription_id":"sub"},"api_server_config":{"api_server_name":"api"},` +
	`"cluster_config":{"resource_group":"rg","location":"westus2","cluster_network_config":{"vnet_name":"vnet","route_table":"rt"}},`

func TestBuildCmdFromProvisionConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
	}{
		{"malformed", `{"version":"v1",`, "decode provision config"},
		{"wrong type", `{"version":"v1","kubelet_config":{"enable_kubelet_config_file":"true"}}`, "decode provision config"},
		{"required", `{"version":"v1"}`, "required field"},
		{"version", `{` + requiredProvisionFields + `"version":"bad"}`, "unsupported version"},
		{"hugepages", `{` + requiredProvisionFields + `"version":"v1","custom_linux_os_config":{"transparent_defrag":"bad"}}`, "transparent_defrag"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			require.NoError(t, os.WriteFile(path, []byte(tc.input), 0o600))
			cmd, _, err := buildCmdFromProvisionConfig(t.Context(), path, "unused-gpu-path")
			require.ErrorContains(t, err, tc.want)
			require.Nil(t, cmd)
		})
	}

	t.Run("normalizes before rendering", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.json")
		input := `{` + requiredProvisionFields + `
			"version":"v1", "kubernetes_version":"1.34.0", "future_field":true,
			"kubelet_config":{
				"enable_kubelet_config_file":true,
				"kubelet_flags":{
					"--docker-endpoint":"obsolete",
					"--enforce-node-allocatable":"pods,kube-reserved,system-reserved",
					"--kube-reserved-cgroup":"untrusted",
					"--feature-gates":"DynamicKubeletConfig=true",
					"--streaming-connection-idle-timeout":"4h"
				},
				"kubelet_config_file_config":{
					"server_tls_bootstrap":true,
					"streaming_connection_idle_timeout":"4h"
				}
			}
		}`
		require.NoError(t, os.WriteFile(path, []byte(input), 0o600))
		cmd, _, err := buildCmdFromProvisionConfig(t.Context(), path, writeTestGPUComponentsFile(t))
		require.NoError(t, err)
		env := envSliceToMap(cmd.Env)
		require.NotContains(t, env["KUBELET_FLAGS"], "docker-endpoint")
		require.NotContains(t, env["KUBELET_FLAGS"], "DynamicKubeletConfig")
		require.NotContains(t, env["KUBELET_FLAGS"], "streaming-connection-idle-timeout")
		require.Contains(t, env["KUBELET_FLAGS"], "--kube-reserved-cgroup=/kubereserved.slice")
		require.Contains(t, env["KUBELET_FLAGS"], "RotateKubeletServerCertificate=true")
		data, err := base64.StdEncoding.DecodeString(env["KUBELET_CONFIG_FILE_CONTENT"])
		require.NoError(t, err)
		var file map[string]any
		require.NoError(t, json.Unmarshal(data, &file))
		require.NotContains(t, file, "streamingConnectionIdleTimeout")
		require.Equal(t, "/kubereserved.slice", file["kubeReservedCgroup"])
	})
}

// logRecord holds a captured slog record for test assertions.
type logRecord struct {
	Level   slog.Level
	Message string
	Attrs   map[string]string
}

// logCapturer is a slog.Handler that captures log records for test verification.
type logCapturer struct {
	mu      sync.Mutex
	records []logRecord
}

func (c *logCapturer) Enabled(_ context.Context, _ slog.Level) bool { return true }

func (c *logCapturer) Handle(_ context.Context, r slog.Record) error {
	rec := logRecord{
		Level:   r.Level,
		Message: r.Message,
		Attrs:   make(map[string]string),
	}
	r.Attrs(func(a slog.Attr) bool {
		rec.Attrs[a.Key] = a.Value.String()
		return true
	})
	c.mu.Lock()
	c.records = append(c.records, rec)
	c.mu.Unlock()
	return nil
}

func (c *logCapturer) WithAttrs(_ []slog.Attr) slog.Handler { return c }
func (c *logCapturer) WithGroup(_ string) slog.Handler      { return c }

func (c *logCapturer) getRecords() []logRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]logRecord, len(c.records))
	copy(out, c.records)
	return out
}

// installLogCapturer replaces the default slog logger with a capturing handler
// and returns the capturer. It restores the original logger when the test ends.
func installLogCapturer(t *testing.T) *logCapturer {
	t.Helper()
	logCap := &logCapturer{}
	orig := slog.Default()
	slog.SetDefault(slog.New(logCap))
	t.Cleanup(func() { slog.SetDefault(orig) })
	return logCap
}

type testExitError struct {
	Code int
}

func (e *testExitError) Error() string {
	return "exit status " + strconv.Itoa(e.ExitCode())
}

func (e *testExitError) ExitCode() int {
	return e.Code
}

type TestAppConfig struct {
	RunFunc func(*exec.Cmd) error
}

type TestApp struct {
	App         *App
	eventLogger *helpers.EventLogger
}

// testGPUComponentsJSON is minimal valid components.json content. GPU config loading
// is fatal (see loadGPUConfig), so any test that builds a CSE command via
// buildCmdFromProvisionConfig needs a valid file to read.
const testGPUComponentsJSON = `{
	"GPUContainerImages": [
		{
			"downloadURL": "mcr.microsoft.com/aks/aks-gpu-cuda-lts:580.11.07-20240101120000",
			"gpuVersion": {"renovateTag": "name=aks-gpu-cuda-lts", "latestVersion": "580.11.07-20240101120000"}
		}
	]
}`

// writeTestGPUComponentsFile writes a minimal valid components.json to a temp file
// and returns its path.
func writeTestGPUComponentsFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "components.json")
	require.NoError(t, os.WriteFile(path, []byte(testGPUComponentsJSON), 0o600))
	return path
}

func NewTestApp(t *testing.T, cfg TestAppConfig) *TestApp {
	eventsDir := t.TempDir()
	runFunc := cfg.RunFunc
	if runFunc == nil {
		runFunc = func(*exec.Cmd) error { return nil }
	}
	eventLogger := helpers.NewEventLogger(eventsDir)
	return &TestApp{
		eventLogger: eventLogger,
		App: &App{
			cmdRun:                runFunc,
			eventLogger:           eventLogger,
			gpuComponentsFilePath: writeTestGPUComponentsFile(t),
			readyReportMarkerPath: filepath.Join(t.TempDir(), "experimental_skip_ready_report"),
		},
	}
}

type preScriptFailureCase struct {
	name       string
	config     string
	gpuConfig  string
	missingNBC bool
	noFlags    bool
	wantError  string
}

func runPreScriptFailureReportingCase(t *testing.T, tc preScriptFailureCase, markerExists, dryRun bool) {
	t.Helper()
	var commands [][]string
	tt := NewTestApp(t, TestAppConfig{RunFunc: func(cmd *exec.Cmd) error {
		commands = append(commands, cmd.Args)
		return nil
	}})
	var reports []string
	tt.App.goalStateReporter = func(_ context.Context, failed bool, description string) error {
		require.True(t, failed)
		reports = append(reports, description)
		return nil
	}
	if markerExists {
		require.NoError(t, os.WriteFile(tt.App.readyReportMarkerPath, nil, 0o600))
	}
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	if tc.config != "" {
		require.NoError(t, os.WriteFile(configPath, []byte(tc.config), 0o600))
	}
	tt.App.gpuComponentsFilePath = filepath.Join(dir, "components.json")
	if tc.gpuConfig != "" {
		require.NoError(t, os.WriteFile(tt.App.gpuComponentsFilePath, []byte(tc.gpuConfig), 0o600))
	}
	flags := ProvisionFlags{ProvisionConfig: configPath}
	if tc.missingNBC {
		flags = ProvisionFlags{NBCCmd: filepath.Join(dir, "nbc-cmd.sh")}
	} else if tc.noFlags {
		flags = ProvisionFlags{}
	}

	result, err := tt.App.runProvision(t.Context(), flags, dryRun)

	require.ErrorContains(t, err, tc.wantError)
	require.Equal(t, "240", result.ExitCode)
	require.Equal(t, err.Error(), result.Error)
	require.Empty(t, commands)
	if markerExists && !dryRun {
		require.Len(t, reports, 1)
		var reported ProvisionResult
		require.NoError(t, json.Unmarshal([]byte(reports[0]), &reported))
		require.Equal(t, *result, reported)
	} else {
		require.Empty(t, reports)
	}
}

func TestApp_ProvisionReportsPreScriptFailure(t *testing.T) {
	testCases := []preScriptFailureCase{
		{name: "malformed config", config: `{"version":`, wantError: "decode provision config"},
		{name: "invalid config", config: `{"version":"v1"}`, wantError: "validate provision config"},
		{name: "missing config", wantError: "open provision file"},
		{name: "missing GPU config", config: `{` + requiredProvisionFields + `"version":"v1"}`, wantError: "failed to load GPU config"},
		{name: "malformed GPU config", config: `{` + requiredProvisionFields + `"version":"v1"}`, gpuConfig: `{`, wantError: "failed to load GPU config"},
		{name: "missing NBC command", missingNBC: true, wantError: "read NBC command file"},
		{name: "missing flags", noFlags: true, wantError: "--provision-config or --nbc-cmd is required"},
	}
	reportingModes := []struct {
		name         string
		markerExists bool
		dryRun       bool
	}{
		{name: "marker", markerExists: true},
		{name: "no-marker"},
		{name: "marker-dry-run", markerExists: true, dryRun: true},
		{name: "no-marker-dry-run", dryRun: true},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range reportingModes {
				t.Run(mode.name, func(t *testing.T) {
					runPreScriptFailureReportingCase(t, tc, mode.markerExists, mode.dryRun)
				})
			}
		})
	}
}

func TestApp_ProvisionPreservesErrorWhenFailureReportingFails(t *testing.T) {
	logs := installLogCapturer(t)
	reportErr := errors.New("reporter unavailable")
	tt := NewTestApp(t, TestAppConfig{})
	tt.App.goalStateReporter = func(context.Context, bool, string) error { return reportErr }
	require.NoError(t, os.WriteFile(tt.App.readyReportMarkerPath, nil, 0o600))

	result, err := tt.App.runProvision(t.Context(), ProvisionFlags{}, false)

	require.ErrorContains(t, err, "--provision-config or --nbc-cmd is required")
	require.Equal(t, "240", result.ExitCode)
	require.Contains(t, logs.getRecords(), logRecord{
		Level:   slog.LevelError,
		Message: "failed to report provisioning status to Azure fabric",
		Attrs:   map[string]string{"error": reportErr.Error()},
	})
}

func TestApp_ProvisionReportsAfterScriptExecution(t *testing.T) {
	for _, scriptErr := range []error{nil, errors.New("provisioning script failed")} {
		t.Run(strconv.FormatBool(scriptErr != nil), func(t *testing.T) {
			var commands [][]string
			tt := NewTestApp(t, TestAppConfig{RunFunc: func(cmd *exec.Cmd) error {
				commands = append(commands, cmd.Args)
				if cmd.Args[0] == "/bin/bash" {
					return scriptErr
				}
				return nil
			}})
			reported := false
			tt.App.goalStateReporter = func(_ context.Context, failed bool, description string) error {
				require.Len(t, commands, 1, "report must follow provisioning")
				require.Equal(t, scriptErr != nil, failed)
				if failed {
					var reported ProvisionResult
					require.NoError(t, json.Unmarshal([]byte(description), &reported))
					require.Equal(t, "-1", reported.ExitCode)
					require.Equal(t, scriptErr.Error(), reported.Error)
				} else {
					require.Empty(t, description)
				}
				reported = true
				return nil
			}
			require.NoError(t, os.WriteFile(tt.App.readyReportMarkerPath, nil, 0o600))
			path := filepath.Join(t.TempDir(), "nbc-cmd.sh")
			require.NoError(t, os.WriteFile(path, []byte("#!/bin/bash\n"), 0o600))

			_, err := tt.App.runProvision(t.Context(), ProvisionFlags{NBCCmd: path}, false)

			require.ErrorIs(t, err, scriptErr)
			require.True(t, reported)
			require.Equal(t, [][]string{{"/bin/bash", "--", path}}, commands)
		})
	}
}

func TestApp_ProvisionSuccessWhenReportingFails(t *testing.T) {
	logs := installLogCapturer(t)
	tt := NewTestApp(t, TestAppConfig{})
	reportErr := errors.New("reporter unavailable")
	tt.App.goalStateReporter = func(context.Context, bool, string) error { return reportErr }
	require.NoError(t, os.WriteFile(tt.App.readyReportMarkerPath, nil, 0o600))
	path := filepath.Join(t.TempDir(), "nbc-cmd.sh")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/bash\n"), 0o600))

	_, err := tt.App.runProvision(t.Context(), ProvisionFlags{NBCCmd: path}, false)

	require.NoError(t, err)
	require.Contains(t, logs.getRecords(), logRecord{
		Level:   slog.LevelError,
		Message: "failed to report provisioning status to Azure fabric",
		Attrs:   map[string]string{"error": reportErr.Error()},
	})
}

func TestApp_ProvisionReportsPanic(t *testing.T) {
	for _, markerExists := range []bool{false, true} {
		t.Run(strconv.FormatBool(markerExists), func(t *testing.T) {
			var reports []string
			tt := NewTestApp(t, TestAppConfig{RunFunc: func(*exec.Cmd) error {
				panic("provisioning panic")
			}})
			tt.App.goalStateReporter = func(_ context.Context, failed bool, description string) error {
				require.True(t, failed)
				reports = append(reports, description)
				return nil
			}
			if markerExists {
				require.NoError(t, os.WriteFile(tt.App.readyReportMarkerPath, nil, 0o600))
			}
			path := filepath.Join(t.TempDir(), "nbc-cmd.sh")
			require.NoError(t, os.WriteFile(path, []byte("#!/bin/bash\n"), 0o600))

			result, err := tt.App.runProvision(t.Context(), ProvisionFlags{NBCCmd: path}, false)

			require.ErrorContains(t, err, "panic during provisioning: provisioning panic")
			require.NotNil(t, result)
			require.Equal(t, "240", result.ExitCode)
			require.Equal(t, err.Error(), result.Error)
			if markerExists {
				require.Len(t, reports, 1)
				var reported ProvisionResult
				require.NoError(t, json.Unmarshal([]byte(reports[0]), &reported))
				require.Equal(t, *result, reported)
			} else {
				require.Empty(t, reports)
			}
		})
	}
}

func TestApp_Run(t *testing.T) {
	t.Run("missing command argument", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		exitCode := tt.App.Run(context.Background(), []string{"aks-node-controller"})
		assert.Equal(t, 1, exitCode)
	})

	t.Run("unknown command", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		exitCode := tt.App.Run(context.Background(), []string{"aks-node-controller", "unknown"})
		assert.Equal(t, 1, exitCode)
	})

	t.Run("--version flag returns success exit code", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		exitCode := tt.App.Run(context.Background(), []string{"aks-node-controller", "--version"})
		assert.Equal(t, 0, exitCode)
	})

	t.Run("version command returns success exit code", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		exitCode := tt.App.Run(context.Background(), []string{"aks-node-controller", "version"})
		assert.Equal(t, 0, exitCode)
	})

	t.Run("--help flag returns success exit code", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		exitCode := tt.App.Run(context.Background(), []string{"aks-node-controller", "--help"})
		assert.Equal(t, 0, exitCode)
	})

	t.Run("help command returns success exit code", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		exitCode := tt.App.Run(context.Background(), []string{"aks-node-controller", "help"})
		assert.Equal(t, 0, exitCode)
	})

	t.Run("download-hotfix rejects unexpected arguments", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		exitCode := tt.App.Run(context.Background(), []string{"aks-node-controller", "download-hotfix", "extra"})
		assert.Equal(t, 1, exitCode)
	})

	t.Run("generalize rejects unexpected arguments", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		logCap := installLogCapturer(t)
		exitCode := tt.App.Run(context.Background(), []string{"aks-node-controller", generalizeCommand, "--keep-agent", "extra"})
		assert.Equal(t, 1, exitCode)
		records := logCap.getRecords()
		require.NotEmpty(t, records)
		last := records[len(records)-1]
		assert.Equal(t, slog.LevelError, last.Level)
		assert.Contains(t, last.Attrs["error"], "unexpected generalize arguments: extra")
	})

	t.Run("download-hotfix returns success when VHD version already matches target", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		origVersion := Version
		Version = "202604.01.1"
		defer func() { Version = origVersion }()

		configPath := filepath.Join(t.TempDir(), "hotfix-config.json")
		require.NoError(t, os.WriteFile(configPath, []byte(`{"version": "202604.01.1"}`), 0o644))
		tt.App.hotfixVersionPath = configPath

		exitCode := tt.App.Run(context.Background(), []string{"aks-node-controller", "download-hotfix"})
		assert.Equal(t, 0, exitCode)
	})

	t.Run("provision command with missing flag", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		exitCode := tt.App.Run(context.Background(), []string{"aks-node-controller", "provision"})
		assert.Equal(t, 1, exitCode)
	})

	t.Run("provision command with valid flag", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		exitCode := tt.App.Run(context.Background(), []string{"aks-node-controller", "provision", "--provision-config=parser/testdata/test_aksnodeconfig.json"})
		assert.Equal(t, 0, exitCode)

		events := tt.eventLogger.Events()
		assert.Len(t, events, 2)
		assert.Contains(t, events[0].Message, "Starting")
		assert.Contains(t, events[1].Message, "Completed")
	})

	t.Run("provision command with provision-config and nbc-cmd flag", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		params := []string{"aks-node-controller", "provision", "--nbc-cmd=parser/testdata/test_nbccmd.sh"}
		exitCode := tt.App.Run(context.Background(), params)
		assert.Equal(t, 0, exitCode)

		events := tt.eventLogger.Events()
		assert.Len(t, events, 2)
		assert.Contains(t, events[0].Message, "Starting")
		assert.Contains(t, events[1].Message, "Completed")
	})

	t.Run("provision command with command runner error", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{
			RunFunc: func(*exec.Cmd) error { return &testExitError{Code: 666} },
		})
		exitCode := tt.App.Run(context.Background(), []string{"aks-node-controller", "provision", "--provision-config=parser/testdata/test_aksnodeconfig.json"})
		assert.Equal(t, 666, exitCode)

		events := tt.eventLogger.Events()
		assert.Len(t, events, 2)
		assert.Equal(t, "Error", events[1].EventLevel)
	})
}

func TestApp_ApplyHotfix(t *testing.T) {
	t.Run("apply embedded hotfix payload", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		applied := false
		tt.App.applyEmbeddedHotfix = func(string) error {
			applied = true
			return nil
		}

		err := tt.App.runApplyHotfixCommand(context.Background())

		require.NoError(t, err)
		assert.True(t, applied)
	})

	t.Run("embedded hotfix failure is logged ", func(t *testing.T) {
		logs := installLogCapturer(t)
		executed := false
		tt := NewTestApp(t, TestAppConfig{
			RunFunc: func(*exec.Cmd) error {
				executed = true
				return nil
			},
		})
		tt.App.applyEmbeddedHotfix = func(string) error {
			return errors.New("rendered nodecustomdata application failed")
		}

		err := tt.App.runApplyHotfixCommand(context.Background())

		require.Error(t, err)
		assert.False(t, executed)
		assert.Contains(t, logs.getRecords(), logRecord{
			Level:   slog.LevelError,
			Message: "aks-node-controller failed to apply embedded hotfix payload",
			Attrs:   map[string]string{"error": "rendered nodecustomdata application failed"},
		})
	})
}

func TestApp_Provision(t *testing.T) {
	t.Run("dry-run does not apply embedded hotfix payload", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		applied := false
		tt.App.applyEmbeddedHotfix = func(string) error {
			applied = true
			return nil
		}

		_, err := tt.App.runProvision(
			context.Background(),
			ProvisionFlags{NBCCmd: "parser/testdata/test_nbccmd.sh"},
			true,
		)

		require.NoError(t, err)
		assert.False(t, applied)
	})

	t.Run("valid provision config", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		_, err := tt.App.Provision(context.Background(), ProvisionFlags{ProvisionConfig: "parser/testdata/test_aksnodeconfig.json"})
		assert.NoError(t, err)
	})

	t.Run("invalid provision config path", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		_, err := tt.App.Provision(context.Background(), ProvisionFlags{ProvisionConfig: "invalid.json"})
		assert.Error(t, err)
	})

	t.Run("command runner error", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{
			RunFunc: func(*exec.Cmd) error { return errors.New("command runner error") },
		})
		_, err := tt.App.Provision(context.Background(), ProvisionFlags{ProvisionConfig: "parser/testdata/test_aksnodeconfig.json"})
		assert.Error(t, err)
	})

	t.Run("nbc cmd is executed by passing the script path to bash", func(t *testing.T) {
		scriptPath := filepath.Join(t.TempDir(), "test_nbccmd.sh")
		require.NoError(t, os.WriteFile(scriptPath, []byte("#!/bin/bash\necho success running nbc_cmd.sh\n"), 0o600))

		var gotCmd *exec.Cmd
		tt := NewTestApp(t, TestAppConfig{
			RunFunc: func(cmd *exec.Cmd) error {
				gotCmd = cmd
				return cmdRunner(cmd)
			},
		})

		result, err := tt.App.Provision(context.Background(), ProvisionFlags{NBCCmd: scriptPath})
		require.NoError(t, err)
		require.NotNil(t, gotCmd)
		assert.Equal(t, "/bin/bash", gotCmd.Path)
		assert.Equal(t, []string{"/bin/bash", "--", scriptPath}, gotCmd.Args)
		assert.Equal(t, "0", result.ExitCode)
		assert.Contains(t, result.Output, "success running nbc_cmd.sh")
	})

	t.Run("nbc cmd is always passed as a script path, even when it starts with a dash", func(t *testing.T) {
		tempDir := t.TempDir()
		t.Chdir(tempDir)
		scriptPath := "-test_nbccmd.sh"
		require.NoError(t, os.WriteFile(scriptPath, []byte("#!/bin/bash\necho success running dashed nbc_cmd.sh\n"), 0o600))

		var gotCmd *exec.Cmd
		tt := NewTestApp(t, TestAppConfig{
			RunFunc: func(cmd *exec.Cmd) error {
				gotCmd = cmd
				return cmdRunner(cmd)
			},
		})

		result, err := tt.App.Provision(context.Background(), ProvisionFlags{NBCCmd: scriptPath})
		require.NoError(t, err)
		require.NotNil(t, gotCmd)
		assert.Equal(t, []string{"/bin/bash", "--", scriptPath}, gotCmd.Args)
		assert.Equal(t, "0", result.ExitCode)
		assert.Contains(t, result.Output, "success running dashed nbc_cmd.sh")
	})

	t.Run("nbc cmd file read errors are wrapped", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		scriptPath := filepath.Join(t.TempDir(), "missing.sh")

		result, err := tt.App.Provision(context.Background(), ProvisionFlags{NBCCmd: scriptPath})
		require.Error(t, err)
		assert.ErrorIs(t, err, os.ErrNotExist)
		assert.Equal(t, "240", result.ExitCode)
		assert.Contains(t, result.Error, "read NBC command file "+scriptPath)
	})

	t.Run("compareEnvs failure does not block nbc-cmd provisioning", func(t *testing.T) {
		// Use an invalid provision-config path so compareEnvs will fail internally.
		// Provisioning via nbc-cmd should still succeed.
		scriptPath := filepath.Join(t.TempDir(), "test_nbccmd.sh")
		require.NoError(t, os.WriteFile(scriptPath, []byte("#!/bin/bash\necho provisioned\n"), 0o600))

		tt := NewTestApp(t, TestAppConfig{
			RunFunc: cmdRunner,
		})
		result, err := tt.App.Provision(context.Background(), ProvisionFlags{
			ProvisionConfig: "/nonexistent/invalid_config.json",
			NBCCmd:          scriptPath,
		})
		require.NoError(t, err)
		assert.Equal(t, "0", result.ExitCode)
		assert.Contains(t, result.Output, "provisioned")
	})

	t.Run("compareEnvs panic does not block nbc-cmd provisioning", func(t *testing.T) {
		// Use a nil eventLogger so that compareEnvs panics with a nil pointer
		// dereference when it calls eventLogger.LogEvent after parsing succeeds.
		// The defer/recover inside compareEnvs must catch this and allow
		// provisioning to proceed normally.
		scriptPath := filepath.Join(t.TempDir(), "test_nbccmd.sh")
		require.NoError(t, os.WriteFile(scriptPath, []byte("#!/bin/bash\necho provisioned after panic\n"), 0o600))

		app := &App{
			cmdRun:                cmdRunner,
			eventLogger:           nil, // nil to trigger panic inside compareEnvs
			gpuComponentsFilePath: writeTestGPUComponentsFile(t),
		}
		result, err := app.Provision(context.Background(), ProvisionFlags{
			ProvisionConfig: "parser/testdata/test_aksnodeconfig.json",
			NBCCmd:          scriptPath,
		})
		require.NoError(t, err)
		assert.Equal(t, "0", result.ExitCode)
		assert.Contains(t, result.Output, "provisioned after panic")
	})
}

func TestApp_ProvisionScriptlessMode(t *testing.T) {
	for _, tc := range []struct {
		name          string
		config        bool
		nbc           bool
		inheritedMode string
		intent        string
		wantMode      string
	}{
		{"explicit phase3", true, false, "stale", "phase3", "phase3"},
		{"config only without intent", true, false, "phase3", "", ""},
		{"NBC missing for explicit NBC intent", true, false, "phase3", "nbc", ""},
		{"stale intent for another config", true, false, "phase3", "stale", ""},
		{"stale intent for identical config", true, false, "phase3", "stale-same-config", ""},
		{"unverifiable intent write order", true, false, "phase3", "same-timestamp", ""},
		{"unrecognized intent", true, false, "phase3", "unknown", ""},
		{"unreadable intent", true, false, "phase3", "directory", ""},
		{"nbc only", false, true, "phase3", "", ""},
		{"config and nbc compare", true, true, "phase3", "phase3", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AKS_SCRIPTLESS_MODE", tc.inheritedMode)
			flags := ProvisionFlags{}
			if tc.config {
				config, err := os.ReadFile("parser/testdata/test_aksnodeconfig.json")
				require.NoError(t, err)
				flags.ProvisionConfig = filepath.Join(t.TempDir(), "config.json")
				require.NoError(t, os.WriteFile(flags.ProvisionConfig, config, 0o600))
				modePath := flags.ProvisionConfig + nodeconfigutils.ProvisioningModeFileSuffix
				intent := ""
				switch tc.intent {
				case "phase3", "stale-same-config", "same-timestamp":
					intent = nodeconfigutils.Phase3ProvisioningIntent(config)
				case "nbc":
					intent = fmt.Sprintf("nbc:%x\n", sha256.Sum256(config))
				case "stale":
					intent = nodeconfigutils.Phase3ProvisioningIntent([]byte("previous config"))
				case "unknown":
					intent = "unexpected-mode\n"
				case "directory":
					require.NoError(t, os.Mkdir(modePath, 0o700))
				}
				if intent != "" {
					require.NoError(t, os.WriteFile(modePath, []byte(intent), 0o600))
					configTime := time.Unix(100, 0)
					intentTime := configTime.Add(time.Second)
					switch tc.intent {
					case "stale-same-config":
						intentTime = configTime.Add(-time.Second)
					case "same-timestamp":
						intentTime = configTime
					}
					require.NoError(t, os.Chtimes(flags.ProvisionConfig, configTime, configTime))
					require.NoError(t, os.Chtimes(modePath, intentTime, intentTime))
				}
			}
			if tc.nbc {
				flags.NBCCmd = filepath.Join(t.TempDir(), "nbc-cmd.sh")
				require.NoError(t, os.WriteFile(flags.NBCCmd, []byte("#!/bin/bash\ntrue\n"), 0o600))
			}
			called := false
			tt := NewTestApp(t, TestAppConfig{
				RunFunc: func(cmd *exec.Cmd) error {
					called = true
					assert.Equal(t, tc.wantMode, envSliceToMap(cmd.Environ())["AKS_SCRIPTLESS_MODE"])
					return nil
				},
			})

			_, err := tt.App.Provision(t.Context(), flags)

			require.NoError(t, err)
			assert.True(t, called)
		})
	}
}

func TestApp_Provision_DryRun(t *testing.T) {
	tt := NewTestApp(t, TestAppConfig{})
	tt.App.cmdRun = cmdRunner // Use real cmdRunner to test dry-run override
	exitCode := tt.App.Run(context.Background(), []string{"aks-node-controller", "provision", "--provision-config=parser/testdata/test_aksnodeconfig.json", "--dry-run"})
	assert.Equal(t, 0, exitCode)
	if reflect.ValueOf(tt.App.cmdRun).Pointer() != reflect.ValueOf(cmdRunnerDryRun).Pointer() {
		t.Fatal("app.cmdRunner is expected to be cmdRunnerDryRun")
	}
}

func TestRemoveProvisioningInputs(t *testing.T) {
	dir := t.TempDir()
	flags := ProvisionFlags{
		NBCCmd:          filepath.Join(dir, "nbc cmd.sh"),
		ProvisionConfig: filepath.Join(dir, "config.json"),
	}
	require.NoError(t, os.WriteFile(flags.NBCCmd, []byte(`TLS_BOOTSTRAP_TOKEN="bootstrap-secret" /bin/true`), 0o600))
	require.NoError(t, os.WriteFile(flags.ProvisionConfig, []byte(`{"bootstrapping_config":`), 0o600))
	modePath := flags.ProvisionConfig + nodeconfigutils.ProvisioningModeFileSuffix
	require.NoError(t, os.WriteFile(modePath, []byte("phase3:stale\n"), 0o600))

	for range 2 {
		require.NoError(t, removeProvisioningInputs(flags))
		require.NoFileExists(t, flags.NBCCmd)
		require.NoFileExists(t, flags.ProvisionConfig)
		require.NoFileExists(t, modePath)
	}
	require.NoError(t, removeProvisioningInputs(ProvisionFlags{}))
}

func TestReadProvisioningModeUsesExecutedConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	executedConfig := []byte(`{"version":"v1"}`)
	replacement := []byte(`{"version":"v1","pre_provision_only":true}`)
	require.NoError(t, os.WriteFile(path, replacement, 0o600))
	require.NoError(t, os.WriteFile(path+nodeconfigutils.ProvisioningModeFileSuffix,
		[]byte(nodeconfigutils.Phase3ProvisioningIntent(replacement)), 0o600))

	mode, err := readProvisioningMode(path, executedConfig)
	require.ErrorContains(t, err, "mismatched")
	require.Empty(t, mode)
}

func TestRemoveProvisioningInputsAttemptsAllFiles(t *testing.T) {
	dir := t.TempDir()
	flags := ProvisionFlags{
		NBCCmd:          filepath.Join(dir, "nbc.sh"),
		ProvisionConfig: filepath.Join(dir, "config.json"),
	}
	require.NoError(t, os.Mkdir(flags.NBCCmd, 0o700))
	child := filepath.Join(flags.NBCCmd, "must-not-be-removed")
	require.NoError(t, os.WriteFile(child, nil, 0o600))
	require.NoError(t, os.WriteFile(flags.ProvisionConfig, []byte("{}"), 0o600))
	modePath := flags.ProvisionConfig + nodeconfigutils.ProvisioningModeFileSuffix
	require.NoError(t, os.WriteFile(modePath, []byte("phase3:stale\n"), 0o600))

	require.ErrorContains(t, removeProvisioningInputs(flags), flags.NBCCmd)
	require.FileExists(t, child)
	require.NoFileExists(t, flags.ProvisionConfig)
	require.NoFileExists(t, modePath)
}

func TestRemoveProvisioningInputsIntentCleanupFailureIsNonfatal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(path, []byte("{}"), 0o600))
	modePath := path + nodeconfigutils.ProvisioningModeFileSuffix
	require.NoError(t, os.Mkdir(modePath, 0o700))
	child := filepath.Join(modePath, "must-not-be-removed")
	require.NoError(t, os.WriteFile(child, nil, 0o600))

	require.NoError(t, removeProvisioningInputs(ProvisionFlags{ProvisionConfig: path}))
	require.NoFileExists(t, path)
	require.FileExists(t, child)
}

func TestWriteProvisioningFileCleansUpTemporaryFileOnFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "directory")
	require.NoError(t, os.Mkdir(path, 0o700))
	require.Error(t, writeProvisioningFile(path, []byte(`{"ExitCode":"240"}`)))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "directory", entries[0].Name())
}

func requireProvisioningInputs(t *testing.T, flags ProvisionFlags, present bool) {
	t.Helper()
	for _, path := range []string{flags.ProvisionConfig, flags.NBCCmd} {
		if path == "" {
			continue
		}
		if !present {
			require.NoFileExists(t, path)
			continue
		}
		content, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Contains(t, string(content), "bootstrap-secret")
	}
}

func TestRunProvisionRemovesInputsAfterExecution(t *testing.T) {
	for _, test := range []struct {
		name         string
		jsonOnly     bool
		nbcOnly      bool
		preProvision bool
		dryRun       bool
		fail         bool
	}{
		{name: "both inputs"},
		{name: "JSON only", jsonOnly: true},
		{name: "NBC only", nbcOnly: true},
		{name: "PIS bake", preProvision: true},
		{name: "dry run", dryRun: true},
		{name: "failure retains inputs", fail: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			flags := ProvisionFlags{ProvisionConfig: filepath.Join(dir, "config.json")}
			config := `{` + requiredProvisionFields + `"version":"v1","kubernetes_version":"1.34.0",
				"bootstrapping_config":{"tls_bootstrapping_token":"bootstrap-secret"},
				"kubelet_config":{"kubelet_client_key":"private-key","kubelet_client_cert_content":"client-cert"},
				"pre_provision_only":` + strconv.FormatBool(test.preProvision) + `}`
			require.NoError(t, os.WriteFile(flags.ProvisionConfig, []byte(config), 0o600))
			if test.nbcOnly {
				require.NoError(t, os.Remove(flags.ProvisionConfig))
				flags.ProvisionConfig = ""
			}
			if !test.jsonOnly {
				flags.NBCCmd = filepath.Join(dir, "nbc.sh")
				script := `PRE_PROVISION_ONLY="` + strconv.FormatBool(test.preProvision) + `" TLS_BOOTSTRAP_TOKEN="bootstrap-secret" /bin/true`
				require.NoError(t, os.WriteFile(flags.NBCCmd, []byte(script), 0o600))
			}
			tt := NewTestApp(t, TestAppConfig{RunFunc: func(cmd *exec.Cmd) error {
				requireProvisioningInputs(t, flags, true)
				cmd.Path = "/bin/true"
				if test.fail {
					cmd.Path = "/bin/false"
				}
				cmd.Args = []string{cmd.Path}
				return cmdRunner(cmd)
			}})

			_, err := tt.App.runProvision(t.Context(), flags, test.dryRun)
			require.Equal(t, test.fail, err != nil, "unexpected provisioning error: %v", err)
			requireProvisioningInputs(t, flags, test.dryRun || test.fail)
		})
	}
}

func TestRunProvisionReportsInputCleanupFailure(t *testing.T) {
	dir := t.TempDir()
	flags := ProvisionFlags{
		NBCCmd: filepath.Join(dir, "nbc.sh"), ProvisionConfig: filepath.Join(dir, "nonempty-directory"),
	}
	require.NoError(t, os.WriteFile(flags.NBCCmd, []byte("/bin/true"), 0o600))
	require.NoError(t, os.Mkdir(flags.ProvisionConfig, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(flags.ProvisionConfig, "child"), nil, 0o600))
	oldPath := osCfg.ProvisionJSONFilePath
	t.Cleanup(func() { osCfg.ProvisionJSONFilePath = oldPath })
	osCfg.ProvisionJSONFilePath = filepath.Join(dir, "provision.json")
	require.NoError(t, os.WriteFile(osCfg.ProvisionJSONFilePath, []byte(`{"ExitCode":"0"}`), 0o600))
	tt := NewTestApp(t, TestAppConfig{RunFunc: cmdRunner})

	result, err := tt.App.runProvision(t.Context(), flags, false)
	require.ErrorContains(t, err, "clean up provisioning inputs")
	require.Equal(t, "240", result.ExitCode)
	require.NoFileExists(t, flags.NBCCmd)
	data, err := os.ReadFile(osCfg.ProvisionJSONFilePath)
	require.NoError(t, err)
	var persisted ProvisionResult
	require.NoError(t, json.Unmarshal(data, &persisted))
	require.Equal(t, *result, persisted)
}

func TestApp_ProvisionWait(t *testing.T) {
	testData := `{"ExitCode": "0", "Output": "hello world", "Error": ""}`

	t.Run("event path (file created after call)", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		tempDir := t.TempDir()
		p := ProvisionStatusFiles{
			ProvisionJSONFile:     filepath.Join(tempDir, "provision.json"),
			ProvisionCompleteFile: filepath.Join(tempDir, "provision.complete"),
		}

		go func() {
			time.Sleep(150 * time.Millisecond)
			_ = os.WriteFile(p.ProvisionJSONFile, []byte(testData), 0644)
			_, _ = os.Create(p.ProvisionCompleteFile)
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		data, err := tt.App.ProvisionWait(ctx, p)
		assert.NoError(t, err)
		assert.Equal(t, testData, data)
	})

	t.Run("fast path (file exists before call)", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		tempDir := t.TempDir()
		p := ProvisionStatusFiles{
			ProvisionJSONFile:     filepath.Join(tempDir, "provision.json"),
			ProvisionCompleteFile: filepath.Join(tempDir, "provision.complete"),
		}
		_ = os.WriteFile(p.ProvisionJSONFile, []byte(testData), 0644)
		_, _ = os.Create(p.ProvisionCompleteFile)

		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		data, err := tt.App.ProvisionWait(ctx, p)
		assert.NoError(t, err)
		assert.Equal(t, testData, data)
	})

	t.Run("provision completion with failure ExitCode", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		tempDir := t.TempDir()
		p := ProvisionStatusFiles{
			ProvisionJSONFile:     filepath.Join(tempDir, "provision.json"),
			ProvisionCompleteFile: filepath.Join(tempDir, "provision.complete"),
		}
		failJSON := `{"ExitCode": "7", "Error": "boom", "Output": "trace"}`
		_ = os.WriteFile(p.ProvisionJSONFile, []byte(failJSON), 0644)
		_, _ = os.Create(p.ProvisionCompleteFile)

		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		_, err := tt.App.ProvisionWait(ctx, p)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "provision failed")
	})

	t.Run("timeout waiting for completion", func(t *testing.T) {
		tt := NewTestApp(t, TestAppConfig{})
		tempDir := t.TempDir()
		p := ProvisionStatusFiles{
			ProvisionJSONFile:     filepath.Join(tempDir, "provision.json"),
			ProvisionCompleteFile: filepath.Join(tempDir, "provision.complete"),
		}

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := tt.App.ProvisionWait(ctx, p)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "context deadline exceeded")
	})
}

func Test_readAndEvaluateProvision(t *testing.T) {
	writeTemp := func(t *testing.T, content string) string {
		t.Helper()
		f, err := os.CreateTemp(t.TempDir(), "provision_*.json")
		require.NoError(t, err)
		_, err = f.WriteString(content)
		require.NoError(t, err)
		f.Close()
		return f.Name()
	}

	t.Run("valid provision file", func(t *testing.T) {
		p := writeTemp(t, `{"ExitCode":"0","Output":"ok","Error":""}`)
		got, err := readAndEvaluateProvision(p)
		assert.NoError(t, err)
		assert.Contains(t, got, `"ExitCode":"0"`)
	})

	t.Run("missing provision file", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "does_not_exist.json")
		_, err := readAndEvaluateProvision(p)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "no such file")
	})

	t.Run("invalid provision file (bad JSON)", func(t *testing.T) {
		p := writeTemp(t, `not-json`)
		_, err := readAndEvaluateProvision(p)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "invalid character")
	})

	t.Run("non-zero ExitCode returns error", func(t *testing.T) {
		p := writeTemp(t, `{"ExitCode":"50","Output":"boom","Error":"bad"}`)
		_, err := readAndEvaluateProvision(p)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "provision failed")
		assert.Equal(t, 50, errToExitCode(err))
	})

	t.Run("invalid ExitCode returns error", func(t *testing.T) {
		p := writeTemp(t, `{"ExitCode":"unknown","Output":"boom","Error":"bad"}`)
		_, err := readAndEvaluateProvision(p)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "invalid ExitCode")
	})

	t.Run("missing ExitCode returns error", func(t *testing.T) {
		p := writeTemp(t, `{"Output":"boom","Error":"bad"}`)
		_, err := readAndEvaluateProvision(p)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "missing ExitCode")
	})
}

func TestParseEnvVarsFromNBCCmdContent(t *testing.T) {
	t.Run("simple unquoted vars", func(t *testing.T) {
		content := `ADMINUSER=azureuser KUBERNETES_VERSION=1.33.7 MOBY_VERSION=`
		got := parseEnvVarsFromNBCCmdContent(content)
		assert.Equal(t, "azureuser", got["ADMINUSER"])
		assert.Equal(t, "1.33.7", got["KUBERNETES_VERSION"])
		assert.Empty(t, got["MOBY_VERSION"])
	})

	t.Run("quoted values", func(t *testing.T) {
		content := `ENABLE_MANAGED_GPU="false" DISABLE_SSH="false"`
		got := parseEnvVarsFromNBCCmdContent(content)
		assert.Equal(t, "false", got["ENABLE_MANAGED_GPU"])
		assert.Equal(t, "false", got["DISABLE_SSH"])
	})

	t.Run("url values", func(t *testing.T) {
		content := `KUBE_BINARY_URL=https://packages.aks.azure.com/kubernetes/v1.33.7/binaries/kubernetes-node-linux-amd64.tar.gz`
		got := parseEnvVarsFromNBCCmdContent(content)
		assert.Equal(t, "https://packages.aks.azure.com/kubernetes/v1.33.7/binaries/kubernetes-node-linux-amd64.tar.gz", got["KUBE_BINARY_URL"])
	})

	t.Run("skips shell commands", func(t *testing.T) {
		content := `echo hello; ADMINUSER=azureuser /usr/bin/nohup /bin/bash -c "script"`
		got := parseEnvVarsFromNBCCmdContent(content)
		assert.Equal(t, "azureuser", got["ADMINUSER"])
		assert.NotContains(t, got, "echo")
	})

	t.Run("handles missing space between assignments", func(t *testing.T) {
		content := `KUBELET_CONFIG_FILE_ENABLED="true"PRE_PROVISION_ONLY="false"`
		got := parseEnvVarsFromNBCCmdContent(content)
		assert.Equal(t, "true", got["KUBELET_CONFIG_FILE_ENABLED"])
		assert.Equal(t, "false", got["PRE_PROVISION_ONLY"])
	})

	t.Run("semicolons as delimiters", func(t *testing.T) {
		content := `PROVISION_OUTPUT="/var/log/azure/cluster-provision-cse-output.log"; echo foo; ADMINUSER=azureuser`
		got := parseEnvVarsFromNBCCmdContent(content)
		assert.Equal(t, "/var/log/azure/cluster-provision-cse-output.log", got["PROVISION_OUTPUT"])
		assert.Equal(t, "azureuser", got["ADMINUSER"])
	})

	t.Run("real nbc command snippet", func(t *testing.T) {
		content := `PROVISION_OUTPUT="/var/log/azure/cluster-provision-cse-output.log";` +
			` echo $(date),$(hostname) > ${PROVISION_OUTPUT};` +
			` ADMINUSER=azureuser MOBY_VERSION= TENANT_ID=72f988bf-86f1-41af-91ab-2d7cd011db47` +
			` KUBERNETES_VERSION=1.33.7` +
			` KUBE_BINARY_URL=https://packages.aks.azure.com/kubernetes/v1.33.7/binaries/kubernetes-node-linux-amd64.tar.gz` +
			` VM_TYPE=vmss NETWORK_PLUGIN=kubenet ENABLE_MANAGED_GPU="false"` +
			` GPU_NEEDS_FABRIC_MANAGER="false" CSE_TIMEOUT="900"` +
			` /usr/bin/nohup /bin/bash -c "/bin/bash /opt/azure/containers/provision_start.sh"`
		got := parseEnvVarsFromNBCCmdContent(content)
		assert.Equal(t, "/var/log/azure/cluster-provision-cse-output.log", got["PROVISION_OUTPUT"])
		assert.Equal(t, "azureuser", got["ADMINUSER"])
		assert.Empty(t, got["MOBY_VERSION"])
		assert.Equal(t, "72f988bf-86f1-41af-91ab-2d7cd011db47", got["TENANT_ID"])
		assert.Equal(t, "1.33.7", got["KUBERNETES_VERSION"])
		assert.Equal(t, "vmss", got["VM_TYPE"])
		assert.Equal(t, "kubenet", got["NETWORK_PLUGIN"])
		assert.Equal(t, "false", got["ENABLE_MANAGED_GPU"])
		assert.Equal(t, "false", got["GPU_NEEDS_FABRIC_MANAGER"])
		assert.Equal(t, "900", got["CSE_TIMEOUT"])
	})

	t.Run("single-quoted values", func(t *testing.T) {
		content := `PROXY_VARS='export HTTPS_PROXY="https://proxy:8443"; export http_proxy="http://proxy:8080";'`
		got := parseEnvVarsFromNBCCmdContent(content)
		assert.Equal(t, `export HTTPS_PROXY="https://proxy:8443"; export http_proxy="http://proxy:8080";`, got["PROXY_VARS"])
	})
}

// compareEnvsConfigEnv builds a CSE env map from the test provision config,
// filtering out OS env vars (same as compareEnvs does).
func compareEnvsConfigEnv(t *testing.T) map[string]string {
	t.Helper()
	cmd, _, err := buildCmdFromProvisionConfig(context.Background(), "parser/testdata/test_aksnodeconfig.json", writeTestGPUComponentsFile(t))
	require.NoError(t, err)
	osEnv := envSliceToMap(os.Environ())
	allEnv := envSliceToMap(cmd.Env)
	configEnv := make(map[string]string, len(allEnv))
	for k, v := range allEnv {
		if osVal, inOS := osEnv[k]; !inOS || osVal != v {
			configEnv[k] = v
		}
	}
	return configEnv
}

// compareEnvsWriteNBCCmd writes an NBC command script to a temp file and returns its path.
func compareEnvsWriteNBCCmd(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "nbc_cmd.sh")
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

// compareEnvsBuildNBCContent builds NBC cmd content from configEnv with optional exclusions and modifications.
func compareEnvsBuildNBCContent(configEnv map[string]string, exclude map[string]bool, modify map[string]string, extra []string) string {
	var parts []string
	for k, v := range configEnv {
		if exclude[k] {
			continue
		}
		if newVal, ok := modify[k]; ok {
			parts = append(parts, k+"="+newVal)
			continue
		}
		if v == "" {
			parts = append(parts, k+"=")
		} else {
			parts = append(parts, k+"=\""+v+"\"")
		}
	}
	parts = append(parts, extra...)
	return strings.Join(parts, " ")
}

func TestCompareEnvs_MatchingEnvs(t *testing.T) {
	tt := NewTestApp(t, TestAppConfig{})
	logCap := installLogCapturer(t)
	configEnv := compareEnvsConfigEnv(t)

	nbcContent := compareEnvsBuildNBCContent(configEnv, nil, nil, nil)
	nbcPath := compareEnvsWriteNBCCmd(t, nbcContent)

	compareEnvs(context.Background(), ProvisionFlags{
		ProvisionConfig: "parser/testdata/test_aksnodeconfig.json",
		NBCCmd:          nbcPath,
	}, tt.eventLogger, tt.App.gpuComponentsFilePath)

	records := logCap.getRecords()
	var foundNoOp bool
	for _, r := range records {
		if strings.Contains(r.Message, "env compare: no differences found") {
			foundNoOp = true
		}
		assert.NotContains(t, r.Message, "env var differences", "expected no differences logged")
	}
	assert.True(t, foundNoOp, "expected 'no differences' log message")

	events := tt.eventLogger.Events()
	require.NotEmpty(t, events)
	var found bool
	for _, e := range events {
		if strings.Contains(e.TaskName, "CompareEnvs") {
			assert.Contains(t, e.Message, "env vars match")
			found = true
		}
	}
	assert.True(t, found, "expected CompareEnvs guest agent event")
}

func TestCompareEnvs_OnlyInProvisionConfig(t *testing.T) {
	tt := NewTestApp(t, TestAppConfig{})
	logCap := installLogCapturer(t)
	configEnv := compareEnvsConfigEnv(t)

	nbcContent := compareEnvsBuildNBCContent(configEnv, map[string]bool{"ADMINUSER": true}, nil, nil)
	nbcPath := compareEnvsWriteNBCCmd(t, nbcContent)

	compareEnvs(context.Background(), ProvisionFlags{
		ProvisionConfig: "parser/testdata/test_aksnodeconfig.json",
		NBCCmd:          nbcPath,
	}, tt.eventLogger, tt.App.gpuComponentsFilePath)

	records := logCap.getRecords()
	var foundDiff bool
	for _, r := range records {
		if strings.Contains(r.Message, "only-in-pc: ADMINUSER") {
			foundDiff = true
		}
	}
	assert.True(t, foundDiff, "expected summary log containing 'only-in-pc: ADMINUSER'")

	events := tt.eventLogger.Events()
	var found bool
	for _, e := range events {
		if strings.Contains(e.TaskName, "CompareEnvs") {
			assert.Contains(t, e.Message, "only-in-pc: ADMINUSER")
			found = true
		}
	}
	assert.True(t, found, "expected CompareEnvs guest agent event")
}

func TestCompareEnvs_OnlyInNBCCmd(t *testing.T) {
	tt := NewTestApp(t, TestAppConfig{})
	logCap := installLogCapturer(t)
	configEnv := compareEnvsConfigEnv(t)

	nbcContent := compareEnvsBuildNBCContent(configEnv, nil, nil, []string{`EXTRA_NBC_ONLY="extra_value"`})
	nbcPath := compareEnvsWriteNBCCmd(t, nbcContent)

	compareEnvs(context.Background(), ProvisionFlags{
		ProvisionConfig: "parser/testdata/test_aksnodeconfig.json",
		NBCCmd:          nbcPath,
	}, tt.eventLogger, tt.App.gpuComponentsFilePath)

	records := logCap.getRecords()
	var foundDiff bool
	for _, r := range records {
		if strings.Contains(r.Message, "only-in-nbc: EXTRA_NBC_ONLY") {
			foundDiff = true
		}
	}
	assert.True(t, foundDiff, "expected summary log containing 'only-in-nbc: EXTRA_NBC_ONLY'")

	events := tt.eventLogger.Events()
	var found bool
	for _, e := range events {
		if strings.Contains(e.TaskName, "CompareEnvs") {
			assert.Contains(t, e.Message, "only-in-nbc: EXTRA_NBC_ONLY")
			found = true
		}
	}
	assert.True(t, found, "expected CompareEnvs guest agent event")
}

func TestCompareEnvs_DifferingValues(t *testing.T) {
	tt := NewTestApp(t, TestAppConfig{})
	logCap := installLogCapturer(t)
	configEnv := compareEnvsConfigEnv(t)

	nbcContent := compareEnvsBuildNBCContent(configEnv, nil, map[string]string{"LOCATION": "changed"}, nil)
	nbcPath := compareEnvsWriteNBCCmd(t, nbcContent)

	compareEnvs(context.Background(), ProvisionFlags{
		ProvisionConfig: "parser/testdata/test_aksnodeconfig.json",
		NBCCmd:          nbcPath,
	}, tt.eventLogger, tt.App.gpuComponentsFilePath)

	records := logCap.getRecords()
	var foundDiff bool
	for _, r := range records {
		if strings.Contains(r.Message, "differs: LOCATION") {
			foundDiff = true
		}
	}
	assert.True(t, foundDiff, "expected summary log containing 'differs: LOCATION'")

	events := tt.eventLogger.Events()
	var found bool
	for _, e := range events {
		if strings.Contains(e.TaskName, "CompareEnvs") {
			assert.Contains(t, e.Message, "differs: LOCATION")
			found = true
		}
	}
	assert.True(t, found, "expected CompareEnvs guest agent event")
}

func TestCompareEnvs_MultipleDifferences(t *testing.T) {
	tt := NewTestApp(t, TestAppConfig{})
	logCap := installLogCapturer(t)
	configEnv := compareEnvsConfigEnv(t)

	nbcContent := compareEnvsBuildNBCContent(
		configEnv,
		map[string]bool{"ADMINUSER": true},
		map[string]string{"LOCATION": "changed"},
		[]string{`EXTRA_VAR="new"`},
	)
	nbcPath := compareEnvsWriteNBCCmd(t, nbcContent)

	compareEnvs(context.Background(), ProvisionFlags{
		ProvisionConfig: "parser/testdata/test_aksnodeconfig.json",
		NBCCmd:          nbcPath,
	}, tt.eventLogger, tt.App.gpuComponentsFilePath)

	records := logCap.getRecords()
	var foundSummary bool
	for _, r := range records {
		if strings.Contains(r.Message, "env var differences (3)") {
			foundSummary = true
			assert.Contains(t, r.Message, "only-in-pc: ADMINUSER")
			assert.Contains(t, r.Message, "only-in-nbc: EXTRA_VAR")
			assert.Contains(t, r.Message, "differs: LOCATION")
		}
	}
	assert.True(t, foundSummary, "expected summary log with all 3 differences")

	events := tt.eventLogger.Events()
	var found bool
	for _, e := range events {
		if strings.Contains(e.TaskName, "CompareEnvs") {
			assert.Contains(t, e.Message, "env var differences (3)")
			assert.Contains(t, e.Message, "only-in-pc: ADMINUSER")
			assert.Contains(t, e.Message, "only-in-nbc: EXTRA_VAR")
			assert.Contains(t, e.Message, "differs: LOCATION")
			found = true
		}
	}
	assert.True(t, found, "expected CompareEnvs guest agent event")
}

func TestDiffEnvMaps_MCRRepositoryBase(t *testing.T) {
	tests := []struct {
		name     string
		pc       map[string]string
		nbc      map[string]string
		expected []string
	}{
		{
			name: "matching public default",
			pc:   map[string]string{"MCR_REPOSITORY_BASE": "mcr.microsoft.com/"},
			nbc:  map[string]string{"MCR_REPOSITORY_BASE": "mcr.microsoft.com/"},
		},
		{
			name: "matching non-public base with slash",
			pc:   map[string]string{"MCR_REPOSITORY_BASE": "mcr.azure.cn/"},
			nbc:  map[string]string{"MCR_REPOSITORY_BASE": "mcr.azure.cn/"},
		},
		{
			name:     "different endpoints",
			pc:       map[string]string{"MCR_REPOSITORY_BASE": "mcr.microsoft.com"},
			nbc:      map[string]string{"MCR_REPOSITORY_BASE": "mcr.azure.cn/"},
			expected: []string{"differs: MCR_REPOSITORY_BASE"},
		},
		{
			name:     "different trailing slash",
			pc:       map[string]string{"MCR_REPOSITORY_BASE": "mcr.azure.cn"},
			nbc:      map[string]string{"MCR_REPOSITORY_BASE": "mcr.azure.cn/"},
			expected: []string{"differs: MCR_REPOSITORY_BASE"},
		},
		{
			name:     "missing from parser",
			nbc:      map[string]string{"MCR_REPOSITORY_BASE": "mcr.azure.cn/"},
			expected: []string{"only-in-nbc: MCR_REPOSITORY_BASE"},
		},
		{
			name:     "missing from NBC",
			pc:       map[string]string{"MCR_REPOSITORY_BASE": "mcr.microsoft.com"},
			expected: []string{"only-in-pc: MCR_REPOSITORY_BASE"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, diffEnvMaps(tt.pc, tt.nbc))
		})
	}
}

func TestDiffEnvMaps_IgnoresProxyVarsCompatibilityDifference(t *testing.T) {
	pcEnv := map[string]string{
		"PROXY_VARS": `if [ -n "${HTTP_PROXY_URLS}" ]; then export HTTP_PROXY="${HTTP_PROXY_URLS}"; fi`,
		"LOCATION":   "westus",
	}
	nbcEnv := map[string]string{
		"PROXY_VARS": `export http_proxy="http://proxy.example:8080";`,
		"LOCATION":   "eastus",
	}

	assert.Equal(t, []string{"differs: LOCATION"}, diffEnvMaps(pcEnv, nbcEnv))
}
