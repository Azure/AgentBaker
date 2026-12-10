package parser

import (
	"context"
	"encoding/base64"
	"testing"

	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"
	"github.com/Azure/agentbaker/aks-node-controller/pkg/nodeconfigutils"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func TestKubeletConfigFileFieldsRoundTrip(t *testing.T) {
	tests := []struct {
		name   string
		config *aksnodeconfigv1.KubeletConfigFileConfig
		want   string
	}{
		{
			name:   "omitted fields default to disabled read-only port",
			config: &aksnodeconfigv1.KubeletConfigFileConfig{},
			want:   `{"readOnlyPort": 0}`,
		},
		{
			name: "nonzero read-only port preserved",
			config: &aksnodeconfigv1.KubeletConfigFileConfig{
				ReadOnlyPort: 10255,
			},
			want: `{"readOnlyPort": 10255}`,
		},
		{
			name: "explicit false and zero duration",
			config: &aksnodeconfigv1.KubeletConfigFileConfig{
				EnableServer:          new(false),
				RuntimeRequestTimeout: "0s",
			},
			want: `{"readOnlyPort": 0, "enableServer": false, "runtimeRequestTimeout": "0s"}`,
		},
		{
			name: "custom node settings",
			config: &aksnodeconfigv1.KubeletConfigFileConfig{
				EventRecordQps:            proto.Int32(15),
				EventBurst:                proto.Int32(25),
				NodeStatusUpdateFrequency: "10s",
				NodeStatusReportFrequency: "1m",
				NodeLeaseDurationSeconds:  proto.Int32(40),
				PodPidsLimit:              proto.Int32(4096),
				SerializeImagePulls:       new(false),
				MaxParallelImagePulls:     proto.Int32(4),
				RegistryPullQps:           proto.Int32(20),
				RegistryBurst:             proto.Int32(30),
				KubeApiQps:                proto.Int32(50),
				KubeApiBurst:              proto.Int32(100),
				SingleProcessOomKill:      new(true),
				HairpinMode:               "hairpin-veth",
				MemorySwap: &aksnodeconfigv1.MemorySwapConfiguration{
					SwapBehavior: "LimitedSwap",
				},
			},
			want: `{
				"readOnlyPort":0,
				"eventRecordQPS":15,"eventBurst":25,
				"nodeStatusUpdateFrequency":"10s","nodeStatusReportFrequency":"1m",
				"nodeLeaseDurationSeconds":40,"podPidsLimit":4096,
				"serializeImagePulls":false,"maxParallelImagePulls":4,
				"registryPullQPS":20,"registryBurst":30,"kubeAPIQPS":50,"kubeAPIBurst":100,
				"singleProcessOOMKill":true,"hairpinMode":"hairpin-veth",
				"memorySwap":{"swapBehavior":"LimitedSwap"}
			}`,
		},
		{
			name: "swap disabled",
			config: &aksnodeconfigv1.KubeletConfigFileConfig{
				MemorySwap: &aksnodeconfigv1.MemorySwapConfiguration{SwapBehavior: "NoSwap"},
			},
			want: `{"readOnlyPort":0,"memorySwap":{"swapBehavior":"NoSwap"}}`,
		},
		{
			name: "swap policy is not enum validated",
			config: &aksnodeconfigv1.KubeletConfigFileConfig{
				MemorySwap: &aksnodeconfigv1.MemorySwapConfiguration{SwapBehavior: "invalid-policy"},
			},
			want: `{"readOnlyPort":0,"memorySwap":{"swapBehavior":"invalid-policy"}}`,
		},
		{
			name: "linux fields and taints",
			config: &aksnodeconfigv1.KubeletConfigFileConfig{
				EnableServer:             new(true),
				VolumePluginDir:          "/etc/kubernetes/volumeplugins",
				CgroupDriver:             "systemd",
				RuntimeRequestTimeout:    "2m",
				ContainerRuntimeEndpoint: "unix:///run/containerd/containerd.sock",
				RegisterWithTaints: []*aksnodeconfigv1.KubeletTaint{
					{Key: "workload", Value: "batch", Effect: "NoSchedule"},
					{Key: "workload", Value: "batch", Effect: "PreferNoSchedule"},
					{Key: "maintenance", Effect: "NoExecute", TimeAdded: "2026-01-02T03:04:05Z"},
				},
				HairpinMode: "promiscuous-bridge",
			},
			want: `{
				"readOnlyPort": 0,
				"enableServer": true,
				"volumePluginDir": "/etc/kubernetes/volumeplugins",
				"cgroupDriver": "systemd",
				"runtimeRequestTimeout": "2m",
				"containerRuntimeEndpoint": "unix:///run/containerd/containerd.sock",
				"registerWithTaints": [
					{"key": "workload", "value": "batch", "effect": "NoSchedule"},
					{"key": "workload", "value": "batch", "effect": "PreferNoSchedule"},
					{"key": "maintenance", "effect": "NoExecute", "timeAdded": "2026-01-02T03:04:05Z"}
				],
				"hairpinMode": "promiscuous-bridge"
			}`,
		},
		{
			name: "windows paths",
			config: &aksnodeconfigv1.KubeletConfigFileConfig{
				VolumePluginDir:          `C:\k\volumeplugins`,
				ContainerRuntimeEndpoint: "npipe:////./pipe/containerd-containerd",
			},
			want: `{
				"readOnlyPort": 0,
				"volumePluginDir": "C:\\k\\volumeplugins",
				"containerRuntimeEndpoint": "npipe:////./pipe/containerd-containerd"
			}`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			original := &aksnodeconfigv1.Configuration{
				KubeletConfig: &aksnodeconfigv1.KubeletConfig{
					KubeletConfigFileConfig: test.config,
				},
			}
			payload, err := nodeconfigutils.MarshalConfigurationV1(original)
			require.NoError(t, err)
			restored, err := nodeconfigutils.UnmarshalConfigurationV1(payload)
			require.NoError(t, err)
			require.True(t, proto.Equal(original, restored), "node configuration JSON round trip")

			wire, err := proto.Marshal(original)
			require.NoError(t, err)
			decoded := &aksnodeconfigv1.Configuration{}
			require.NoError(t, proto.Unmarshal(wire, decoded))
			require.True(t, proto.Equal(original, decoded), "protobuf wire round trip")

			content := getKubeletConfigFileContent(restored.GetKubeletConfig())
			require.JSONEq(t, test.want, content)
			encoded := getKubeletConfigFileContentBase64(restored.GetKubeletConfig())
			decodedContent, err := base64.StdEncoding.DecodeString(encoded)
			require.NoError(t, err)
			require.Equal(t, content, string(decodedContent))
		})
	}
}

func TestKubeletConfigFileOutputIncludesReadOnlyPort(t *testing.T) {
	config := &aksnodeconfigv1.KubeletConfig{
		KubeletConfigFileConfig: &aksnodeconfigv1.KubeletConfigFileConfig{
			Kind:           "KubeletConfiguration",
			ApiVersion:     "kubelet.config.k8s.io/v1beta1",
			Address:        "0.0.0.0",
			EventRecordQps: proto.Int32(0),
			CpuCfsQuota:    new(false),
		},
	}
	require.JSONEq(t, `{
    "kind": "KubeletConfiguration",
    "apiVersion": "kubelet.config.k8s.io/v1beta1",
    "address": "0.0.0.0",
    "readOnlyPort": 0,
    "eventRecordQPS": 0,
    "cpuCFSQuota": false
}`, getKubeletConfigFileContent(config))
	require.Empty(t, getKubeletConfigFileContent(nil))
	require.Equal(t, "{}", getKubeletConfigFileContent(&aksnodeconfigv1.KubeletConfig{}))
}

func TestKubeletConfigSchemaDoesNotActivateFlagMigration(t *testing.T) {
	for _, version := range []string{"1.31.0", "1.32.0", "1.33.0", "1.34.0", "1.35.0", "1.36.0", "1.37.0", "1.38.0-alpha.1", "1.38.0"} {
		t.Run(version, func(t *testing.T) {
			config := &aksnodeconfigv1.Configuration{
				KubernetesVersion: version,
				KubeletConfig: &aksnodeconfigv1.KubeletConfig{
					KubeletFlags: map[string]string{
						"--enable-server":              "false",
						"--volume-plugin-dir":          "/etc/kubernetes/volumeplugins",
						"--cgroup-driver":              "systemd",
						"--runtime-request-timeout":    "2m",
						"--container-runtime-endpoint": "unix:///run/containerd/containerd.sock",
						"--register-with-taints":       "workload=batch:NoSchedule",
						"--hairpin-mode":               "promiscuous-bridge",
					},
				},
			}

			original := proto.Clone(config)
			command, err := BuildCSECmd(context.Background(), config, nil)
			require.NoError(t, err)
			env := environToMap(command.Env)
			require.Equal(t, "false", env["KUBELET_CONFIG_FILE_ENABLED"])
			wantFlags := "--cgroup-driver=systemd" +
				" --container-runtime-endpoint=unix:///run/containerd/containerd.sock" +
				" --enable-server=false --hairpin-mode=promiscuous-bridge" +
				" --register-with-taints=workload=batch:NoSchedule" +
				" --runtime-request-timeout=2m --volume-plugin-dir=/etc/kubernetes/volumeplugins"
			require.Equal(t, wantFlags, env["KUBELET_FLAGS"])
			require.True(t, proto.Equal(original, config), "flag-only input must not be modified")
		})
	}
}
