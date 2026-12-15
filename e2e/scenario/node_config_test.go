package scenario

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Azure/agentbaker/aks-node-controller/parser"
	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"
	"github.com/Azure/agentbaker/aks-node-controller/pkg/nodeconfigutils"
	"github.com/Azure/agentbaker/e2e/components"
	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/pkg/agent"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Masterminds/semver/v3"
	"github.com/stretchr/testify/require"
)

func TestWindowsKubeletCloudConfigFlagCompatibility(t *testing.T) {
	for _, version := range []string{"1.33.13", "1.34.0", "1.36.5"} {
		t.Run(version, func(t *testing.T) {
			nbc, err := baseTemplateWindows("westus2", version)
			require.NoError(t, err)
			args := nbc.GetOrderedKubeletConfigStringForPowershell(nil)
			if version == "1.33.13" {
				require.Contains(t, args, "--cloud-config=c:\\k\\azure.json")
			} else {
				require.NotContains(t, args, "--cloud-config=")
			}
			require.Contains(t, args, "--cloud-provider=external")
		})
	}
}

func latestSupportedWindowsTestVersion(t *testing.T, distro datamodel.Distro, cached []string) *semver.Version {
	t.Helper()
	var latest *semver.Version
	for _, raw := range cached {
		version, err := semver.StrictNewVersion(components.RemoveLeadingV(raw))
		require.NoError(t, err)
		if windowsKubernetesVersionSupported(distro, version) && (latest == nil || version.GreaterThan(latest)) {
			latest = version
		}
	}
	require.NotNil(t, latest, "components.json must list supported Windows Kubernetes releases for %s", distro)
	return latest
}

func TestWindowsDefaultsPreferCachedVersionsNearCurrentClusterVersion(t *testing.T) {
	cached := components.GetExpectedPackageVersions("kubernetes-binaries", "windows", "default")
	for _, vhd := range []*config.Image{
		config.VHDWindows2022Containerd, config.VHDWindows2022ContainerdGen2,
		config.VHDWindows2025, config.VHDWindows2025Gen2, config.VHDWindows2025Gen2TL,
	} {
		selected := latestSupportedWindowsTestVersion(t, vhd.Distro, cached)
		uncached := selected.IncPatch()
		for _, version := range []string{selected.String(), uncached.String()} {
			t.Run(vhd.Name+"/"+version, func(t *testing.T) {
				cluster := nodeConfigTestCluster(version)
				cluster.Model.Properties.KubernetesVersion = to.Ptr("1.30.12")
				nbc, err := getBaseNBC(t.Context(), cluster, vhd)
				require.NoError(t, err)
				require.Equal(t, selected.String(), nbc.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion)
				require.Equal(t, fmt.Sprintf("https://packages.aks.azure.com/kubernetes/v%[1]s/windowszip/v%[1]s-1int.zip", selected.String()), nbc.K8sComponents.WindowsPackageURL)
			})
		}
	}
	cluster := nodeConfigTestCluster("1.36.5")
	cluster.Model.Properties.CurrentKubernetesVersion = nil
	_, err := getBaseNBC(t.Context(), cluster, config.VHDWindows2022Containerd)
	require.ErrorContains(t, err, "no current Kubernetes version")
}

func TestWindows2022DefaultsCapBothVersionAndPackage(t *testing.T) {
	cached := components.GetExpectedPackageVersions("kubernetes-binaries", "windows", "default")
	for i := range cached {
		cached[i] = components.RemoveLeadingV(cached[i])
	}
	for _, vhd := range []*config.Image{config.VHDWindows2022Containerd, config.VHDWindows2022ContainerdGen2} {
		t.Run(vhd.Name, func(t *testing.T) {
			nbc, err := getBaseNBC(t.Context(), nodeConfigTestCluster("1.37.1"), vhd)
			require.NoError(t, err)
			version := nbc.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion
			parsed, err := semver.StrictNewVersion(version)
			require.NoError(t, err)
			require.Equal(t, uint64(1), parsed.Major())
			require.Less(t, parsed.Minor(), uint64(37))
			require.GreaterOrEqual(t, parsed.Minor(), uint64(34))
			require.Contains(t, cached, version)
			require.Equal(t, fmt.Sprintf("https://packages.aks.azure.com/kubernetes/v%[1]s/windowszip/v%[1]s-1int.zip", version), nbc.K8sComponents.WindowsPackageURL)
		})
	}
}

func TestWindowsKubernetesVersionSelection(t *testing.T) {
	for _, tc := range []struct {
		name    string
		distro  datamodel.Distro
		cluster string
		cached  []string
		want    string
	}{
		{"prefers cached patch over uncached cluster patch", datamodel.AKSWindows2022Containerd, "v1.36.5", []string{"v1.35.10", "v1.36.4"}, "1.36.4"},
		{"prefers newest cached patch even when cluster patch is cached", datamodel.AKSWindows2022Containerd, "1.36.5", []string{"1.36.5", "1.36.10", "1.36.9"}, "1.36.10"},
		{"prefers closest older minor when cluster minor is uncached", datamodel.AKSWindows2025Gen2, "1.36.5", []string{"v1.34.11", "v1.37.0", "v1.35.8", "v1.33.13"}, "1.35.8"},
		{"WS2025 supports 1.32 exactly", datamodel.AKSWindows2025, "1.32.0", []string{"v1.32.12"}, "1.32.12"},
		{"WS2025 has no 1.36 ceiling", datamodel.AKSWindows2025Gen2, "1.37.1", []string{"v1.36.4", "v1.37.0"}, "1.37.0"},
		{"WS2022 caps below 1.37 with semantic patch ordering", datamodel.AKSWindows2022Containerd, "1.37.1",
			[]string{"v1.36.9", "v1.37.0", "v1.36.10", "v1.36.11-rc.1", "invalid"}, "1.36.10"},
		{"WS2022 Gen2 allows three-minor skew", datamodel.AKSWindows2022ContainerdGen2, "1.39.0", []string{"v1.36.10"}, "1.36.10"},
		{"WS2022 rejects four-minor skew", datamodel.AKSWindows2022Containerd, "1.40.0", []string{"v1.36.10"}, ""},
		{"WS2022 rejects unsupported cached versions", datamodel.AKSWindows2022Containerd, "1.37.0", []string{"v1.37.0"}, ""},
		{"WS2025 cannot upgrade beyond an old control plane", datamodel.AKSWindows2025Gen2TL, "1.31.14", []string{"v1.32.0", "v1.31.14"}, ""},
		{"missing compatible metadata fails", datamodel.AKSWindows2022Containerd, "1.37.0", nil, ""},
		{"supported cluster version still requires cached metadata", datamodel.AKSWindows2022Containerd, "1.36.5", nil, ""},
		{"invalid cluster version fails", datamodel.AKSWindows2025, "invalid", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			version, err := selectWindowsKubernetesVersion(tc.distro, tc.cluster, tc.cached)
			if tc.want == "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, version)
		})
	}
}

func TestWindows2025ScenarioMutatorsPreserveDefaultVersion(t *testing.T) {
	cached := components.GetExpectedPackageVersions("kubernetes-binaries", "windows", "default")
	for _, name := range []string{"Windows2025", "Windows2025Gen2", "Windows2025Gen2TrustedLaunch"} {
		t.Run(name, func(t *testing.T) {
			var registered *Scenario
			for _, candidate := range List() {
				if candidate.Name == name {
					registered = candidate
					break
				}
			}
			require.NotNil(t, registered)
			clusterVersion := latestSupportedWindowsTestVersion(t, registered.VHD.Distro, cached)
			cluster := nodeConfigTestCluster(clusterVersion.String())
			nbc, err := getBaseNBC(t.Context(), cluster, registered.VHD)
			require.NoError(t, err)
			version := nbc.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion
			packageURL := nbc.K8sComponents.WindowsPackageURL
			s := &Scenario{Config: registered.Config, Runtime: &ScenarioRuntime{Cluster: cluster}}
			require.NoError(t, prepareNodeConfiguration(t.Context(), s, nbc))
			require.Equal(t, version, nbc.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion)
			require.Equal(t, packageURL, nbc.K8sComponents.WindowsPackageURL)
		})
	}
}

func TestWindowsOverridesRespectOSSupport(t *testing.T) {
	for _, tc := range []struct {
		vhd     *config.Image
		version string
		valid   bool
	}{
		{config.VHDWindows2022Containerd, "1.36.0", true},
		{config.VHDWindows2022Containerd, "1.37.0", false},
		{config.VHDWindows2025Gen2, "1.32.0", true},
		{config.VHDWindows2025Gen2, "1.31.14", false},
	} {
		t.Run(tc.vhd.Name+"/"+tc.version, func(t *testing.T) {
			cluster := nodeConfigTestCluster("1.36.5")
			nbc, err := baseTemplateWindows("westus2", "1.36.5")
			require.NoError(t, err)
			nbc.AgentPoolProfile.Distro = tc.vhd.Distro
			s := &Scenario{
				Config: Config{
					VHD: tc.vhd,
					BootstrapConfigMutatorWithError: func(_ context.Context, _ *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) error {
						nbc.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion = tc.version
						nbc.K8sComponents.WindowsPackageURL = fmt.Sprintf("https://packages.aks.azure.com/kubernetes/v%[1]s/windowszip/v%[1]s-1int.zip", tc.version)
						return nil
					},
				},
				Runtime: &ScenarioRuntime{Cluster: cluster},
			}
			err = prepareNodeConfiguration(t.Context(), s, nbc)
			if !tc.valid {
				require.ErrorContains(t, err, "does not support Kubernetes")
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.version, nbc.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion)
		})
	}
}

func TestExperimentalSettingsScenarioModes(t *testing.T) {
	originalDisable, originalPreProvision := config.Config.DisableScriptless, config.Config.TestPreProvision
	t.Cleanup(func() {
		config.Config.DisableScriptless, config.Config.TestPreProvision = originalDisable, originalPreProvision
	})
	for _, mode := range []struct {
		disable, preProvision bool
	}{{false, false}, {true, false}, {false, true}, {true, true}} {
		config.Config.DisableScriptless, config.Config.TestPreProvision = mode.disable, mode.preProvision
		require.Equal(t, mode.disable || mode.preProvision, skipExperimentalSettingsWithoutANC(t.Context()) != "")
	}
}

func TestCommonSysctlConfigHonorsExplicitOverrides(t *testing.T) {
	s := &Scenario{}
	require.Equal(t, "8", commonSysctlConfig(s)["net.ipv4.tcp_retries2"])
	s.Runtime = &ScenarioRuntime{}
	require.Equal(t, "8", commonSysctlConfig(s)["net.ipv4.tcp_retries2"])
	s.Runtime.AKSNodeConfig = &aksnodeconfigv1.Configuration{
		CustomLinuxOsConfig: &aksnodeconfigv1.CustomLinuxOsConfig{
			SysctlConfig: &aksnodeconfigv1.SysctlConfig{
				NetIpv4TcpRetries2: to.Ptr(int32(7)),
				NetCoreSomaxconn:   to.Ptr(int32(0)),
			},
		},
	}
	expected := commonSysctlConfig(s)
	require.Equal(t, "7", expected["net.ipv4.tcp_retries2"])
	require.Equal(t, "0", expected["net.core.somaxconn"])
	require.Equal(t, "16384", expected["net.ipv4.tcp_max_syn_backlog"])
}

func TestCreateAKSNodeConfigPreservesProvisioningPhase(t *testing.T) {
	for _, bake := range []bool{true, false} {
		t.Run(fmt.Sprintf("bake=%t", bake), func(t *testing.T) {
			nbc, err := baseTemplateLinux("westus2", "1.37.1", "amd64")
			require.NoError(t, err)
			nbc.EnableScriptlessAKSNodeConfig = true
			nbc.PreProvisionOnly = bake
			cfg, err := createAKSNodeConfig(nodeConfigTestCluster("1.37.1"), config.VHDUbuntu2404Gen2Containerd,
				func(_ *Cluster, cfg *aksnodeconfigv1.Configuration) error {
					cfg.PreProvisionOnly = bake
					return nil
				})
			require.NoError(t, err)
			require.Equal(t, bake, cfg.PreProvisionOnly)
			data, err := nodeconfigutils.MarshalConfigurationV1(cfg)
			require.NoError(t, err)
			nbc.AKSNodeConfigJSON = string(data)
			require.NoError(t, agent.ValidateAndSetLinuxNodeBootstrappingConfigurationWithError(nbc))
			require.Equal(t, string(data), nbc.AKSNodeConfigJSON)
			cmd, err := parser.BuildCSECmd(t.Context(), cfg, nil)
			require.NoError(t, err)
			require.Contains(t, cmd.Env, fmt.Sprintf("PRE_PROVISION_ONLY=%t", bake))
		})
	}
}

func TestPrepareNodeConfigurationNBCOptOutPreservesComparison(t *testing.T) {
	originalDisableScriptless := config.Config.DisableScriptless
	config.Config.DisableScriptless = false
	t.Cleanup(func() { config.Config.DisableScriptless = originalDisableScriptless })

	for _, vhd := range []*config.Image{
		config.VHDUbuntu2204Gen2Containerd,
		config.VHDUbuntu2404Gen1Containerd,
		config.VHDUbuntu2604MinimalGen2Containerd,
		config.VHDAzureLinuxV3Gen2,
	} {
		for _, tc := range []struct {
			name    string
			optOut  bool
			withANC bool
			force   bool
		}{
			{name: "ANC default", withANC: true},
			{name: "ANC default without mutators"},
			{name: "explicit NBC opt-out with comparison", optOut: true, withANC: true},
			{name: "explicit NBC opt-out without comparison", optOut: true},
			{name: "sampled NBC overrides both bootstrap mutators", withANC: true, force: true},
			{name: "sampled NBC without comparison", force: true},
		} {
			t.Run(vhd.Name+"/"+tc.name, func(t *testing.T) {
				nbc, err := baseTemplateLinux("westus2", "1.36.5", "amd64")
				require.NoError(t, err)
				nbc.AgentPoolProfile.Distro = vhd.Distro
				nbc.SubscriptionID = "test-subscription"
				nbc.ResourceGroupName = "test-resource-group"
				nbc.ContainerService.Properties.HostedMasterProfile = &datamodel.HostedMasterProfile{
					FQDN: "test-api.example.com",
				}
				s := &Scenario{
					Config: Config{
						VHD:                      vhd,
						ForceScriptlessNBCCSECmd: tc.force,
					},
					Runtime: &ScenarioRuntime{Cluster: nodeConfigTestCluster("1.36.5"), EnableScriptlessNBCCSECmd: true},
				}
				if tc.withANC {
					s.AKSNodeConfigMutator = func(_ *Cluster, cfg *aksnodeconfigv1.Configuration) {
						cfg.NetworkConfig.NetworkPlugin = aksnodeconfigv1.NetworkPlugin_NETWORK_PLUGIN_AZURE
					}
				}
				if tc.optOut {
					s.BootstrapConfigMutator = func(_ *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) {
						nbc.EnableScriptlessAKSNodeConfig = false
					}
				}
				if tc.force {
					s.BootstrapConfigMutator = func(_ *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) {
						nbc.EnableScriptlessAKSNodeConfig = true
					}
					s.BootstrapConfigMutatorWithError = func(_ context.Context, _ *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) error {
						nbc.EnableScriptlessAKSNodeConfig = true
						nbc.EnableScriptlessNBCCSECmd = false
						return nil
					}
				}

				require.NoError(t, prepareNodeConfiguration(t.Context(), s, nbc))
				wantNBC := tc.optOut || tc.force
				require.Equal(t, !wantNBC, nbc.EnableScriptlessAKSNodeConfig)
				require.Equal(t, wantNBC, nbc.EnableScriptlessNBCCSECmd)
				require.Equal(t, wantNBC, usesScriptlessNBCCSECmd(s))
				require.False(t, nbc.EnableScriptlessCSECmd)
				if tc.withANC || !wantNBC {
					require.NotNil(t, s.Runtime.AKSNodeConfig)
					require.True(t, json.Valid([]byte(nbc.AKSNodeConfigJSON)))
					if tc.withANC {
						require.Equal(t, aksnodeconfigv1.NetworkPlugin_NETWORK_PLUGIN_AZURE, s.Runtime.AKSNodeConfig.NetworkConfig.NetworkPlugin)
						require.Contains(t, nbc.AKSNodeConfigJSON, "NETWORK_PLUGIN_AZURE")
					}
				} else {
					require.Nil(t, s.Runtime.AKSNodeConfig)
					require.Empty(t, nbc.AKSNodeConfigJSON)
				}
			})
		}
	}
}

func TestPrepareNodeConfigurationPreservesCachingMode(t *testing.T) {
	for _, phase3 := range []bool{false, true} {
		for _, bake := range []bool{false, true} {
			t.Run(fmt.Sprintf("phase3=%t/bake=%t", phase3, bake), func(t *testing.T) {
				nbc, err := baseTemplateLinux("westus2", "1.36.5", "amd64")
				require.NoError(t, err)
				nbc.PreProvisionOnly = bake
				nbc.SubscriptionID = "test-subscription"
				nbc.ResourceGroupName = "test-resource-group"
				nbc.ContainerService.Properties.HostedMasterProfile = &datamodel.HostedMasterProfile{
					FQDN: "test-api.example.com",
				}
				s := &Scenario{
					Config: Config{
						VHD:                  config.VHDUbuntu2604MinimalGen2Containerd,
						VHDCaching:           true,
						AKSNodeConfigMutator: func(_ *Cluster, _ *aksnodeconfigv1.Configuration) {},
					},
					Runtime: &ScenarioRuntime{Cluster: nodeConfigTestCluster("1.36.5"), EnableScriptlessNBCCSECmd: true},
				}
				if phase3 {
					s.BootstrapConfigMutator = func(_ *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) {
						nbc.EnableScriptlessAKSNodeConfig = true
					}
				}
				require.NoError(t, prepareNodeConfiguration(t.Context(), s, nbc))
				require.Equal(t, phase3, nbc.EnableScriptlessAKSNodeConfig)
				require.Equal(t, !phase3, nbc.EnableScriptlessNBCCSECmd)
				require.Equal(t, bake, s.Runtime.AKSNodeConfig.PreProvisionOnly)
			})
		}
	}
}

func TestForcedNBCRejectsUnsupportedProvisioning(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Scenario, *datamodel.NodeBootstrappingConfiguration)
	}{
		{"disabled", func(_ *Scenario, _ *datamodel.NodeBootstrappingConfiguration) { config.Config.DisableScriptless = true }},
		{"pre-provision run", func(_ *Scenario, _ *datamodel.NodeBootstrappingConfiguration) { config.Config.TestPreProvision = true }},
		{"pre-provision config", func(_ *Scenario, nbc *datamodel.NodeBootstrappingConfiguration) { nbc.PreProvisionOnly = true }},
		{"VHD caching", func(s *Scenario, _ *datamodel.NodeBootstrappingConfiguration) { s.VHDCaching = true }},
		{"CustomData only", func(_ *Scenario, nbc *datamodel.NodeBootstrappingConfiguration) {
			nbc.CustomDataOnlyProvisioning = true
		}},
		{"unsupported image", func(s *Scenario, _ *datamodel.NodeBootstrappingConfiguration) { s.VHD = config.VHDAzureLinuxV2Gen2 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := config.Config
			config.Config = config.DefaultConfiguration()
			t.Cleanup(func() { config.Config = original })
			nbc, err := baseTemplateLinux("westus2", "1.36.5", "amd64")
			require.NoError(t, err)
			s := &Scenario{
				Config:  Config{VHD: config.VHDUbuntu2204Gen2Containerd, ForceScriptlessNBCCSECmd: true},
				Runtime: &ScenarioRuntime{},
			}
			tc.change(s, nbc)
			require.ErrorContains(t, prepareNodeConfiguration(t.Context(), s, nbc), "cannot use forced scriptless NBC-command")
		})
	}
}

func TestLinuxKubeletConfigFileDefaults(t *testing.T) {
	for _, version := range []string{"1.33.12", "1.36.5", "1.37.1"} {
		for _, arch := range []string{"amd64", "arm64"} {
			t.Run(version+"/"+arch, func(t *testing.T) {
				nbc, err := baseTemplateLinux("westus2", version, arch)
				require.NoError(t, err)
				require.True(t, nbc.EnableKubeletConfigFile)
				vhd := *config.VHDUbuntu2404Gen2Containerd
				vhd.Arch = arch
				cfg, err := createAKSNodeConfig(nodeConfigTestCluster(version), &vhd)
				require.NoError(t, err)
				require.True(t, cfg.KubeletConfig.EnableKubeletConfigFile)
				require.NotContains(t, cfg.KubeletConfig.KubeletFlags, "--max-pods")
				require.NotContains(t, cfg.KubeletConfig.KubeletFlags, "--kube-reserved")
				cmd, err := parser.BuildCSECmd(t.Context(), cfg, nil)
				require.NoError(t, err)
				env := make(map[string]string)
				for _, entry := range cmd.Env {
					key, value, _ := strings.Cut(entry, "=")
					env[key] = value
				}
				require.Equal(t, "true", env["KUBELET_CONFIG_FILE_ENABLED"])
				content, err := base64.StdEncoding.DecodeString(env["KUBELET_CONFIG_FILE_CONTENT"])
				require.NoError(t, err)
				var file datamodel.AKSKubeletConfiguration
				require.NoError(t, json.Unmarshal(content, &file))
				require.Equal(t, "KubeletConfiguration", file.Kind)
				require.Equal(t, int32(110), file.MaxPods)
				require.Equal(t, clusterDNSServiceIP, file.ClusterDNS[0])
				require.Equal(t, "1638Mi", file.KubeReserved["memory"])
			})
		}
	}
}

func TestCreateAKSNodeConfigPreservesScenarioOverrides(t *testing.T) {
	cfg, err := createAKSNodeConfig(nodeConfigTestCluster("1.37.1"), config.VHDUbuntu2404Gen2Containerd,
		func(_ *Cluster, cfg *aksnodeconfigv1.Configuration) error {
			file := cfg.KubeletConfig.KubeletConfigFileConfig
			file.MaxPods = to.Ptr(int32(73))
			file.KubeReserved = map[string]string{"cpu": "200m", "memory": "1Gi"}
			file.ClusterDns = []string{"169.254.10.11"}
			file.ServerTlsBootstrap = false
			file.FailSwapOn = to.Ptr(false)
			return nil
		})
	require.NoError(t, err)
	file := cfg.KubeletConfig.KubeletConfigFileConfig
	require.Equal(t, int32(73), file.GetMaxPods())
	require.Equal(t, map[string]string{"cpu": "200m", "memory": "1Gi"}, file.KubeReserved)
	require.Equal(t, []string{"169.254.10.11"}, file.ClusterDns)
	require.False(t, file.ServerTlsBootstrap)
	require.NotNil(t, file.FailSwapOn)
	require.False(t, *file.FailSwapOn)
}

func TestKubeletConfigFileExplicitOptOut(t *testing.T) {
	for _, name := range []string{
		"Ubuntu2204_NodeHardening_KubeReservedSlice_CLIFlags",
		"Ubuntu2604Minimal_NodeHardening_KubeReservedSlice_CLIFlags",
	} {
		t.Run(name, func(t *testing.T) {
			var scenario *Scenario
			for _, registered := range List() {
				if registered.Name == name {
					scenario = registered
					break
				}
			}
			require.NotNil(t, scenario, "scenario %s must remain registered", name)
			nbc, err := baseTemplateLinux("westus2", "1.37.1", "amd64")
			require.NoError(t, err)
			scenario.BootstrapConfigMutator(nil, nbc)
			require.False(t, nbc.EnableKubeletConfigFile)
			cfg, err := createAKSNodeConfig(nodeConfigTestCluster("1.37.1"), scenario.VHD,
				func(cluster *Cluster, cfg *aksnodeconfigv1.Configuration) error {
					scenario.AKSNodeConfigMutator(cluster, cfg)
					return nil
				})
			require.NoError(t, err)
			require.False(t, cfg.KubeletConfig.EnableKubeletConfigFile)
			require.Equal(t, "110", cfg.KubeletConfig.KubeletFlags["--max-pods"])
			require.Equal(t, "pods,kube-reserved,system-reserved", cfg.KubeletConfig.KubeletFlags["--enforce-node-allocatable"])
		})
	}
}

func TestLocalDNSKubeletSettingsPreserveConfigFileParity(t *testing.T) {
	for _, registered := range List() {
		if !strings.HasPrefix(registered.Name, "LocalDNS/") &&
			!strings.HasPrefix(registered.Name, "LocalDNSNoHostsPlugin/") {
			continue
		}
		t.Run(registered.Name, func(t *testing.T) {
			nbc, err := baseTemplateLinux("eastus", "1.34.0", "amd64")
			require.NoError(t, err)
			registered.BootstrapConfigMutator(nil, nbc)
			cfg, err := createAKSNodeConfig(nodeConfigTestCluster("1.34.0"), registered.VHD,
				func(cluster *Cluster, cfg *aksnodeconfigv1.Configuration) error {
					registered.AKSNodeConfigMutator(cluster, cfg)
					return nil
				})
			require.NoError(t, err)
			require.True(t, cfg.KubeletConfig.EnableKubeletConfigFile)
			require.NotContains(t, cfg.KubeletConfig.KubeletFlags, "--cluster-dns")
			require.NotContains(t, cfg.KubeletConfig.KubeletFlags, "--cluster-dns",
				"LocalDNS must not reintroduce a flag translated into the config file")
			require.Equal(t, []string{localDNSClusterListenerIP},
				cfg.KubeletConfig.KubeletConfigFileConfig.ClusterDns)
		})
	}
}

func TestLocalDNSForwardsToClusterDNSServiceIP(t *testing.T) {
	assertCoreDNSForwarding := func(t *testing.T, corefile string) {
		t.Helper()
		require.Contains(t, corefile, "forward . "+clusterDNSServiceIP)
		require.NotContains(t, corefile, "10.0.0.10", "LocalDNS must not use the default service IP")
	}

	t.Run("CSE", func(t *testing.T) {
		nbc, err := baseTemplateLinux("eastus", "1.34.0", "amd64")
		require.NoError(t, err)

		for _, variant := range []struct {
			name         string
			includeHosts bool
		}{
			{name: "base"},
			{name: "with_hosts", includeHosts: true},
		} {
			t.Run(variant.name, func(t *testing.T) {
				// CSE uses this separate top-level profile, not the nested AgentPoolProfiles[0].
				corefile, err := agent.GenerateLocalDNSCoreFile(nbc, nbc.AgentPoolProfile, variant.includeHosts)
				require.NoError(t, err)
				assertCoreDNSForwarding(t, corefile)
			})
		}
	})

	t.Run("ANC", func(t *testing.T) {
		cfg, err := createAKSNodeConfig(nodeConfigTestCluster("1.34.0"), config.VHDUbuntu2404Gen2Containerd)
		require.NoError(t, err)
		require.Equal(t, clusterDNSServiceIP, cfg.GetClusterConfig().GetClusterNetworkConfig().GetCoreDnsServiceIp())

		// Build the command to inspect its rendered corefiles without executing provisioning.
		cmd, err := parser.BuildCSECmd(t.Context(), cfg, nil)
		require.NoError(t, err)
		env := make(map[string]string)
		for _, entry := range cmd.Env {
			key, value, _ := strings.Cut(entry, "=")
			env[key] = value
		}
		for _, key := range []string{"LOCALDNS_GENERATED_COREFILE", "LOCALDNS_COREFILE_BASE", "LOCALDNS_COREFILE_WITH_HOSTS"} {
			t.Run(key, func(t *testing.T) {
				require.NotEmpty(t, env[key])
				corefile, err := base64.StdEncoding.DecodeString(env[key])
				require.NoError(t, err)
				assertCoreDNSForwarding(t, string(corefile))
			})
		}
	})
}
