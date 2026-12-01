package scenario

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/Azure/agentbaker/e2e/components"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/Masterminds/semver/v3"
)

// Pin the bake inputs so that reinstalling them during NodePrep cannot pass a hash comparison.
const windowsPISBaseKubeletVersion = "1.33.1"

//go:embed windows_pis_binaries.ps1
var windowsPISBinariesScript string

func configureWindowsPISBinaries(_ *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) {
	nbc.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion = windowsPISBaseKubeletVersion
	nbc.K8sComponents.WindowsPackageURL = fmt.Sprintf("https://packages.aks.azure.com/kubernetes/v%[1]s/windowszip/v%[1]s-1int.zip", windowsPISBaseKubeletVersion)
	kc := nbc.ContainerService.Properties.OrchestratorProfile.KubernetesConfig
	// BasePrep resolves this stock URL to DALEC; customization installs the cached combined archive directly.
	kc.WindowsContainerdURL = "https://packages.aks.azure.com/containerd/windows/v2.0.4-azure.1/binaries/containerd-v2.0.4-azure.1-windows-amd64.tar.gz"
	kc.WindowsHcsshimURL = ""
	kc.WindowsMobyContainerdURL = ""
	kc.WindowsCrictlURL = ""
}

func windowsPISCustomizationVersion(versions []string) (string, error) {
	base := semver.MustParse(windowsPISBaseKubeletVersion)
	var selected *semver.Version
	for _, raw := range versions {
		v, err := semver.StrictNewVersion(components.RemoveLeadingV(raw))
		if err != nil || v.Major() != base.Major() || v.Minor() != base.Minor() || v.Prerelease() != "" || !v.GreaterThan(base) {
			continue
		}
		if selected == nil || v.GreaterThan(selected) {
			selected = v
		}
	}
	if selected == nil {
		return "", fmt.Errorf("Windows PIS customization requires a cached Kubernetes 1.33 patch newer than %s in components.json", base)
	}
	return selected.String(), nil
}

func customizeWindowsPISBinaries(ctx context.Context, s *Scenario) error {
	version, err := windowsPISCustomizationVersion(components.GetExpectedPackageVersions("kubernetes-binaries", "windows", "default"))
	if err != nil {
		return err
	}
	script := windowsPISBinariesScript + fmt.Sprintf("\nInstall-WindowsPISBinaries -KubeletVersion '%s' -BaseKubeletVersion '%s'\n", version, windowsPISBaseKubeletVersion)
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
