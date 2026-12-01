package scenario

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/stretchr/testify/require"
	resourcev1 "k8s.io/api/resource/v1"
)

func TestValidateRootSlices(t *testing.T) {
	const expected = "system.slice\nkubepods.slice\nkubereserved.slice\n"
	tests := []struct {
		name    string
		output  string
		wantErr []string
	}{
		{name: "expected root slices", output: expected},
		{name: "different order", output: "kubereserved.slice\nsystem.slice\nkubepods.slice\n"},
		{name: "user sessions allowed", output: expected + "user.slice\n"},
		{
			name:    "unexpected root slices",
			output:  expected + "localdns.slice\nazure.slice\naks.slice\n",
			wantErr: []string{`unexpected root slice "localdns.slice"`, `unexpected root slice "azure.slice"`, `unexpected root slice "aks.slice"`, "systemReserved.memory"},
		},
		{
			name:    "similar name is not allowed",
			output:  expected + "system-other.slice\n",
			wantErr: []string{`unexpected root slice "system-other.slice"`},
		},
		{
			name:   "kubereserved absent without hardening",
			output: "system.slice\nkubepods.slice\n",
		},
		{
			name: "empty output",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateRootSlices(tt.output)
			if len(tt.wantErr) == 0 {
				require.NoError(t, err)
				return
			}
			for _, message := range tt.wantErr {
				require.ErrorContains(t, err, message)
			}
		})
	}
}

func TestListPopulatedRootSlices(t *testing.T) {
	tests := []struct {
		name    string
		v1      bool
		files   map[string]string
		wantErr bool
	}{
		{name: "absent extra slice"},
		{name: "empty extra slice", files: map[string]string{"azure.slice/cgroup.events": "populated 0\nfrozen 0\n"}},
		{name: "populated extra slice", files: map[string]string{"azure.slice/cgroup.events": "populated 1\nfrozen 0\n"}, wantErr: true},
		{name: "missing events", files: map[string]string{"azure.slice/cgroup.procs": ""}, wantErr: true},
		{name: "invalid events", files: map[string]string{"azure.slice/cgroup.events": "frozen 0\n"}, wantErr: true},
		{name: "v1 empty descendants", v1: true, files: map[string]string{"azure.slice/cgroup.procs": "", "azure.slice/extensions.slice/cgroup.procs": ""}},
		{name: "v1 populated descendant", v1: true, files: map[string]string{"azure.slice/cgroup.procs": "", "azure.slice/extensions.slice/cgroup.procs": "123\n"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			hierarchy := root
			if tt.v1 {
				hierarchy = filepath.Join(root, "systemd")
				require.NoError(t, os.Mkdir(hierarchy, 0o700))
			} else {
				require.NoError(t, os.WriteFile(filepath.Join(root, "cgroup.controllers"), nil, 0o600))
			}
			for name, content := range tt.files {
				path := filepath.Join(hierarchy, name)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			}
			script := strings.ReplaceAll(listPopulatedRootSlicesScript, "/sys/fs/cgroup", root)
			output, err := exec.CommandContext(t.Context(), "bash", "-c", script).CombinedOutput()
			if err == nil {
				err = validateRootSlices(string(output))
			}
			if tt.wantErr {
				require.Error(t, err, "%s", output)
			} else {
				require.NoError(t, err, "%s", output)
			}
		})
	}
}

func TestRootSlicePlacementUbuntu2204Exception(t *testing.T) {
	for _, tt := range []struct {
		name       string
		osRelease  string
		waagent    string
		extraSlice string
		wantErr    string
	}{
		{"22.04 legacy waagent", "ID=ubuntu\nVERSION_ID=22.04\n", "/azure.slice/walinuxagent.service", "azure.slice", ""},
		{"22.04 already migrated", "ID=ubuntu\nVERSION_ID=22.04\n", "/system.slice/walinuxagent.service", "", ""},
		{"22.04 rejects LocalDNS root slice", "ID=ubuntu\nVERSION_ID=22.04\n", "/azure.slice/walinuxagent.service", "localdns.slice", `unexpected root slice "localdns.slice"`},
		{"22.04 rejects AKS root slice", "ID=ubuntu\nVERSION_ID=22.04\n", "/azure.slice/walinuxagent.service", "aks.slice", `unexpected root slice "aks.slice"`},
		{"22.04 rejects unrelated placement", "ID=ubuntu\nVERSION_ID=22.04\n", "/other.slice/walinuxagent.service", "", "expected waagent under /azure.slice"},
		{"24.04 rejects legacy waagent", "ID=ubuntu\nVERSION_ID=24.04\n", "/azure.slice/walinuxagent.service", "azure.slice", "expected waagent under /system.slice"},
		{"26.04 rejects populated Azure slice", "ID=ubuntu\nVERSION_ID=26.04\n", "/system.slice/walinuxagent.service", "azure.slice", `unexpected root slice "azure.slice"`},
		{"Azure Linux rejects legacy waagent", "ID=azurelinux\nVERSION_ID=3.0\n", "/azure.slice/walinuxagent.service", "azure.slice", "expected waagent under /system.slice"},
		{"Azure Linux migrated waagent", "ID=azurelinux\nVERSION_ID=3.0\n", "/system.slice/walinuxagent.service", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			osRelease := filepath.Join(root, "os-release")
			require.NoError(t, os.WriteFile(osRelease, []byte(tt.osRelease), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(root, "cgroup.controllers"), nil, 0o600))
			if tt.extraSlice != "" {
				path := filepath.Join(root, tt.extraSlice)
				require.NoError(t, os.Mkdir(path, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(path, "cgroup.events"), []byte("populated 1\n"), 0o600))
			}
			const mockSystemctl = `
systemctl() {
    case "$1:$2" in
        show:kubelet.service) printf '%s\n' kubereserved.slice ;;
        show:walinuxagent.service) printf '%s\n' "$WAAGENT_CGROUP" ;;
        is-active:--quiet) [ "$3" = walinuxagent.service ] ;;
        *) echo "Unexpected systemctl arguments: $*" >&2; return 1 ;;
    esac
}
`
			script := strings.NewReplacer(
				"/etc/os-release", osRelease,
				"/sys/fs/cgroup", root,
			).Replace(validateRootSlicePlacementScript + listPopulatedRootSlicesScript)
			cmd := exec.CommandContext(t.Context(), "bash", "-c", mockSystemctl+script)
			cmd.Env = append(os.Environ(), "WAAGENT_CGROUP="+tt.waagent)
			output, err := cmd.CombinedOutput()
			if err == nil {
				err = validateRootSlices(string(output))
			}
			if tt.wantErr == "" {
				require.NoError(t, err, "%s", output)
			} else {
				require.Error(t, err)
				require.Contains(t, string(output)+err.Error(), tt.wantErr)
			}
		})
	}
}

func TestIsKnownCVMInitrdFailure(t *testing.T) {
	const unit = "initrd-core-tmpfiles-setup.service"
	const missingConfig = "Failed to open 'core-writable.conf': No such file or directory"
	const missingConfigRead = "Failed to read 'core-writable.conf': No such file or directory"
	const summaries = "\ninitrd-core-tmpfiles-setup.service: Main process exited, code=exited, status=1/FAILURE" +
		"\ninitrd-core-tmpfiles-setup.service: Failed with result 'exit-code'." +
		"\nFailed to start initrd-core-tmpfiles-setup.service - Create initial writable directories."
	tests := []struct {
		name     string
		vhd      *config.Image
		cvm      bool
		unit     string
		messages string
		want     bool
	}{
		{"2404 known error", config.VHDUbuntu2404CVMGen2Containerd, true, unit, missingConfig + summaries, true},
		{"2604 known open error", config.VHDUbuntu2604MinimalCVMGen2Containerd, true, unit, missingConfig + summaries, true},
		{"2604 repeated read error", config.VHDUbuntu2604MinimalCVMGen2Containerd, true, unit, missingConfigRead + summaries + "\n" + missingConfigRead + summaries + "\n", true},
		{"different error", config.VHDUbuntu2404CVMGen2Containerd, true, unit, "Failed to open 'core-writable.conf': Permission denied" + summaries, false},
		{"read permission error", config.VHDUbuntu2604MinimalCVMGen2Containerd, true, unit, "Failed to read 'core-writable.conf': Permission denied" + summaries, false},
		{"different config", config.VHDUbuntu2404CVMGen2Containerd, true, unit, "Failed to open 'other.conf': No such file or directory" + summaries, false},
		{"additional error", config.VHDUbuntu2604MinimalCVMGen2Containerd, true, unit, missingConfig + summaries + "\nFailed to create directory: Read-only file system", false},
		{
			"read with additional error", config.VHDUbuntu2604MinimalCVMGen2Containerd, true, unit,
			missingConfigRead + summaries + "\nFailed to create directory: Read-only file system", false,
		},
		{"different exit status", config.VHDUbuntu2404CVMGen2Containerd, true, unit, missingConfig + "\ninitrd-core-tmpfiles-setup.service: Main process exited, code=exited, status=2/INVALIDARGUMENT", false},
		{"missing diagnostic", config.VHDUbuntu2404CVMGen2Containerd, true, unit, summaries, false},
		{"empty journal", config.VHDUbuntu2404CVMGen2Containerd, true, unit, "", false},
		{"TPM unit", config.VHDUbuntu2604MinimalCVMGen2Containerd, true, "systemd-tpm2-setup.service", missingConfig, false},
		{"non-CVM scenario", config.VHDUbuntu2404CVMGen2Containerd, false, unit, missingConfig, false},
		{"non-CVM image", config.VHDUbuntu2404Gen2Containerd, true, unit, missingConfig, false},
		{"2004 image", config.VHDUbuntu2004CVMGen2Containerd, true, unit, missingConfig, false},
		{"missing image", nil, true, unit, missingConfig, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Scenario{Tags: Tags{CVM: tt.cvm}, Config: Config{VHD: tt.vhd}}
			require.Equal(t, tt.want, isKnownCVMInitrdFailure(s, tt.unit, tt.messages))
		})
	}
}

func TestValidateDRAMIGAllocation(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*resourcev1.ResourceClaim, *resourcev1.ResourceSliceList)
		wantErr string
	}{
		{name: "matching allocated MIG device"},
		{
			name: "fully qualified attributes",
			mutate: func(_ *resourcev1.ResourceClaim, slices *resourcev1.ResourceSliceList) {
				attrs := slices.Items[0].Spec.Devices[0].Attributes
				attrs["gpu.nvidia.com/type"] = attrs["type"]
				attrs["gpu.nvidia.com/profile"] = attrs["profile"]
				delete(attrs, "type")
				delete(attrs, "profile")
			},
		},
		{
			name: "missing allocation",
			mutate: func(claim *resourcev1.ResourceClaim, _ *resourcev1.ResourceSliceList) {
				claim.Status.Allocation = nil
			},
			wantErr: "no allocation",
		},
		{
			name: "empty allocation",
			mutate: func(claim *resourcev1.ResourceClaim, _ *resourcev1.ResourceSliceList) {
				claim.Status.Allocation.Devices.Results = nil
			},
			wantErr: "exactly one allocated device",
		},
		{
			name: "multiple allocated devices",
			mutate: func(claim *resourcev1.ResourceClaim, _ *resourcev1.ResourceSliceList) {
				results := &claim.Status.Allocation.Devices.Results
				*results = append(*results, (*results)[0])
			},
			wantErr: "exactly one allocated device",
		},
		{
			name: "wrong request",
			mutate: func(claim *resourcev1.ResourceClaim, _ *resourcev1.ResourceSliceList) {
				claim.Status.Allocation.Devices.Results[0].Request = "other"
			},
			wantErr: `got request "other"`,
		},
		{
			name: "wrong allocated driver",
			mutate: func(claim *resourcev1.ResourceClaim, _ *resourcev1.ResourceSliceList) {
				claim.Status.Allocation.Devices.Results[0].Driver = "other.example.com"
			},
			wantErr: `from driver "other.example.com"`,
		},
		{
			name: "missing resource slices",
			mutate: func(_ *resourcev1.ResourceClaim, slices *resourcev1.ResourceSliceList) {
				slices.Items = nil
			},
			wantErr: "not found on node",
		},
		{
			name: "wrong slice driver",
			mutate: func(_ *resourcev1.ResourceClaim, slices *resourcev1.ResourceSliceList) {
				slices.Items[0].Spec.Driver = "other.example.com"
			},
			wantErr: "not found on node",
		},
		{
			name: "wrong pool",
			mutate: func(_ *resourcev1.ResourceClaim, slices *resourcev1.ResourceSliceList) {
				slices.Items[0].Spec.Pool.Name = "other-pool"
			},
			wantErr: "not found on node",
		},
		{
			name: "wrong node",
			mutate: func(_ *resourcev1.ResourceClaim, slices *resourcev1.ResourceSliceList) {
				slices.Items[0].Spec.NodeName = to.Ptr("other-node")
			},
			wantErr: "not found on node",
		},
		{
			name: "missing node",
			mutate: func(_ *resourcev1.ResourceClaim, slices *resourcev1.ResourceSliceList) {
				slices.Items[0].Spec.NodeName = nil
			},
			wantErr: "not found on node",
		},
		{
			name: "matching device exists but was not allocated",
			mutate: func(claim *resourcev1.ResourceClaim, _ *resourcev1.ResourceSliceList) {
				claim.Status.Allocation.Devices.Results[0].Device = "other-device"
			},
			wantErr: "not found on node",
		},
		{
			name: "full GPU instead of MIG",
			mutate: func(_ *resourcev1.ResourceClaim, slices *resourcev1.ResourceSliceList) {
				slices.Items[0].Spec.Devices[0].Attributes["type"] = resourcev1.DeviceAttribute{StringValue: to.Ptr("gpu")}
			},
			wantErr: `has type "gpu", expected "mig"`,
		},
		{
			name: "wrong MIG profile",
			mutate: func(_ *resourcev1.ResourceClaim, slices *resourcev1.ResourceSliceList) {
				slices.Items[0].Spec.Devices[0].Attributes["profile"] = resourcev1.DeviceAttribute{StringValue: to.Ptr("2g.20gb")}
			},
			wantErr: `has profile "2g.20gb", expected "1g.10gb"`,
		},
		{
			name: "missing type",
			mutate: func(_ *resourcev1.ResourceClaim, slices *resourcev1.ResourceSliceList) {
				delete(slices.Items[0].Spec.Devices[0].Attributes, "type")
			},
			wantErr: `no string attribute "type"`,
		},
		{
			name: "missing profile",
			mutate: func(_ *resourcev1.ResourceClaim, slices *resourcev1.ResourceSliceList) {
				delete(slices.Items[0].Spec.Devices[0].Attributes, "profile")
			},
			wantErr: `no string attribute "profile"`,
		},
		{
			name: "non-string profile",
			mutate: func(_ *resourcev1.ResourceClaim, slices *resourcev1.ResourceSliceList) {
				slices.Items[0].Spec.Devices[0].Attributes["profile"] = resourcev1.DeviceAttribute{IntValue: to.Ptr(int64(1))}
			},
			wantErr: `no string attribute "profile"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claim := &resourcev1.ResourceClaim{
				Status: resourcev1.ResourceClaimStatus{
					Allocation: &resourcev1.AllocationResult{
						Devices: resourcev1.DeviceAllocationResult{
							Results: []resourcev1.DeviceRequestAllocationResult{{
								Request: "gpu", Driver: "gpu.nvidia.com", Pool: "scenario-node", Device: "mig-device",
							}},
						},
					},
				},
			}
			slices := &resourcev1.ResourceSliceList{
				Items: []resourcev1.ResourceSlice{{
					Spec: resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						Pool:     resourcev1.ResourcePool{Name: "scenario-node"},
						NodeName: to.Ptr("scenario-node"),
						Devices: []resourcev1.Device{{
							Name: "mig-device",
							Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":    {StringValue: to.Ptr("mig")},
								"profile": {StringValue: to.Ptr("1g.10gb")},
							},
						}},
					},
				}},
			}
			if tt.mutate != nil {
				tt.mutate(claim, slices)
			}
			err := validateDRAMIGAllocation(claim, slices, "scenario-node", "1g.10gb")
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestValidateSysctlOutput(t *testing.T) {
	tests := []struct {
		name     string
		output   string
		expected map[string]string
		wantErr  bool
	}{
		{
			name:     "empty value",
			output:   "net.ipv4.ip_local_reserved_ports = \n",
			expected: map[string]string{"net.ipv4.ip_local_reserved_ports": ""},
		},
		{
			name:     "nonempty value does not match empty",
			output:   "net.ipv4.ip_local_reserved_ports = 65330\n",
			expected: map[string]string{"net.ipv4.ip_local_reserved_ports": ""},
			wantErr:  true,
		},
		{
			name:     "missing empty value",
			output:   "net.ipv4.ip_local_port_range = 32768\t65535\n",
			expected: map[string]string{"net.ipv4.ip_local_reserved_ports": ""},
			wantErr:  true,
		},
		{
			name:   "multiple values with kernel whitespace",
			output: "net.ipv4.ip_local_port_range = 32768\t65535\nnet.netfilter.nf_conntrack_max = 2097152\n",
			expected: map[string]string{
				"net.ipv4.ip_local_port_range":   "32768 65535",
				"net.netfilter.nf_conntrack_max": "2097152",
			},
		},
		{
			name:     "numeric prefix does not match",
			output:   "net.netfilter.nf_conntrack_max = 20971520\n",
			expected: map[string]string{"net.netfilter.nf_conntrack_max": "2097152"},
			wantErr:  true,
		},
		{
			name:     "port list prefix does not match",
			output:   "net.ipv4.ip_local_reserved_ports = 65330,65331\n",
			expected: map[string]string{"net.ipv4.ip_local_reserved_ports": "65330"},
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateSysctlOutput(tt.output, tt.expected)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestWindowsFileContainsBootstrapTokenScriptDoesNotExposeToken(t *testing.T) {
	const token = "bake00.0123456789abcdef"

	script, err := windowsFileContainsBootstrapTokenScript(`C:\AzureData\CustomDataSetupScript.ps1`, token)
	require.NoError(t, err)
	require.NotContains(t, script, token)

	hash := sha256.Sum256([]byte(token))
	require.Contains(t, script, hex.EncodeToString(hash[:]))
	for _, marker := range []string{
		windowsScanAbsentMarker,
		windowsScanPresentMarker,
		windowsScanFileMissingMarker,
		windowsScanErrorMarker,
	} {
		require.Contains(t, script, marker)
	}
}

func TestParseWindowsContentScanResult(t *testing.T) {
	tests := []struct {
		name          string
		result        *podExecResult
		containsToken bool
		wantErr       bool
	}{
		{
			name:   "absent marker with success",
			result: &podExecResult{exitCode: "0", stdout: windowsScanAbsentMarker},
		},
		{
			name:          "present marker with collapsed Windows SSH exit code",
			result:        &podExecResult{exitCode: "1", stdout: windowsScanPresentMarker},
			containsToken: true,
		},
		{
			name:    "runtime error marker",
			result:  &podExecResult{exitCode: "1", stdout: windowsScanErrorMarker},
			wantErr: true,
		},
		{
			name:    "file missing marker",
			result:  &podExecResult{exitCode: "1", stdout: windowsScanFileMissingMarker},
			wantErr: true,
		},
		{
			name:    "missing marker",
			result:  &podExecResult{exitCode: "0"},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			containsToken, err := parseWindowsContentScanResult(tt.result)
			require.Equal(t, tt.containsToken, containsToken)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
