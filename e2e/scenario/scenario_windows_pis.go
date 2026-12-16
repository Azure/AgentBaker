package scenario

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	"github.com/Azure/agentbaker/e2e/components"
	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/e2e/logging"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/Masterminds/semver/v3"
)

//go:embed windows_pis_binaries.ps1
var windowsPISBinariesScript string

type windowsPISVersions struct {
	baseKubernetes   string
	customKubernetes string
	containerd       string
}

func windowsPISBinariesEnabled(ctx context.Context, baseVHD *config.Image) bool {
	reason := skipUnlessCurrentBuildWindowsVHD(baseVHD, "Windows PIS binary customization requires this pipeline run's CSE and cached components")
	if reason != "" {
		logging.Logf(ctx, "Skipping Windows PIS binary customization checks; retaining VHD-caching lifecycle checks: %s", reason)
		return false
	}
	return true
}

func windowsPISBootstrapConfigMutator(baseVHD *config.Image) func(context.Context, *Cluster, *datamodel.NodeBootstrappingConfiguration) error {
	return func(ctx context.Context, cluster *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) error {
		if !windowsPISBinariesEnabled(ctx, baseVHD) {
			return nil
		}
		versions, err := windowsPISPackageVersions(cluster, nbc.AgentPoolProfile.Distro)
		if err != nil {
			return err
		}
		configureWindowsPISBinaries(nbc, versions)
		return nil
	}
}

func configureWindowsPISBinaries(nbc *datamodel.NodeBootstrappingConfiguration, versions windowsPISVersions) {
	nbc.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion = versions.baseKubernetes
	nbc.K8sComponents.WindowsPackageURL = fmt.Sprintf("https://packages.aks.azure.com/kubernetes/v%[1]s/windowszip/v%[1]s-1int.zip", versions.baseKubernetes)
	kc := nbc.ContainerService.Properties.OrchestratorProfile.KubernetesConfig
	// This stock request selects cached DALEC 2.0 packages, independently of the customer archive.
	kc.WindowsContainerdURL = "https://packages.aks.azure.com/containerd/windows/v2.0.4-azure.1/binaries/containerd-v2.0.4-azure.1-windows-amd64.tar.gz"
	kc.WindowsHcsshimURL = ""
	kc.WindowsMobyContainerdURL = ""
	kc.WindowsCrictlURL = ""
}

func windowsPISPackageVersions(cluster *Cluster, distro datamodel.Distro) (windowsPISVersions, error) {
	if cluster == nil || cluster.Model == nil || cluster.Model.Properties == nil || cluster.Model.Properties.CurrentKubernetesVersion == nil {
		return windowsPISVersions{}, fmt.Errorf("Windows PIS version selection requires the cluster's current Kubernetes version")
	}
	var osVersion string
	switch distro {
	case datamodel.AKSWindows2022Containerd, datamodel.AKSWindows2022ContainerdGen2:
		osVersion = "ws2022"
	case datamodel.AKSWindows2025, datamodel.AKSWindows2025Gen2, datamodel.AKSWindows2025Gen2TL:
		osVersion = "ws2025"
	default:
		return windowsPISVersions{}, fmt.Errorf("Windows PIS package selection does not support %s", distro)
	}
	return selectWindowsPISVersions(
		components.GetExpectedPackageVersions("kubernetes-binaries", "windows", "default"),
		components.GetExpectedPackageVersions("containerd", "windows", osVersion),
		*cluster.Model.Properties.CurrentKubernetesVersion,
		distro,
	)
}

func selectWindowsPISVersions(kubernetes, containerd []string, clusterVersion string, distro datamodel.Distro) (windowsPISVersions, error) {
	var result windowsPISVersions
	candidates, err := compatibleWindowsKubernetesVersions(distro, clusterVersion, kubernetes)
	if err != nil {
		return result, err
	}
	for i := 0; i+1 < len(candidates); i++ {
		newer, older := candidates[i], candidates[i+1]
		// Prefer two patches in one minor; otherwise retain the newest adjacent-minor pair.
		if newer.Minor() == older.Minor() {
			result.baseKubernetes, result.customKubernetes = older.String(), newer.String()
			break
		}
		if result.baseKubernetes == "" && newer.Minor() == older.Minor()+1 {
			result.baseKubernetes, result.customKubernetes = older.String(), newer.String()
		}
	}
	if result.baseKubernetes == "" {
		return result, fmt.Errorf("components.json must contain two distinct Windows Kubernetes versions in the same or adjacent supported minors for %s compatible with control plane %s", distro, clusterVersion)
	}

	var selected *semver.Version
	for _, raw := range containerd {
		v, err := semver.StrictNewVersion(components.RemoveLeadingV(raw))
		if err != nil || v.Major() != 2 || (v.Prerelease() != "" && !strings.HasPrefix(v.Prerelease(), "azure.")) {
			continue
		}
		if selected == nil || v.GreaterThan(selected) {
			selected = v
		}
	}
	if selected == nil {
		return result, fmt.Errorf("components.json must contain a containerd 2.x combined package for %s", distro)
	}
	result.containerd = selected.String()
	return result, nil
}

func customizeWindowsPISBinaries(ctx context.Context, s *Scenario) error {
	if !windowsPISBinariesEnabled(ctx, s.VHD) {
		return nil
	}
	versions, err := windowsPISPackageVersions(s.Runtime.Cluster, s.VHD.Distro)
	if err != nil {
		return err
	}
	script := windowsPISBinariesScript + fmt.Sprintf("\nInstall-WindowsPISBinaries -KubeletVersion '%s' -BaseKubeletVersion '%s' -ContainerdArchive 'containerd-v%s-windows-amd64.tar.gz'\n",
		versions.customKubernetes, versions.baseKubernetes, versions.containerd)
	if _, err := RunCommand(ctx, s, script); err != nil {
		return fmt.Errorf("customize Windows binaries after BasePrep: %w", err)
	}
	return nil
}

func validateWindowsPISBinaries(ctx context.Context, s *Scenario, baseVHD *config.Image) error {
	// The provisioned scenario uses the captured image, not the original VHD selector.
	if !windowsPISBinariesEnabled(ctx, baseVHD) {
		return nil
	}
	script := windowsPISBinariesScript + "\nTest-WindowsPISBinaries\n"
	_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, script, 0, "NodePrep must preserve customer-installed PIS binaries")
	return err
}
