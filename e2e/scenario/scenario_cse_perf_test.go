package scenario

import (
	"testing"
	"time"

	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"
	"github.com/Azure/agentbaker/e2e/components"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/stretchr/testify/require"
)

func TestValidateCSETimings(t *testing.T) {
	thresholds := CSETimingThresholds{
		TotalCSEThreshold: 3 * time.Second,
		TaskThresholds: map[string]time.Duration{
			"installContainerRuntime": 2 * time.Second,
		},
	}
	for _, tc := range []struct {
		name        string
		total       time.Duration
		install     time.Duration
		wantFailure string
	}{
		{name: "within limits", total: 3 * time.Second, install: 2 * time.Second},
		{name: "total exceeds limit", total: 4 * time.Second, install: 2 * time.Second, wantFailure: "TotalCSEDuration"},
		{name: "task exceeds limit", total: 3 * time.Second, install: 3 * time.Second, wantFailure: "Task_installContainerRuntime"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Scenario{
				Runtime: &ScenarioRuntime{
					CSETimingReport: &CSETimingReport{Tasks: []CSETaskTiming{
						{TaskName: "AKS.CSE.cse_start", Duration: tc.total},
						{TaskName: "AKS.CSE.installContainerRuntime", Duration: tc.install},
					}},
				},
			}
			report, err := ValidateCSETimings(t.Context(), s, thresholds)
			require.Same(t, s.Runtime.CSETimingReport, report)
			if tc.wantFailure == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			require.Len(t, s.adoTestCases, 2)
			for _, result := range s.adoTestCases {
				require.Equal(t, "e2e.cse", result.ClassName)
				if result.Name == tc.wantFailure {
					require.NotEmpty(t, result.Message)
				} else {
					require.Empty(t, result.Message)
				}
			}
		})
	}
}

func TestPMCInstallScenariosUseVHDCachedKubelet(t *testing.T) {
	releases := map[string]string{
		"Ubuntu2204_PreinstalledBinaries_PMCInstall":        "r2204",
		"Ubuntu2404_PreinstalledBinaries_PMCInstall":        "r2404",
		"Ubuntu2604Minimal_PreinstalledBinaries_PMCInstall": "r2604",
	}
	found := 0
	for _, s := range List() {
		release, ok := releases[s.Name]
		if !ok {
			continue
		}
		found++
		t.Run(s.Name, func(t *testing.T) {
			cachedKubelet := components.GetExpectedPackageVersions("kubelet", "ubuntu", release)
			cachedKubectl := components.GetExpectedPackageVersions("kubectl", "ubuntu", release)

			nbc := &datamodel.NodeBootstrappingConfiguration{
				ContainerService: &datamodel.ContainerService{Properties: &datamodel.Properties{OrchestratorProfile: &datamodel.OrchestratorProfile{}}},
				AgentPoolProfile: &datamodel.AgentPoolProfile{KubernetesConfig: &datamodel.KubernetesConfig{CustomKubeBinaryURL: "https://example.invalid/kube.tar.gz"}},
			}
			require.NoError(t, s.BootstrapConfigMutatorWithError(t.Context(), nil, nbc))
			version := nbc.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion
			require.Contains(t, cachedKubelet, version)
			require.Contains(t, cachedKubectl, version)
			require.Empty(t, nbc.AgentPoolProfile.KubernetesConfig.CustomKubeBinaryURL)

			cfg := &aksnodeconfigv1.Configuration{KubeBinaryConfig: &aksnodeconfigv1.KubeBinaryConfig{KubeBinaryUrl: "https://example.invalid/kube.tar.gz"}}
			require.NoError(t, s.AKSNodeConfigMutatorWithError(t.Context(), nil, cfg))
			require.Equal(t, version, cfg.KubernetesVersion)
			require.Empty(t, cfg.KubeBinaryConfig.KubeBinaryUrl)
		})
	}
	require.Equal(t, len(releases), found)
}
