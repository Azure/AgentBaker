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

	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/e2e/logging"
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

type azureTestPolicy func(*http.Request) *http.Response

func (f azureTestPolicy) Do(req *policy.Request) (*http.Response, error) {
	return f(req.Raw()), nil
}

type vmCreationTestCase struct {
	name           string
	provisionCode  string
	extensionCode  string
	running        bool
	sshFails       bool
	skipSSH        bool
	wantErrCode    string
	wantSSH        bool
	vmCreated      bool
	extensionAfter bool
}

func TestCreateVMProvisioningErrorPrecedence(t *testing.T) {
	for _, tt := range []vmCreationTestCase{
		{name: "allocation failed", provisionCode: "AllocationFailed", wantErrCode: "AllocationFailed"},
		{name: "OS provisioning failed with running guest and SSH failure", provisionCode: "OSProvisioningTimedOut", running: true, sshFails: true, wantSSH: true, wantErrCode: "OSProvisioningTimedOut"},
		{name: "CSE failed with guest diagnostics available", extensionCode: "VMExtensionProvisioningError", running: true, wantSSH: true, wantErrCode: "VMExtensionProvisioningError"},
		{name: "CSE failed with SSH validation disabled", extensionCode: "VMExtensionProvisioningError", running: true, skipSSH: true, wantErrCode: "VMExtensionProvisioningError"},
		{name: "creation succeeded but SSH failed", running: true, sshFails: true, wantSSH: true},
		{name: "creation and SSH succeeded", running: true, wantSSH: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			previousAzure := config.Azure
			config.Azure = tt.client(t)
			t.Cleanup(func() { config.Azure = previousAzure })
			s := &Scenario{
				Config: Config{SkipSSHConnectivityValidation: tt.skipSSH},
				Runtime: &ScenarioRuntime{
					VMName: "vm",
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
			dialSSH := func(_ context.Context, _ *Bastion, ip string, _ []byte) (*SSHClient, error) {
				require.Equal(t, "10.0.0.4", ip)
				sshCalled = true
				if tt.sshFails {
					return nil, sshErr
				}
				return sshClient, nil
			}
			extensions := []*armcompute.VirtualMachineExtension{{Name: to.Ptr(cseExtensionName)}}
			vm, err := createVM(logging.WithLogger(t.Context(), t), s, "rg", armcompute.VirtualMachine{}, extensions, dialSSH)
			require.NotNil(t, vm)
			assert.Equal(t, tt.wantSSH, sshCalled)
			require.True(t, tt.vmCreated, "must create the VM")
			if tt.provisionCode == "" {
				assert.True(t, tt.extensionAfter, "must create extensions after the VM")
			}
			if tt.wantErrCode != "" {
				var responseErr *azcore.ResponseError
				require.ErrorAs(t, err, &responseErr, "provisioning error must survive diagnostics failures")
				assert.Equal(t, tt.wantErrCode, responseErr.ErrorCode)
				assert.Equal(t, tt.wantErrCode == "AllocationFailed", isRetryableVMCreationError(fmt.Errorf("create VM: %w", err)))
			} else if !tt.sshFails {
				require.NoError(t, err)
				require.NotNil(t, vm.VM)
			}
			if tt.wantSSH && tt.sshFails {
				assert.ErrorIs(t, err, sshErr)
				assert.ErrorContains(t, err, "failed to start bastion tunnel:")
				if tt.wantErrCode == "" {
					assert.False(t, isRetryableVMCreationError(err))
				}
			}
			if tt.wantSSH && !tt.sshFails {
				assert.Same(t, sshClient, vm.SSHClient, "retain the connection for guest diagnostics")
			}
		})
	}
}

func TestVMProvisioningErrorClassification(t *testing.T) {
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
		{code: "RetryableError", status: 200, wantRetry: true},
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
				err = fmt.Errorf("create VM: %w", err)
				var responseErr *azcore.ResponseError
				require.ErrorAs(t, err, &responseErr)
				require.Same(t, armErr, responseErr)
				require.Equal(t, tc.wantRetry, isRetryableVMCreationError(err))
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
		require.False(t, isRetryableVMCreationError(err))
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

	allocErr := fmt.Errorf("create VM: %w", &azcore.ResponseError{StatusCode: 200, ErrorCode: "AllocationFailed"})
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

func (tt *vmCreationTestCase) client(t *testing.T) *config.AzureClient {
	t.Helper()
	respond := azureTestPolicy(func(req *http.Request) *http.Response { return tt.respond(t, req) })
	options := &arm.ClientOptions{ClientOptions: policy.ClientOptions{
		PerCallPolicies: []policy.Policy{respond},
	}}
	client := &config.AzureClient{}
	var err error
	client.VMs, err = armcompute.NewVirtualMachinesClient("test", nil, options)
	require.NoError(t, err)
	client.VMExtensions, err = armcompute.NewVirtualMachineExtensionsClient("test", nil, options)
	require.NoError(t, err)
	client.NetworkInterfaces, err = armnetwork.NewInterfacesClient("test", nil, options)
	require.NoError(t, err)
	return client
}

func (tt *vmCreationTestCase) respond(t *testing.T, req *http.Request) *http.Response {
	t.Helper()
	const vmPath = "/subscriptions/test/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/vm"
	const extensionPath = vmPath + "/extensions/" + cseExtensionName
	const nicPath = "/subscriptions/test/resourceGroups/rg/providers/Microsoft.Network/networkInterfaces/vm"
	failedOperation := func(code string) string {
		return fmt.Sprintf(`{"status":"Failed","error":{"code":%q,"message":"provisioning failed"}}`, code)
	}
	status := http.StatusOK
	header := http.Header{"Content-Type": {"application/json"}}
	var body string
	switch {
	case req.Method == http.MethodPut && req.URL.Path == vmPath:
		tt.vmCreated = true
		status = http.StatusCreated
		header.Set("Azure-AsyncOperation", "https://management.azure.com/operations/create")
		body = `{"properties":{"provisioningState":"Creating"}}`
	case req.Method == http.MethodGet && req.URL.Path == "/operations/create":
		body = `{"status":"Succeeded"}`
		if tt.provisionCode != "" {
			body = failedOperation(tt.provisionCode)
		}
	case req.Method == http.MethodPut && req.URL.Path == extensionPath:
		require.True(t, tt.vmCreated)
		tt.extensionAfter = true
		status = http.StatusCreated
		header.Set("Azure-AsyncOperation", "https://management.azure.com/operations/extension")
		body = `{"properties":{"provisioningState":"Creating"}}`
	case req.Method == http.MethodGet && req.URL.Path == "/operations/extension":
		body = `{"status":"Succeeded"}`
		if tt.extensionCode != "" {
			body = failedOperation(tt.extensionCode)
		}
	case req.Method == http.MethodGet && req.URL.Path == extensionPath:
		body = `{"properties":{"provisioningState":"Succeeded"}}`
	case req.Method == http.MethodGet && req.URL.Path == vmPath:
		powerState := "deallocated"
		if tt.running {
			powerState = "running"
		}
		body = fmt.Sprintf(`{"id":%q,"name":"vm","properties":{"networkProfile":{"networkInterfaces":[{"id":%q}]},
			"instanceView":{"statuses":[{"code":"PowerState/%s"}]}}}`, vmPath, nicPath, powerState)
	case req.Method == http.MethodGet && strings.EqualFold(req.URL.Path, nicPath):
		body = `{"properties":{"ipConfigurations":[{"properties":{"primary":false,"privateIPAddress":"10.0.0.5"}},
			{"properties":{"primary":true,"privateIPAddress":"10.0.0.4"}}]}}`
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

func TestUseNVMeDiskPlacementUsesFinalVMSize(t *testing.T) {
	client, err := armcompute.NewResourceSKUsClient("test", nil, &arm.ClientOptions{
		ClientOptions: policy.ClientOptions{PerCallPolicies: []policy.Policy{
			azureTestPolicy(func(req *http.Request) *http.Response {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(`{"value":[
						{"name":"Standard_D2ds_v7","resourceType":"virtualMachines","capabilities":[{"name":"DiskControllerTypes","value":"NVMe"}]},
						{"name":"Standard_D2pds_v5","resourceType":"virtualMachines","capabilities":[]}
					]}`)),
					Request: req,
				}
			}),
		}},
	})
	require.NoError(t, err)
	previousAzure := config.Azure
	config.Azure = &config.AzureClient{ResourceSKUs: client}
	t.Cleanup(func() { config.Azure = previousAzure })

	model := func(size string) armcompute.VirtualMachine {
		return armcompute.VirtualMachine{Properties: &armcompute.VirtualMachineProperties{
			HardwareProfile: &armcompute.HardwareProfile{VMSize: to.Ptr(armcompute.VirtualMachineSizeTypes(size))},
		}}
	}
	// The SKU catalogue cache lives for the process, so use a region no other test uses.
	s := &Scenario{
		Location: "NVMePlacementTest" + t.Name(),
		Runtime:  &ScenarioRuntime{VMSize: "Standard_D2ds_v7"},
	}

	got, err := useNVMeDiskPlacement(t.Context(), s, model("Standard_D2pds_v5"))
	require.NoError(t, err)
	assert.False(t, got, "a VM size pinned by VMConfigMutator must not inherit the default size's NVMe placement")

	got, err = useNVMeDiskPlacement(t.Context(), s, model("Standard_D2ds_v7"))
	require.NoError(t, err)
	assert.True(t, got)

	s.Config.UseNVMe = true
	got, err = useNVMeDiskPlacement(t.Context(), s, model("Standard_D2pds_v5"))
	require.NoError(t, err)
	assert.True(t, got, "explicit UseNVMe wins")
}
