package scenario

import (
	"fmt"
	"testing"
	"time"

	"github.com/Azure/agentbaker/e2e/components"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v8"
	"github.com/stretchr/testify/require"
)

func TestCachedKubePackageScenarioInputs(t *testing.T) {
	scenarios := map[string]struct{ distro, release string }{
		"Ubuntu2204_PreinstalledBinaries_PMCInstall":        {"ubuntu", "r2204"},
		"Ubuntu2404_PreinstalledBinaries_PMCInstall":        {"ubuntu", "r2404"},
		"Ubuntu2604Minimal_PreinstalledBinaries_PMCInstall": {"ubuntu", "r2604"},
		"AzureLinuxV3_PreinstalledBinaries":                 {"azurelinux", "v3.0"},
	}
	for _, s := range List() {
		packages, ok := scenarios[s.Name]
		if !ok {
			continue
		}
		delete(scenarios, s.Name)
		t.Run(s.Name, func(t *testing.T) {
			versions := components.GetExpectedPackageVersions("kubelet", packages.distro, packages.release)
			require.NotEmpty(t, versions)
			cluster := nodeConfigTestCluster(versions[0])
			expected, err := components.GetCachedKubernetesVersion(packages.distro, packages.release, versions[0])
			require.NoError(t, err)
			nbc, err := getBaseNBC(t.Context(), cluster, s.VHD)
			require.NoError(t, err)
			cfg, err := createAKSNodeConfig(cluster, s.VHD)
			require.NoError(t, err)
			nbc.AgentPoolProfile.KubernetesConfig.CustomKubeBinaryURL = "https://example.com/kubernetes.tar.gz"
			cfg.KubeBinaryConfig.KubeBinaryUrl = "https://example.com/kubernetes.tar.gz"
			require.NoError(t, s.BootstrapConfigMutatorWithError(t.Context(), cluster, nbc))
			require.NoError(t, s.AKSNodeConfigMutatorWithError(t.Context(), cluster, cfg))
			require.Equal(t, expected, nbc.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion)
			require.Equal(t, expected, cfg.KubernetesVersion)
			require.Empty(t, nbc.AgentPoolProfile.KubernetesConfig.CustomKubeBinaryURL)
			require.Empty(t, cfg.KubeBinaryConfig.KubeBinaryUrl)
			vmss := &armcompute.VirtualMachineScaleSet{}
			s.VMConfigMutator(vmss)
			require.Equal(t, "true", *vmss.Tags["ShouldEnforceKubePMCInstall"])
		})
	}
	require.Empty(t, scenarios, "cached-package scenarios must remain registered")
}

func TestValidateCachedKubePackagePath(t *testing.T) {
	for _, format := range []struct{ name, extraction string }{
		{"deb", "extractDebBinaryFromFile"},
		{"rpm", "extractBinaryFromRPM"},
	} {
		for _, tc := range []struct {
			name      string
			omitTask  string
			download  string
			wantError string
		}{
			{name: "cache hit"},
			{name: "missing package path", omitTask: "AKS.CSE.configureKubeletAndKubectl.installKubeletKubectlFromPkg", wantError: "installKubeletKubectlFromPkg did not run"},
			{name: "binary fallback", omitTask: "AKS.CSE.installkubelet." + format.extraction, wantError: "package extraction was expected"},
			{name: "kubectl binary fallback", omitTask: "AKS.CSE.installkubectl." + format.extraction, wantError: "package extraction was expected"},
			{name: "kubelet downloaded before extraction", download: "kubelet", wantError: "kubelet was downloaded from PMC"},
			{name: "kubectl downloaded before extraction", download: "kubectl", wantError: "kubectl was downloaded from PMC"},
			{name: "unrelated package download", download: "azure-acr-credential-provider"},
		} {
			t.Run(format.name+"/"+tc.name, func(t *testing.T) {
				report := &CSETimingReport{}
				for _, task := range []string{
					"AKS.CSE.configureKubeletAndKubectl.installKubeletKubectlFromPkg",
					"AKS.CSE.installkubelet." + format.extraction,
					"AKS.CSE.installkubectl." + format.extraction,
				} {
					if task != tc.omitTask {
						report.Tasks = append(report.Tasks, CSETaskTiming{TaskName: task})
					}
				}
				var log string
				if tc.download != "" {
					log = fmt.Sprintf("Did not find cached %s file, downloading %s version 1.34.12", format.name, tc.download)
				}
				err := validateCachedKubePackagePath(report, log, format.extraction)
				if tc.wantError == "" {
					require.NoError(t, err)
				} else {
					require.ErrorContains(t, err, tc.wantError)
				}
			})
		}
	}
}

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
