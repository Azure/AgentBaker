/*
Portions Copyright (c) Microsoft Corporation.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package parser

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/Azure/agentbaker/aks-node-controller/helpers"
	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"
	"github.com/Azure/agentbaker/aks-node-controller/pkg/nodeconfigutils"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

var expectedKubeletConfigFlags = "--address=0.0.0.0" +
	" --anonymous-auth=false" +
	" --authentication-token-webhook=true" +
	" --authorization-mode=Webhook" +
	" --cgroups-per-qos=true" +
	" --client-ca-file=/etc/kubernetes/certs/ca.crt" +
	" --cluster-dns=10.0.0.10" +
	" --cluster-domain=cluster.local" +
	" --enforce-node-allocatable=pods" +
	" --event-qps=0" +
	" --eviction-hard=memory.available<750Mi,nodefs.available<10%,nodefs.inodesFree<5%" +
	" --feature-gates=RotateKubeletServerCertificate=true,DynamicKubeletConfig=false" +
	" --image-gc-high-threshold=85" +
	" --image-gc-low-threshold=80" +
	" --kube-reserved=cpu=100m,memory=1638Mi" +
	" --max-pods=110" +
	" --node-status-update-frequency=10s" +
	" --pod-manifest-path=/etc/kubernetes/manifests" +
	" --pod-max-pids=-1" +
	" --protect-kernel-defaults=true" +
	" --read-only-port=10255" +
	" --resolv-conf=/etc/resolv.conf" +
	" --rotate-certificates=true" +
	" --rotate-server-certificates=true" +
	" --system-reserved=cpu=2,memory=1Gi" +
	" --tls-cert-file=/etc/kubernetes/certs/kubeletserver.crt" +
	" --tls-cipher-suites=TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256," +
	"TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305,TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305," +
	"TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,TLS_RSA_WITH_AES_256_GCM_SHA384,TLS_RSA_WITH_AES_128_GCM_SHA256" +
	" --tls-private-key-file=/etc/kubernetes/certs/kubeletserver.key"

var expectedKubeletJSON = `{
    "kind": "KubeletConfiguration",
    "apiVersion": "kubelet.config.k8s.io/v1beta1",
    "staticPodPath": "/etc/kubernetes/manifests",
    "address": "0.0.0.0",
    "readOnlyPort": 10255,
    "tlsCertFile": "/etc/kubernetes/certs/kubeletserver.crt",
    "tlsPrivateKeyFile": "/etc/kubernetes/certs/kubeletserver.key",
    "tlsCipherSuites": [
        "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256",
        "TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256",
        "TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305",
        "TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384",
        "TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305",
        "TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384",
        "TLS_RSA_WITH_AES_256_GCM_SHA384",
        "TLS_RSA_WITH_AES_128_GCM_SHA256"
    ],
    "rotateCertificates": true,
    "serverTLSBootstrap": true,
    "authentication": {
        "x509": {
            "clientCAFile": "/etc/kubernetes/certs/ca.crt"
        },
        "webhook": {
            "enabled": true
        }
    },
    "authorization": {
        "mode": "Webhook"
    },
    "eventRecordQPS": 0,
    "clusterDomain": "cluster.local",
    "clusterDNS": [
        "10.0.0.10"
    ],
    "nodeStatusUpdateFrequency": "10s",
    "imageGCHighThresholdPercent": 90,
    "imageGCLowThresholdPercent": 70,
    "cgroupsPerQOS": true,
    "cpuManagerPolicy": "static",
    "topologyManagerPolicy": "best-effort",
    "maxPods": 110,
    "podPidsLimit": 12345,
    "resolvConf": "/etc/resolv.conf",
    "cpuCFSQuota": false,
    "cpuCFSQuotaPeriod": "200ms",
    "evictionHard": {
        "memory.available": "750Mi",
        "nodefs.available": "10%",
        "nodefs.inodesFree": "5%"
    },
    "protectKernelDefaults": true,
    "featureGates": {
        "CustomCPUCFSQuotaPeriod": true,
        "DynamicKubeletConfig": false,
        "RotateKubeletServerCertificate": true
    },
    "failSwapOn": false,
    "containerLogMaxSize": "1000M",
    "containerLogMaxFiles": 99,
    "systemReserved": {
        "cpu": "2",
        "memory": "1Gi"
    },
    "kubeReserved": {
        "cpu": "100m",
        "memory": "1638Mi"
    },
    "enforceNodeAllocatable": [
        "pods"
    ],
    "allowedUnsafeSysctls": [
        "kernel.msg*",
        "net.ipv4.route.min_pmtu"
    ],
    "seccompDefault": true
}`

func Test_getSysctlContent(t *testing.T) {
	// Test_getSysctlContent tests the getSysctlContent function.
	type args struct {
		s *aksnodeconfigv1.SysctlConfig
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "Default SysctlConfig",
			args: args{
				s: &aksnodeconfigv1.SysctlConfig{},
			},
			want: base64.StdEncoding.EncodeToString(
				[]byte(`net.core.message_burst=80
net.core.message_cost=40
net.core.somaxconn=16384
net.ipv4.neigh.default.gc_thresh1=4096
net.ipv4.neigh.default.gc_thresh2=8192
net.ipv4.neigh.default.gc_thresh3=16384
net.ipv4.tcp_max_syn_backlog=16384
net.ipv4.tcp_retries2=8
`)),
		},
		{
			name: "SysctlConfig with custom values",
			args: args{
				// The kernel caps fs.file-max at LONG_MAX, which is MaxInt64 on 64-bit nodes.
				s: &aksnodeconfigv1.SysctlConfig{
					NetIpv4TcpMaxSynBacklog: new(int32(9999)),
					NetCoreRmemDefault:      new(int32(9999)),
					NetIpv4IpLocalPortRange: new("32768 62535"),
					FsFileMax:               to.Ptr(int64(math.MaxInt64)),
				},
			},
			want: base64.StdEncoding.EncodeToString(
				[]byte(`fs.file-max=9223372036854775807
net.core.message_burst=80
net.core.message_cost=40
net.core.rmem_default=9999
net.core.somaxconn=16384
net.ipv4.ip_local_port_range=32768 62535
net.ipv4.neigh.default.gc_thresh1=4096
net.ipv4.neigh.default.gc_thresh2=8192
net.ipv4.neigh.default.gc_thresh3=16384
net.ipv4.tcp_max_syn_backlog=9999
net.ipv4.tcp_retries2=8
`)),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getSysctlContent(tt.args.s); got != tt.want {
				t.Errorf("getSysctlContent() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSysctlSettingsRoundTrip(t *testing.T) {
	tests := []struct {
		name string
		json string
		want map[string]string
	}{
		{
			name: "omitted sysctl config",
			json: `{}`,
		},
		{
			name: "empty sysctl config",
			json: `{"sysctlConfig": {}}`,
		},
		{
			name: "custom settings",
			json: `{"sysctlConfig": {
				"fsInotifyMaxUserInstances": 2048,
				"netIpv4TcpFinTimeout": 3,
				"netCoreRmemMax": 8388608,
				"netIpv4TcpRmem": "4096 131072 6291456",
				"netIpv4TcpWmem": "4096 65536 8388608",
				"netCoreBpfJitLimit": "4294967296",
				"netIpv4IpLocalReservedPorts": "30000-31000,32000",
				"netIpv4TcpRetries2": 12
			}}`,
			want: map[string]string{
				"fs.inotify.max_user_instances":    "2048",
				"net.ipv4.tcp_fin_timeout":         "3",
				"net.core.rmem_max":                "8388608",
				"net.ipv4.tcp_rmem":                "4096 131072 6291456",
				"net.ipv4.tcp_wmem":                "4096 65536 8388608",
				"net.core.bpf_jit_limit":           "4294967296",
				"net.ipv4.ip_local_reserved_ports": "30000-31000,32000",
				"net.ipv4.tcp_retries2":            "12",
			},
		},
		{
			name: "explicit zero values preserve presence",
			json: `{"sysctlConfig": {
				"fsInotifyMaxUserInstances": 0,
				"netIpv4TcpFinTimeout": 0,
				"netIpv4TcpRetries2": 0,
				"netCoreBpfJitLimit": "0"
			}}`,
			want: map[string]string{
				"fs.inotify.max_user_instances": "0",
				"net.ipv4.tcp_fin_timeout":      "0",
				"net.ipv4.tcp_retries2":         "0",
				"net.core.bpf_jit_limit":        "0",
			},
		},
		{
			name: "explicit empty reservations",
			json: `{"sysctlConfig": {"netIpv4IpLocalReservedPorts": ""}}`,
			want: map[string]string{"net.ipv4.ip_local_reserved_ports": ""},
		},
		{
			name: "automatic reservation unchanged",
			json: `{"sysctlConfig": {"netIpv4IpLocalPortRange": "32768 65400"}}`,
			want: map[string]string{
				"net.ipv4.ip_local_port_range":     "32768 65400",
				"net.ipv4.ip_local_reserved_ports": "65330",
			},
		},
		{
			name: "customer reservations retain automatic port",
			json: `{"sysctlConfig": {
				"netIpv4IpLocalPortRange": "32768 65400",
				"netIpv4IpLocalReservedPorts": "30000-31000,32000"
			}}`,
			want: map[string]string{
				"net.ipv4.ip_local_port_range":     "32768 65400",
				"net.ipv4.ip_local_reserved_ports": "30000-31000,32000,65330",
			},
		},
		{
			name: "empty reservations retain automatic port",
			json: `{"sysctlConfig": {
				"netIpv4IpLocalPortRange": "32768 65400",
				"netIpv4IpLocalReservedPorts": ""
			}}`,
			want: map[string]string{
				"net.ipv4.ip_local_port_range":     "32768 65400",
				"net.ipv4.ip_local_reserved_ports": "65330",
			},
		},
		{
			name: "existing automatic port not duplicated",
			json: `{"sysctlConfig": {
				"netIpv4IpLocalPortRange": "32768 65400",
				"netIpv4IpLocalReservedPorts": "32000,65330"
			}}`,
			want: map[string]string{
				"net.ipv4.ip_local_port_range":     "32768 65400",
				"net.ipv4.ip_local_reserved_ports": "32000,65330",
			},
		},
		{
			name: "range covering automatic port not duplicated",
			json: `{"sysctlConfig": {
				"netIpv4IpLocalPortRange": "32768 65400",
				"netIpv4IpLocalReservedPorts": "65300-65400"
			}}`,
			want: map[string]string{
				"net.ipv4.ip_local_port_range":     "32768 65400",
				"net.ipv4.ip_local_reserved_ports": "65300-65400",
			},
		},
		{
			name: "automatic reservation threshold unchanged",
			json: `{"sysctlConfig": {"netIpv4IpLocalPortRange": "32768 65330"}}`,
			want: map[string]string{"net.ipv4.ip_local_port_range": "32768 65330"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			payload := []byte(`{"kubernetesVersion":"1.34.0","customLinuxOsConfig":` + test.json + `}`)
			config, err := nodeconfigutils.UnmarshalConfigurationV1(payload)
			require.NoError(t, err)
			encoded, err := nodeconfigutils.MarshalConfigurationV1(config)
			require.NoError(t, err)
			restored, err := nodeconfigutils.UnmarshalConfigurationV1(encoded)
			require.NoError(t, err)
			require.True(t, proto.Equal(config, restored))
			wire, err := proto.Marshal(restored)
			require.NoError(t, err)
			decoded := &aksnodeconfigv1.Configuration{}
			require.NoError(t, proto.Unmarshal(wire, decoded))
			require.True(t, proto.Equal(config, decoded))

			command, err := BuildCSECmd(context.Background(), decoded, nil)
			require.NoError(t, err)
			content, err := base64.StdEncoding.DecodeString(environToMap(command.Env)["SYSCTL_CONTENT"])
			require.NoError(t, err)
			require.True(t, strings.HasSuffix(string(content), "\n"))
			want := map[string]string{
				"net.core.message_burst":            "80",
				"net.core.message_cost":             "40",
				"net.core.somaxconn":                "16384",
				"net.ipv4.neigh.default.gc_thresh1": "4096",
				"net.ipv4.neigh.default.gc_thresh2": "8192",
				"net.ipv4.neigh.default.gc_thresh3": "16384",
				"net.ipv4.tcp_max_syn_backlog":      "16384",
				"net.ipv4.tcp_retries2":             "8",
			}
			maps.Copy(want, test.want)
			got := make(map[string]string)
			for line := range strings.SplitSeq(strings.TrimSuffix(string(content), "\n"), "\n") {
				key, value, ok := strings.Cut(line, "=")
				require.True(t, ok, "expected key=value: %q", line)
				require.NotContains(t, got, key, "duplicate sysctl key")
				got[key] = value
			}
			require.Equal(t, want, got)
		})
	}
}

func TestReservedPortsContain(t *testing.T) {
	for _, test := range []struct {
		ports string
		want  bool
	}{
		{"", false},
		{"6533", false},
		{"16533", false},
		{"65330", true},
		{"32000,65330", true},
		{"65330-65400", true},
		{"65000-65330", true},
		{"65000-65329", false},
		{"65331-65400", false},
	} {
		t.Run(test.ports, func(t *testing.T) {
			require.Equal(t, test.want, reservedPortsContain(test.ports, ipLocalReservedPorts))
		})
	}
}

func Test_getUlimitContent(t *testing.T) {
	type args struct {
		u *aksnodeconfigv1.UlimitConfig
	}
	str9999 := "9999"
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "Default UlimitConfig",
			args: args{
				u: &aksnodeconfigv1.UlimitConfig{},
			},
			want: "[Service] ",
		},
		{
			name: "UlimitConfig with custom values",
			args: args{
				u: &aksnodeconfigv1.UlimitConfig{
					NoFile:          &str9999,
					MaxLockedMemory: &str9999,
				},
			},
			want: "[Service] LimitMEMLOCK=9999 LimitNOFILE=9999 ",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getUlimitContent(tt.args.u); got != tt.want {
				t.Errorf("getUlimitContent() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_createSortedKeyValueStringPairs(t *testing.T) {
	type args struct {
		m         map[string]any
		delimiter string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "Empty map",
			args: args{
				m:         map[string]any{},
				delimiter: ",",
			},
			want: "",
		},
		{
			name: "Single key-value pair",
			args: args{
				m:         map[string]any{"key1": "value1"},
				delimiter: " ",
			},
			want: "key1=value1",
		},
		{
			name: "Multiple key-value pairs with delimiter ,",
			args: args{
				m:         map[string]any{"key1": "value1", "key2": "value2"},
				delimiter: ",",
			},
			want: "key1=value1,key2=value2",
		},
		{
			name: "Multiple key-value pairs with delimiter space",
			args: args{
				m:         map[string]any{"key1": "value1", "key2": "value2"},
				delimiter: " ",
			},
			want: "key1=value1 key2=value2",
		},
		{
			name: "Sorting key-value pairs",
			args: args{
				m:         map[string]any{"b": "valb", "a": "vala", "c": "valc"},
				delimiter: ",",
			},
			want: "a=vala,b=valb,c=valc",
		},
		{
			name: "Multiple key-value pairs with delimiter line breaker \\n where values are a combination of strings and integers",
			args: args{
				m:         map[string]any{"key1": "value1", "key2": "value2", "key3": 3, "key4": 4},
				delimiter: "\n",
			},
			want: "key1=value1\nkey2=value2\nkey3=3\nkey4=4",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := createSortedKeyValuePairs(tt.args.m, tt.args.delimiter); got != tt.want {
				t.Errorf("createSortedKeyValuePairs() with map[string]string = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_createSortedKeyValueInt32Pairs(t *testing.T) {
	type args struct {
		m         map[string]int32
		delimiter string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "Empty map",
			args: args{
				m:         map[string]int32{},
				delimiter: ",",
			},
			want: "",
		},
		{
			name: "Single key-value pair",
			args: args{
				m:         map[string]int32{"key1": 1},
				delimiter: " ",
			},
			want: "key1=1",
		},
		{
			name: "Multiple key-value pairs",
			args: args{
				m:         map[string]int32{"key1": 1, "key2": 2},
				delimiter: ",",
			},
			want: "key1=1,key2=2",
		},
		{
			name: "Multiple key-value pairs with delimiter space",
			args: args{
				m:         map[string]int32{"key1": 1, "key2": 2},
				delimiter: " ",
			},
			want: "key1=1 key2=2",
		},
		{
			name: "Sorting key-value pairs",
			args: args{
				m:         map[string]int32{"b": 2, "a": 1, "c": 3},
				delimiter: ",",
			},
			want: "a=1,b=2,c=3",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := createSortedKeyValuePairs(tt.args.m, tt.args.delimiter); got != tt.want {
				t.Errorf("createSortedKeyValuePairs() with map[string]int32 = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestContainerdImagePullTemplates(t *testing.T) {
	for _, version := range []string{"1.7.22", "2.2.4"} {
		for _, noGPU := range []bool{false, true} {
			for _, tc := range []struct {
				name     string
				settings *aksnodeconfigv1.ContainerdConfig
			}{
				{"absent", nil},
				{"empty", &aksnodeconfigv1.ContainerdConfig{}},
				{"false", &aksnodeconfigv1.ContainerdConfig{ImagePullWithSyncFs: new(false)}},
				{"true", &aksnodeconfigv1.ContainerdConfig{ImagePullWithSyncFs: new(true)}},
				{"zero timeout", &aksnodeconfigv1.ContainerdConfig{ImagePullProgressTimeout: new("0s")}},
				{"both", &aksnodeconfigv1.ContainerdConfig{ImagePullWithSyncFs: new(true), ImagePullProgressTimeout: new("1m30s")}},
			} {
				t.Run(fmt.Sprintf("%s/noGPU=%t/%s", version, noGPU, tc.name), func(t *testing.T) {
					assertContainerdImagePullTemplate(t, tc.settings, noGPU, version)
				})
			}
		}
	}
}

func assertContainerdImagePullTemplate(t *testing.T, settings *aksnodeconfigv1.ContainerdConfig, noGPU bool, version string) {
	t.Helper()
	cfg := &aksnodeconfigv1.Configuration{
		KubernetesVersion: "1.34.0",
		GpuConfig:         &aksnodeconfigv1.GpuConfig{EnableNvidia: new(true)},
		ContainerdConfig:  settings,
	}
	rendered, err := containerdConfigFromAKSNodeConfig(cfg, noGPU, version)
	require.NoError(t, err)
	plugin := "io.containerd.grpc.v1.cri"
	if isContainerdV2(version) {
		plugin = "io.containerd.cri.v1.images"
	}
	header := `[plugins."` + plugin + `"]` + "\n"
	start := strings.Index(rendered, header)
	require.NotEqual(t, -1, start)
	section := rendered[start+len(header):]
	if next := regexp.MustCompile(`(?m)^[ \t]*\[`).FindStringIndex(section); next != nil {
		section = section[:next[0]]
	}
	if settings != nil && settings.ImagePullWithSyncFs != nil {
		require.Contains(t, section, fmt.Sprintf("  image_pull_with_sync_fs = %t\n", settings.GetImagePullWithSyncFs()))
		require.Equal(t, 1, strings.Count(rendered, "image_pull_with_sync_fs"))
	} else {
		require.NotContains(t, rendered, "image_pull_with_sync_fs")
	}
	if settings != nil && settings.ImagePullProgressTimeout != nil {
		require.Contains(t, section, fmt.Sprintf("  image_pull_progress_timeout = %q\n", settings.GetImagePullProgressTimeout()))
		require.Equal(t, 1, strings.Count(rendered, "image_pull_progress_timeout"))
	} else {
		require.NotContains(t, rendered, "image_pull_progress_timeout")
	}
	if settings == nil || (settings.ImagePullWithSyncFs == nil && settings.ImagePullProgressTimeout == nil) {
		cfg.ContainerdConfig = nil
		baseline, err := containerdConfigFromAKSNodeConfig(cfg, noGPU, version)
		require.NoError(t, err)
		require.Equal(t, baseline, rendered)
	}
}

func TestContainerdTransferTemplates(t *testing.T) {
	const header = `[plugins."io.containerd.transfer.v1.local"]`
	for _, version := range []string{"1.7.22", "2.3.7"} {
		for _, noGPU := range []bool{false, true} {
			for _, kata := range []bool{false, true} {
				for _, streaming := range []bool{false, true} {
					if kata && streaming {
						continue
					}
					t.Run(fmt.Sprintf("%s/noGPU=%t/kata=%t/streaming=%t", version, noGPU, kata, streaming), func(t *testing.T) {
						cfg := &aksnodeconfigv1.Configuration{
							KubernetesVersion:       "1.34.0",
							GpuConfig:               &aksnodeconfigv1.GpuConfig{EnableNvidia: new(true)},
							IsKata:                  kata,
							EnableArtifactStreaming: streaming,
						}
						baseline, err := containerdConfigFromAKSNodeConfig(cfg, noGPU, version)
						require.NoError(t, err)
						require.NotContains(t, baseline, header)
						for _, tc := range []struct {
							name     string
							transfer *aksnodeconfigv1.TransferConfig
							want     string
						}{
							{"absent", nil, ""},
							{"empty", &aksnodeconfigv1.TransferConfig{}, "\n" + header},
							{"downloads only", &aksnodeconfigv1.TransferConfig{
								MaxConcurrentDownloads: new(int32(1)),
							}, "\n" + header + "\n  max_concurrent_downloads = 1"},
							{"explicit zero and false", &aksnodeconfigv1.TransferConfig{
								MaxConcurrentDownloads:      new(int32(0)),
								ConcurrentLayerFetchBuffer:  new(int64(0)),
								MaxConcurrentUploadedLayers: new(int32(0)),
								CheckPlatformSupported:      new(false),
								ConfigPath:                  new(""),
								MaxConcurrentUnpacks:        new(int32(0)),
							}, "\n" + header + `
  max_concurrent_downloads = 0
  concurrent_layer_fetch_buffer = 0
  max_concurrent_uploaded_layers = 0
  check_platform_supported = false
  config_path = ""
  max_concurrent_unpacks = 0`},
							{"full", &aksnodeconfigv1.TransferConfig{
								MaxConcurrentDownloads:      new(int32(3)),
								ConcurrentLayerFetchBuffer:  new(int64(1048576)),
								MaxConcurrentUploadedLayers: new(int32(2)),
								CheckPlatformSupported:      new(true),
								ConfigPath:                  new("/etc/containerd/certs.d"),
								MaxConcurrentUnpacks:        new(int32(3)),
								UnpackConfig: []*aksnodeconfigv1.UnpackConfiguration{
									{
										Platform: "linux/amd64", Snapshotter: "overlayfs", Differ: "walking",
										ConfigType: "application/vnd.oci.image.config.v1+json",
										LayerTypes: []string{
											"application/vnd.oci.image.layer.v1.tar",
											"application/vnd.oci.image.layer.v1.tar+gzip",
											"application/vnd.oci.image.layer.v1.tar+zstd",
											"application/vnd.docker.image.rootfs.diff.tar",
											"application/vnd.docker.image.rootfs.diff.tar.gzip",
										},
										Optional: new(false),
									},
									{Platform: "linux/arm64", Snapshotter: "overlayfs", Optional: new(true)},
								},
							}, "\n" + header + `
  max_concurrent_downloads = 3
  concurrent_layer_fetch_buffer = 1048576
  max_concurrent_uploaded_layers = 2
  check_platform_supported = true
  config_path = "/etc/containerd/certs.d"
  max_concurrent_unpacks = 3
  [[plugins."io.containerd.transfer.v1.local".unpack_config]]
    platform = "linux/amd64"
    snapshotter = "overlayfs"
    differ = "walking"
    config_type = "application/vnd.oci.image.config.v1+json"
    layer_types = ["application/vnd.oci.image.layer.v1.tar", "application/vnd.oci.image.layer.v1.tar+gzip", "application/vnd.oci.image.layer.v1.tar+zstd", "application/vnd.docker.image.rootfs.diff.tar", "application/vnd.docker.image.rootfs.diff.tar.gzip"]
    optional = false
  [[plugins."io.containerd.transfer.v1.local".unpack_config]]
    platform = "linux/arm64"
    snapshotter = "overlayfs"
    optional = true`},
						} {
							t.Run(tc.name, func(t *testing.T) {
								cfg.ContainerdConfig = &aksnodeconfigv1.ContainerdConfig{TransferConfig: tc.transfer}
								rendered, err := containerdConfigFromAKSNodeConfig(cfg, noGPU, version)
								require.NoError(t, err)
								require.Equal(t, strings.Replace(baseline, "\n[metrics]", tc.want+"\n[metrics]", 1), rendered)
								require.NotContains(t, rendered, "use_local_image_pull")
							})
						}
					})
				}
			}
		}
	}
}

func Test_getContainerdConfig(t *testing.T) {
	type args struct {
		aksnodeconfig *aksnodeconfigv1.Configuration
		noGpu         bool
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "Default Containerd Configurations",
			args: args{
				aksnodeconfig: &aksnodeconfigv1.Configuration{
					NeedsCgroupv2: new(true),
				},
			},
			want: base64.StdEncoding.EncodeToString([]byte(`version = 2
oom_score = -999
[plugins."io.containerd.grpc.v1.cri"]
  sandbox_image = ""
  enable_cdi = true
  [plugins."io.containerd.grpc.v1.cri".containerd]
    default_runtime_name = "runc"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options]
      BinaryName = "/usr/bin/runc"
      SystemdCgroup = true
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.untrusted]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.untrusted.options]
      BinaryName = "/usr/bin/runc"
  [plugins."io.containerd.grpc.v1.cri".registry.headers]
    X-Meta-Source-Client = ["azure/aks"]
[metrics]
  address = "0.0.0.0:10257"
`)),
		},
		{
			name: "Default Containerd Configurations with NeedsCgroupv2 unset",
			args: args{
				aksnodeconfig: &aksnodeconfigv1.Configuration{
					NeedsCgroupv2: new(false),
				},
			},
			want: base64.StdEncoding.EncodeToString([]byte(`version = 2
oom_score = -999
[plugins."io.containerd.grpc.v1.cri"]
  sandbox_image = ""
  enable_cdi = true
  [plugins."io.containerd.grpc.v1.cri".containerd]
    default_runtime_name = "runc"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options]
      BinaryName = "/usr/bin/runc"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.untrusted]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.untrusted.options]
      BinaryName = "/usr/bin/runc"
  [plugins."io.containerd.grpc.v1.cri".registry.headers]
    X-Meta-Source-Client = ["azure/aks"]
[metrics]
  address = "0.0.0.0:10257"
`)),
		},
		{
			name: "Containerd Configurations with bool noGpu set to false",
			args: args{
				aksnodeconfig: &aksnodeconfigv1.Configuration{
					NeedsCgroupv2: new(true),
					GpuConfig: &aksnodeconfigv1.GpuConfig{
						EnableNvidia: new(true),
					},
				},
				noGpu: false,
			},
			want: base64.StdEncoding.EncodeToString([]byte(`version = 2
oom_score = -999
[plugins."io.containerd.grpc.v1.cri"]
  sandbox_image = ""
  enable_cdi = true
  [plugins."io.containerd.grpc.v1.cri".containerd]
    default_runtime_name = "nvidia-container-runtime"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.nvidia-container-runtime]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.nvidia-container-runtime.options]
      BinaryName = "/usr/bin/nvidia-container-runtime"
      SystemdCgroup = true
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.untrusted]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.untrusted.options]
      BinaryName = "/usr/bin/nvidia-container-runtime"
  [plugins."io.containerd.grpc.v1.cri".registry.headers]
    X-Meta-Source-Client = ["azure/aks"]
[metrics]
  address = "0.0.0.0:10257"
`)),
		},
		{
			name: "Containerd Configurations with bool noGpu set to true",
			args: args{
				aksnodeconfig: &aksnodeconfigv1.Configuration{
					NeedsCgroupv2: new(true),
				},
				noGpu: true,
			},
			want: base64.StdEncoding.EncodeToString([]byte(`version = 2
oom_score = -999
[plugins."io.containerd.grpc.v1.cri"]
  sandbox_image = ""
  enable_cdi = true
  [plugins."io.containerd.grpc.v1.cri".containerd]
    default_runtime_name = "runc"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options]
      BinaryName = "/usr/bin/runc"
      SystemdCgroup = true
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.untrusted]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.untrusted.options]
      BinaryName = "/usr/bin/runc"
  [plugins."io.containerd.grpc.v1.cri".registry.headers]
    X-Meta-Source-Client = ["azure/aks"]
[metrics]
  address = "0.0.0.0:10257"
`)),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getContainerdConfigBase64(tt.args.aksnodeconfig, ""); got != tt.want {
				t.Errorf("getContainerdConfig() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestContainerdKataConfigMatchesNodeBootstrappingConfig(t *testing.T) {
	config := &aksnodeconfigv1.Configuration{
		IsKata: true,
	}

	for _, version := range []string{"", "1.7.22", "2.3.7"} {
		for _, noGPU := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/noGPU=%t", version, noGPU), func(t *testing.T) {
				got, err := containerdConfigFromAKSNodeConfig(config, noGPU, version)
				require.NoError(t, err)

				for _, want := range []string{
					`[plugins."io.containerd.grpc.v1.cri".containerd]`,
					`disable_snapshot_annotations = false`,
					`[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata]`,
					`privileged_without_host_devices = true`,
					`[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata.options]`,
					`ConfigPath = "/usr/share/defaults/kata-containers/configuration.toml"`,
					`[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-v2]`,
					`snapshotter = "erofs"`,
					`pod_annotations = ["io.katacontainers.snapshot-name"]`,
					`[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-cc]`,
				} {
					require.Contains(t, got, want)
				}
				require.NotContains(t, got, `.containerd.runtimes.katacli`)
				require.NotContains(t, got, `plugins."io.containerd.cri.v1.images"`)
				require.NotContains(t, got, `plugins."io.containerd.cri.v1.runtime"`)
			})
		}
	}
}

func Test_getContainerdConfigV2(t *testing.T) {
	type args struct {
		aksnodeconfig *aksnodeconfigv1.Configuration
		noGpu         bool
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "Containerd v2 default config",
			args: args{
				aksnodeconfig: &aksnodeconfigv1.Configuration{
					ContainerdConfig: &aksnodeconfigv1.ContainerdConfig{
						ContainerdVersion: "2.0.0",
					},
				},
			},
			want: base64.StdEncoding.EncodeToString([]byte(`version = 2
oom_score = -999
[plugins."io.containerd.cri.v1.images"]
  [plugins."io.containerd.cri.v1.images".pinned_images]
    sandbox = ""
  [plugins."io.containerd.cri.v1.images".registry.headers]
    X-Meta-Source-Client = ["azure/aks"]
[plugins."io.containerd.cri.v1.runtime".containerd]
    default_runtime_name = "runc"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.runc]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.runc.options]
      BinaryName = "/usr/bin/runc"
      SystemdCgroup = true
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.untrusted]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.untrusted.options]
      BinaryName = "/usr/bin/runc"
[metrics]
  address = "0.0.0.0:10257"
`)),
		},
		{
			name: "Containerd v2 with GPU",
			args: args{
				aksnodeconfig: &aksnodeconfigv1.Configuration{
					NeedsCgroupv2: new(true),
					ContainerdConfig: &aksnodeconfigv1.ContainerdConfig{
						ContainerdVersion: "2.0.1",
					},
					GpuConfig: &aksnodeconfigv1.GpuConfig{
						EnableNvidia: new(true),
					},
				},
				noGpu: false,
			},
			want: base64.StdEncoding.EncodeToString([]byte(`version = 2
oom_score = -999
[plugins."io.containerd.cri.v1.images"]
  [plugins."io.containerd.cri.v1.images".pinned_images]
    sandbox = ""
  [plugins."io.containerd.cri.v1.images".registry.headers]
    X-Meta-Source-Client = ["azure/aks"]
[plugins."io.containerd.cri.v1.runtime".containerd]
    default_runtime_name = "nvidia-container-runtime"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.nvidia-container-runtime]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.nvidia-container-runtime.options]
      BinaryName = "/usr/bin/nvidia-container-runtime"
      SystemdCgroup = true
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.untrusted]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.untrusted.options]
      BinaryName = "/usr/bin/nvidia-container-runtime"
[metrics]
  address = "0.0.0.0:10257"
`)),
		},
		{
			name: "Containerd v2 no GPU template",
			args: args{
				aksnodeconfig: &aksnodeconfigv1.Configuration{
					ContainerdConfig: &aksnodeconfigv1.ContainerdConfig{
						ContainerdVersion: "2.0.0",
					},
					GpuConfig: &aksnodeconfigv1.GpuConfig{
						EnableNvidia: new(true),
					},
				},
				noGpu: true,
			},
			want: base64.StdEncoding.EncodeToString([]byte(`version = 2
oom_score = -999
[plugins."io.containerd.cri.v1.images"]
  [plugins."io.containerd.cri.v1.images".pinned_images]
    sandbox = ""
  [plugins."io.containerd.cri.v1.images".registry.headers]
    X-Meta-Source-Client = ["azure/aks"]
[plugins."io.containerd.cri.v1.runtime".containerd]
    default_runtime_name = "runc"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.runc]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.runc.options]
      BinaryName = "/usr/bin/runc"
      SystemdCgroup = true
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.untrusted]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.untrusted.options]
      BinaryName = "/usr/bin/runc"
[metrics]
  address = "0.0.0.0:10257"
`)),
		},
		{
			name: "Containerd v1 still uses old templates",
			args: args{
				aksnodeconfig: &aksnodeconfigv1.Configuration{
					NeedsCgroupv2: new(true),
					ContainerdConfig: &aksnodeconfigv1.ContainerdConfig{
						ContainerdVersion: "1.7.22",
					},
				},
			},
			want: base64.StdEncoding.EncodeToString([]byte(`version = 2
oom_score = -999
[plugins."io.containerd.grpc.v1.cri"]
  sandbox_image = ""
  enable_cdi = true
  [plugins."io.containerd.grpc.v1.cri".containerd]
    default_runtime_name = "runc"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options]
      BinaryName = "/usr/bin/runc"
      SystemdCgroup = true
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.untrusted]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.untrusted.options]
      BinaryName = "/usr/bin/runc"
  [plugins."io.containerd.grpc.v1.cri".registry.headers]
    X-Meta-Source-Client = ["azure/aks"]
[metrics]
  address = "0.0.0.0:10257"
`)),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			containerdVersion := tt.args.aksnodeconfig.GetContainerdConfig().GetContainerdVersion()
			var got string
			if tt.args.noGpu {
				got = getNoGPUContainerdConfigBase64(tt.args.aksnodeconfig, containerdVersion)
			} else {
				got = getContainerdConfigBase64(tt.args.aksnodeconfig, containerdVersion)
			}
			if got != tt.want {
				t.Errorf("getContainerdConfig() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestACLArtifactStreamingContainerdConfig(t *testing.T) {
	tests := []struct {
		name              string
		containerdVersion string
		noGPU             bool
	}{
		{name: "containerd v1", containerdVersion: "1.7.22"},
		{name: "containerd v1 no GPU", containerdVersion: "1.7.22", noGPU: true},
		{name: "containerd v2", containerdVersion: "2.0.0"},
		{name: "containerd v2 no GPU", containerdVersion: "2.0.0", noGPU: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config, err := containerdConfigFromAKSNodeConfig(&aksnodeconfigv1.Configuration{
				EnableArtifactStreaming: true,
			}, tt.noGPU, tt.containerdVersion)
			if err != nil {
				t.Fatalf("containerdConfigFromAKSNodeConfig() error = %v", err)
			}

			if count := strings.Count(config, `snapshotter = "overlaybd"`); count != 1 {
				t.Errorf("expected exactly one overlaybd snapshotter, got %d in:\n%s", count, config)
			}
			for _, expected := range []string{
				`disable_snapshot_annotations = false`,
				`[proxy_plugins.overlaybd]`,
				`type = "snapshot"`,
				`address = "/run/overlaybd-snapshotter/overlaybd.sock"`,
			} {
				if !strings.Contains(config, expected) {
					t.Errorf("expected rendered config to contain %q:\n%s", expected, config)
				}
			}
		})
	}
}

func Test_getKubenetTemplate(t *testing.T) {
	tests := []struct {
		name string
		want string
	}{
		{
			name: "Kubenet template",
			want: base64.StdEncoding.EncodeToString([]byte(`{
	"cniVersion": "0.3.1",
	"name": "kubenet",
	"plugins": [{
		"type": "bridge",
		"bridge": "cbr0",
		"mtu": 1500,
		"addIf": "eth0",
		"isGateway": true,
		"ipMasq": false,
		"promiscMode": true,
		"hairpinMode": false,
		"ipam": {
			"type": "host-local",
			"ranges": [{{range $i, $range := .PodCIDRRanges}}{{if $i}}, {{end}}[{"subnet": "{{$range}}"}]{{end}}],
			"routes": [{{range $i, $route := .Routes}}{{if $i}}, {{end}}{"dst": "{{$route}}"}{{end}}]
		}
	},
	{
		"type": "portmap",
		"capabilities": {"portMappings": true},
		"externalSetMarkChain": "KUBE-MARK-MASQ"
	}]
}
`)),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getKubenetTemplate(); got != tt.want {
				t.Errorf("getKubenetTemplate() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getAzureEnvironmentFilepath(t *testing.T) {
	type args struct {
		v *aksnodeconfigv1.Configuration
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "Nil CustomCloudConfig",
			args: args{
				v: &aksnodeconfigv1.Configuration{},
			},
			want: "",
		},
		{
			name: "Empty AzureEnvironmentFilepath",
			args: args{
				v: &aksnodeconfigv1.Configuration{
					CustomCloudConfig: &aksnodeconfigv1.CustomCloudConfig{},
				},
			},
			want: "",
		},
		{
			name: "AzureEnvironmentFilepath when it is AKSCustomCloud",
			args: args{
				v: &aksnodeconfigv1.Configuration{
					CustomCloudConfig: &aksnodeconfigv1.CustomCloudConfig{
						CustomCloudEnvName: helpers.AksCustomCloudName,
					},
				},
			},
			want: "/etc/kubernetes/akscustom.json",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getAzureEnvironmentFilepath(tt.args.v); got != tt.want {
				t.Errorf("getAzureEnvironmentFilepath() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getEnsureNoDupePromiscuousBridge(t *testing.T) {
	type args struct {
		nc *aksnodeconfigv1.NetworkConfig
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{
			name: "NetworkConfig with no promiscuous bridge",
			args: args{
				nc: &aksnodeconfigv1.NetworkConfig{
					NetworkPlugin: aksnodeconfigv1.NetworkPlugin_NETWORK_PLUGIN_AZURE,
					NetworkPolicy: aksnodeconfigv1.NetworkPolicy_NETWORK_POLICY_AZURE,
				},
			},
			want: false,
		},
		{
			name: "NetworkConfig with promiscuous bridge",
			args: args{
				nc: &aksnodeconfigv1.NetworkConfig{
					NetworkPlugin: aksnodeconfigv1.NetworkPlugin_NETWORK_PLUGIN_KUBENET,
					NetworkPolicy: aksnodeconfigv1.NetworkPolicy_NETWORK_POLICY_AZURE,
				},
			},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getEnsureNoDupePromiscuousBridge(tt.args.nc); got != tt.want {
				t.Errorf("getEnsureNoDupePromiscuousBridge() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getHasSearchDomain(t *testing.T) {
	type args struct {
		csd *aksnodeconfigv1.CustomSearchDomainConfig
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{
			name: "CustomSearchDomain with empty search domain should return false",
			args: args{
				csd: &aksnodeconfigv1.CustomSearchDomainConfig{},
			},
			want: false,
		},
		{
			name: "CustomSearchDomain with empty search domain user should return false",
			args: args{
				csd: &aksnodeconfigv1.CustomSearchDomainConfig{
					DomainName:    "fakedomain.com",
					RealmPassword: "fakepassword",
				},
			},
			want: false,
		},
		{
			name: "CustomSearchDomain with search domain, user and password should return true",
			args: args{
				csd: &aksnodeconfigv1.CustomSearchDomainConfig{
					DomainName:    "fakedomain.com",
					RealmUser:     "fakeuser",
					RealmPassword: "fakepassword",
				},
			},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getHasSearchDomain(tt.args.csd); got != tt.want {
				t.Errorf("getHasSearchDomain() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getCustomCACertsStatus(t *testing.T) {
	type args struct {
		customCACerts []string
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{
			name: "Empty customCACerts",
			args: args{
				customCACerts: []string{},
			},
			want: false,
		},
		{
			name: "Non-empty customCACerts",
			args: args{
				customCACerts: []string{"cert1", "cert2"},
			},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getCustomCACertsStatus(tt.args.customCACerts); got != tt.want {
				t.Errorf("getCustomCACertsStatus() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getStringifiedStringArray(t *testing.T) {
	type args struct {
		arr       []string
		delimiter string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "Empty array input should return empty string",
			args: args{
				arr:       []string{},
				delimiter: ",",
			},
			want: "",
		},
		{
			name: "Single element array input should return the element without delimiter",
			args: args{
				arr:       []string{"element1"},
				delimiter: ",",
			},
			want: "element1",
		},
		{
			name: "Multiple element array input should return the elements separated by delimiter",
			args: args{
				arr:       []string{"element1", "element2", "element3"},
				delimiter: ",",
			},
			want: "element1,element2,element3",
		},
		{
			name: "Multiple element array input with space delimiter should return the elements separated by space",
			args: args{
				arr:       []string{"element1", "element2", "element3"},
				delimiter: " ",
			},
			want: "element1 element2 element3",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getStringifiedStringArray(tt.args.arr, tt.args.delimiter); got != tt.want {
				t.Errorf("getStringifiedStringArray() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_deref(t *testing.T) {
	type args struct {
		p *any
	}
	var s any = "test"
	var i any = 123
	var b any = true
	tests := []struct {
		name string
		args args
		want any
	}{
		{
			name: "Dereference nil pointer should not panic and should return interface{}(nil)",
			args: args{
				p: nil,
			},
			want: any(nil),
		},
		{
			name: "Dereference pointer to string should return the string",
			args: args{
				p: &s,
			},
			want: "test",
		},
		{
			name: "Dereference pointer to int should return the int",
			args: args{
				p: &i,
			},
			want: 123,
		},
		{
			name: "Dereference pointer to bool should return the bool",
			args: args{
				p: &b,
			},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := deref(tt.args.p); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("deref() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsKubernetesVersionGe(t *testing.T) {
	type args struct {
		actualVersion string
		version       string
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{
			name: "1.24.5 is greater than or equal to 1.24.5",
			args: args{
				actualVersion: "1.24.5",
				version:       "1.24.5",
			},
			want: true,
		},
		{
			name: "1.23.5 is greater than or equal to 1.23.4",
			args: args{
				actualVersion: "1.23.5",
				version:       "1.23.4",
			},
			want: true,
		},
		{
			name: "1.23.5 is not greater than or equal to 1.24.4",
			args: args{
				actualVersion: "1.23.5",
				version:       "1.24.4",
			},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsKubernetesVersionGe(tt.args.actualVersion, tt.args.version); got != tt.want {
				t.Errorf("IsKubernetesVersionGe() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getPortRangeEndValue(t *testing.T) {
	type args struct {
		portRange string
	}
	tests := []struct {
		name string
		args args
		want int
	}{
		{
			name: "empty string",
			args: args{
				portRange: "",
			},
			want: -1,
		},
		{
			name: "Port range with single port",
			args: args{
				portRange: "80",
			},
			want: -1,
		},
		{
			name: "Port range with valid start and end port",
			args: args{
				portRange: "80 90",
			},
			want: 90,
		},
		{
			name: "Port range with start and end port separated by - (invalid delimiter)",
			args: args{
				portRange: "80-90",
			},
			want: -1,
		},
		{
			name: "Port range with 3 ports (invalid)",
			args: args{
				portRange: "80 90 100",
			},
			want: -1,
		},
		{
			name: "start value is larger than end value (invalid)",
			args: args{
				portRange: "110 90",
			},
			want: -1,
		},
		{
			name: "start value is equal to end value (invalid)",
			args: args{
				portRange: "80 80",
			},
			want: -1,
		},
		{
			name: "either value is not a number (invalid)",
			args: args{
				portRange: "80 abc",
			},
			want: -1,
		},
		{
			name: "either value is smaller than 0 (invalid)",
			args: args{
				portRange: "-1 80",
			},
			want: -1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getPortRangeEndValue(tt.args.portRange); got != tt.want {
				t.Errorf("getPortRangeEndValue() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getShouldConfigureHTTPProxy(t *testing.T) {
	type args struct {
		httpProxyConfig *aksnodeconfigv1.HttpProxyConfig
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{
			name: "Nil HTTPProxyConfig",
			args: args{},
			want: false,
		},
		{
			name: "Empty HTTPProxyConfig",
			args: args{
				httpProxyConfig: &aksnodeconfigv1.HttpProxyConfig{},
			},
			want: false,
		},
		{
			name: "HTTPProxyConfig with empty HttpProxy and valid HttpsProxy",
			args: args{
				httpProxyConfig: &aksnodeconfigv1.HttpProxyConfig{
					HttpProxy:  "",
					HttpsProxy: "https://fakeproxy.com:8080",
				},
			},
			want: true,
		},
		{
			name: "HTTPProxyConfig with valid HttpProxy and empty HttpsProxy",
			args: args{
				httpProxyConfig: &aksnodeconfigv1.HttpProxyConfig{
					HttpProxy:  "http://fakeproxy.com:8080",
					HttpsProxy: "",
				},
			},
			want: true,
		},
		{
			name: "HTTPProxyConfig with empty HttpProxy and empty HttpsProxy",
			args: args{
				httpProxyConfig: &aksnodeconfigv1.HttpProxyConfig{
					HttpProxy:      "",
					HttpsProxy:     "",
					NoProxyEntries: []string{"fakesite1.com", "fakesite2.com"},
				},
			},
			want: false,
		},
		{
			name: "HTTPProxyConfig with valid HttpProxy",
			args: args{
				httpProxyConfig: &aksnodeconfigv1.HttpProxyConfig{
					HttpProxy: "http://fakeproxy.com:8080",
				},
			},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getShouldConfigureHTTPProxy(tt.args.httpProxyConfig); got != tt.want {
				t.Errorf("getShouldConfigureHTTPProxy() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getProxyVariables(t *testing.T) {
	const expectedProxyVars = `if [ -n "${HTTP_PROXY_URLS}" ]; then export HTTP_PROXY="${HTTP_PROXY_URLS}" http_proxy="${HTTP_PROXY_URLS}"; fi; ` +
		`if [ -n "${HTTPS_PROXY_URLS}" ]; then export HTTPS_PROXY="${HTTPS_PROXY_URLS}" https_proxy="${HTTPS_PROXY_URLS}"; fi; ` +
		`if [ -n "${NO_PROXY_URLS}" ]; then export NO_PROXY="${NO_PROXY_URLS}" no_proxy="${NO_PROXY_URLS}"; fi`

	t.Run("empty config has no compatibility payload", func(t *testing.T) {
		if got := getProxyVariables(nil); got != "" {
			t.Errorf("getProxyVariables() = %q, want empty string", got)
		}
		if got := getProxyVariables(&aksnodeconfigv1.HttpProxyConfig{}); got != "" {
			t.Errorf("getProxyVariables() = %q, want empty string", got)
		}
	})

	t.Run("exports uppercase and lowercase proxy variables", func(t *testing.T) {
		got := getProxyVariables(&aksnodeconfigv1.HttpProxyConfig{
			HttpProxy:      "http://proxy.example.com:8080",
			HttpsProxy:     "https://proxy.example.com:8443",
			NoProxyEntries: []string{"127.0.0.1", "localhost", ".svc"},
		})

		if got != expectedProxyVars {
			t.Errorf("getProxyVariables() = %q, want %q", got, expectedProxyVars)
		}
		for _, proxyVar := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy"} {
			if !strings.Contains(got, proxyVar) {
				t.Errorf("getProxyVariables() missing %s in %q", proxyVar, got)
			}
		}
	})

	t.Run("does not embed customer controlled shell content", func(t *testing.T) {
		httpProxy := `http://user:p'ass"word/$(touch http-injected);` + "`touch http-injected`" + `/*?[x]\value`
		httpsProxy := `https://proxy.example/$(touch https-injected)`
		noProxyEntry := `$(touch no-proxy-injected)`
		got := getProxyVariables(&aksnodeconfigv1.HttpProxyConfig{
			HttpProxy:      httpProxy,
			HttpsProxy:     httpsProxy,
			NoProxyEntries: []string{"localhost", noProxyEntry, ".svc"},
		})

		for _, unsafeValue := range []string{httpProxy, httpsProxy, noProxyEntry} {
			if strings.Contains(got, unsafeValue) {
				t.Errorf("getProxyVariables() embedded unsafe value %q in %q", unsafeValue, got)
			}
		}
	})
}

func Test_getShouldConfigureHTTPProxyCA(t *testing.T) {
	type args struct {
		httpProxyConfig *aksnodeconfigv1.HttpProxyConfig
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{
			name: "Nil HTTPProxyConfig",
			args: args{},
			want: false,
		},
		{
			name: "Empty HTTPProxyConfig",
			args: args{
				httpProxyConfig: &aksnodeconfigv1.HttpProxyConfig{},
			},
			want: false,
		},
		{
			name: "HTTPProxyConfig with empty CA",
			args: args{
				httpProxyConfig: &aksnodeconfigv1.HttpProxyConfig{
					HttpProxy:      "http://fakeproxy.com:8080",
					ProxyTrustedCa: "",
				},
			},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getShouldConfigureHTTPProxyCA(tt.args.httpProxyConfig); got != tt.want {
				t.Errorf("getShouldConfigureHTTPProxyCA() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGetTargetEnvironment(t *testing.T) {
	type args struct {
		v *aksnodeconfigv1.Configuration
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "Nil CustomCloudConfig",
			args: args{},
			want: helpers.DefaultCloudName,
		},
		{
			name: "Empty CustomCloudConfig",
			args: args{
				v: &aksnodeconfigv1.Configuration{
					CustomCloudConfig: &aksnodeconfigv1.CustomCloudConfig{},
				},
			},
			want: helpers.DefaultCloudName,
		},
		{
			name: "CustomCloudConfig with empty TargetEnvironment",
			args: args{
				v: &aksnodeconfigv1.Configuration{
					CustomCloudConfig: &aksnodeconfigv1.CustomCloudConfig{},
				},
			},
			want: helpers.DefaultCloudName,
		},
		{
			name: "CustomCloudConfig with TargetEnvironment",
			args: args{
				v: &aksnodeconfigv1.Configuration{
					CustomCloudConfig: &aksnodeconfigv1.CustomCloudConfig{
						CustomCloudEnvName: helpers.AksCustomCloudName,
					},
				},
			},
			want: helpers.AksCustomCloudName,
		},
		{
			name: "China location cluster config",
			args: args{
				v: &aksnodeconfigv1.Configuration{
					CustomCloudConfig: &aksnodeconfigv1.CustomCloudConfig{},
					ClusterConfig: &aksnodeconfigv1.ClusterConfig{
						Location: "china",
					},
				},
			},
			want: helpers.AzureChinaCloud,
		},
		{
			name: "Germany location cluster config",
			args: args{
				v: &aksnodeconfigv1.Configuration{
					CustomCloudConfig: &aksnodeconfigv1.CustomCloudConfig{},
					ClusterConfig: &aksnodeconfigv1.ClusterConfig{
						Location: "germanynortheast",
					},
				},
			},
			want: helpers.AzureGermanCloud,
		},
		{
			name: "usgov location cluster config",
			args: args{
				v: &aksnodeconfigv1.Configuration{
					CustomCloudConfig: &aksnodeconfigv1.CustomCloudConfig{},
					ClusterConfig: &aksnodeconfigv1.ClusterConfig{
						Location: "usdod",
					},
				},
			},
			want: helpers.AzureUSGovernmentCloud,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := GetTargetEnvironment(tt.args.v); got != tt.want {
				t.Errorf("GetTargetEnvironment() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getTargetCloud(t *testing.T) {
	type args struct {
		v *aksnodeconfigv1.Configuration
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "Nil CustomCloudConfig",
			args: args{},
			want: helpers.DefaultCloudName,
		},
		{
			name: "Empty CustomCloudConfig",
			args: args{
				v: &aksnodeconfigv1.Configuration{
					CustomCloudConfig: &aksnodeconfigv1.CustomCloudConfig{},
				},
			},
			want: helpers.DefaultCloudName,
		},
		{
			name: "CustomCloudConfig with TargetEnvironment",
			args: args{
				v: &aksnodeconfigv1.Configuration{
					CustomCloudConfig: &aksnodeconfigv1.CustomCloudConfig{
						CustomCloudEnvName: helpers.AksCustomCloudName,
					},
				},
			},
			want: helpers.AzureStackCloud,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getTargetCloud(tt.args.v); got != tt.want {
				t.Errorf("getTargetCloud() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getArmResourceEndpoint(t *testing.T) {
	tests := []struct {
		name string
		v    *aksnodeconfigv1.Configuration
		want string
	}{
		{
			name: "Empty config returns public cloud default",
			v:    &aksnodeconfigv1.Configuration{},
			want: "https://management.azure.com/",
		},
		{
			name: "Public cloud location returns public cloud default",
			v: &aksnodeconfigv1.Configuration{
				ClusterConfig: &aksnodeconfigv1.ClusterConfig{Location: "eastus"},
			},
			want: "https://management.azure.com/",
		},
		{
			name: "China cloud by location returns Mooncake endpoint",
			v: &aksnodeconfigv1.Configuration{
				ClusterConfig: &aksnodeconfigv1.ClusterConfig{Location: "chinaeast2"},
			},
			want: "https://management.chinacloudapi.cn/",
		},
		{
			name: "US Gov by location returns Fairfax endpoint",
			v: &aksnodeconfigv1.Configuration{
				ClusterConfig: &aksnodeconfigv1.ClusterConfig{Location: "usgovvirginia"},
			},
			want: "https://management.usgovcloudapi.net/",
		},
		{
			name: "Legacy Germany uses the public ARM token resource",
			v: &aksnodeconfigv1.Configuration{
				ClusterConfig: &aksnodeconfigv1.ClusterConfig{Location: "germanycentral"},
			},
			want: "https://management.azure.com/",
		},
		{
			name: "AKS custom cloud with resourceManagerEndpoint in CustomEnvJsonContent",
			v: &aksnodeconfigv1.Configuration{
				CustomCloudConfig: &aksnodeconfigv1.CustomCloudConfig{
					CustomCloudEnvName:   helpers.AksCustomCloudName,
					CustomEnvJsonContent: `{"resourceManagerEndpoint":"https://management.azure.microsoft.fakecustomcloud/"}`,
				},
			},
			want: "https://management.azure.microsoft.fakecustomcloud/",
		},
		{
			name: "AKS custom cloud with empty CustomEnvJsonContent returns empty",
			v: &aksnodeconfigv1.Configuration{
				CustomCloudConfig: &aksnodeconfigv1.CustomCloudConfig{
					CustomCloudEnvName: helpers.AksCustomCloudName,
				},
			},
			want: "",
		},
		{
			name: "AKS custom cloud with malformed JSON returns empty",
			v: &aksnodeconfigv1.Configuration{
				CustomCloudConfig: &aksnodeconfigv1.CustomCloudConfig{
					CustomCloudEnvName:   helpers.AksCustomCloudName,
					CustomEnvJsonContent: `{not-json`,
				},
			},
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getArmResourceEndpoint(tt.v); got != tt.want {
				t.Errorf("getArmResourceEndpoint() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getLinuxAdminUsername(t *testing.T) {
	type args struct {
		username string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "Empty username",
			args: args{
				username: "",
			},
			want: helpers.DefaultLinuxUser,
		},
		{
			name: "Non-empty username",
			args: args{
				username: "testuser",
			},
			want: "testuser",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getLinuxAdminUsername(tt.args.username); got != tt.want {
				t.Errorf("getLinuxAdminUsername() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getIsSgxEnabledSKU(t *testing.T) {
	type args struct {
		vmSize string
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{
			name: "Empty vmSize",
			args: args{
				vmSize: "",
			},
			want: false,
		},
		{
			name: "Standard_D2s_v3",
			args: args{
				vmSize: "Standard_D2s_v3",
			},
			want: false,
		},
		{
			name: helpers.VMSizeStandardDc2s,
			args: args{
				vmSize: helpers.VMSizeStandardDc2s,
			},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getIsSgxEnabledSKU(tt.args.vmSize); got != tt.want {
				t.Errorf("getIsSgxEnabledSKU() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getKubeletConfigFileContent(t *testing.T) {
	type args struct {
		kubeletConfig *aksnodeconfigv1.KubeletConfig
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "Default KubeletConfig",
			args: args{
				kubeletConfig: &aksnodeconfigv1.KubeletConfig{
					KubeletConfigFileConfig: &aksnodeconfigv1.KubeletConfigFileConfig{
						Kind:              "KubeletConfiguration",
						ApiVersion:        "kubelet.config.k8s.io/v1beta1",
						StaticPodPath:     "/etc/kubernetes/manifests",
						Address:           "0.0.0.0",
						ReadOnlyPort:      10255,
						TlsCertFile:       "/etc/kubernetes/certs/kubeletserver.crt",
						TlsPrivateKeyFile: "/etc/kubernetes/certs/kubeletserver.key",
						TlsCipherSuites: []string{
							"TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256",
							"TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256",
							"TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305",
							"TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384",
							"TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305",
							"TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384",
							"TLS_RSA_WITH_AES_256_GCM_SHA384",
							"TLS_RSA_WITH_AES_128_GCM_SHA256",
						},
						RotateCertificates: true,
						ServerTlsBootstrap: true,
						Authentication: &aksnodeconfigv1.KubeletAuthentication{
							X509: &aksnodeconfigv1.KubeletX509Authentication{
								ClientCaFile: "/etc/kubernetes/certs/ca.crt",
							},
							Webhook: &aksnodeconfigv1.KubeletWebhookAuthentication{
								Enabled: true,
							},
						},
						Authorization: &aksnodeconfigv1.KubeletAuthorization{
							Mode: "Webhook",
						},
						EventRecordQps: new(int32(0)),
						ClusterDomain:  "cluster.local",
						ClusterDns: []string{
							"10.0.0.10",
						},
						NodeStatusUpdateFrequency:   "10s",
						ImageGcHighThresholdPercent: new(int32(90)),
						ImageGcLowThresholdPercent:  new(int32(70)),
						CgroupsPerQos:               new(true),
						CpuManagerPolicy:            "static",
						TopologyManagerPolicy:       "best-effort",
						MaxPods:                     new(int32(110)),
						PodPidsLimit:                new(int32(12345)),
						ResolvConf:                  "/etc/resolv.conf",
						CpuCfsQuota:                 new(false),
						CpuCfsQuotaPeriod:           "200ms",
						EvictionHard: map[string]string{
							"memory.available":  "750Mi",
							"nodefs.available":  "10%",
							"nodefs.inodesFree": "5%",
						},
						ProtectKernelDefaults: true,
						FeatureGates: map[string]bool{
							"CustomCPUCFSQuotaPeriod":        true,
							"RotateKubeletServerCertificate": true,
							"DynamicKubeletConfig":           false,
						},
						FailSwapOn:           new(false),
						ContainerLogMaxSize:  "1000M",
						ContainerLogMaxFiles: new(int32(99)),
						SystemReserved: map[string]string{
							"cpu":    "2",
							"memory": "1Gi",
						},
						KubeReserved: map[string]string{
							"cpu":    "100m",
							"memory": "1638Mi",
						},
						EnforceNodeAllocatable: []string{
							"pods",
						},
						AllowedUnsafeSysctls: []string{
							"kernel.msg*",
							"net.ipv4.route.min_pmtu",
						},
						SeccompDefault: true,
					},
				},
			},
			want: expectedKubeletJSON,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getKubeletConfigFileContent(tt.args.kubeletConfig); got != tt.want {
				// Normalize JSON strings to avoid any formatting differences such as space, indent, line breaking
				var gotJSON, wantJSON map[string]any
				if err := json.Unmarshal([]byte(got), &gotJSON); err != nil {
					t.Fatalf("Failed to unmarshal generated JSON: %v", err)
				}
				if err := json.Unmarshal([]byte(tt.want), &wantJSON); err != nil {
					t.Fatalf("Failed to unmarshal expected JSON: %v", err)
				}
				if diff := cmp.Diff(wantJSON, gotJSON); diff != "" {
					t.Errorf("Generated JSON does not match expected JSON (-want +got):\n%s", diff)
					t.Errorf("Generated config file: %s", got)
					t.Errorf("Expected config file: %s", tt.want)
				}
			}
		})
	}
}

func Test_getKubeletFlags(t *testing.T) {
	type args struct {
		kubeletConfig *aksnodeconfigv1.KubeletConfig
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "Default KubeletFlags",
			args: args{
				kubeletConfig: &aksnodeconfigv1.KubeletConfig{
					KubeletFlags: map[string]string{
						"--address":                      "0.0.0.0",
						"--pod-manifest-path":            "/etc/kubernetes/manifests",
						"--cluster-domain":               "cluster.local",
						"--cluster-dns":                  "10.0.0.10",
						"--cgroups-per-qos":              "true",
						"--tls-cert-file":                "/etc/kubernetes/certs/kubeletserver.crt",
						"--tls-private-key-file":         "/etc/kubernetes/certs/kubeletserver.key",
						"--tls-cipher-suites":            "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305,TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305,TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,TLS_RSA_WITH_AES_256_GCM_SHA384,TLS_RSA_WITH_AES_128_GCM_SHA256",
						"--max-pods":                     "110",
						"--node-status-update-frequency": "10s",
						"--image-gc-high-threshold":      "85",
						"--image-gc-low-threshold":       "80",
						"--event-qps":                    "0",
						"--pod-max-pids":                 "-1",
						"--enforce-node-allocatable":     "pods",
						"--rotate-certificates":          "true",
						"--rotate-server-certificates":   "true",
						"--read-only-port":               "10255",
						"--protect-kernel-defaults":      "true",
						"--resolv-conf":                  "/etc/resolv.conf",
						"--anonymous-auth":               "false",
						"--client-ca-file":               "/etc/kubernetes/certs/ca.crt",
						"--authentication-token-webhook": "true",
						"--authorization-mode":           "Webhook",
						"--eviction-hard":                "memory.available<750Mi,nodefs.available<10%,nodefs.inodesFree<5%",
						"--feature-gates":                "RotateKubeletServerCertificate=true,DynamicKubeletConfig=false", // what if you turn off dynamic kubelet using dynamic kubelet?
						"--system-reserved":              "cpu=2,memory=1Gi",
						"--kube-reserved":                "cpu=100m,memory=1638Mi",
					},
				},
			},
			want: expectedKubeletConfigFlags,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getKubeletFlags(tt.args.kubeletConfig); got != tt.want {
				t.Errorf("getKubeletFlags() = %v, want %v", got, tt.want)
			}
		})
	}
}

const expectedlocalDNSCorefile = `# ***********************************************************************************
# WARNING: Changes to this file will be overwritten and not persisted.
# ***********************************************************************************
# whoami (used for health check of DNS)
health-check.localdns.local:53 {
    bind 169.254.10.10 169.254.10.11
    reload
    whoami
}
# VnetDNS overrides apply to DNS traffic from pods with dnsPolicy:default or kubelet (referred to as VnetDNS traffic).
.:53 {
    log
    bind 169.254.10.10
    # Check /etc/localdns/hosts first for critical AKS FQDNs (mcr.microsoft.com, packages.aks.azure.com, etc.)
    hosts /etc/localdns/hosts {
        ttl 5
        reload 5s
        fallthrough
    }
    forward . 168.63.129.16 {
        prefer_udp
        policy sequential
        max_concurrent 1000
    }
    ready 169.254.10.10:8181
    cache 3600 {
        success 9984
        denial 9984
        serve_stale 3600s immediate
        servfail 0
    }
    loadbalance
    loop
    nsid localdns
    prometheus :9253
    template ANY ANY internal.cloudapp.net {
        match "^(?:[^.]+\.){4,}internal\.cloudapp\.net\.$"
        rcode NXDOMAIN
        fallthrough
    }
    template ANY ANY reddog.microsoft.com {
        rcode NXDOMAIN
    }
}
cluster.local:53 {
    errors
    bind 169.254.10.10
    forward . 10.0.0.10 {
        force_tcp
        policy sequential
        max_concurrent 1000
    }
    ready 169.254.10.10:8181
    cache 3600 {
        success 9984
        denial 9984
        servfail 0
    }
    loadbalance
    loop
    nsid localdns
    prometheus :9253
}
testdomain456.com:53 {
    log
    bind 169.254.10.10
    forward . 10.0.0.10 {
        prefer_udp
        policy sequential
        max_concurrent 1000
    }
    ready 169.254.10.10:8181
    cache 3600 {
        success 9984
        denial 9984
        serve_stale 3600s verify
        servfail 0
    }
    loadbalance
    loop
    nsid localdns
    prometheus :9253
}
# KubeDNS overrides apply to DNS traffic from pods with dnsPolicy:ClusterFirst (referred to as KubeDNS traffic).
.:53 {
    errors
    bind 169.254.10.11
    # Check /etc/localdns/hosts first for critical AKS FQDNs (mcr.microsoft.com, packages.aks.azure.com, etc.)
    hosts /etc/localdns/hosts {
        ttl 5
        reload 5s
        fallthrough
    }
    forward . 10.0.0.10 {
        prefer_udp
        policy sequential
        max_concurrent 2000
    }
    ready 169.254.10.11:8181
    cache 3600 {
        success 9984
        denial 9984
        serve_stale 72000s verify
        servfail 0
    }
    loadbalance
    loop
    nsid localdns-pod
    prometheus :9253
    template ANY ANY internal.cloudapp.net {
        match "^(?:[^.]+\.){4,}internal\.cloudapp\.net\.$"
        rcode NXDOMAIN
        fallthrough
    }
    template ANY ANY reddog.microsoft.com {
        rcode NXDOMAIN
    }
}`

// normalizeCorefileString normalizes a corefile string for comparison by collapsing
// blank lines and whitespace runs.
func normalizeCorefileString(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimSpace(s)
	s = regexp.MustCompile(`\n\s*\n+`).ReplaceAllString(s, "\n")
	s = regexp.MustCompile(`[ \t]+`).ReplaceAllString(s, " ")
	return s
}

// assertCorefileBase64Contains decodes a base64 corefile and checks it contains (or does not contain) the expected substrings.
func assertCorefileBase64Contains(t *testing.T, got, wantContains, wantNotContains string) {
	t.Helper()
	if wantContains == "" && wantNotContains == "" {
		if got != "" {
			t.Errorf("expected empty string, got %q", got)
		}
		return
	}
	if wantContains != "" {
		decoded, err := base64.StdEncoding.DecodeString(got)
		if err != nil {
			t.Fatalf("failed to decode base64: %v", err)
		}
		if !strings.Contains(normalizeCorefileString(string(decoded)), normalizeCorefileString(wantContains)) {
			t.Errorf("expected decoded corefile to contain %q, got:\n%s", wantContains, string(decoded))
		}
	}
	if wantNotContains != "" {
		decoded, err := base64.StdEncoding.DecodeString(got)
		if err != nil {
			t.Fatalf("failed to decode base64: %v", err)
		}
		if strings.Contains(string(decoded), wantNotContains) {
			t.Errorf("expected decoded corefile NOT to contain %q, got:\n%s", wantNotContains, string(decoded))
		}
	}
}

func Test_getLocalDNSCorefileBase64(t *testing.T) {
	type args struct {
		aksnodeconfig      *aksnodeconfigv1.Configuration
		includeHostsPlugin bool
	}
	tests := []struct {
		name            string
		args            args
		wantContains    string
		wantNotContains string
	}{
		{
			name: "aksnodeconfig is nil, should return empty string",
			args: args{
				aksnodeconfig:      nil,
				includeHostsPlugin: true,
			},
			wantContains: "",
		},
		{
			name: "LocalDNSProfile is nil, should return empty string",
			args: args{
				aksnodeconfig:      &aksnodeconfigv1.Configuration{},
				includeHostsPlugin: true,
			},
			wantContains: "",
		},
		{
			name: "EnableLocalDNS state is false, should return empty string",
			args: args{
				aksnodeconfig: &aksnodeconfigv1.Configuration{
					LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
						EnableLocalDns: false,
					},
				},
				includeHostsPlugin: true,
			},
			wantContains: "",
		},
		{
			name: "enabled LocalDNS with nil overrides still enables reload",
			args: args{
				aksnodeconfig: &aksnodeconfigv1.Configuration{
					LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{EnableLocalDns: true},
				},
			},
			wantContains: "health-check.localdns.local:53 {\n    bind 169.254.10.10 169.254.10.11\n    reload\n    whoami\n}",
		},
		{
			name: "enabled LocalDNS with empty overrides still enables reload",
			args: args{
				aksnodeconfig: &aksnodeconfigv1.Configuration{
					LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
						EnableLocalDns:   true,
						VnetDnsOverrides: map[string]*aksnodeconfigv1.LocalDnsOverrides{},
						KubeDnsOverrides: map[string]*aksnodeconfigv1.LocalDnsOverrides{},
					},
				},
				includeHostsPlugin: true,
			},
			wantContains: "health-check.localdns.local:53 {\n    bind 169.254.10.10 169.254.10.11\n    reload\n    whoami\n}",
		},
		{
			name: "LocalDNSProfile enabled returns base64 string with hosts plugin",
			args: args{
				aksnodeconfig: &aksnodeconfigv1.Configuration{
					LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
						EnableLocalDns:       true,
						CpuLimitInMilliCores: new(int32(2008)),
						MemoryLimitInMb:      new(int32(512)),
						VnetDnsOverrides: map[string]*aksnodeconfigv1.LocalDnsOverrides{
							".": {
								QueryLogging:                "Log",
								Protocol:                    "PreferUDP",
								ForwardDestination:          "VnetDNS",
								ForwardPolicy:               "Sequential",
								MaxConcurrent:               new(int32(1000)),
								CacheDurationInSeconds:      new(int32(3600)),
								ServeStaleDurationInSeconds: new(int32(3600)),
								ServeStale:                  "Immediate",
							},
							"cluster.local": {
								QueryLogging:                "Error",
								Protocol:                    "ForceTCP",
								ForwardDestination:          "ClusterCoreDNS",
								ForwardPolicy:               "Sequential",
								MaxConcurrent:               new(int32(1000)),
								CacheDurationInSeconds:      new(int32(3600)),
								ServeStaleDurationInSeconds: new(int32(3600)),
								ServeStale:                  "Disable",
							},
							"testdomain456.com": {
								QueryLogging:                "Log",
								Protocol:                    "PreferUDP",
								ForwardDestination:          "ClusterCoreDNS",
								ForwardPolicy:               "Sequential",
								MaxConcurrent:               new(int32(1000)),
								CacheDurationInSeconds:      new(int32(3600)),
								ServeStaleDurationInSeconds: new(int32(3600)),
								ServeStale:                  "Verify",
							},
						},
						KubeDnsOverrides: map[string]*aksnodeconfigv1.LocalDnsOverrides{
							".": {
								QueryLogging:                "Error",
								Protocol:                    "PreferUDP",
								ForwardDestination:          "ClusterCoreDNS",
								ForwardPolicy:               "Sequential",
								MaxConcurrent:               new(int32(2000)),
								CacheDurationInSeconds:      new(int32(3600)),
								ServeStaleDurationInSeconds: new(int32(72000)),
								ServeStale:                  "Verify",
							},
						},
					},
				},
				includeHostsPlugin: true,
			},
			wantContains: expectedlocalDNSCorefile,
		},
		{
			name: "LocalDNSProfile enabled returns base64 string without hosts plugin",
			args: args{
				aksnodeconfig: &aksnodeconfigv1.Configuration{
					LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
						EnableLocalDns:       true,
						CpuLimitInMilliCores: new(int32(2008)),
						MemoryLimitInMb:      new(int32(512)),
						VnetDnsOverrides: map[string]*aksnodeconfigv1.LocalDnsOverrides{
							".": {
								QueryLogging:                "Log",
								Protocol:                    "PreferUDP",
								ForwardDestination:          "VnetDNS",
								ForwardPolicy:               "Sequential",
								MaxConcurrent:               new(int32(1000)),
								CacheDurationInSeconds:      new(int32(3600)),
								ServeStaleDurationInSeconds: new(int32(3600)),
								ServeStale:                  "Immediate",
							},
						},
						KubeDnsOverrides: map[string]*aksnodeconfigv1.LocalDnsOverrides{
							".": {
								QueryLogging:                "Error",
								Protocol:                    "PreferUDP",
								ForwardDestination:          "ClusterCoreDNS",
								ForwardPolicy:               "Sequential",
								MaxConcurrent:               new(int32(2000)),
								CacheDurationInSeconds:      new(int32(3600)),
								ServeStaleDurationInSeconds: new(int32(72000)),
								ServeStale:                  "Verify",
							},
						},
					},
				},
				includeHostsPlugin: false,
			},
			wantNotContains: "hosts /etc/localdns/hosts",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := getLocalDnsCorefileBase64WithHostsPlugin(tt.args.aksnodeconfig, tt.args.includeHostsPlugin)
			assertCorefileBase64Contains(t, got, tt.wantContains, tt.wantNotContains)
			if tt.args.aksnodeconfig.GetLocalDnsProfile().GetEnableLocalDns() {
				decoded, err := base64.StdEncoding.DecodeString(got)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Count(string(decoded), "\n    reload\n") != 1 {
					t.Errorf("expected exactly one Corefile reload directive, got:\n%s", decoded)
				}
				assertLocalDNSLoadBalanceBlocks(t, string(decoded))
			}
		})
	}
}

func assertLocalDNSLoadBalanceBlocks(t *testing.T, corefile string) {
	t.Helper()
	for block := range strings.SplitSeq(corefile, "\n}\n") {
		if strings.Contains(block, "\n    forward . ") && strings.Count(block, "\n    loadbalance\n") != 1 {
			t.Errorf("expected loadbalance in every forwarding server block:\n%s", block)
		}
	}
}

func Test_getLocalDNSCorefileBase64ForwardHealthCheckAndFailfast(t *testing.T) {
	tests := []struct {
		name            string
		healthCheck     *aksnodeconfigv1.LocalDnsHealthCheck
		failfast        *bool
		kubeDNS         bool
		wantContains    string
		wantNotContains []string
	}{
		{
			name:            "no health check config omits health_check",
			wantNotContains: []string{"health_check", "failfast_all_unhealthy_upstreams"},
		},
		{
			name:            "empty health check config omits health_check",
			healthCheck:     &aksnodeconfigv1.LocalDnsHealthCheck{},
			wantNotContains: []string{"health_check", "failfast_all_unhealthy_upstreams"},
		},
		{
			name: "empty duration omits health_check",
			healthCheck: &aksnodeconfigv1.LocalDnsHealthCheck{
				Duration: new(""),
			},
			wantNotContains: []string{"health_check"},
		},
		{
			name: "no_rec without duration omits health_check",
			healthCheck: &aksnodeconfigv1.LocalDnsHealthCheck{
				NoRec: new(true),
			},
			wantNotContains: []string{"health_check", "no_rec"},
		},
		{
			name: "domain without duration omits health_check",
			healthCheck: &aksnodeconfigv1.LocalDnsHealthCheck{
				Domain: new("health.local."),
			},
			wantNotContains: []string{"health_check", "domain health.local."},
		},
		{
			name: "duration only relies on CoreDNS default recursive domain",
			healthCheck: &aksnodeconfigv1.LocalDnsHealthCheck{
				Duration: new("1s"),
			},
			wantContains: "health_check 1s",
			wantNotContains: []string{
				"no_rec",
				"domain .",
				"domain health.local.",
			},
		},
		{
			name: "duration with explicit no_rec false omits no_rec",
			healthCheck: &aksnodeconfigv1.LocalDnsHealthCheck{
				Duration: new("1s"),
				NoRec:    new(false),
			},
			wantContains:    "health_check 1s",
			wantNotContains: []string{"no_rec"},
		},
		{
			name: "duration with explicit failfast false omits failfast",
			healthCheck: &aksnodeconfigv1.LocalDnsHealthCheck{
				Duration: new("1s"),
			},
			failfast:        new(false),
			wantContains:    "health_check 1s",
			wantNotContains: []string{"failfast_all_unhealthy_upstreams"},
		},
		{
			name: "duration and no_rec",
			healthCheck: &aksnodeconfigv1.LocalDnsHealthCheck{
				Duration: new("1s"),
				NoRec:    new(true),
			},
			wantContains:    "health_check 1s no_rec",
			wantNotContains: []string{"domain health.local."},
		},
		{
			name: "duration and domain",
			healthCheck: &aksnodeconfigv1.LocalDnsHealthCheck{
				Duration: new("1s"),
				Domain:   new("health.local."),
			},
			wantContains:    "health_check 1s domain health.local.",
			wantNotContains: []string{"no_rec"},
		},
		{
			name: "duration with empty domain omits domain",
			healthCheck: &aksnodeconfigv1.LocalDnsHealthCheck{
				Duration: new("1s"),
				Domain:   new(""),
			},
			wantContains:    "health_check 1s",
			wantNotContains: []string{"domain "},
		},
		{
			name: "duration renders in KubeDNS overrides",
			healthCheck: &aksnodeconfigv1.LocalDnsHealthCheck{
				Duration: new("1s"),
			},
			kubeDNS:      true,
			wantContains: "health_check 1s",
		},
		{
			name: "duration no_rec domain and failfast",
			healthCheck: &aksnodeconfigv1.LocalDnsHealthCheck{
				Duration: new("1s"),
				NoRec:    new(true),
				Domain:   new("health.local."),
			},
			failfast: new(true),
			wantContains: strings.Join([]string{
				"health_check 1s no_rec domain health.local.",
				"failfast_all_unhealthy_upstreams",
			}, "\n        "),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			override := &aksnodeconfigv1.LocalDnsOverrides{
				QueryLogging:                  "Log",
				Protocol:                      "PreferUDP",
				ForwardDestination:            "VnetDNS",
				ForwardPolicy:                 "Sequential",
				MaxConcurrent:                 new(int32(1000)),
				CacheDurationInSeconds:        new(int32(3600)),
				ServeStaleDurationInSeconds:   new(int32(3600)),
				ServeStale:                    "Immediate",
				FailfastAllUnhealthyUpstreams: tt.failfast,
				HealthCheck:                   tt.healthCheck,
			}
			profile := &aksnodeconfigv1.LocalDnsProfile{EnableLocalDns: true}
			if tt.kubeDNS {
				profile.KubeDnsOverrides = map[string]*aksnodeconfigv1.LocalDnsOverrides{".": override}
			} else {
				profile.VnetDnsOverrides = map[string]*aksnodeconfigv1.LocalDnsOverrides{".": override}
			}
			got := getLocalDnsCorefileBase64WithHostsPlugin(&aksnodeconfigv1.Configuration{LocalDnsProfile: profile}, false)

			decoded, err := base64.StdEncoding.DecodeString(got)
			if err != nil {
				t.Fatalf("failed to decode generated corefile: %v", err)
			}
			corefile := normalizeCorefileString(string(decoded))
			assertCorefileContents(t, corefile, string(decoded), tt.wantContains, tt.wantNotContains)
		})
	}
}

// assertCorefileContents checks a normalized corefile against inclusion and exclusion
// expectations. raw is the un-normalized corefile, reported on failure so the message
// shows the template's real output.
func assertCorefileContents(t *testing.T, corefile, raw, wantContains string, wantNotContains []string) {
	t.Helper()
	if wantContains != "" && !strings.Contains(corefile, normalizeCorefileString(wantContains)) {
		t.Fatalf("expected generated corefile to contain %q, got:\n%s", wantContains, raw)
	}
	for _, want := range wantNotContains {
		if strings.Contains(corefile, normalizeCorefileString(want)) {
			t.Fatalf("expected generated corefile not to contain %q, got:\n%s", want, raw)
		}
	}
}

// Test_getLocalDNSCorefileBase64ServeStalePolicy covers the serve_stale_policy directive
// (CoreDNS >= 1.14.7). The directive is only valid alongside an emitted serve_stale line,
// so the template must never render it on its own, and it is restricted to the default
// (".") server block, so it must never render in a per-domain block.
func Test_getLocalDNSCorefileBase64ServeStalePolicy(t *testing.T) {
	tests := []struct {
		name            string
		domain          string // defaults to "." when empty
		serveStale      string
		policy          string
		kubeDNS         bool
		wantContains    string
		wantNotContains []string
	}{
		{
			name:            "no policy omits serve_stale_policy",
			serveStale:      "Immediate",
			wantNotContains: []string{"serve_stale_policy"},
		},
		{
			name:       "prefer positive with immediate",
			serveStale: "Immediate",
			policy:     "PreferPositive",
			wantContains: strings.Join([]string{
				"serve_stale 3600s immediate",
				"serve_stale_policy prefer_positive",
			}, "\n        "),
		},
		{
			name:       "prefer positive with verify",
			serveStale: "Verify",
			policy:     "PreferPositive",
			wantContains: strings.Join([]string{
				"serve_stale 3600s verify",
				"serve_stale_policy prefer_positive",
			}, "\n        "),
		},
		{
			// serve_stale is not emitted at all, so the policy must not be either.
			name:            "prefer positive with disable omits both",
			serveStale:      "Disable",
			policy:          "PreferPositive",
			wantNotContains: []string{"serve_stale_policy", "serve_stale "},
		},
		{
			// Guards against a dangling directive if ServeStale ever carries a value
			// outside the known set: the outer "ne Disable" check would pass, but no
			// serve_stale line is rendered.
			name:            "prefer positive with unknown serve stale omits both",
			serveStale:      "Bogus",
			policy:          "PreferPositive",
			wantNotContains: []string{"serve_stale_policy", "serve_stale "},
		},
		{
			name:            "unknown policy value omits serve_stale_policy",
			serveStale:      "Immediate",
			policy:          "PreferNegative",
			wantContains:    "serve_stale 3600s immediate",
			wantNotContains: []string{"serve_stale_policy"},
		},
		{
			name:       "renders in KubeDNS overrides",
			serveStale: "Immediate",
			policy:     "PreferPositive",
			kubeDNS:    true,
			wantContains: strings.Join([]string{
				"serve_stale 3600s immediate",
				"serve_stale_policy prefer_positive",
			}, "\n        "),
		},
		{
			// The policy is restricted to the default (".") server block. A per-domain
			// block still gets its serve_stale line, but never the policy.
			name:            "omitted in a cluster.local VnetDNS block",
			domain:          "cluster.local",
			serveStale:      "Immediate",
			policy:          "PreferPositive",
			wantContains:    "serve_stale 3600s immediate",
			wantNotContains: []string{"serve_stale_policy"},
		},
		{
			name:            "omitted in a cluster.local KubeDNS block",
			domain:          "cluster.local",
			serveStale:      "Verify",
			policy:          "PreferPositive",
			kubeDNS:         true,
			wantContains:    "serve_stale 3600s verify",
			wantNotContains: []string{"serve_stale_policy"},
		},
		{
			// A custom domain takes a different path through the template than
			// cluster.local, which is special-cased by $fwdToClusterCoreDNS.
			name:            "omitted in a custom-domain VnetDNS block",
			domain:          "testdomain.com",
			serveStale:      "Immediate",
			policy:          "PreferPositive",
			wantContains:    "serve_stale 3600s immediate",
			wantNotContains: []string{"serve_stale_policy"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			override := &aksnodeconfigv1.LocalDnsOverrides{
				QueryLogging:                "Log",
				Protocol:                    "PreferUDP",
				ForwardDestination:          "VnetDNS",
				ForwardPolicy:               "Sequential",
				MaxConcurrent:               new(int32(1000)),
				CacheDurationInSeconds:      new(int32(3600)),
				ServeStaleDurationInSeconds: new(int32(3600)),
				ServeStale:                  tt.serveStale,
				ServeStalePolicy:            tt.policy,
			}
			profile := &aksnodeconfigv1.LocalDnsProfile{EnableLocalDns: true}
			domain := tt.domain
			if domain == "" {
				domain = "."
			}
			if tt.kubeDNS {
				profile.KubeDnsOverrides = map[string]*aksnodeconfigv1.LocalDnsOverrides{domain: override}
			} else {
				profile.VnetDnsOverrides = map[string]*aksnodeconfigv1.LocalDnsOverrides{domain: override}
			}
			got := getLocalDnsCorefileBase64WithHostsPlugin(&aksnodeconfigv1.Configuration{LocalDnsProfile: profile}, false)

			decoded, err := base64.StdEncoding.DecodeString(got)
			if err != nil {
				t.Fatalf("failed to decode generated corefile: %v", err)
			}
			corefile := normalizeCorefileString(string(decoded))
			assertCorefileContents(t, corefile, string(decoded), tt.wantContains, tt.wantNotContains)
		})
	}
}

func Test_shouldEnableLocalDns(t *testing.T) {
	type args struct {
		aksnodeconfig *aksnodeconfigv1.Configuration
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "nil config",
			args: args{aksnodeconfig: nil},
			want: "false",
		},
		{
			name: "nil LocalDnsProfile",
			args: args{aksnodeconfig: &aksnodeconfigv1.Configuration{}},
			want: "false",
		},
		{
			name: "LocalDns disabled",
			args: args{aksnodeconfig: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					EnableLocalDns: false},
			}},
			want: "false",
		},
		{
			name: "LocalDns enabled",
			args: args{aksnodeconfig: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					EnableLocalDns: true},
			}},
			want: "true",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldEnableLocalDns(tt.args.aksnodeconfig); got != tt.want {
				t.Errorf("shouldEnableLocalDns() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_shouldEnableHostsPlugin(t *testing.T) {
	type args struct {
		aksnodeconfig *aksnodeconfigv1.Configuration
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "nil config",
			args: args{aksnodeconfig: nil},
			want: "false",
		},
		{
			name: "nil LocalDnsProfile",
			args: args{aksnodeconfig: &aksnodeconfigv1.Configuration{}},
			want: "false",
		},
		{
			name: "LocalDns disabled, HostsPlugin enabled",
			args: args{aksnodeconfig: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					EnableLocalDns:    false,
					EnableHostsPlugin: true},
			}},
			want: "false",
		},
		{
			name: "LocalDns enabled, HostsPlugin disabled",
			args: args{aksnodeconfig: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					EnableLocalDns:    true,
					EnableHostsPlugin: false},
			}},
			want: "false",
		},
		{
			name: "both LocalDns and HostsPlugin enabled",
			args: args{aksnodeconfig: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					EnableLocalDns:    true,
					EnableHostsPlugin: true},
			}},
			want: "true",
		},
		{
			name: "both disabled",
			args: args{aksnodeconfig: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					EnableLocalDns:    false,
					EnableHostsPlugin: false},
			}},
			want: "false",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldEnableHostsPlugin(tt.args.aksnodeconfig); got != tt.want {
				t.Errorf("shouldEnableHostsPlugin() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_shouldEnableLocalDnsLivePatching(t *testing.T) {
	tests := []struct {
		name          string
		aksnodeconfig *aksnodeconfigv1.Configuration
		want          string
	}{
		{name: "nil config", aksnodeconfig: nil, want: "false"},
		{name: "nil LocalDnsProfile", aksnodeconfig: &aksnodeconfigv1.Configuration{}, want: "false"},
		{
			name: "LocalDns disabled, live patching enabled",
			aksnodeconfig: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{EnableLocalDns: false, EnableLivePatching: true},
			},
			want: "false",
		},
		{
			name: "LocalDns enabled, live patching not set",
			aksnodeconfig: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{EnableLocalDns: true},
			},
			want: "false",
		},
		{
			name: "LocalDns and live patching enabled",
			aksnodeconfig: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{EnableLocalDns: true, EnableLivePatching: true},
			},
			want: "true",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldEnableLocalDnsLivePatching(tt.aksnodeconfig); got != tt.want {
				t.Errorf("shouldEnableLocalDnsLivePatching() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getLocalDnsCpuLimitInPercentage(t *testing.T) {
	type args struct {
		aksnodeconfig *aksnodeconfigv1.Configuration
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "nil LocalDnsProfile",
			args: args{aksnodeconfig: &aksnodeconfigv1.Configuration{}},
			want: defaultLocalDnsCpuLimitInPercentage,
		},
		{
			name: "zero CPU limit",
			args: args{aksnodeconfig: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					CpuLimitInMilliCores: new(int32(0))},
			}},
			want: defaultLocalDnsCpuLimitInPercentage,
		},
		{
			name: "1000m CPU (1 core -> 100%) with localdns enabled",
			args: args{aksnodeconfig: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					EnableLocalDns:       true,
					CpuLimitInMilliCores: new(int32(1000))},
			}},
			want: "100.0%",
		},
		{
			name: "localdns not enabled",
			args: args{aksnodeconfig: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					EnableLocalDns:       false,
					CpuLimitInMilliCores: new(int32(250))},
			}},
			want: "200.0%",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := GetLocalDnsCpuLimitInPercentage(tt.args.aksnodeconfig); got != tt.want {
				t.Errorf("GetLocalDnsCpuLimitInPercentage() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getLocalDnsMemoryLimitInMb(t *testing.T) {
	type args struct {
		aksnodeconfig *aksnodeconfigv1.Configuration
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "nil LocalDnsProfile",
			args: args{aksnodeconfig: &aksnodeconfigv1.Configuration{}},
			want: defaultLocalDnsMemoryLimitInMb,
		},
		{
			name: "zero memory limit",
			args: args{aksnodeconfig: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					EnableLocalDns:  true,
					MemoryLimitInMb: new(int32(0))},
			}},
			want: defaultLocalDnsMemoryLimitInMb,
		},
		{
			name: "512 MB memory with localdns enabled",
			args: args{aksnodeconfig: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					EnableLocalDns:  true,
					MemoryLimitInMb: new(int32(512))},
			}},
			want: "512M",
		},
		{
			name: "localdns not enabled",
			args: args{aksnodeconfig: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					EnableLocalDns:  false,
					MemoryLimitInMb: new(int32(2048))},
			}},
			want: "128M",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := GetLocalDnsMemoryLimitInMb(tt.args.aksnodeconfig); got != tt.want {
				t.Errorf("GetLocalDnsMemoryLimitInMb() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getLocalDnsCriticalFqdns(t *testing.T) {
	type args struct {
		config *aksnodeconfigv1.Configuration
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "returns empty string when config is nil",
			args: args{config: nil},
			want: "",
		},
		{
			name: "returns empty string when LocalDnsProfile is nil",
			args: args{config: &aksnodeconfigv1.Configuration{}},
			want: "",
		},
		{
			name: "returns empty string when CriticalFqdns is nil",
			args: args{config: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					EnableLocalDns: true,
				},
			}},
			want: "",
		},
		{
			name: "returns empty string when CriticalFqdns is empty",
			args: args{config: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					EnableLocalDns: true,
					CriticalFqdns:  []string{},
				},
			}},
			want: "",
		},
		{
			name: "returns comma-separated FQDNs",
			args: args{config: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					EnableLocalDns: true,
					CriticalFqdns: []string{
						"mcr.microsoft.com",
						"packages.microsoft.com",
						"login.microsoftonline.com",
					},
				},
			}},
			want: "mcr.microsoft.com,packages.microsoft.com,login.microsoftonline.com",
		},
		{
			name: "returns single FQDN without trailing comma",
			args: args{config: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					EnableLocalDns: true,
					CriticalFqdns:  []string{"mcr.microsoft.com"},
				},
			}},
			want: "mcr.microsoft.com",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getLocalDnsCriticalFqdns(tt.args.config); got != tt.want {
				t.Errorf("getLocalDnsCriticalFqdns() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getLocalDnsHostsPluginRefreshIntervalInSeconds(t *testing.T) {
	type args struct {
		config *aksnodeconfigv1.Configuration
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "returns empty string when config is nil",
			args: args{config: nil},
			want: "",
		},
		{
			name: "returns empty string when LocalDnsProfile is nil",
			args: args{config: &aksnodeconfigv1.Configuration{}},
			want: "",
		},
		{
			name: "returns empty string when refresh interval is nil",
			args: args{config: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{},
			}},
			want: "",
		},
		{
			name: "returns empty string when refresh interval is non-positive",
			args: args{config: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					HostsPluginRefreshIntervalInSeconds: new(int32(0)),
				},
			}},
			want: "",
		},
		{
			name: "returns the refresh interval in seconds",
			args: args{config: &aksnodeconfigv1.Configuration{
				LocalDnsProfile: &aksnodeconfigv1.LocalDnsProfile{
					HostsPluginRefreshIntervalInSeconds: new(int32(45)),
				},
			}},
			want: "45",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getLocalDnsHostsPluginRefreshIntervalInSeconds(tt.args.config); got != tt.want {
				t.Errorf("getLocalDnsHostsPluginRefreshIntervalInSeconds() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_getStringFromNetworkPluginType(t *testing.T) {
	tests := []struct {
		name string
		enum aksnodeconfigv1.NetworkPlugin
		want string
	}{
		{"azure", aksnodeconfigv1.NetworkPlugin_NETWORK_PLUGIN_AZURE, helpers.NetworkPluginAzure},
		{"kubenet", aksnodeconfigv1.NetworkPlugin_NETWORK_PLUGIN_KUBENET, helpers.NetworkPluginKubenet},
		{"none matches scriptful raw string", aksnodeconfigv1.NetworkPlugin_NETWORK_PLUGIN_NONE, helpers.NetworkPluginNone},
		{"unspecified", aksnodeconfigv1.NetworkPlugin_NETWORK_PLUGIN_UNSPECIFIED, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getStringFromNetworkPluginType(tt.enum); got != tt.want {
				t.Errorf("getStringFromNetworkPluginType() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_getStringFromNetworkPolicyType(t *testing.T) {
	tests := []struct {
		name string
		enum aksnodeconfigv1.NetworkPolicy
		want string
	}{
		{"azure", aksnodeconfigv1.NetworkPolicy_NETWORK_POLICY_AZURE, helpers.NetworkPolicyAzure},
		{"calico", aksnodeconfigv1.NetworkPolicy_NETWORK_POLICY_CALICO, helpers.NetworkPolicyCalico},
		{"cilium matches scriptful raw string", aksnodeconfigv1.NetworkPolicy_NETWORK_POLICY_CILIUM, "cilium"},
		{"none matches scriptful raw string", aksnodeconfigv1.NetworkPolicy_NETWORK_POLICY_NONE, helpers.NetworkPolicyNone},
		{"unspecified", aksnodeconfigv1.NetworkPolicy_NETWORK_POLICY_UNSPECIFIED, ""},
		{"unknown", aksnodeconfigv1.NetworkPolicy(99), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getStringFromNetworkPolicyType(tt.enum); got != tt.want {
				t.Errorf("getStringFromNetworkPolicyType() = %q, want %q", got, tt.want)
			}
		})
	}
}
