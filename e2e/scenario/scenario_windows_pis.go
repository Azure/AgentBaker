package scenario

import (
	"context"
	_ "embed"
	"fmt"
	"sort"
	"strings"

	"github.com/Azure/agentbaker/e2e/components"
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

func configureWindowsPISBinaries(_ context.Context, cluster *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) error {
	versions, err := windowsPISPackageVersions(cluster)
	if err != nil {
		return err
	}
	nbc.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion = versions.baseKubernetes
	nbc.K8sComponents.WindowsPackageURL = fmt.Sprintf("https://packages.aks.azure.com/kubernetes/v%[1]s/windowszip/v%[1]s-1int.zip", versions.baseKubernetes)
	kc := nbc.ContainerService.Properties.OrchestratorProfile.KubernetesConfig
	// BasePrep resolves this stock URL to DALEC; customization installs the cached combined archive directly.
	kc.WindowsContainerdURL = fmt.Sprintf("https://packages.aks.azure.com/containerd/windows/v%[1]s/binaries/containerd-v%[1]s-windows-amd64.tar.gz", versions.containerd)
	kc.WindowsHcsshimURL = ""
	kc.WindowsMobyContainerdURL = ""
	kc.WindowsCrictlURL = ""
	return nil
}

func windowsPISPackageVersions(cluster *Cluster) (windowsPISVersions, error) {
	if cluster == nil || cluster.Model == nil || cluster.Model.Properties == nil || cluster.Model.Properties.CurrentKubernetesVersion == nil {
		return windowsPISVersions{}, fmt.Errorf("Windows PIS version selection requires the cluster's current Kubernetes version")
	}
	return selectWindowsPISVersions(
		components.GetExpectedPackageVersions("kubernetes-binaries", "windows", "default"),
		components.GetExpectedPackageVersions("containerd", "windows", "ws2022"),
		components.GetExpectedPackageVersions("containerd", "windows", "ws2025"),
		*cluster.Model.Properties.CurrentKubernetesVersion,
	)
}

func selectWindowsPISVersions(kubernetes, containerd2022, containerd2025 []string, clusterVersion string) (windowsPISVersions, error) {
	var result windowsPISVersions
	controlPlane, err := semver.StrictNewVersion(components.RemoveLeadingV(clusterVersion))
	if err != nil {
		return result, fmt.Errorf("parse Windows PIS cluster Kubernetes version %q: %w", clusterVersion, err)
	}
	var candidates semver.Collection
	seen := map[string]bool{}
	for _, raw := range kubernetes {
		v, err := semver.StrictNewVersion(components.RemoveLeadingV(raw))
		// Windows 2025 requires 1.32+. Kubelets must not be a newer minor than the API server,
		// or more than three minors behind it. Newer patches in the same minor are allowed.
		if err != nil || v.Major() != controlPlane.Major() || v.Minor() < 32 || v.Prerelease() != "" ||
			v.Minor() > controlPlane.Minor() || controlPlane.Minor()-v.Minor() > 3 {
			continue
		}
		key := fmt.Sprintf("%d.%d.%d", v.Major(), v.Minor(), v.Patch())
		if seen[key] {
			continue
		}
		seen[key] = true
		candidates = append(candidates, v)
	}
	sort.Sort(candidates)
	for i := len(candidates) - 1; i > 0; i-- {
		newer, older := candidates[i], candidates[i-1]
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
		return result, fmt.Errorf("components.json must contain two distinct Windows Kubernetes versions in the same or adjacent supported minors compatible with control plane %s", controlPlane)
	}

	supported2025 := map[string]bool{}
	for _, raw := range containerd2025 {
		supported2025[components.RemoveLeadingV(raw)] = true
	}
	var selected *semver.Version
	for _, raw := range containerd2022 {
		version := components.RemoveLeadingV(raw)
		if !supported2025[version] {
			continue
		}
		v, err := semver.StrictNewVersion(version)
		if err != nil || v.Major() != 2 || (v.Prerelease() != "" && !strings.HasPrefix(v.Prerelease(), "azure.")) {
			continue
		}
		if selected == nil || v.GreaterThan(selected) {
			selected = v
		}
	}
	if selected == nil {
		return result, fmt.Errorf("components.json must contain a containerd 2.x combined package shared by Windows ws2022 and ws2025")
	}
	result.containerd = selected.String()
	return result, nil
}

func customizeWindowsPISBinaries(ctx context.Context, s *Scenario) error {
	versions, err := windowsPISPackageVersions(s.Runtime.Cluster)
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

func validateWindowsPISBinaries(ctx context.Context, s *Scenario) error {
	script := windowsPISBinariesScript + "\nTest-WindowsPISBinaries\n"
	_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, script, 0, "NodePrep must preserve customer-installed PIS binaries")
	return err
}
