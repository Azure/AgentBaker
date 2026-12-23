package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Run with IMAGE_CACHE_SYSTEMD_TEST=1 against a private user's systemd manager.
//
//nolint:gocognit
func TestImageCacheSystemdLifecycle(t *testing.T) {
	if os.Getenv("IMAGE_CACHE_SYSTEMD_TEST") != "1" {
		t.Skip("requires a systemd user manager")
	}
	systemdRun, err := exec.LookPath("systemd-run")
	require.NoError(t, err)
	systemctl, err := exec.LookPath("systemctl")
	require.NoError(t, err)
	systemdNotify, err := exec.LookPath("systemd-notify")
	require.NoError(t, err)
	testBinary, err := os.Executable()
	require.NoError(t, err)
	source, err := os.ReadFile("../parts/linux/cloud-init/artifacts/cse_helpers.sh")
	require.NoError(t, err)
	_, function, ok := strings.Cut(string(source), "prepullImages() (")
	require.True(t, ok)
	function, _, ok = strings.Cut(function, "\n)\n")
	require.True(t, ok)
	function = "prepullImages() (" + function + "\n)\n"
	_, eventFunction, ok := strings.Cut(string(source), "logs_to_events() {")
	require.True(t, ok)
	eventFunction, _, ok = strings.Cut(eventFunction, "\n}\n")
	require.True(t, ok)
	function = "logs_to_events() {" + eventFunction + "\n}\n" + function

	for _, test := range []struct {
		name, mode, state, runtimeState string
		exitCode                        int
		timeout                         bool
	}{
		{name: "JSON survives launcher", mode: "json", state: "success"},
		{name: "NBC survives launcher", mode: "nbc", state: "success"},
		{name: "worker failure", mode: "json", state: "failed", exitCode: 7},
		{name: "worker timeout", mode: "json", state: "failed", timeout: true},
		{name: "delayed runtime JSON", mode: "json", runtimeState: "delayed"},
		{name: "delayed runtime NBC", mode: "nbc", runtimeState: "delayed"},
		{name: "failed runtime", mode: "json", runtimeState: "failed"},
		{name: "never-ready runtime", mode: "json", runtimeState: "never-ready"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			id := fmt.Sprintf("image-cache-test-%d-%d", os.Getpid(), time.Now().UnixNano())
			parent, worker := id+"-parent.service", id+"-worker.service"
			runtime := id + "-containerd.service"
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_ = exec.CommandContext(ctx, systemctl, "--user", "stop", parent, worker, runtime).Run()
				_ = exec.CommandContext(ctx, systemctl, "--user", "reset-failed", parent, worker, runtime).Run()
			})
			write := func(name, data string) string {
				path := filepath.Join(dir, name)
				require.NoError(t, os.WriteFile(path, []byte(data), 0700))
				return path
			}
			runtimeSeconds, runtimeProperty := 330, "5min 30s"
			if test.timeout {
				runtimeSeconds, runtimeProperty = 3, "3s"
			}
			// Use a user-owned unit and shorten only the timeout case.
			write("systemd-run", fmt.Sprintf(`#!/bin/bash
args=()
for arg in "$@"; do
    case "$arg" in
        --unit=aks-image-prefetch) args+=("--unit=%s");;
        --property=RuntimeMaxSec=330) args+=("--property=RuntimeMaxSec=%d");;
        --property=ExecStartPre=*)
            arg="${arg//containerd.service/%s}"
            args+=("${arg//systemctl /systemctl --user }");;
        *) args+=("$arg");;
    esac
done
exec %q --user "${args[@]}"
`, worker, runtimeSeconds, runtime, systemdRun))
			write("systemctl", fmt.Sprintf("#!/bin/sh\nexec %q --user \"$@\"\n", systemctl))
			binary := write("selected-anc", fmt.Sprintf(`#!/bin/bash
set -eu
if [ "$1" = image-cache-unit-status ]; then
    export PATH=%q:"$PATH"
    exec %q -test.run '^TestImageCacheUnitCaptureProcess$' -- %q %q
fi
printf '%%s\n' "${ENABLE_NETWORKING_IMAGE_CACHE-unset}" "$ANC_IMAGE_CACHE_MODE" \
    "$ANC_IMAGE_CACHE_INPUT" "$HTTP_PROXY" "$SSL_CERT_FILE" \
    "$CONTAINERD_NAMESPACE" "${KUBELET_CLIENT_KEY-unset}" "$*" > %q
while [ ! -f %q ]; do sleep 0.05; done
exit %d
`, dir, testBinary, worker, dir, filepath.Join(dir, "started"), filepath.Join(dir, "release"), test.exitCode))
			launcher := write("launcher", fmt.Sprintf(`#!/bin/bash
set -eu
export PATH=%q:"$PATH"
export HTTP_PROXY='http://proxy.example:3128'
export SSL_CERT_FILE='/etc/custom certificates.pem'
export CONTAINERD_NAMESPACE=k8s.io
export KUBELET_CLIENT_KEY=must-not-be-forwarded
ENABLE_NETWORKING_IMAGE_CACHE=true
ANC_IMAGE_CACHE_MODE=%q
ANC_IMAGE_CACHE_INPUT='/opt/azure/config with spaces.json'
ANC_SELECTED_BIN_PATH=%q
EVENTS_LOGGING_DIR=%q
%s
logs_to_events "AKS.CSE.prepullImages.launch" prepullImages || true
`, dir, test.mode, binary, filepath.Join(dir, "events")+"/", function))
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			property := func(unit, name string) string {
				readCtx, readCancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer readCancel()
				value, readErr := exec.CommandContext(readCtx, "systemctl", "--user", "show",
					unit, "--property="+name, "--value").Output()
				if readErr != nil {
					return ""
				}
				return strings.TrimSpace(string(value))
			}
			runtimeExit := 0
			if test.runtimeState == "failed" {
				runtimeExit = 7
			}
			runtimeScript := write("containerd", fmt.Sprintf(`#!/bin/bash
set -eu
while [ ! -f %q ]; do sleep 0.05; done
if [ %d -ne 0 ]; then exit %d; fi
%q --ready
exec sleep 60
`, filepath.Join(dir, "runtime-ready"), runtimeExit, runtimeExit, systemdNotify))
			if test.runtimeState == "" {
				write("runtime-ready", "")
			}
			output, err := exec.CommandContext(ctx, systemdRun, "--user", "--unit="+runtime,
				"--property=Type=notify", "--property=NotifyAccess=all",
				"--property=TimeoutStartSec=45", "--no-block", runtimeScript).CombinedOutput()
			require.NoError(t, err, "%s", output)
			runtimeState := "activating"
			if test.runtimeState == "" {
				runtimeState = "active"
			}
			require.Eventually(t, func() bool {
				return property(runtime, "ActiveState") == runtimeState
			}, 3*time.Second, 25*time.Millisecond)
			launchStart := time.Now()
			output, err = exec.CommandContext(ctx, systemdRun, "--user", "--unit="+parent,
				"--property=Type=exec", "--remain-after-exit", launcher).CombinedOutput()
			require.NoError(t, err, "%s", output)
			if test.runtimeState != "" {
				require.Eventually(t, func() bool {
					_, statErr := os.Stat(filepath.Join(dir, "started"))
					return statErr == nil || property(worker, "SubState") == "start-pre"
				}, 3*time.Second, 25*time.Millisecond)
				require.NoFileExists(t, filepath.Join(dir, "started"),
					"worker executed while containerd was still activating")
				require.Equal(t, "start-pre", property(worker, "SubState"))
				require.Equal(t, "activating", property(runtime, "ActiveState"))
				if test.runtimeState != "never-ready" {
					write("runtime-ready", "")
				}
			}
			launchWait := 5 * time.Second
			if test.runtimeState == "never-ready" {
				launchWait = 17 * time.Second
			}
			require.Eventually(t, func() bool {
				return property(parent, "SubState") == "exited"
			}, launchWait, 25*time.Millisecond, "launcher exceeded its bounded launch acknowledgement")
			require.Less(t, time.Since(launchStart), 17*time.Second)
			require.Equal(t, "0", property(parent, "ExecMainStatus"))
			events, err := filepath.Glob(filepath.Join(dir, "events", "*.json"))
			require.NoError(t, err)
			require.Len(t, events, 2, "launch timing and outcome must be recorded before the worker finishes")
			tasks := map[string]bool{}
			for _, path := range events {
				data, readErr := os.ReadFile(path)
				require.NoError(t, readErr)
				var event struct{ TaskName string }
				require.NoError(t, json.Unmarshal(data, &event))
				tasks[event.TaskName] = true
			}
			if test.runtimeState == "failed" || test.runtimeState == "never-ready" {
				require.Equal(t, map[string]bool{
					"AKS.CSE.prepullImages.launch":       true,
					"AKS.CSE.prepullImages.launchFailed": true,
				}, tasks)
				require.NoFileExists(t, filepath.Join(dir, "started"))
				if test.runtimeState == "failed" {
					require.Equal(t, "failed", property(runtime, "ActiveState"))
				} else {
					require.Equal(t, "activating", property(runtime, "ActiveState"))
					write("runtime-ready", "")
					require.Eventually(t, func() bool {
						return property(runtime, "ActiveState") == "active"
					}, 3*time.Second, 25*time.Millisecond)
					require.Never(t, func() bool {
						_, statErr := os.Stat(filepath.Join(dir, "started"))
						return statErr == nil
					}, 500*time.Millisecond, 25*time.Millisecond,
						"timed-out readiness check must not launch later when containerd becomes ready")
				}
				t.Logf("runtime=%s: bounded fail-open launch, no worker execution", test.runtimeState)
				return
			}
			require.Equal(t, map[string]bool{
				"AKS.CSE.prepullImages.launch":          true,
				"AKS.CSE.prepullImages.launchSucceeded": true,
			}, tasks)
			require.Eventually(t, func() bool {
				_, statErr := os.Stat(filepath.Join(dir, "started"))
				return statErr == nil
			}, 5*time.Second, 25*time.Millisecond)
			data, err := os.ReadFile(filepath.Join(dir, "started"))
			require.NoError(t, err)
			require.Equal(t, "unset\n"+test.mode+"\n/opt/azure/config with spaces.json\n"+
				"http://proxy.example:3128\n/etc/custom certificates.pem\nk8s.io\nunset\n"+
				"prepull-images --source image-cache\n", string(data))
			require.Equal(t, runtimeProperty, property(worker, "RuntimeMaxUSec"))
			require.Equal(t, "10s", property(worker, "TimeoutStopUSec"))
			require.Equal(t, "control-group", property(worker, "KillMode"))
			var runtimeReadyAt, workerStartedAt uint64
			_, err = fmt.Sscan(property(runtime, "ActiveEnterTimestampMonotonic"), &runtimeReadyAt)
			require.NoError(t, err)
			_, err = fmt.Sscan(property(worker, "ExecMainStartTimestampMonotonic"), &workerStartedAt)
			require.NoError(t, err)
			require.Positive(t, runtimeReadyAt)
			require.LessOrEqual(t, runtimeReadyAt, workerStartedAt)
			t.Logf("containerd active=%d us, worker executed=%d us", runtimeReadyAt, workerStartedAt)
			group := property(worker, "ControlGroup")
			require.NotEmpty(t, group)
			require.NotEqual(t, property(parent, "ControlGroup"), group)
			require.NoError(t, exec.CommandContext(ctx, "systemctl", "--user", "stop", parent).Run())
			require.Equal(t, "running", property(worker, "SubState"))
			if !test.timeout {
				write("release", "")
			}
			var lifecycle imageCacheUnitStatus
			require.Eventually(t, func() bool {
				data, readErr := os.ReadFile(filepath.Join(dir, "unit-status.json"))
				return readErr == nil && json.Unmarshal(data, &lifecycle) == nil
			}, 5*time.Second, 25*time.Millisecond, "ExecStopPost must retain evidence before unit GC")
			require.NotEmpty(t, lifecycle.BootID)
			require.NotEmpty(t, lifecycle.InvocationID)
			require.Equal(t, "image-cache", lifecycle.Source)
			require.Equal(t, test.mode, lifecycle.InputMode)
			require.Equal(t, group, lifecycle.Properties["ControlGroup"])
			require.NotEqual(t, "0", lifecycle.Properties["ExecMainPID"])
			require.NotEqual(t, "0", lifecycle.Properties["ExecMainStartTimestampMonotonic"])
			require.NotEqual(t, "0", lifecycle.Properties["ExecMainExitTimestampMonotonic"])
			require.Equal(t, runtimeProperty, lifecycle.Properties["RuntimeMaxUSec"])
			require.Equal(t, "exec", lifecycle.Properties["Type"])
			require.Equal(t, "no", lifecycle.Properties["RemainAfterExit"])
			require.Equal(t, "0077", lifecycle.Properties["UMask"])
			for _, name := range []string{"Before", "After", "Requires", "Wants", "BindsTo", "PartOf"} {
				require.Contains(t, lifecycle.Properties, name)
				require.NotContains(t, strings.Fields(lifecycle.Properties[name]), "kubelet.service")
				require.NotContains(t, strings.Fields(lifecycle.Properties[name]), parent)
			}
			require.Empty(t, lifecycle.CaptureError)
			lifecycleData, err := json.Marshal(lifecycle)
			require.NoError(t, err)
			t.Logf("retained-unit-evidence: %s", lifecycleData)
			if test.timeout {
				require.Equal(t, "timeout", lifecycle.ServiceResult)
			} else {
				require.Equal(t, fmt.Sprint(test.exitCode), lifecycle.Properties["ExecMainStatus"])
				if test.exitCode == 0 {
					require.Equal(t, "success", lifecycle.ServiceResult)
				} else {
					require.Equal(t, "exit-code", lifecycle.ServiceResult)
				}
			}
		})
	}
}

func TestImageCacheUnitCaptureProcess(t *testing.T) {
	index := -1
	for i, arg := range os.Args {
		if arg == "--" {
			index = i
		}
	}
	if index < 0 {
		t.Skip("only used by the private systemd lifecycle fixture")
	}
	unit, dir := os.Args[index+1], os.Args[index+2]
	app := &App{imageCacheUnitStatusPath: filepath.Join(dir, "unit-status.json"), imageCacheStatusPath: filepath.Join(dir, "worker-status.json")}
	require.NoError(t, app.recordImageCacheUnit(t.Context(), unit))
}
