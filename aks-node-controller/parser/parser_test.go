package parser

import (
	"context"
	"encoding/base64"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Azure/agentbaker/aks-node-controller/helpers"
	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"
	"github.com/Azure/agentbaker/aks-node-controller/pkg/nodeconfigutils"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestCloudInitHandoff(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a Unix shell")
	}
	script, err := executeBootstrapTemplate(&aksnodeconfigv1.Configuration{})
	require.NoError(t, err)
	script = strings.ReplaceAll(script, `/usr/bin/nohup /bin/bash -c "/bin/bash /opt/azure/containers/provision_start.sh"`, "echo provisioned")
	for _, tt := range []struct {
		name         string
		handoff      bool
		initExitCode int
		exitCode     int
	}{
		{"missing marker retries successfully", false, 0, 0},
		{"retry failure is propagated", false, 7, 7},
		{"successful early init skips retry", true, 7, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			initPath := filepath.Join(dir, "init.sh")
			initCalled := filepath.Join(dir, "init-called")
			initScript := fmt.Sprintf("#!/bin/sh\n: > \"$INIT_CALLED\"\nexit %d\n", tt.initExitCode)
			require.NoError(t, os.WriteFile(initPath, []byte(initScript), 0755))
			marker := filepath.Join(dir, "init.done")
			if tt.handoff {
				require.NoError(t, os.WriteFile(marker, nil, 0600))
			}
			testScript := strings.ReplaceAll(script, "/var/log/azure/cluster-provision.log", filepath.Join(dir, "init.log"))
			testScript = strings.ReplaceAll(testScript, "/run/aks/init-aks-cloud.done", marker)
			cmd := exec.Command("/bin/bash", "-c", testScript)
			cmd.Env = append(os.Environ(), "INIT_AKS_CLOUD_FILEPATH="+initPath,
				"PROVISION_OUTPUT="+filepath.Join(dir, "provision.log"), "INIT_CALLED="+initCalled)
			output, err := cmd.CombinedOutput()
			if tt.exitCode != 0 {
				var exitErr *exec.ExitError
				require.ErrorAs(t, err, &exitErr, string(output))
				require.Equal(t, tt.exitCode, exitErr.ExitCode())
				require.NotContains(t, string(output), "provisioned")
			} else {
				require.NoError(t, err, string(output))
				require.Contains(t, string(output), "provisioned")
			}
			if tt.handoff {
				require.NoFileExists(t, initCalled)
			} else {
				require.FileExists(t, initCalled)
			}
		})
	}
}

func TestBuildCSECmdContainerdImagePullSettings(t *testing.T) {
	for _, version := range []string{"1.7.22", "2.2.4"} {
		t.Run(version, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "containerd"), []byte(fmt.Sprintf(`#!/bin/sh
[ "$1" = "--version" ] || exit 1
echo "containerd containerd.io %s test"
`, version)), 0755))
			t.Setenv("PATH", dir)
			cfg := &aksnodeconfigv1.Configuration{ContainerdConfig: &aksnodeconfigv1.ContainerdConfig{
				ImagePullWithSyncFs:      new(false),
				ImagePullProgressTimeout: new("0s"),
				TransferConfig: &aksnodeconfigv1.TransferConfig{
					MaxConcurrentDownloads: new(int32(1)),
				},
			}}
			cmd, err := BuildCSECmd(context.Background(), cfg, nil)
			require.NoError(t, err)
			env := environToMap(cmd.Env)
			for _, key := range []string{"CONTAINERD_CONFIG_CONTENT", "CONTAINERD_CONFIG_NO_GPU_CONTENT"} {
				content, err := base64.StdEncoding.DecodeString(env[key])
				require.NoError(t, err)
				require.Contains(t, string(content), "image_pull_with_sync_fs = false")
				require.Contains(t, string(content), `image_pull_progress_timeout = "0s"`)
				require.Contains(t, string(content), "[plugins.\"io.containerd.transfer.v1.local\"]\n  max_concurrent_downloads = 1\n")
				if isContainerdV2(version) {
					require.Contains(t, string(content), "  max_concurrent_unpacks = 1\n[metrics]")
				} else {
					require.Contains(t, string(content), "  max_concurrent_downloads = 1\n[metrics]")
				}
			}
			require.NotContains(t, env, "ANC_CONFIGURE_CONTAINERD_BINARY")
			require.NotContains(t, env, "CONTAINERD_IMAGE_PULL_WITH_SYNC_FS")
			require.NotContains(t, env, "CONTAINERD_IMAGE_PULL_PROGRESS_TIMEOUT")
		})
	}
}

func TestBuildCSECmd(t *testing.T) {
	tests := []struct {
		name                 string
		folder               string
		k8sVersion           string
		aksNodeConfigUpdator func(*aksnodeconfigv1.Configuration)
		validator            func(cmd *exec.Cmd)
	}{
		{
			name:       "AKSUbuntu2204 containerd with multi-instance GPU",
			folder:     "AKSUbuntu2204+Containerd+MIG",
			k8sVersion: "1.19.13",
			aksNodeConfigUpdator: func(aksNodeConfig *aksnodeconfigv1.Configuration) {
				aksNodeConfig.GpuConfig.GpuInstanceProfile = "MIG7g"
				aksNodeConfig.GpuConfig.MigStrategy = "Single"
				// Skip GPU driver install
				aksNodeConfig.GpuConfig.EnableNvidia = new(false)
				aksNodeConfig.VmSize = "Standard_ND96asr_v4"
			},
			validator: func(cmd *exec.Cmd) {
				vars := environToMap(cmd.Env)
				assertHasKeyWithValue(t, vars, "LOCATION", "southcentralus")
				assert.Equal(t, "false", vars["GPU_NODE"])
				assertHasKeyWithValue(t, vars, "MIG_NODE", "true")
				assertHasKeyWithValue(t, vars, "GPU_INSTANCE_PROFILE", "MIG7g")
				assertHasKeyWithValue(t, vars, "NVIDIA_MIG_PROFILE_LAYOUT", "")
				assertHasKeyWithValue(t, vars, "NVIDIA_MIG_STRATEGY", "Single")
				assert.NotEmpty(t, vars["CONTAINERD_CONFIG_NO_GPU_CONTENT"])
				// Ensure the containerd config does not use the
				// nvidia container runtime when skipping the
				// GPU driver install, since it will fail to run even non-GPU
				// pods, as it will not be installed.
				containerdConfigFileContent, err := getBase64DecodedValue([]byte(vars["CONTAINERD_CONFIG_NO_GPU_CONTENT"]))
				require.NoError(t, err)
				expectedShimConfig := `version = 2
oom_score = -999
[plugins."io.containerd.grpc.v1.cri"]
  sandbox_image = ""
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
`
				require.Equal(t, expectedShimConfig, containerdConfigFileContent)
			},
		},
		{
			name:       "AKSUbuntu2204 with a populated MIG profile layout",
			folder:     "AKSUbuntu2204+Containerd+MIG",
			k8sVersion: "1.19.13",
			aksNodeConfigUpdator: func(aksNodeConfig *aksnodeconfigv1.Configuration) {
				aksNodeConfig.GpuConfig.MigProfileLayout = []string{"MIG3g", "MIG2g", "MIG1g", "MIG1g"}
			},
			validator: func(cmd *exec.Cmd) {
				vars := environToMap(cmd.Env)
				assertHasKeyWithValue(t, vars, "GPU_INSTANCE_PROFILE", "")
				assertHasKeyWithValue(t, vars, "NVIDIA_MIG_PROFILE_LAYOUT", "MIG3g,MIG2g,MIG1g,MIG1g")
				assertHasKeyWithValue(t, vars, "NVIDIA_MIG_STRATEGY", "")
				assertHasKeyWithValue(t, vars, "MIG_NODE", "true")
			},
		},
		{
			name:       "AKSUbuntu2204 DisableSSH with enabled ssh",
			folder:     "AKSUbuntu2204+SSHStatusOn",
			k8sVersion: "1.24.2",
			aksNodeConfigUpdator: func(aksNodeConfig *aksnodeconfigv1.Configuration) {
				aksNodeConfig.EnableSsh = new(true)
			},
			validator: func(cmd *exec.Cmd) {
				vars := environToMap(cmd.Env)
				assert.Equal(t, "false", vars["DISABLE_SSH"])
			},
		},
		{
			name:       "AKSUbuntu2204 DISABLE_PUBKEY_AUTH with disabled pubkey auth",
			folder:     "AKSUbuntu2204+DisablePubkeyAuth",
			k8sVersion: "1.24.2",
			aksNodeConfigUpdator: func(aksNodeConfig *aksnodeconfigv1.Configuration) {
				aksNodeConfig.DisablePubkeyAuth = new(true)
			},
			validator: func(cmd *exec.Cmd) {
				vars := environToMap(cmd.Env)
				assert.Equal(t, "true", vars["DISABLE_PUBKEY_AUTH"])
			},
		},
		{
			name:       "AKSUbuntu2204 DISABLE_PUBKEY_AUTH with enabled pubkey auth",
			folder:     "AKSUbuntu2204+EnablePubkeyAuth",
			k8sVersion: "1.24.2",
			aksNodeConfigUpdator: func(aksNodeConfig *aksnodeconfigv1.Configuration) {
				aksNodeConfig.DisablePubkeyAuth = new(false)
			},
			validator: func(cmd *exec.Cmd) {
				vars := environToMap(cmd.Env)
				assert.Equal(t, "false", vars["DISABLE_PUBKEY_AUTH"])
			},
		},
		{
			name:       "AKSUbuntu2204 DISABLE_PUBKEY_AUTH with default (nil) pubkey auth",
			folder:     "AKSUbuntu2204+DefaultPubkeyAuth",
			k8sVersion: "1.24.2",
			aksNodeConfigUpdator: func(aksNodeConfig *aksnodeconfigv1.Configuration) {
				// DisablePubkeyAuth is nil by default, which should result in "false"
			},
			validator: func(cmd *exec.Cmd) {
				vars := environToMap(cmd.Env)
				assert.Equal(t, "false", vars["DISABLE_PUBKEY_AUTH"])
			},
		},
		{
			name:       "AKSUbuntu2204 in China",
			folder:     "AKSUbuntu2204+China",
			k8sVersion: "1.24.2",
			aksNodeConfigUpdator: func(aksNodeConfig *aksnodeconfigv1.Configuration) {
				aksNodeConfig.ClusterConfig.Location = "chinaeast2"
				aksNodeConfig.CustomCloudConfig.CustomCloudEnvName = helpers.AzureChinaCloud
			},
			validator: func(cmd *exec.Cmd) {
				vars := environToMap(cmd.Env)
				assert.Equal(t, helpers.AzureChinaCloud, vars["TARGET_ENVIRONMENT"])
				assert.Equal(t, helpers.AzureChinaCloud, vars["TARGET_CLOUD"])
				assert.Equal(t, "false", vars["IS_CUSTOM_CLOUD"])
				assert.Equal(t, "https://management.chinacloudapi.cn/", vars["ARM_RESOURCE_ENDPOINT"])
				assertHasKeyWithValue(t, vars, "MCR_REPOSITORY_BASE", "mcr.azure.cn/")
			},
		},
		{
			name:       "AKSUbuntu2204 with custom cloud",
			folder:     "AKSUbuntu2204+CustomCloud",
			k8sVersion: "1.24.2",
			aksNodeConfigUpdator: func(aksNodeConfig *aksnodeconfigv1.Configuration) {
				aksNodeConfig.CustomCloudConfig.CustomCloudEnvName = helpers.AksCustomCloudName
			},
			validator: func(cmd *exec.Cmd) {
				vars := environToMap(cmd.Env)
				assert.Equal(t, helpers.AksCustomCloudName, vars["TARGET_ENVIRONMENT"])
				assert.Equal(t, helpers.AzureStackCloud, vars["TARGET_CLOUD"])
				assert.Equal(t, "true", vars["IS_CUSTOM_CLOUD"])
			},
		},
		{
			name:       "AKSUbuntu2204 with cloud provider config overrides",
			folder:     "AKSUbuntu2204+CloudProviderOverrides",
			k8sVersion: "1.24.2",
			aksNodeConfigUpdator: func(aksNodeConfig *aksnodeconfigv1.Configuration) {
				aksNodeConfig.ClusterConfig.CloudProviderConfig = &aksnodeconfigv1.CloudProviderConfig{
					Backoff:              new(false),
					BackoffMode:          "v1",
					BackoffRetries:       to.Ptr[int32](9),
					BackoffExponent:      new(1.5),
					BackoffDuration:      to.Ptr[int32](12),
					BackoffJitter:        new(0.5),
					RateLimit:            new(false),
					RateLimitQps:         new(3.2),
					RateLimitQpsWrite:    new(4.2),
					RateLimitBucket:      to.Ptr[int32](42),
					RateLimitBucketWrite: to.Ptr[int32](43),
				}
			},
			validator: func(cmd *exec.Cmd) {
				vars := environToMap(cmd.Env)
				assert.Equal(t, "false", vars["CLOUDPROVIDER_BACKOFF"])
				assert.Equal(t, "v1", vars["CLOUDPROVIDER_BACKOFF_MODE"])
				assert.Equal(t, "9", vars["CLOUDPROVIDER_BACKOFF_RETRIES"])
				assert.Equal(t, "1.5", vars["CLOUDPROVIDER_BACKOFF_EXPONENT"])
				assert.Equal(t, "12", vars["CLOUDPROVIDER_BACKOFF_DURATION"])
				assert.Equal(t, "0.5", vars["CLOUDPROVIDER_BACKOFF_JITTER"])
				assert.Equal(t, "false", vars["CLOUDPROVIDER_RATELIMIT"])
				assert.Equal(t, "3.2", vars["CLOUDPROVIDER_RATELIMIT_QPS"])
				assert.Equal(t, "4.2", vars["CLOUDPROVIDER_RATELIMIT_QPS_WRITE"])
				assert.Equal(t, "42", vars["CLOUDPROVIDER_RATELIMIT_BUCKET"])
				assert.Equal(t, "43", vars["CLOUDPROVIDER_RATELIMIT_BUCKET_WRITE"])
			},
		},
		{
			name:       "AKSUbuntu2204 with custom osConfig",
			folder:     "AKSUbuntu2204+CustomOSConfig",
			k8sVersion: "1.24.2",
			aksNodeConfigUpdator: func(aksNodeConfig *aksnodeconfigv1.Configuration) {
				aksNodeConfig.CustomLinuxOsConfig = &aksnodeconfigv1.CustomLinuxOsConfig{
					EnableSwapConfig:           true,
					SwapFileSize:               int32(1500),
					TransparentHugepageSupport: "never",
					TransparentDefrag:          "defer+madvise",
					SysctlConfig: &aksnodeconfigv1.SysctlConfig{
						NetCoreSomaxconn:             to.Ptr[int32](1638499),
						NetCoreRmemDefault:           to.Ptr[int32](456000),
						NetCoreWmemDefault:           to.Ptr[int32](89000),
						NetIpv4TcpTwReuse:            new(true),
						NetIpv4IpLocalPortRange:      new("32768 65400"),
						NetIpv4TcpMaxSynBacklog:      to.Ptr[int32](1638498),
						NetIpv4NeighDefaultGcThresh1: to.Ptr[int32](10001),
					},
				}
			},
			validator: func(cmd *exec.Cmd) {
				vars := environToMap(cmd.Env)
				sysctlContent, err := getBase64DecodedValue([]byte(vars["SYSCTL_CONTENT"]))
				require.NoError(t, err)
				assert.Contains(t, sysctlContent, "net.core.somaxconn=1638499")
				assert.Contains(t, sysctlContent, "net.ipv4.tcp_max_syn_backlog=1638498")
				assert.Contains(t, sysctlContent, "net.ipv4.neigh.default.gc_thresh1=10001")
				assert.Contains(t, sysctlContent, "net.ipv4.neigh.default.gc_thresh2=8192")
				assert.Contains(t, sysctlContent, "net.ipv4.neigh.default.gc_thresh3=16384")
				assert.Contains(t, sysctlContent, "net.ipv4.ip_local_reserved_ports=65330")
			},
		},
		{
			name:       "AzureLinux v2 with kata and DisableUnattendedUpgrades=false",
			folder:     "AzureLinuxv2+Kata+DisableUnattendedUpgrades=false",
			k8sVersion: "1.28.0",
			aksNodeConfigUpdator: func(aksNodeConfig *aksnodeconfigv1.Configuration) {
				aksNodeConfig.IsKata = true
				aksNodeConfig.EnableUnattendedUpgrade = true
				aksNodeConfig.NeedsCgroupv2 = new(true)
			},
			validator: func(cmd *exec.Cmd) {
				vars := environToMap(cmd.Env)
				assert.Equal(t, "true", vars["IS_KATA"])
				assert.Equal(t, "true", vars["ENABLE_UNATTENDED_UPGRADES"])
				assert.Equal(t, "true", vars["NEEDS_CGROUPV2"])
			},
		},
		{
			name:       "AKSUbuntu2204 with LocalDNS and hosts plugin enabled",
			folder:     "AKSUbuntu2204+LocalDNS+HostsPlugin",
			k8sVersion: "1.24.2",
			aksNodeConfigUpdator: func(aksNodeConfig *aksnodeconfigv1.Configuration) {
				aksNodeConfig.LocalDnsProfile = &aksnodeconfigv1.LocalDnsProfile{
					EnableLocalDns:                      true,
					EnableHostsPlugin:                   true,
					HostsPluginRefreshIntervalInSeconds: new(int32(30)),
					EnableLivePatching:                  true,
				}
			},
			validator: func(cmd *exec.Cmd) {
				vars := environToMap(cmd.Env)
				assert.Equal(t, "true", vars["SHOULD_ENABLE_LOCALDNS"])
				assert.Equal(t, "true", vars["SHOULD_ENABLE_HOSTS_PLUGIN"])
				assert.Equal(t, "true", vars["SHOULD_ENABLE_LOCALDNS_LIVE_PATCHING"])
				assert.Equal(t, "30", vars["LOCALDNS_HOSTS_PLUGIN_REFRESH_INTERVAL_IN_SECONDS"])
			},
		},
		{
			name:       "AKSUbuntu2204 with LocalDNS enabled but hosts plugin disabled",
			folder:     "AKSUbuntu2204+LocalDNS",
			k8sVersion: "1.24.2",
			aksNodeConfigUpdator: func(aksNodeConfig *aksnodeconfigv1.Configuration) {
				aksNodeConfig.LocalDnsProfile = &aksnodeconfigv1.LocalDnsProfile{
					EnableLocalDns:    true,
					EnableHostsPlugin: false,
				}
			},
			validator: func(cmd *exec.Cmd) {
				vars := environToMap(cmd.Env)
				assert.Equal(t, "true", vars["SHOULD_ENABLE_LOCALDNS"])
				assert.Equal(t, "false", vars["SHOULD_ENABLE_HOSTS_PLUGIN"])
				assert.Equal(t, "false", vars["SHOULD_ENABLE_LOCALDNS_LIVE_PATCHING"])
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Set up a fake containerd binary returning v1 so detectContainerdVersion
			// consistently returns 1.7.22 regardless of the host system.
			fakeBinDir := t.TempDir()
			require.NoError(t, os.WriteFile(fakeBinDir+"/containerd", []byte("#!/bin/sh\necho 'containerd containerd.io 1.7.22 c814c75'\n"), 0755))
			t.Setenv("PATH", fakeBinDir+":"+os.Getenv("PATH"))

			aksNodeConfig := &aksnodeconfigv1.Configuration{
				LinuxAdminUsername: "azureuser",
				VmSize:             "Standard_DS1_v2",
				ClusterConfig: &aksnodeconfigv1.ClusterConfig{
					Location:      "southcentralus",
					ResourceGroup: "resourceGroupName",
					VmType:        aksnodeconfigv1.VmType_VM_TYPE_VMSS,
					ClusterNetworkConfig: &aksnodeconfigv1.ClusterNetworkConfig{
						SecurityGroupName: "aks-agentpool-36873793-nsg",
						VnetName:          "aks-vnet-07752737",
						VnetResourceGroup: "MC_rg",
						Subnet:            "subnet1",
						RouteTable:        "aks-agentpool-36873793-routetable",
					},
					PrimaryScaleSet: "aks-agent2-36873793-vmss",
				},
				AuthConfig: &aksnodeconfigv1.AuthConfig{
					ServicePrincipalId:     "ClientID",
					ServicePrincipalSecret: "Secret",
					TenantId:               "tenantID",
					SubscriptionId:         "subID",
					AssignedIdentityId:     "userAssignedID",
				},
				NetworkConfig: &aksnodeconfigv1.NetworkConfig{
					VnetCniPluginsUrl: "https://acs-mirror.azureedge.net/azure-cni/v1.1.3/binaries/azure-vnet-cni-linux-amd64-v1.1.3.tgz",
				},
				GpuConfig: &aksnodeconfigv1.GpuConfig{
					ConfigGpuDriver: true,
					GpuDevicePlugin: false,
				},
				EnableUnattendedUpgrade: true,
				KubernetesVersion:       tt.k8sVersion,
				ContainerdConfig: &aksnodeconfigv1.ContainerdConfig{
					ContainerdDownloadUrlBase: "https://storage.googleapis.com/cri-containerd-release/",
					ContainerdVersion:         "1.7.22",
				},
				OutboundCommand: "curl -v --insecure --proxy-insecure https://mcr.microsoft.com/v2/",
				KubeletConfig: &aksnodeconfigv1.KubeletConfig{
					EnableKubeletConfigFile: false,
					KubeletFlags: map[string]string{
						"--address":                           "0.0.0.0",
						"--pod-manifest-path":                 "/etc/kubernetes/manifests",
						"--cloud-provider":                    "azure",
						"--cloud-config":                      "/etc/kubernetes/azure.json",
						"--azure-container-registry-config":   "/etc/kubernetes/azure.json",
						"--cluster-domain":                    "cluster.local",
						"--cluster-dns":                       "10.0.0.10",
						"--cgroups-per-qos":                   "true",
						"--tls-cert-file":                     "/etc/kubernetes/certs/kubeletserver.crt",
						"--tls-private-key-file":              "/etc/kubernetes/certs/kubeletserver.key",
						"--tls-cipher-suites":                 "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305,TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305,TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,TLS_RSA_WITH_AES_256_GCM_SHA384,TLS_RSA_WITH_AES_128_GCM_SHA256",
						"--max-pods":                          "110",
						"--node-status-update-frequency":      "10s",
						"--image-gc-high-threshold":           "85",
						"--image-gc-low-threshold":            "80",
						"--event-qps":                         "0",
						"--pod-max-pids":                      "-1",
						"--enforce-node-allocatable":          "pods",
						"--streaming-connection-idle-timeout": "4h0m0s",
						"--rotate-certificates":               "true",
						"--read-only-port":                    "10255",
						"--protect-kernel-defaults":           "true",
						"--resolv-conf":                       "/etc/resolv.conf",
						"--anonymous-auth":                    "false",
						"--client-ca-file":                    "/etc/kubernetes/certs/ca.crt",
						"--authentication-token-webhook":      "true",
						"--authorization-mode":                "Webhook",
						"--eviction-hard":                     "memory.available<750Mi,nodefs.available<10%,nodefs.inodesFree<5%",
						"--feature-gates":                     "RotateKubeletServerCertificate=true,a=b,PodPriority=true,x=y",
						"--system-reserved":                   "cpu=2,memory=1Gi",
						"--kube-reserved":                     "cpu=100m,memory=1638Mi",
						"--container-log-max-size":            "50M",
						"--register-with-taints":              "testkey1=value1:NoSchedule,testkey2=value2:NoSchedule",
					},
					KubeletNodeLabels: map[string]string{
						"agentpool":                      "agent2",
						"kubernetes.azure.com/agentpool": "agent2",
					},
				},
				CustomCloudConfig: &aksnodeconfigv1.CustomCloudConfig{},
			}

			if tt.aksNodeConfigUpdator != nil {
				tt.aksNodeConfigUpdator(aksNodeConfig)
			}

			cseCMD, err := BuildCSECmd(context.TODO(), aksNodeConfig, nil)
			require.NoError(t, err)

			generateTestDataIfRequested(t, tt.folder, cseCMD)

			if tt.validator != nil {
				tt.validator(cseCMD)
			}
		})
	}
}

func TestBuildCSECmd_MCRRepositoryBase(t *testing.T) {
	tests := []struct {
		name     string
		location string
		expected string
	}{
		{name: "empty", expected: "mcr.microsoft.com/"},
		{name: "public", location: "eastus", expected: "mcr.microsoft.com/"},
		{name: "unknown", location: "unknownregion", expected: "mcr.microsoft.com/"},
		{name: "China east 2", location: "chinaeast2", expected: "mcr.azure.cn/"},
		{name: "China east 3", location: "chinaeast3", expected: "mcr.azure.cn/"},
		{name: "China north 2", location: "chinanorth2", expected: "mcr.azure.cn/"},
		{name: "China north 3", location: "chinanorth3", expected: "mcr.azure.cn/"},
		{name: "USNat east", location: "usnateast", expected: "mcr.microsoft.eaglex.ic.gov/"},
		{name: "USNat west", location: "usnatwest", expected: "mcr.microsoft.eaglex.ic.gov/"},
		{name: "USSec east", location: "usseceast", expected: "mcr.microsoft.scloud/"},
		{name: "USSec west", location: "ussecwest", expected: "mcr.microsoft.scloud/"},
		{name: "USSec west central", location: "ussecwestcentral", expected: "mcr.microsoft.scloud/"},
		{name: "Bleu France central", location: "bleufrancecentral", expected: "mcr.sovcloud-azure.fr/"},
		{name: "Bleu France south", location: "bleufrancesouth", expected: "mcr.sovcloud-azure.fr/"},
		{name: "Delos Germany central", location: "deloscloudgermanycentral", expected: "mcr.sovcloud-azure.de/"},
		{name: "Delos Germany north", location: "deloscloudgermanynorth", expected: "mcr.sovcloud-azure.de/"},
		{name: "Delos prefix must match RP", location: "deloseast", expected: "mcr.microsoft.com/"},
		{name: "legacy Germany northeast", location: "germanynortheast", expected: "mcr.microsoft.com/"},
		{name: "legacy Germany central", location: "germanycentral", expected: "mcr.microsoft.com/"},
		{name: "USGov Virginia", location: "usgovvirginia", expected: "mcr.microsoft.com/"},
		{name: "USGov Arizona", location: "usgovarizona", expected: "mcr.microsoft.com/"},
		{name: "USGov Texas", location: "usgovtexas", expected: "mcr.microsoft.com/"},
		{name: "USDoD", location: "usdodcentral", expected: "mcr.microsoft.com/"},
		{name: "GovSG central", location: "singaporecentral", expected: "mcr.microsoft.com/"},
		{name: "GovSG north", location: "singaporenorth", expected: "mcr.microsoft.com/"},
		{name: "prefix only", location: "eastuschina", expected: "mcr.microsoft.com/"},
	}
	for _, tt := range tests {
		for _, location := range []string{tt.location, " \t" + strings.ToUpper(tt.location) + " \n", strings.Join(strings.Split(tt.location, ""), " ")} {
			for _, cloud := range []string{"", helpers.AksCustomCloudName} {
				t.Run(fmt.Sprintf("%s/location=%q/cloud=%s", tt.name, location, cloud), func(t *testing.T) {
					config := &aksnodeconfigv1.Configuration{
						ClusterConfig: &aksnodeconfigv1.ClusterConfig{Location: location},
						CustomCloudConfig: &aksnodeconfigv1.CustomCloudConfig{
							CustomCloudEnvName: cloud,
						},
					}
					cmd, err := BuildCSECmd(context.Background(), config, nil)
					require.NoError(t, err)
					assertHasKeyWithValue(t, environToMap(cmd.Env), "MCR_REPOSITORY_BASE", tt.expected)
				})
			}
		}
	}
}

func TestBuildCSECmd_SetsServicePrincipalFileContent(t *testing.T) {
	secret := "super-secret-value"
	cmd, err := BuildCSECmd(context.TODO(), &aksnodeconfigv1.Configuration{
		AuthConfig: &aksnodeconfigv1.AuthConfig{ServicePrincipalSecret: secret},
	}, nil)
	require.NoError(t, err)

	vars := environToMap(cmd.Env)

	// The value should be exactly the secret, without additional base64 encoding.
	// Actually the client which passes the secret to aks-node-controller should have base64 encoded it first.
	assert.Equal(t, secret, vars["SERVICE_PRINCIPAL_FILE_CONTENT"])
}

func TestBuildCSECmd_SetsCustomDataOnlyProvisioning(t *testing.T) {
	cmd, err := BuildCSECmd(context.TODO(), &aksnodeconfigv1.Configuration{
		CustomDataOnlyProvisioning: true,
	}, nil)
	require.NoError(t, err)

	vars := environToMap(cmd.Env)
	assert.Equal(t, "true", vars["CUSTOM_DATA_ONLY_PROVISIONING"])
}

func TestBuildCSECmd_CiliumNetworkPolicy(t *testing.T) {
	for _, policy := range []string{"4", `"NETWORK_POLICY_CILIUM"`} {
		t.Run(policy, func(t *testing.T) {
			cfg := &aksnodeconfigv1.Configuration{}
			err := protojson.Unmarshal([]byte(fmt.Sprintf(`{
				"networkConfig": {
					"networkPlugin": "NETWORK_PLUGIN_AZURE",
					"networkPolicy": %s
				}
			}`, policy)), cfg)
			require.NoError(t, err)

			cmd, err := BuildCSECmd(context.TODO(), cfg, nil)
			require.NoError(t, err)

			vars := environToMap(cmd.Env)
			assert.Equal(t, "azure", vars["NETWORK_PLUGIN"])
			assert.Equal(t, "cilium", vars["NETWORK_POLICY"])
			assert.Equal(t, "false", vars["ENSURE_NO_DUPE_PROMISCUOUS_BRIDGE"])
		})
	}
}

func TestBuildCSECmd_SetsEnableManagedGpuDra(t *testing.T) {
	tests := []struct {
		name     string
		enabled  bool
		expected string
	}{
		{
			name:     "disabled by default",
			expected: "false",
		},
		{
			name:     "enabled",
			enabled:  true,
			expected: "true",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &aksnodeconfigv1.Configuration{}
			if tt.enabled {
				cfg.GpuConfig = &aksnodeconfigv1.GpuConfig{EnableManagedGpuDra: true}
			}
			cmd, err := BuildCSECmd(context.TODO(), cfg, nil)
			require.NoError(t, err)

			vars := environToMap(cmd.Env)
			assert.Equal(t, tt.expected, vars["ENABLE_MANAGED_GPU_DRA"])
		})
	}
}

func TestBuildCSECmd_SetsEnableKmpp(t *testing.T) {
	tests := []struct {
		name     string
		enabled  bool
		expected string
	}{
		{
			name:     "disabled by default",
			expected: "false",
		},
		{
			name:     "enabled",
			enabled:  true,
			expected: "true",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &aksnodeconfigv1.Configuration{EnableKmpp: tt.enabled}
			cmd, err := BuildCSECmd(context.TODO(), cfg, nil)
			require.NoError(t, err)

			vars := environToMap(cmd.Env)
			assert.Equal(t, tt.expected, vars["ENABLE_KMPP"])
		})
	}
}

func TestBuildCSECmd_StreamingConnectionIdleTimeout_VersionGated(t *testing.T) {
	testCases := []struct {
		name           string
		k8sVersion     string
		expectInConfig bool
	}{
		{
			name:           "k8s 1.33 keeps streamingConnectionIdleTimeout in config file",
			k8sVersion:     "1.33.0",
			expectInConfig: true,
		},
		{
			name:           "k8s 1.34.0 removes streamingConnectionIdleTimeout from config file",
			k8sVersion:     "1.34.0",
			expectInConfig: false,
		},
		{
			name:           "k8s 1.35.0 removes streamingConnectionIdleTimeout from config file",
			k8sVersion:     "1.35.0",
			expectInConfig: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			config := &aksnodeconfigv1.Configuration{
				KubernetesVersion: tc.k8sVersion,
				KubeletConfig: &aksnodeconfigv1.KubeletConfig{
					EnableKubeletConfigFile: true,
					KubeletConfigFileConfig: &aksnodeconfigv1.KubeletConfigFileConfig{
						StreamingConnectionIdleTimeout: "4h",
						ClusterDomain:                  "cluster.local",
					},
				},
			}

			cmd, err := BuildCSECmd(context.TODO(), config, nil)
			require.NoError(t, err)

			vars := environToMap(cmd.Env)
			configContent := vars["KUBELET_CONFIG_FILE_CONTENT"]
			require.NotEmpty(t, configContent, "KUBELET_CONFIG_FILE_CONTENT should not be empty")

			decoded, err := base64.StdEncoding.DecodeString(configContent)
			require.NoError(t, err)

			configJSON := string(decoded)
			if tc.expectInConfig {
				assert.Contains(t, configJSON, "streamingConnectionIdleTimeout",
					"expected streamingConnectionIdleTimeout in config file for k8s %s", tc.k8sVersion)
			} else {
				assert.NotContains(t, configJSON, "streamingConnectionIdleTimeout",
					"expected streamingConnectionIdleTimeout to be absent from config file for k8s %s", tc.k8sVersion)
			}
		})
	}
}

func TestAKSNodeConfigCompatibilityFromJsonToCSECommand(t *testing.T) {
	tests := []struct {
		name      string
		folder    string
		validator func(cmd *exec.Cmd)
	}{
		{
			name:   "with empty config. Parser Should provide default values to unset fields.",
			folder: "Compatibility+EmptyConfig",
			validator: func(cmd *exec.Cmd) {
				vars := environToMap(cmd.Env)
				sysctlContent, err := getBase64DecodedValue([]byte(vars["SYSCTL_CONTENT"]))
				require.NoError(t, err)
				assert.Contains(t, sysctlContent, fmt.Sprintf("net.ipv4.tcp_retries2=%v", 8))
				assert.Contains(t, sysctlContent, fmt.Sprintf("net.core.message_burst=%v", 80))
				assert.Contains(t, sysctlContent, fmt.Sprintf("net.core.message_cost=%v", 40))
				assert.Contains(t, sysctlContent, fmt.Sprintf("net.core.somaxconn=%v", 16384))
				assert.Contains(t, sysctlContent, fmt.Sprintf("net.ipv4.tcp_max_syn_backlog=%v", 16384))
				assert.Contains(t, sysctlContent, fmt.Sprintf("net.ipv4.neigh.default.gc_thresh1=%v", 4096))
				assert.Contains(t, sysctlContent, fmt.Sprintf("net.ipv4.neigh.default.gc_thresh2=%v", 8192))
				assert.Contains(t, sysctlContent, fmt.Sprintf("net.ipv4.neigh.default.gc_thresh3=%v", 16384))
				assertHasKeyWithValue(t, vars, "IS_KATA", "false")
				assertHasKeyWithValue(t, vars, "ENABLE_UNATTENDED_UPGRADES", "false")
				assertHasKeyWithValue(t, vars, "NEEDS_CGROUPV2", "false")
				assertHasKeyWithValue(t, vars, "ADMINUSER", "azureuser")
				assertHasKeyWithValue(t, vars, "SWAP_FILE_SIZE_MB", "0")
				assertHasKeyWithValue(t, vars, "SHOULD_CONFIG_TRANSPARENT_HUGE_PAGE", "false")
				assertHasKeyWithValue(t, vars, "THP_ENABLED", "")
				assertHasKeyWithValue(t, vars, "THP_DEFRAG", "")
				assertHasKeyWithValue(t, vars, "DISABLE_SSH", "false")
				assertHasKeyWithValue(t, vars, "IS_VHD", "true")
				assertHasKeyWithValue(t, vars, "MOBY_VERSION", "")
				assertHasKeyWithValue(t, vars, "LOAD_BALANCER_SKU", "")
				assertHasKeyWithValue(t, vars, "NETWORK_POLICY", "")
				assertHasKeyWithValue(t, vars, "NETWORK_PLUGIN", "")
				assertHasKeyWithValue(t, vars, "VNET_CNI_PLUGINS_URL", "")
				assertHasKeyWithValue(t, vars, "LOCATION", "")
				assertHasKeyWithValue(t, vars, "GPU_NODE", "false")
				assertHasKeyWithValue(t, vars, "MIG_NODE", "false")
				assertHasKeyWithValue(t, vars, "GPU_INSTANCE_PROFILE", "")
				assertHasKeyWithValue(t, vars, "NVIDIA_MIG_PROFILE_LAYOUT", "")
				assertHasKeyWithValue(t, vars, "CUSTOM_CA_TRUST_COUNT", "0")
				assertHasKeyWithValue(t, vars, "SHOULD_CONFIGURE_CUSTOM_CA_TRUST", "false")
				assertHasKeyWithValue(t, vars, "KUBELET_FLAGS", "")
				assertHasKeyWithValue(t, vars, "KUBELET_NODE_LABELS", "")
				assertHasKeyWithValue(t, vars, "HTTP_PROXY_URLS", "")
				assertHasKeyWithValue(t, vars, "HTTPS_PROXY_URLS", "")
				assertHasKeyWithValue(t, vars, "NO_PROXY_URLS", "")
				assertHasKeyWithValue(t, vars, "HTTP_PROXY_TRUSTED_CA", "")
				assertHasKeyWithValue(t, vars, "TARGET_ENVIRONMENT", helpers.DefaultCloudName)
				assertHasKeyWithValue(t, vars, "MCR_REPOSITORY_BASE", "mcr.microsoft.com/")
				assertHasKeyWithValue(t, vars, "ARM_RESOURCE_ENDPOINT", "https://management.azure.com/")
				assertHasKeyWithValue(t, vars, "TLS_BOOTSTRAP_TOKEN", "")
				assertHasKeyWithValue(t, vars, "REMOVE_BOOTSTRAP_KUBECONFIG", "false")
				assertHasKeyWithValue(t, vars, "ENABLE_SECURE_TLS_BOOTSTRAPPING", "false")
				assertHasKeyWithValue(t, vars, "SECURE_TLS_BOOTSTRAPPING_AAD_RESOURCE", "")
				assertHasKeyWithValue(t, vars, "SECURE_TLS_BOOTSTRAPPING_USER_ASSIGNED_IDENTITY_ID", "")
				assertHasKeyWithValue(t, vars, "CUSTOM_SECURE_TLS_BOOTSTRAPPING_CLIENT_DOWNLOAD_URL", "")
				assertHasKeyWithValue(t, vars, "SECURE_TLS_BOOTSTRAPPING_VALIDATE_KUBECONFIG_TIMEOUT", "")
				assertHasKeyWithValue(t, vars, "SECURE_TLS_BOOTSTRAPPING_GET_ACCESS_TOKEN_TIMEOUT", "")
				assertHasKeyWithValue(t, vars, "SECURE_TLS_BOOTSTRAPPING_GET_INSTANCE_DATA_TIMEOUT", "")
				assertHasKeyWithValue(t, vars, "SECURE_TLS_BOOTSTRAPPING_GET_NONCE_TIMEOUT", "")
				assertHasKeyWithValue(t, vars, "SECURE_TLS_BOOTSTRAPPING_GET_ATTESTED_DATA_TIMEOUT", "")
				assertHasKeyWithValue(t, vars, "SECURE_TLS_BOOTSTRAPPING_GET_CREDENTIAL_TIMEOUT", "")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cseCMD, err := BuildCSECmd(context.TODO(), &aksnodeconfigv1.Configuration{}, nil)
			require.NoError(t, err)

			generateTestDataIfRequested(t, tt.folder, cseCMD)

			if tt.validator != nil {
				tt.validator(cseCMD)
			}
		})
	}
}

func environToMap(env []string) map[string]string {
	envMap := make(map[string]string)
	for _, e := range env {
		kv := strings.SplitN(e, "=", 2)
		if len(kv) == 2 {
			envMap[kv[0]] = kv[1]
		}
	}
	return envMap
}

func TestContractCompatibilityHandledByProtobuf(t *testing.T) {
	t.Run("with unexpected new fields in json should be ignored", func(t *testing.T) {
		// The unexpected fields will natively be ignored when unmarshalling the json to the contract object.
		// We use this test to ensure it.
		assert.Equal(t,
			loadAKSNodeConfig("./testdata/test_aksnodeconfig.json"),
			loadAKSNodeConfig("./testdata/test_aksnodeconfig_fields_unexpected.json"),
		)
	})

	t.Run("with missing fields in json should be set with default values", func(t *testing.T) {
		aksNodeConfigUT := loadAKSNodeConfig("./testdata/test_aksnodeconfig_fields_missing.json")
		assert.Empty(t, aksNodeConfigUT.GetLinuxAdminUsername())

		// if an optional (explicit presence) bool field is unset, it will be set to nil by protobuf by default.
		// Here we don't use the getter because getter is nil safe and will default to false.
		assert.Nil(t, aksNodeConfigUT.IsVhd)

		// if an optional (explicit presence) field is unset, it will be set to nil by protobuf by default.
		// Here we don't use the getter because getter is nil safe and will default to false.
		assert.Nil(t, aksNodeConfigUT.ClusterConfig.LoadBalancerConfig.ExcludeMasterFromStandardLoadBalancer)

		// if an optional enum field is unset, it will be set to 0 (in this case LoadBalancerConfig_UNSPECIFIED) by protobuf by default.
		assert.Equal(t, aksnodeconfigv1.LoadBalancerSku_LOAD_BALANCER_SKU_UNSPECIFIED, aksNodeConfigUT.ClusterConfig.LoadBalancerConfig.GetLoadBalancerSku())
	})

	t.Run("marshal/unmarshal", func(t *testing.T) {
		content, err := os.ReadFile("./testdata/test_aksnodeconfig.json")
		require.NoError(t, err)
		cfg, err := nodeconfigutils.UnmarshalConfigurationV1(content)
		require.NoError(t, err)
		marshalled, err := nodeconfigutils.MarshalConfigurationV1(cfg)
		require.NoError(t, err)
		assert.JSONEq(t, string(content), string(marshalled))
	})
}

func getBase64DecodedValue(data []byte) (string, error) {
	decoded, err := base64.StdEncoding.DecodeString(string(data))
	if err != nil {
		return "", err
	}

	return string(decoded), nil
}

func loadAKSNodeConfig(jsonFilePath string) *aksnodeconfigv1.Configuration {
	content, err := os.ReadFile(jsonFilePath)
	if err != nil {
		log.Fatal(err)
	}
	cfg, err := nodeconfigutils.UnmarshalConfigurationV1(content)
	if err != nil {
		log.Printf("Failed to unmarshal the aksnodeconfigv1 from json: %v", err)
	}
	return cfg
}

func generateTestDataIfRequested(t *testing.T, folder string, cmd *exec.Cmd) {
	if os.Getenv("GENERATE_TEST_DATA") == "true" {
		if _, err := os.Stat(fmt.Sprintf("./testdata/%s", folder)); os.IsNotExist(err) {
			e := os.MkdirAll(fmt.Sprintf("./testdata/%s", folder), 0755)
			assert.NoError(t, e)
		}
		err := os.WriteFile(fmt.Sprintf("./testdata/%s/generatedCSECommand", folder), []byte(cmd.String()), 0644)
		assert.NoError(t, err)
	}
}

func assertHasKeyWithValue[K comparable, V any](t *testing.T, m map[K]V, key K, value V) {
	assert.Contains(t, m, key, "expected map to contain key: %v", key)
	assert.Equal(t, value, m[key], "expected map to have key-value pair %s=%v", key, value)
}

func TestParseContainerdVersionOutput(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   string
	}{
		{
			name:   "containerd v2 with package revision",
			output: "containerd github.com/containerd/containerd/v2 2.3.2-1 fff62f14765df376e5fc36f5a8f8e795b5670f61",
			want:   "2.3.2",
		},
		{
			name:   "containerd v2 without package revision",
			output: "containerd github.com/containerd/containerd/v2 v2.0.0 abc123",
			want:   "2.0.0",
		},
		{
			name:   "containerd v1 with package revision",
			output: "containerd containerd.io 1.7.22-1 c814c75abc123",
			want:   "1.7.22",
		},
		{
			name:   "containerd v1 without package revision",
			output: "containerd containerd.io 1.7.22 c814c75abc123",
			want:   "1.7.22",
		},
		{
			name:   "containerd v2 pre-release suffix",
			output: "containerd github.com/containerd/containerd/v2 2.0.0-beta.1 abc123",
			want:   "2.0.0",
		},
		{
			name:   "containerd v2 rc suffix",
			output: "containerd github.com/containerd/containerd/v2 v2.1.0-rc.2 abc123",
			want:   "2.1.0",
		},
		{
			name:   "empty output",
			output: "",
			want:   "",
		},
		{
			name:   "unexpected format",
			output: "not a valid output",
			want:   "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseContainerdVersionOutput(tt.output)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestBuildCSECmd_DetectsContainerdV2FromSystem(t *testing.T) {
	// Create a fake containerd binary that outputs a v2 version string.
	tmpDir := t.TempDir()
	fakeBin := tmpDir + "/containerd"
	err := os.WriteFile(fakeBin, []byte("#!/bin/sh\necho 'containerd github.com/containerd/containerd/v2 2.3.2-1 fff62f14765df376e5fc36f5a8f8e795b5670f61'\n"), 0755)
	require.NoError(t, err)

	// Prepend tmpDir to PATH so our fake binary is found first.
	t.Setenv("PATH", tmpDir+":"+os.Getenv("PATH"))

	for _, isKata := range []bool{false, true} {
		t.Run(fmt.Sprintf("isKata=%t", isKata), func(t *testing.T) {
			config := &aksnodeconfigv1.Configuration{
				IsKata:           isKata,
				NeedsCgroupv2:    new(true),
				ContainerdConfig: &aksnodeconfigv1.ContainerdConfig{},
			}

			cmd, err := BuildCSECmd(context.TODO(), config, nil)
			require.NoError(t, err)

			vars := environToMap(cmd.Env)
			assert.Equal(t, fmt.Sprintf("%t", isKata), vars["IS_KATA"])
			for _, key := range []string{"CONTAINERD_CONFIG_CONTENT", "CONTAINERD_CONFIG_NO_GPU_CONTENT"} {
				containerdConfig, err := getBase64DecodedValue([]byte(vars[key]))
				require.NoError(t, err)
				if isKata {
					assert.Contains(t, containerdConfig, `plugins."io.containerd.grpc.v1.cri"`)
					assert.Contains(t, containerdConfig, `disable_snapshot_annotations = false`)
					assert.NotContains(t, containerdConfig, `plugins."io.containerd.cri.v1.images"`)
					assert.NotContains(t, containerdConfig, `plugins."io.containerd.cri.v1.runtime"`)
				} else {
					assert.Contains(t, containerdConfig, `plugins."io.containerd.cri.v1.images"`)
					assert.NotContains(t, containerdConfig, `[plugins."io.containerd.grpc.v1.cri".containerd]`)
				}
			}
		})
	}
}

func TestBuildCSECmd_FallsBackToV1WhenContainerdDetectionFails(t *testing.T) {
	// Ensure no containerd binary is found by setting PATH to an empty temp dir.
	tmpDir := t.TempDir()
	t.Setenv("PATH", tmpDir)

	config := &aksnodeconfigv1.Configuration{
		// ContainerdVersion is intentionally NOT set and detection will fail.
		ContainerdConfig: &aksnodeconfigv1.ContainerdConfig{},
	}

	// BuildCSECmd should NOT return an error even when containerd detection fails.
	cmd, err := BuildCSECmd(context.TODO(), config, nil)
	require.NoError(t, err)

	vars := environToMap(cmd.Env)

	// Version should remain empty (detection failed gracefully).
	assert.Empty(t, vars["CONTAINERD_VERSION"])

	// Verify the v1 containerd config template was used (uses "io.containerd.grpc.v1.cri" path).
	containerdConfig, err := getBase64DecodedValue([]byte(vars["CONTAINERD_CONFIG_NO_GPU_CONTENT"]))
	require.NoError(t, err)
	assert.Contains(t, containerdConfig, `plugins."io.containerd.grpc.v1.cri"`)
	assert.NotContains(t, containerdConfig, `plugins."io.containerd.cri.v1.images"`)
}
