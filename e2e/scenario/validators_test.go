package scenario

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/stretchr/testify/require"
	resourcev1 "k8s.io/api/resource/v1"
)

func TestValidateKubeletEventBurst(t *testing.T) {
	for _, test := range []struct {
		name, content string
		valid         bool
	}{
		{"exact value", `{"eventBurst":25}`, true},
		{"different formatting", "{\n \"eventBurst\" : 25\n}", true},
		{"substring match", `{"eventBurst":250}`, false},
		{"missing", `{}`, false},
		{"null", `{"eventBurst":null}`, false},
		{"string", `{"eventBurst":"25"}`, false},
		{"invalid JSON", `{"eventBurst":`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validateKubeletEventBurst(test.content, 25)
			if test.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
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

func TestValidateKubenetHairpinProducer(t *testing.T) {
	tests := []struct {
		name               string
		anc                bool
		nbcCommand         bool
		disableCompilation bool
		networkIsolated    bool
		candidateImage     bool
		want               bool
	}{
		{name: "source NBC on default image", disableCompilation: true, want: true},
		{name: "compiled ANC on default image", anc: true, want: true},
		{name: "compiled NBC command on default image", nbcCommand: true, want: true},
		{name: "prebuilt ANC on default image", anc: true, disableCompilation: true},
		{name: "prebuilt NBC command on default image", nbcCommand: true, disableCompilation: true},
		{name: "network-isolated prebuilt ANC on default image", anc: true, networkIsolated: true},
		{name: "prebuilt ANC on selected build image", anc: true, disableCompilation: true, candidateImage: true, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original := config.Config
			config.Config = config.DefaultConfiguration()
			t.Cleanup(func() { config.Config = original })
			config.Config.DisableScriptLessCompilation = tt.disableCompilation
			if tt.candidateImage {
				config.Config.SIGVersionTagName = "buildId"
				config.Config.SIGVersionTagValue = "candidate"
			}
			s := &Scenario{
				Config: Config{VHD: config.VHDUbuntu2404Gen2Containerd},
				Tags:   Tags{NetworkIsolated: tt.networkIsolated},
				Runtime: &ScenarioRuntime{
					NBC: &datamodel.NodeBootstrappingConfiguration{
						EnableScriptlessAKSNodeConfig: tt.anc,
						EnableScriptlessNBCCSECmd:     tt.nbcCommand,
					},
				},
			}
			require.Equal(t, tt.want, shouldValidateKubenetHairpin(s))
		})
	}
}

func TestValidateKubenetHairpinState(t *testing.T) {
	const valid = `{
		"cni": [{"bridge": "cbr0", "promiscMode": false, "hairpinMode": true}],
		"bridge": [{"ifname": "cbr0", "flags": ["UP"]}],
		"ports": [{"ifname": "veth0", "hairpin": true}],
		"filter": "Bridge table: filter\n\nBridge chain: OUTPUT, entries: 0, policy: ACCEPT\n"
	}`
	tests := []struct {
		name    string
		old     string
		new     string
		wantErr string
	}{
		{"native hairpin configuration", "", "", ""},
		{"promiscuous CNI", `"promiscMode": false`, `"promiscMode": true`, "expected CNI hairpinMode"},
		{"missing CNI mode", `"promiscMode": false`, `"promiscMode": null`, "expected CNI hairpinMode"},
		{"CNI hairpin disabled", `"hairpinMode": true`, `"hairpinMode": false`, "expected CNI hairpinMode"},
		{"promiscuous kernel bridge", `["UP"]`, `["UP", "PROMISC"]`, "non-promiscuous"},
		{"bridge down", `["UP"]`, `[]`, "cbr0 up"},
		{"no live ports", `[{"ifname": "veth0", "hairpin": true}]`, `[]`, "live kubenet bridge port"},
		{"kernel hairpin disabled", `"hairpin": true`, `"hairpin": false`, "hairpin forwarding"},
		{"missing kernel hairpin", `"hairpin": true`, `"hairpin": null`, "hairpin forwarding"},
		{"obsolete dedup chain", "Bridge chain: OUTPUT,", "Bridge chain: AKS-DEDUP-PROMISC,", "obsolete AKS-DEDUP-PROMISC"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := valid
			if tt.old != "" {
				data = strings.Replace(data, tt.old, tt.new, 1)
			}
			err := validateKubenetHairpinState(data)
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}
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

func TestWaagentExtHandlerErrors(t *testing.T) {
	const goalStateGone = "2026-12-09T01:53:29.001531Z ERROR ExtHandler ExtHandler Error fetching the goal state: [ProtocolError] Error fetching goal state\n" +
		"Inner error: [ResourceGoneError] [HTTP Failed] [410: Gone] b'<Error/>'\n" +
		"Traceback (most recent call last):\n"
	const goalStateTimeout = "2026-12-09T01:53:29.001531Z ERROR ExtHandler ExtHandler Error fetching the goal state: [ProtocolError] Error fetching goal state\n" +
		"Inner error: [HttpError] [HTTP Failed] GET ... timed out\n"
	const certificates = "2026-12-09T01:53:29.001531Z ERROR ExtHandler ExtHandler Error fetching the goal state certificates: Cannot convert PFX to PEM\n"

	require.Empty(t, waagentExtHandlerErrors("INFO ExtHandler ok\n"+goalStateGone))
	require.Len(t, waagentExtHandlerErrors(goalStateTimeout), 1)
	require.Len(t, waagentExtHandlerErrors(certificates), 1)
	require.Len(t, waagentExtHandlerErrors(goalStateGone+certificates), 1)
}
