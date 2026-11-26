package scenario

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/e2e/logging"
	"github.com/Azure/agentbaker/pkg/agent"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v8"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/containerservice/armcontainerservice/v8"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v10"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestCloudConfigScriptlessMutations(t *testing.T) {
	const payload = `#cloud-config-archive
- type: text/cloud-boothook
  content: |
    #!/bin/bash
    set -euo pipefail
    mkdir -p /opt/azure/containers
    nohup /bin/bash /opt/azure/containers/provision_preload.sh >/dev/null 2>&1 &
    #hotfix-marker
    systemctl start --no-block aks-node-controller.service
- type: text/cloud-config
  content: |
    datasource:
      Azure:
        experimental_skip_ready_report: true
    bootcmd:
    - [/bin/echo, archive-bootcmd]
`
	for _, tt := range []struct {
		name   string
		mutate func(string) (string, error)
		want   string
	}{
		{
			name: "NBC binary",
			mutate: func(data string) (string, error) {
				return CustomDataWithNBCCmdHack(data, "https://example.test/anc")
			},
			want: "https://example.test/anc",
		},
		{
			name: "ANC hotfix fixture",
			mutate: func(data string) (string, error) {
				return CustomDataWithANCHotfixFlowFixture(data, "https://example.test/anc")
			},
			want: ancNBCCmdMarker,
		},
		{
			name: "file fixtures",
			mutate: func(data string) (string, error) {
				return injectWriteFilesEntriesToCustomData(data, []CustomDataWriteFile{
					{Path: "/opt/azure/containers/fixture", Content: "first\nsecond"},
				})
			},
			want: "/opt/azure/containers/fixture",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			encoded, err := tt.mutate(base64.StdEncoding.EncodeToString([]byte(payload)))
			require.NoError(t, err)
			decoded, err := base64.StdEncoding.DecodeString(encoded)
			require.NoError(t, err)
			var config struct {
				Datasource map[string]map[string]bool `yaml:"datasource"`
				BootCmd    [][]string                 `yaml:"bootcmd"`
			}
			require.True(t, strings.HasPrefix(string(decoded), "#cloud-config-archive\n"))
			var parts []struct {
				Type    string `yaml:"type"`
				Content string `yaml:"content"`
			}
			require.NoError(t, yaml.Unmarshal(decoded, &parts))
			require.Len(t, parts, 2)
			require.Equal(t, "text/cloud-boothook", parts[0].Type)
			require.Equal(t, "text/cloud-config", parts[1].Type)
			require.NoError(t, yaml.Unmarshal([]byte(parts[1].Content), &config))
			require.Equal(t, [][]string{{"/bin/echo", "archive-bootcmd"}}, config.BootCmd)
			script := parts[0].Content
			require.True(t, config.Datasource["Azure"]["experimental_skip_ready_report"])
			require.Contains(t, script, tt.want)
			cmd := exec.Command("bash", "-n")
			cmd.Stdin = strings.NewReader(script)
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, string(output))
		})
	}
}

func TestCloudConfigScriptlessMutationRejectsInvalidArchive(t *testing.T) {
	for _, payload := range []string{
		"#cloud-config-archive\n{}\n",
		"#cloud-config-archive\n- type: text/cloud-config\n  content: 'bootcmd: []'\n",
		"#cloud-config-archive\n- type: text/cloud-boothook\n  content: 42\n",
		"#cloud-config-archive\n- type: text/cloud-boothook\n  content: '#hotfix-marker'\n- type: text/cloud-boothook\n  content: '#hotfix-marker'\n",
	} {
		_, err := CustomDataWithNBCCmdHack(base64.StdEncoding.EncodeToString([]byte(payload)), "https://example.test/anc")
		require.Error(t, err)
	}
}

type vmssCreationTestPolicy func(*http.Request) *http.Response

type vmssCreationTestLogger struct {
	*testing.T
	messages []string
}

func (l *vmssCreationTestLogger) Logf(format string, args ...any) {
	l.messages = append(l.messages, fmt.Sprintf(format, args...))
	l.T.Logf(format, args...)
}

func (f vmssCreationTestPolicy) Do(req *policy.Request) (*http.Response, error) {
	return f(req.Raw()), nil
}

func TestInjectBoothookFilesCompressesAndRestoresContent(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "fixture file")
	observed := filepath.Join(directory, "observed-at-start")
	content := strings.Repeat("# representative bootstrap script content\n", 3000) + "'EOF'\nEOF\n\x00\n"
	input := "#cloud-boothook\nset -euo pipefail\nsystemctl() { cat " + shellSingleQuote(path) +
		" > " + shellSingleQuote(observed) + "; }\nsystemctl start --no-block aks-node-controller.service\n"
	result, err := injectWriteFilesEntriesToCustomData(
		base64.StdEncoding.EncodeToString([]byte(input)),
		[]CustomDataWriteFile{{
			Path: path, Permissions: "0700",
			Owner: fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), Content: content,
		}},
	)
	require.NoError(t, err)
	require.LessOrEqual(t, len(result), agent.MaxCustomDataLength)
	script, err := base64.StdEncoding.DecodeString(result)
	require.NoError(t, err)
	output, err := exec.Command("bash", "-c", string(script)).CombinedOutput()
	require.NoError(t, err, "%s", output)
	actual, err := os.ReadFile(observed)
	require.NoError(t, err)
	require.Equal(t, content, string(actual), "restore the exact fixture before starting the controller")
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0700), info.Mode().Perm())
}

func TestInjectBoothookFilesRejectsOversizeCustomData(t *testing.T) {
	input := "#cloud-boothook\n" + strings.Repeat("# existing bootstrap configuration\n", 3000) +
		"systemctl start --no-block aks-node-controller.service\n"
	result, err := injectWriteFilesEntriesToCustomData(
		base64.StdEncoding.EncodeToString([]byte(input)),
		[]CustomDataWriteFile{{Path: "/test-fixture", Content: "fixture"}},
	)
	require.ErrorContains(t, err, "customData exceeds Azure")
	require.Empty(t, result)
}

type vmssCreationTestCase struct {
	name          string
	provisionCode string
	running       bool
	sshFails      bool
	skipSSH       bool
	viewFails     bool
	noVM          bool
	noNetwork     bool
	listFails     bool
	noNIC         bool
	vmAfterPoll   bool
	pendingPolls  int
	pollCount     int
	wantErr       string
	wantSSH       bool
	polled        bool
}

func TestCreateVMSSProvisioningErrorPrecedence(t *testing.T) {
	for _, tt := range []vmssCreationTestCase{
		{name: "allocation failed", provisionCode: "AllocationFailed", sshFails: true},
		{name: "allocation failed with running guest and SSH failure", provisionCode: "AllocationFailed", running: true, sshFails: true, wantSSH: true},
		{name: "allocation failed without VM", provisionCode: "AllocationFailed", noVM: true},
		{name: "allocation failed without network profile", provisionCode: "AllocationFailed", noNetwork: true},
		{name: "allocation failed while instance listing fails", provisionCode: "AllocationFailed", listFails: true},
		{name: "allocation failed without NIC", provisionCode: "AllocationFailed", noNIC: true},
		{name: "allocation fails after pending without VM", provisionCode: "AllocationFailed", noVM: true, pendingPolls: 2},
		{name: "VM appears while creation is pending", running: true, vmAfterPoll: true, pendingPolls: 2, wantSSH: true},
		{name: "creation completes before VM appears", running: true, vmAfterPoll: true, wantSSH: true},
		{name: "deadline while creation is pending without VM", noVM: true, pendingPolls: 100, wantErr: "timeout waiting for VMSS VM"},
		{name: "successful creation without NIC", noNIC: true, wantErr: "no network interfaces found"},
		{name: "wrapped allocation failed", provisionCode: "ResourceOperationFailure", sshFails: true},
		{name: "OS provisioning failed without running guest", provisionCode: "OSProvisioningTimedOut", sshFails: true},
		{name: "CSE failed with running guest and SSH failure", provisionCode: "VMExtensionProvisioningError", running: true, sshFails: true, wantSSH: true},
		{name: "CSE failed with guest diagnostics available", provisionCode: "VMExtensionProvisioningError", running: true, wantSSH: true},
		{name: "CSE failed with SSH validation disabled", provisionCode: "VMExtensionProvisioningError", running: true, skipSSH: true},
		{name: "instance view unavailable", provisionCode: "AllocationFailed", viewFails: true, sshFails: true},
		{name: "creation succeeded but SSH failed", running: true, sshFails: true, wantSSH: true},
		{name: "creation and SSH succeeded", running: true, wantSSH: true},
		{name: "network available before creation completes", running: true, pendingPolls: 2, wantSSH: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				previousAzure := config.Azure
				config.Azure = tt.client(t)
				t.Cleanup(func() { config.Azure = previousAzure })
				s := &Scenario{
					Config: Config{SkipSSHConnectivityValidation: tt.skipSSH},
					Runtime: &ScenarioRuntime{
						VMSSName: "vmss",
						Cluster: &Cluster{Model: &armcontainerservice.ManagedCluster{
							Location: to.Ptr("southeastasia"),
							Properties: &armcontainerservice.ManagedClusterProperties{
								NodeResourceGroup: to.Ptr("rg"),
							},
						}},
					},
				}
				sshErr := errors.New("SSH handshake failed")
				sshClient := &SSHClient{}
				sshCalled := false
				logger := &vmssCreationTestLogger{T: t}
				dialSSH := func(_ context.Context, _ *Bastion, ip string, _ []byte) (*SSHClient, error) {
					require.True(t, tt.polled)
					require.Equal(t, "10.0.0.4", ip)
					if tt.provisionCode != "" {
						require.Contains(t, strings.Join(logger.messages, "\n"), "VMSS vmss provisioning failed:")
					}
					sshCalled = true
					if tt.sshFails {
						return nil, sshErr
					}
					return sshClient, nil
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				vm, err := createVMSS(logging.WithLogger(ctx, logger), s, "rg", armcompute.VirtualMachineScaleSet{}, dialSSH)
				require.NotNil(t, vm)
				assert.Equal(t, tt.wantSSH, sshCalled)
				if tt.provisionCode != "" {
					var responseErr *azcore.ResponseError
					require.ErrorAs(t, err, &responseErr, "provisioning error must survive discovery or SSH failure")
					assert.Equal(t, tt.provisionCode, responseErr.ErrorCode)
					assert.Equal(t, tt.provisionCode == "AllocationFailed", isRetryableVMSSCreationError(fmt.Errorf("create VMSS: %w", err)))
					assert.NotContains(t, strings.Join(logger.messages, "\n"), "after creation")
				} else if tt.wantErr != "" {
					require.ErrorContains(t, err, tt.wantErr)
				} else if !tt.sshFails {
					require.NoError(t, err)
					require.NotNil(t, vm.VMSS)
				}
				require.True(t, tt.polled, "must exercise the actual SDK provisioning result")
				if tt.wantSSH && tt.sshFails {
					assert.ErrorIs(t, err, sshErr)
					assert.ErrorContains(t, err, "failed to start bastion tunnel:")
					if tt.provisionCode == "" {
						assert.False(t, isRetryableVMSSCreationError(err))
					}
				}
				if tt.wantSSH && !tt.sshFails {
					assert.Same(t, sshClient, vm.SSHClient, "retain the connection for guest diagnostics")
				}
			})
		})
	}
}

func TestVMSSProvisioningErrorClassification(t *testing.T) {
	oldSkip := config.Config.SkipTestsWithSKUCapacityIssue
	t.Cleanup(func() { config.Config.SkipTestsWithSKUCapacityIssue = oldSkip })
	for _, tc := range []struct {
		code      string
		status    int
		message   string
		wantRetry bool
		wantSkip  bool
		// capacityScoped skips only when the scenario opts in via SkipOnCapacityError
		// (AllocationFailed). SkuNotAvailable/quota skip for any scenario.
		capacityScoped bool
	}{
		{code: "AllocationFailed", status: 200, wantRetry: true, wantSkip: true, capacityScoped: true},
		{code: "GalleryImageNotFound", status: 404, wantRetry: true},
		{code: "SkuNotAvailable", status: 409, wantSkip: true},
		{code: "OperationNotAllowed", status: 409, message: "exceeding approved quota", wantSkip: true},
		{code: "OperationNotAllowed", status: 409, message: "another operation is pending"},
		{code: "VMExtensionProvisioningError", status: 200},
		{code: "AllocationFailed", status: 500},
		{code: "GalleryImageNotFound", status: 500},
		{code: "SkuNotAvailable", status: 500},
		{code: "OperationNotAllowed", status: 500, message: "exceeding approved quota"},
	} {
		t.Run(fmt.Sprintf("%s/%d/%s", tc.code, tc.status, tc.message), func(t *testing.T) {
			armErr := &azcore.ResponseError{
				StatusCode: tc.status,
				ErrorCode:  tc.code,
				RawResponse: &http.Response{
					StatusCode: tc.status,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(fmt.Sprintf(`{"error":{"code":%q,"message":%q}}`, tc.code, tc.message))),
				},
			}
			for _, sshErr := range []error{nil, context.DeadlineExceeded} {
				var err error = armErr
				if sshErr != nil {
					err = errors.Join(err, fmt.Errorf("failed to start bastion tunnel: %w", sshErr))
				}
				err = fmt.Errorf("create VMSS: %w", err)
				var responseErr *azcore.ResponseError
				require.ErrorAs(t, err, &responseErr)
				require.Same(t, armErr, responseErr)
				require.Equal(t, tc.wantRetry, isRetryableVMSSCreationError(err))
				for _, skipEnabled := range []bool{false, true} {
					for _, scenarioSkipsOnCapacity := range []bool{false, true} {
						config.Config.SkipTestsWithSKUCapacityIssue = skipEnabled
						// AllocationFailed only skips when the scenario opts in (capacityScoped);
						// SkuNotAvailable/quota skip for any scenario. Both require the global flag.
						wantSkip := tc.wantSkip && skipEnabled && (!tc.capacityScoped || scenarioSkipsOnCapacity)
						skipErr := skipIfSKUNotAvailableErr(err, scenarioSkipsOnCapacity)
						if wantSkip {
							var skipped *skipError
							require.ErrorAs(t, skipErr, &skipped)
						} else {
							require.NoError(t, skipErr)
						}
					}
				}
			}
		})
	}
	for _, err := range []error{nil, fmt.Errorf("failed to start bastion tunnel: %w", context.DeadlineExceeded)} {
		require.False(t, isRetryableVMSSCreationError(err))
		for _, enabled := range []bool{false, true} {
			for _, scenarioSkipsOnCapacity := range []bool{false, true} {
				config.Config.SkipTestsWithSKUCapacityIssue = enabled
				require.NoError(t, skipIfSKUNotAvailableErr(err, scenarioSkipsOnCapacity))
			}
		}
	}
}

// TestShouldSurfaceCapacityError: the retry-loop guard fires only when the scenario opts in,
// the global flag is on, and the error is AllocationFailed.
func TestShouldSurfaceCapacityError(t *testing.T) {
	oldSkip := config.Config.SkipTestsWithSKUCapacityIssue
	t.Cleanup(func() { config.Config.SkipTestsWithSKUCapacityIssue = oldSkip })

	allocErr := fmt.Errorf("failed to wait for VMSS VM: %w", &azcore.ResponseError{StatusCode: 200, ErrorCode: "AllocationFailed"})
	quotaErr := &azcore.ResponseError{StatusCode: 409, ErrorCode: "SkuNotAvailable"}

	for _, tc := range []struct {
		name       string
		optIn      bool
		globalFlag bool
		err        error
		want       bool
	}{
		{name: "opted-in, flag on, AllocationFailed", optIn: true, globalFlag: true, err: allocErr, want: true},
		{name: "opted-in, flag on, non-allocation error", optIn: true, globalFlag: true, err: quotaErr, want: false},
		{name: "opted-in, flag off, AllocationFailed", optIn: true, globalFlag: false, err: allocErr, want: false},
		{name: "not opted-in, flag on, AllocationFailed", optIn: false, globalFlag: true, err: allocErr, want: false},
		{name: "opted-in, flag on, nil error", optIn: true, globalFlag: true, err: nil, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config.Config.SkipTestsWithSKUCapacityIssue = tc.globalFlag
			s := &Scenario{Config: Config{SkipOnCapacityError: tc.optIn}}
			require.Equal(t, tc.want, shouldSurfaceCapacityError(s, tc.err))
		})
	}
}

func (tt *vmssCreationTestCase) client(t *testing.T) *config.AzureClient {
	t.Helper()
	respond := vmssCreationTestPolicy(func(req *http.Request) *http.Response { return tt.respond(t, req) })
	options := &arm.ClientOptions{ClientOptions: policy.ClientOptions{
		PerCallPolicies: []policy.Policy{respond},
	}}
	client := &config.AzureClient{}
	var err error
	client.VMSS, err = armcompute.NewVirtualMachineScaleSetsClient("test", nil, options)
	require.NoError(t, err)
	client.VMSSVM, err = armcompute.NewVirtualMachineScaleSetVMsClient("test", nil, options)
	require.NoError(t, err)
	client.NetworkInterfaces, err = armnetwork.NewInterfacesClient("test", nil, options)
	require.NoError(t, err)
	return client
}

func (tt *vmssCreationTestCase) respond(t *testing.T, req *http.Request) *http.Response {
	t.Helper()
	const vmssPath = "/subscriptions/test/resourceGroups/rg/providers/Microsoft.Compute/virtualMachineScaleSets/vmss"
	const vmPath = vmssPath + "/virtualMachines/0"
	vmBody := func(running bool) string {
		powerState := "deallocated"
		if running {
			powerState = "running"
		}
		return fmt.Sprintf(`{"id":%q,"instanceId":"0","properties":{"networkProfile":{},
			"instanceView":{"statuses":[{"code":"PowerState/%s"}]}}}`, vmPath, powerState)
	}
	status := http.StatusOK
	header := http.Header{"Content-Type": {"application/json"}}
	var body string
	switch {
	case req.Method == http.MethodPut && req.URL.Path == vmssPath:
		status = http.StatusCreated
		header.Set("Azure-AsyncOperation", "https://management.azure.com/operations/create")
		body = `{"properties":{"provisioningState":"Creating"}}`
	case req.Method == http.MethodGet && req.URL.Path == "/operations/create":
		tt.polled = true
		tt.pollCount++
		body = `{"status":"Succeeded"}`
		if tt.provisionCode != "" {
			details := ""
			if tt.provisionCode == "ResourceOperationFailure" {
				details = `,"details":[{"code":"AllocationFailed","message":"insufficient capacity"}]`
			}
			body = fmt.Sprintf(`{"status":"Failed","error":{"code":%q,"message":"provisioning failed",
				"target":"vmss"%s}}`, tt.provisionCode, details)
		}
		if tt.pollCount <= tt.pendingPolls {
			body = `{"status":"InProgress"}`
		}
	case req.Method == http.MethodGet && req.URL.Path == vmssPath:
		body = fmt.Sprintf(`{"id":%q,"properties":{"provisioningState":"Succeeded"}}`, vmssPath)
	case req.Method == http.MethodGet && req.URL.Path == vmssPath+"/virtualMachines":
		body = `{"value":[` + vmBody(true) + `]}`
		if tt.noVM || (tt.vmAfterPoll && !tt.polled) {
			body = `{"value":[]}`
		}
		if tt.noNetwork {
			body = fmt.Sprintf(`{"value":[{"id":%q,"instanceId":"0","properties":{}}]}`, vmPath)
		}
		if tt.listFails {
			status = http.StatusNotFound
			body = `{"error":{"code":"ResourceNotFound","message":"VMSS not found"}}`
		}
	case req.Method == http.MethodGet && strings.EqualFold(req.URL.Path, vmPath+"/networkInterfaces"):
		if !tt.vmAfterPoll {
			require.False(t, tt.polled, "discover available networking before waiting for creation")
		}
		body = `{"value":[{"properties":{"ipConfigurations":[{"properties":{"privateIPAddress":"10.0.0.4"}}]}}]}`
		if tt.noNIC {
			body = `{"value":[]}`
		}
	case req.Method == http.MethodGet && req.URL.Path == vmPath:
		require.True(t, tt.polled)
		require.Equal(t, "instanceView", req.URL.Query().Get("$expand"))
		body = vmBody(tt.running)
		if tt.viewFails {
			status = http.StatusNotFound
			body = `{"error":{"code":"ResourceNotFound","message":"VM not found"}}`
		}
	default:
		t.Fatalf("unexpected Azure request: %s %s", req.Method, req.URL)
	}
	return &http.Response{
		StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: req,
	}
}

func TestWriteScriptHotfixFixture(t *testing.T) {
	buildDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(buildDir, "generated"), 0o755))
	fixture := ScriptHotfixFixture{
		Platform: "ubuntu",
		Files: []ScriptHotfixFile{{
			Destination: "/opt/azure/containers/provision_configs.sh",
			Mode:        "0744",
			Payload:     []byte("#!/bin/bash\necho e2e\n"),
		}},
	}

	require.NoError(t, writeScriptHotfixFixture(buildDir, fixture))
	entries, err := os.ReadDir(filepath.Join(buildDir, "generated"))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "rendered_nodecustomdata_ubuntu.yml", entries[0].Name())

	renderedData, err := os.ReadFile(filepath.Join(
		buildDir,
		"generated",
		"rendered_nodecustomdata_ubuntu.yml",
	))
	require.NoError(t, err)
	var rendered scriptHotfixFixtureNodeCustomData
	require.NoError(t, yaml.Unmarshal(renderedData, &rendered))
	require.Len(t, rendered.WriteFiles, 1)
	require.Equal(t, fixture.Files[0].Destination, rendered.WriteFiles[0].Path)
	require.Equal(t, fixture.Files[0].Mode, rendered.WriteFiles[0].Permissions)
	require.Equal(t, "base64", rendered.WriteFiles[0].Encoding)
	payload, err := base64.StdEncoding.DecodeString(rendered.WriteFiles[0].Content)
	require.NoError(t, err)
	require.Equal(t, fixture.Files[0].Payload, payload)
}

func TestWriteScriptHotfixFixtureRejectsInvalidData(t *testing.T) {
	validFixture := func() ScriptHotfixFixture {
		return ScriptHotfixFixture{
			Platform: "ubuntu",
			Files: []ScriptHotfixFile{{
				Destination: "/opt/azure/containers/provision_configs.sh",
				Mode:        "0744",
				Payload:     []byte("#!/bin/bash\n"),
			}},
		}
	}
	tests := []struct {
		name   string
		mutate func(*ScriptHotfixFixture)
	}{
		{
			name: "relative destination",
			mutate: func(fixture *ScriptHotfixFixture) {
				fixture.Files[0].Destination = "opt/provision_configs.sh"
			},
		},
		{
			name: "invalid mode",
			mutate: func(fixture *ScriptHotfixFixture) {
				fixture.Files[0].Mode = "0999"
			},
		},
		{
			name: "unsupported platform",
			mutate: func(fixture *ScriptHotfixFixture) {
				fixture.Platform = "other"
			},
		},
		{
			name: "empty payload",
			mutate: func(fixture *ScriptHotfixFixture) {
				fixture.Files[0].Payload = nil
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := validFixture()
			test.mutate(&fixture)
			buildDir := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(buildDir, "generated"), 0o755))
			require.Error(t, writeScriptHotfixFixture(buildDir, fixture))
		})
	}
}

// TestCSEExitCodeOutboundConnFail pins the exit code constant to the value emitted by
// ERR_OUTBOUND_CONN_FAIL in parts/linux/cloud-init/artifacts/cse_helpers.sh. If the
// product error code changes, this test forces the harness mitigation to be updated.
func TestGetBaseVMSSModelUsesScenarioVMSize(t *testing.T) {
	s := &Scenario{
		Runtime: &ScenarioRuntime{VMSize: config.DEFAULT_VMSKU},
	}
	assert.Equal(t, s.Runtime.VMSize, scenarioVMSize(s))
}

func TestCSEExitCodeOutboundConnFail(t *testing.T) {
	require.Equal(t, "50", cseExitCodeOutboundConnFail)
}

// TestParseLinuxCSEMessageOutboundExitCode verifies that parseLinuxCSEMessage extracts the
// outbound-connectivity exit code from a real CustomScript extension instance-view status.
// getLinuxCSEExitCode relies on this parsing to classify the retryable e2e flake, so a
// change to the message format must be reflected here.
func TestParseLinuxCSEMessageOutboundExitCode(t *testing.T) {
	tests := []struct {
		name         string
		code         string
		message      string
		wantExitCode string
		wantErr      bool
	}{
		{
			name:         "well-formed CSE json with outbound exit code",
			code:         "ProvisioningState/failed/0",
			message:      `Enable failed: [stdout] { "ExitCode": "50", "Output": "+ exit 50" } [stderr]`,
			wantExitCode: "50",
		},
		{
			name:         "unparsable body falls back to extension exit status",
			code:         "ProvisioningState/failed/0",
			message:      `Enable failed: failed to execute command: command terminated with exit status=50 [stdout]not-json[stderr]`,
			wantExitCode: "50",
		},
		{
			name:         "well-formed CSE json with non-outbound exit code",
			code:         "ProvisioningState/failed/0",
			message:      `Enable failed: [stdout] { "ExitCode": "51", "Output": "+ exit 51" } [stderr]`,
			wantExitCode: "51",
		},
		{
			// Real Ubuntu2204_HTTPSProxy_PrivateDNS/default failure: the outer extension
			// wrapper and the CSE status both report 50.
			name: "real outbound flake, outer exit 50 and cse exit 50",
			code: "ProvisioningState/failed/0",
			message: "failed to execute command: command terminated with exit status=50\n[stdout]\n" +
				`{ "ExitCode": "50", "Output": "Processing manual pages under /usr/local/man...\n++ date\n+ echo 'man-db finished updates'\n+ exit 50", "Error": "", "ExecDuration": "155", "BootDatapoints": { "KubeletStartTime": "n/a" } }` +
				"\n\n[stderr]\ndate: invalid date 'n/a'\n",
			wantExitCode: "50",
		},
		{
			// Real Ubuntu2204_HTTPSProxy_PrivateDNS/scriptless_nbc failure: the outer
			// extension wrapper reports exit status=1, but the CSE status reports 50. The
			// classifier must read the CSE ExitCode field, not the outer wrapper.
			name: "real outbound flake, outer exit 1 but cse exit 50",
			code: "ProvisioningState/failed/0",
			message: "failed to execute command: command terminated with exit status=1\n[stdout]\n" +
				`{ "ExitCode": "50", "Output": "man-db finished updates\n+ exit 50", "Error": "", "ExecDuration": "70", "BootDatapoints": { "KubeletStartTime": "n/a" } }` +
				"\n\n[stderr]\ndate\n",
			wantExitCode: "50",
		},
		{
			name:    "no parsable body",
			code:    "ProvisioningState/failed/0",
			message: `Enable failed with no parsable body`,
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status := armcompute.InstanceViewStatus{
				Code:    to.Ptr(tt.code),
				Message: to.Ptr(tt.message),
			}
			cseStatus, err := parseLinuxCSEMessage(status)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, cseStatus)
			require.Equal(t, tt.wantExitCode, cseStatus.ExitCode)
		})
	}
}
func TestBoothookInsertionPoint(t *testing.T) {
	tests := []struct {
		name     string
		boothook string
		wantLine string
	}{
		{
			name:     "nohup launcher",
			boothook: "#!/bin/bash\necho before\nnohup /bin/bash /opt/azure/containers/aks-node-controller-launcher.sh >/var/log/azure/aks-node-controller.output 2>&1 &\necho after\n",
			wantLine: "nohup /bin/bash /opt/azure/containers/aks-node-controller-launcher.sh",
		},
		{
			// The boothook baker.go and nodeconfigutils render: the fixtures must go before the
			// if, outside the conditional, so both startup paths see them.
			name: "launcher with systemd fallback",
			boothook: "#!/bin/bash\necho before\nif [ -f /opt/azure/containers/aks-node-controller-launcher.sh ]; then\n" +
				"\tnohup /bin/bash /opt/azure/containers/aks-node-controller-launcher.sh > /var/log/azure/aks-node-controller.output 2>&1 &\n" +
				"else\n\tsystemctl start --no-block aks-node-controller.service\nfi\n",
			wantLine: "if [ -f /opt/azure/containers/aks-node-controller-launcher.sh ]; then",
		},
		{
			name:     "systemd launcher fallback",
			boothook: "#!/bin/bash\necho before\nsystemctl start --no-block aks-node-controller.service\necho after\n",
			wantLine: "systemctl start --no-block aks-node-controller.service",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pos := boothookInsertionPoint(tt.boothook)
			require.GreaterOrEqual(t, pos, 0)
			require.True(t, strings.HasPrefix(tt.boothook[pos:], tt.wantLine), "insertion point should be before launcher line")
		})
	}
}

func TestInjectWriteFilesEntriesToBoothookCustomDataPreservesNohupCommand(t *testing.T) {
	boothook := []byte("#!/bin/bash\necho before\nnohup /bin/bash /opt/azure/containers/aks-node-controller-launcher.sh >/var/log/azure/aks-node-controller.output 2>&1 &\necho after\n")
	encoded, err := injectWriteFilesEntriesToBoothookCustomData(boothook, []CustomDataWriteFile{{
		Path:    "/tmp/e2e-marker",
		Content: "hello",
	}})
	require.NoError(t, err)
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	require.NoError(t, err)
	got := string(decoded)
	require.Contains(t, got, "\nnohup /bin/bash /opt/azure/containers/aks-node-controller-launcher.sh")
	require.NotContains(t, got, "nohup\n")
}
