package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	lpsv1 "github.com/Azure/agentbaker/aks-live-patching/pkg/gen/akslivepatching/v1"
	"github.com/Azure/agentbaker/aks-node-controller/common"
	"github.com/Azure/agentbaker/aks-node-controller/helpers"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

func TestImageCacheNormalCSEFailOpen(t *testing.T) {
	if os.Getenv("IMAGE_CACHE_SYSTEMD_TEST") != "1" {
		t.Skip("requires a private systemd user manager")
	}
	systemdRun, err := exec.LookPath("systemd-run")
	require.NoError(t, err)
	systemctl, err := exec.LookPath("systemctl")
	require.NoError(t, err)
	testBinary, err := os.Executable()
	require.NoError(t, err)
	helperSource, err := os.ReadFile("../parts/linux/cloud-init/artifacts/cse_helpers.sh")
	require.NoError(t, err)
	mainSource, err := os.ReadFile("../parts/linux/cloud-init/artifacts/cse_main.sh")
	require.NoError(t, err)
	extract := func(source, start, end string) string {
		_, body, ok := strings.Cut(source, start)
		require.True(t, ok)
		body, _, ok = strings.Cut(body, end)
		require.True(t, ok)
		return start + body + end
	}
	functions := extract(string(helperSource), "prepullImages() (", "\n)\n") +
		strings.Replace(extract(string(helperSource), "logs_to_events() {", "\n}\n"), "logs_to_events() {", "originalLogs() {", 1) +
		extract(string(mainSource), "function nodePrep {", "\n}\n")
	for _, scenario := range []string{"imds-unavailable", "lps-unreachable", "source-disabled", "empty-inventory", "slow-lps"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			unit := fmt.Sprintf("image-cache-cse-%d-%d.service", os.Getpid(), time.Now().UnixNano())
			runtime := strings.TrimSuffix(unit, ".service") + "-containerd.service"
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_ = exec.CommandContext(ctx, systemctl, "--user", "stop", unit, runtime).Run()
				_ = exec.CommandContext(ctx, systemctl, "--user", "reset-failed", unit, runtime).Run()
			})
			write := func(name, data string) string {
				path := filepath.Join(dir, name)
				require.NoError(t, os.WriteFile(path, []byte(data), 0700))
				return path
			}
			bootstrap := write("config.json", fmt.Sprintf(`{
  "version":"v1", "api_server_config":{"api_server_name":"api.example.com"},
  "kubernetes_ca_cert":%q,
  "kubelet_config":{"kubelet_node_labels":{"kubernetes.azure.com/agentpool":"pool"}}
}`, base64.StdEncoding.EncodeToString([]byte(testCAPEM))))
			write("systemd-run", fmt.Sprintf(`#!/bin/bash
args=()
for arg in "$@"; do
    case "$arg" in
        --unit=aks-image-prefetch) args+=("--unit=%s");;
        --property=ExecStartPre=*)
            arg="${arg//containerd.service/%s}"
            args+=("${arg//systemctl /systemctl --user }");;
        *) args+=("$arg");;
    esac
done
exec %q --user "${args[@]}"
`, unit, runtime, systemdRun))
			write("systemctl", fmt.Sprintf("#!/bin/sh\nexec %q --user \"$@\"\n", systemctl))
			selected := write("selected-anc", fmt.Sprintf(`#!/bin/bash
export PATH=%q:"$PATH"
export TMPDIR=%q
exec %q -test.run '^TestImageCacheCSEWorkerProcess$' -- %q %q %q "$@"
`, dir, dir, testBinary, scenario, dir, unit))
			launcher := write("normal-cse", fmt.Sprintf(`#!/bin/bash
set -e
export PATH=%q:"$PATH"
ANC_IMAGE_CACHE_MODE=json
ANC_IMAGE_CACHE_INPUT=%q
ANC_SELECTED_BIN_PATH=%q
EVENTS_LOGGING_DIR=%q
OS=fixture
UBUNTU_OS_NAME=UBUNTU
API_SERVER_NAME=127.0.0.1
%s
logs_to_events() {
    case "$1" in
        AKS.CSE.prepullImages.*) originalLogs "$@";;
        AKS.CSE.ensureKubelet) touch %q;;
        *) return 0;;
    esac
}
reconcileVulnerableKernelModuleMitigation() { return 0; }
should_skip_nvidia_drivers() { echo false; }
isAmdAmaEnabledNode() { return 1; }
checkServiceHealth() { return 0; }
isAzureLinuxOSGuard() { return 1; }
isMarinerOrAzureLinux() { return 1; }
systemctl() { return 1; }
nodePrep
`, dir, bootstrap, selected, filepath.Join(dir, "events")+"/", functions, filepath.Join(dir, "kubelet-started")))
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			output, err := exec.CommandContext(ctx, systemdRun, "--user", "--unit="+runtime,
				"--property=Type=oneshot", "--remain-after-exit", "true").CombinedOutput()
			require.NoError(t, err, "%s", output)
			start := time.Now()
			output, err = exec.CommandContext(ctx, "bash", launcher).CombinedOutput()
			require.NoError(t, err, "%s", output)
			require.Less(t, time.Since(start), 5*time.Second, "normal CSE must wait only for launch acknowledgement")
			require.FileExists(t, filepath.Join(dir, "kubelet-started"))
			require.Contains(t, string(output), "async image pre-pull launched")
			if scenario == "slow-lps" || scenario == "lps-unreachable" {
				require.NoFileExists(t, filepath.Join(dir, "worker-status.json"), "CSE must finish while slow worker is running")
			}
			var lifecycle imageCacheUnitStatus
			require.Eventually(t, func() bool {
				data, readErr := os.ReadFile(filepath.Join(dir, "unit-status.json"))
				return readErr == nil && json.Unmarshal(data, &lifecycle) == nil
			}, 45*time.Second, 100*time.Millisecond)
			require.Equal(t, "success", lifecycle.ServiceResult, "ANC fail-open exit remains zero")
			want := "failed"
			switch scenario {
			case "source-disabled":
				want = "disabled"
			case "empty-inventory":
				want = "no-match"
			}
			require.Equal(t, want, lifecycle.WorkerOutcome)
			app := &App{imageCacheStatusPath: filepath.Join(dir, "worker-status.json")}
			worker := readImageCacheStatus(t, app)
			require.Equal(t, want, worker.Outcome)
			require.Equal(t, lifecycle.InvocationID, worker.InvocationID)
			require.Less(t, worker.FinishedAt.Sub(worker.StartedAt), 40*time.Second)
			if want == "failed" {
				require.NotEmpty(t, worker.Error)
			}
			if evidence := os.Getenv("IMAGE_CACHE_TEST_EVIDENCE"); evidence != "" {
				for _, name := range []string{"unit-status.json", "worker-status.json", "requests.json"} {
					data, readErr := os.ReadFile(filepath.Join(dir, name))
					require.NoError(t, readErr)
					require.NoError(t, os.WriteFile(filepath.Join(evidence, scenario+"-"+name), data, 0600))
				}
			}
		})
	}
}

type imageCacheCSEServer struct {
	lpsv1.UnimplementedLivePatchingServiceServer
	scenario string
	requests atomic.Int32
}

func (s *imageCacheCSEServer) GetComponentConfig(ctx context.Context, req *lpsv1.GetComponentConfigRequest) (*lpsv1.GetComponentConfigResponse, error) {
	s.requests.Add(1)
	if s.scenario == "slow-lps" {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if s.scenario == "source-disabled" {
		return nil, status.Error(codes.NotFound, "canonical source disabled")
	}
	config := imageCacheConfig{SchemaVersion: 1, Source: "image-cache", AgentPool: "pool",
		Revision: fmt.Sprintf("%x", sha256.Sum256([]byte("[]"))), SourceConfigHash: strings.Repeat("a", 64), Images: []imageCacheEntry{}}
	data, _ := json.Marshal(config)
	return &lpsv1.GetComponentConfigResponse{ComponentName: req.GetComponentName(), Config: string(data)}, nil
}

func TestImageCacheCSEWorkerProcess(t *testing.T) {
	_, args, ok := strings.Cut(strings.Join(os.Args, "\x00"), "\x00--\x00")
	if !ok {
		t.Skip("private CSE/systemd subprocess only")
	}
	fields := strings.Split(args, "\x00")
	scenario, dir, unit, command := fields[0], fields[1], fields[2], fields[3]
	app := &App{imageCacheStatusPath: filepath.Join(dir, "worker-status.json"), imageCacheUnitStatusPath: filepath.Join(dir, "unit-status.json"),
		eventLogger: helpers.NewEventLogger(filepath.Join(dir, "completion-events"))}
	if command == "image-cache-unit-status" {
		require.NoError(t, app.recordImageCacheUnit(t.Context(), unit))
		return
	}
	server := &imageCacheCSEServer{scenario: scenario}
	listener := bufconn.Listen(1 << 20)
	grpcServer := grpc.NewServer()
	lpsv1.RegisterLivePatchingServiceServer(grpcServer, server)
	go func() { _ = grpcServer.Serve(listener) }()
	defer grpcServer.Stop()
	defer listener.Close()
	app.grpcDialContext = func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }
	app.fetchAttestedToken = func(context.Context) (string, error) { return "test-attested-token", nil }
	app.fetchVMResourceID = func(context.Context) (string, error) { return "", nil }
	var imdsRequests atomic.Int32
	if scenario == "imds-unavailable" {
		imds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			imdsRequests.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer imds.Close()
		app.fetchAttestedToken = func(ctx context.Context) (string, error) {
			return common.RetryStringFetch(ctx, imdsMaxAttempts, func(ctx context.Context) (string, error) {
				var document map[string]any
				return "", getIMDSJSON(ctx, imds.URL, &document)
			})
		}
	}
	if scenario == "lps-unreachable" {
		app.grpcDialContext = func(context.Context, string) (net.Conn, error) {
			return nil, fmt.Errorf("fixture LPS connection refused")
		}
	}
	app.imageCachePuller = func(context.Context, string) (imageCachePullOutput, error) {
		t.Error("unavailable, disabled and empty inventory must never pull")
		return imageCachePullOutput{}, fmt.Errorf("unexpected pull")
	}
	require.Zero(t, app.Run(t.Context(), append([]string{"aks-node-controller"}, fields[3:]...)))
	requests := map[string]int32{"imds": imdsRequests.Load(), "lps": server.requests.Load(), "pulls": 0}
	require.NoError(t, writeImageCacheJSON(filepath.Join(dir, "requests.json"), requests))
	if scenario == "imds-unavailable" {
		require.Equal(t, int32(imdsMaxAttempts), imdsRequests.Load())
		require.Zero(t, server.requests.Load())
	}
}
