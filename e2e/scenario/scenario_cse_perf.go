package scenario

import (
	"context"
	"fmt"
	"strings"
	"time"

	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"

	"github.com/Azure/agentbaker/e2e/components"
	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v8"
)

// CSE performance thresholds for the golden image (cached) path.
// These represent the expected normal performance when all binaries are pre-cached on the VHD.
// If any of these are exceeded, it indicates a regression in CSE task ordering or apt lock contention.
//
// Thresholds are derived from production telemetry (Ubuntu 22.04, GuestAgentGenericLogs table,
// FA database on azcore cluster, ~35K samples per task over 30 minutes):
//   - Specific thresholds: set at ~p95 to catch regressions while tolerating normal infra variance
//   - DefaultTaskThreshold: 45s catch-all for untracked tasks not covered by specific thresholds
//   - holdWALinuxAgent: bimodal distribution (p50=0.49s, p99=58s) due to apt lock contention,
//     threshold at p90 since cached path should avoid lock contention
var cachedCSEThresholds = CSETimingThresholds{
	TotalCSEThreshold:    60 * time.Second,
	DefaultTaskThreshold: 45 * time.Second, // generous 45s catch-all for untracked tasks
	TaskThresholds: map[string]time.Duration{
		// Core kubelet/containerd install
		"installDebPackageFromFile":   22 * time.Second, // prod p50=3.88s p95=21.55s p99=42.88s
		"holdWALinuxAgent":            24 * time.Second, // prod p50=0.49s p90=23.32s p95=37.47s (bimodal: apt lock)
		"configureKubeletAndKubectl":  38 * time.Second, // includes installKubeletKubectlFromPkg; match its PMC budget
		"ensureContainerd":            3 * time.Second,  // prod p50=0.94s p95=1.99s  p99=2.80s
		"ensureKubelet":               10 * time.Second, // prod p50=3.27s p95=6.20s  p99=10.01s
		"installContainerRuntime":     2 * time.Second,  // prod p50=0.26s p95=0.50s  p99=0.85s
		"installStandaloneContainerd": 5 * time.Second,  // prod p50=0.10s p95=0.18s  p99=0.46s; bumped for E2E variance

		// Kubelet install variants (only one fires per VM depending on install path)
		"installKubeletKubectlFromPkg": 38 * time.Second, // prod p50=14.68s p95=37.45s p99=56.59s (PMC deb path)
		"installKubeletKubectlFromURL": 10 * time.Second, // prod p50=5.43s  p95=9.59s  p99=15.65s (URL path)
		"extractKubeBinaries":          10 * time.Second, // prod p50=5.97s  p95=9.72s  p99=15.21s

		// Credential provider
		"installCredentialProviderFromUrl": 2 * time.Second, // prod p50=1.01s p95=1.83s p99=2.89s
		"installCredentialProviderFromPkg": 5 * time.Second, // prod p50=1.95s p95=4.72s p99=6.34s
		"downloadCredentialProvider":       2 * time.Second, // prod p50=0.63s p95=1.27s p99=2.12s
		"installCredentialProvider":        3 * time.Second, // prod p50=0.94s p95=2.68s p99=6.02s

		// Networking and node configuration
		"retrycmd_nslookup":     4 * time.Second,  // prod p50=0.55s p95=3.89s p99=5.60s
		"configureNodeExporter": 44 * time.Second, // prod p50=1.62s p95=43.9s p99=117.45s (high tail!)
		"ubuntuSnapshotUpdate":  2 * time.Second,  // prod p50=0.59s p95=1.15s p99=1.55s
	},
}

// CSE performance thresholds for the full install path.
// These are more generous since the full path includes downloading and installing packages.
//
// Thresholds are derived from production telemetry (Ubuntu 22.04, same source as cached).
// Full install thresholds are set at ~p99 since the full install path is rarer and more variable.
var fullInstallCSEThresholds = CSETimingThresholds{
	TotalCSEThreshold:    180 * time.Second,
	DefaultTaskThreshold: 60 * time.Second, // generous catch-all for untracked tasks
	TaskThresholds: map[string]time.Duration{
		// Core kubelet/containerd install
		"installDeps":                 90 * time.Second, // no direct prod data; generous for full install
		"installContainerRuntime":     60 * time.Second, // prod p50=0.26s p99=0.78s (cached); much higher on full
		"installDebPackageFromFile":   45 * time.Second, // prod p99=42.88s
		"holdWALinuxAgent":            60 * time.Second, // prod p99=58.07s (bimodal: apt lock contention)
		"configureKubeletAndKubectl":  45 * time.Second, // prod p99=44.39s
		"ensureContainerd":            5 * time.Second,  // prod p99=2.80s; slightly higher for full install
		"ensureKubelet":               15 * time.Second, // prod p99=10.01s; slightly higher for full install
		"installStandaloneContainerd": 5 * time.Second,  // prod p99=0.46s; bumped for E2E variance

		// Kubelet install variants
		"installKubeletKubectlFromPkg": 57 * time.Second, // prod p99=56.59s
		"installKubeletKubectlFromURL": 16 * time.Second, // prod p99=15.65s
		"extractKubeBinaries":          16 * time.Second, // prod p50=5.97s p95=9.72s p99=15.21s

		// Credential provider
		"installCredentialProviderFromUrl": 3 * time.Second, // prod p99=2.89s
		"installCredentialProviderFromPkg": 7 * time.Second, // prod p99=6.34s
		"downloadCredentialProvider":       3 * time.Second, // prod p99=2.12s
		"installCredentialProvider":        7 * time.Second, // prod p99=6.02s

		// Networking and node configuration
		"retrycmd_nslookup":      6 * time.Second,   // prod p99=5.60s
		"configureNodeExporter":  120 * time.Second, // prod p99=117.45s (extreme tail!)
		"ubuntuSnapshotUpdate":   2 * time.Second,   // prod p99=1.55s
		"downloadPkgFromVersion": 4 * time.Second,   // prod p50=0.30s p95=1.04s p99=3.39s
	},
}

// CSE performance thresholds for Ubuntu 24.04 (cached path).
// Derived from production telemetry (GuestAgentGenericLogs, FA/azcore, ~500 samples per task over 10 minutes).
// Ubuntu 24.04 has similar CSE tasks to 22.04 but with slightly different latency profiles.
var cachedCSEThresholdsUbuntu2404 = CSETimingThresholds{
	TotalCSEThreshold:    60 * time.Second,
	DefaultTaskThreshold: 45 * time.Second,
	TaskThresholds: map[string]time.Duration{
		// Core kubelet/containerd install
		"installDebPackageFromFile":   24 * time.Second, // prod p50=4.92s p95=23.74s p99=33.47s
		"holdWALinuxAgent":            11 * time.Second, // prod p50=4.45s p95=10.97s p99=15.09s (less bimodal than 22.04)
		"configureKubeletAndKubectl":  38 * time.Second, // prod p50=21.65s p95=37.28s p99=45.94s
		"ensureContainerd":            2 * time.Second,  // prod p50=0.76s p95=1.34s  p99=1.84s
		"ensureKubelet":               8 * time.Second,  // prod p50=4.32s p95=7.47s  p99=10.50s
		"installContainerRuntime":     2 * time.Second,  // same as 22.04
		"installStandaloneContainerd": 5 * time.Second,  // same as 22.04; bumped for E2E variance

		// Kubelet install variants
		"installKubeletKubectlFromPkg": 37 * time.Second, // prod p50=21.39s p95=36.16s p99=44.51s
		"installKubeletKubectlFromURL": 7 * time.Second,  // prod p50=1.16s  p95=6.42s  (small sample)
		"extractKubeBinaries":          7 * time.Second,  // prod p50=6.28s  (small sample)

		// Credential provider
		"installCredentialProviderFromUrl": 2 * time.Second, // prod p50=0.74s p95=1.49s
		"installCredentialProviderFromPkg": 7 * time.Second, // prod p50=3.01s p95=6.21s p99=8.57s
		"downloadCredentialProvider":       2 * time.Second, // prod p50=0.41s p95=1.22s

		// Networking and node configuration
		"configureNodeExporter": 44 * time.Second, // prod p50=1.37s p95=11.48s p99=60.68s
		"ubuntuSnapshotUpdate":  2 * time.Second,  // same as 22.04
	},
}

// CSE performance thresholds for Ubuntu 24.04 (full install path).
var fullInstallCSEThresholdsUbuntu2404 = CSETimingThresholds{
	TotalCSEThreshold:    180 * time.Second,
	DefaultTaskThreshold: 60 * time.Second,
	TaskThresholds: map[string]time.Duration{
		"installDeps":                 90 * time.Second,
		"installContainerRuntime":     60 * time.Second,
		"installDebPackageFromFile":   34 * time.Second, // prod p99=33.47s
		"holdWALinuxAgent":            16 * time.Second, // prod p99=15.09s (better than 22.04)
		"configureKubeletAndKubectl":  46 * time.Second, // prod p99=45.94s
		"ensureContainerd":            3 * time.Second,  // prod p99=1.84s
		"ensureKubelet":               11 * time.Second, // prod p99=10.50s
		"installStandaloneContainerd": 5 * time.Second,

		"installKubeletKubectlFromPkg": 45 * time.Second, // prod p99=44.51s
		"installKubeletKubectlFromURL": 16 * time.Second,
		"extractKubeBinaries":          16 * time.Second,

		"installCredentialProviderFromUrl": 3 * time.Second,
		"installCredentialProviderFromPkg": 9 * time.Second, // prod p99=8.57s
		"downloadCredentialProvider":       3 * time.Second,

		"configureNodeExporter": 61 * time.Second, // prod p99=60.68s
		"ubuntuSnapshotUpdate":  2 * time.Second,
	},
}

// CSE performance thresholds for Ubuntu 26.04 minimal (cached path).
// TODO(2604): update with accurate data once 26.04 Minimal has sufficient production saturation, for now taking Ubuntu 24.04 thresholds.
var cachedCSEThresholdsUbuntu2604Minimal = CSETimingThresholds{
	TotalCSEThreshold:    60 * time.Second,
	DefaultTaskThreshold: 45 * time.Second,
	TaskThresholds: map[string]time.Duration{
		// Core kubelet/containerd install
		"installDebPackageFromFile":   24 * time.Second, // prod p50=4.92s p95=23.74s p99=33.47s
		"holdWALinuxAgent":            11 * time.Second, // prod p50=4.45s p95=10.97s p99=15.09s (less bimodal than 22.04)
		"configureKubeletAndKubectl":  38 * time.Second, // prod p50=21.65s p95=37.28s p99=45.94s
		"ensureContainerd":            2 * time.Second,  // prod p50=0.76s p95=1.34s  p99=1.84s
		"ensureKubelet":               8 * time.Second,  // prod p50=4.32s p95=7.47s  p99=10.50s
		"installContainerRuntime":     2 * time.Second,  // same as 22.04
		"installStandaloneContainerd": 5 * time.Second,  // same as 22.04; bumped for E2E variance

		// Kubelet install variants
		"installKubeletKubectlFromPkg": 37 * time.Second, // prod p50=21.39s p95=36.16s p99=44.51s
		"installKubeletKubectlFromURL": 7 * time.Second,  // prod p50=1.16s  p95=6.42s  (small sample)
		"extractKubeBinaries":          7 * time.Second,  // prod p50=6.28s  (small sample)

		// Credential provider
		"installCredentialProviderFromUrl": 2 * time.Second, // prod p50=0.74s p95=1.49s
		"installCredentialProviderFromPkg": 7 * time.Second, // prod p50=3.01s p95=6.21s p99=8.57s
		"downloadCredentialProvider":       2 * time.Second, // prod p50=0.41s p95=1.22s

		// Networking and node configuration
		"configureNodeExporter": 44 * time.Second, // prod p50=1.37s p95=11.48s p99=60.68s
		"ubuntuSnapshotUpdate":  2 * time.Second,  // same as 22.04
	},
}

// CSE performance thresholds for Ubuntu 26.04 (full install path).
// TODO(2604): update with accurate data once 26.04 Minimal has sufficient production saturation, for now taking Ubuntu 24.04 thresholds.
var fullInstallCSEThresholdsUbuntu2604Minimal = CSETimingThresholds{
	TotalCSEThreshold:    180 * time.Second,
	DefaultTaskThreshold: 60 * time.Second,
	TaskThresholds: map[string]time.Duration{
		"installDeps":                 90 * time.Second,
		"installContainerRuntime":     60 * time.Second,
		"installDebPackageFromFile":   34 * time.Second, // prod p99=33.47s
		"holdWALinuxAgent":            16 * time.Second, // prod p99=15.09s (better than 22.04)
		"configureKubeletAndKubectl":  46 * time.Second, // prod p99=45.94s
		"ensureContainerd":            3 * time.Second,  // prod p99=1.84s
		"ensureKubelet":               11 * time.Second, // prod p99=10.50s
		"installStandaloneContainerd": 5 * time.Second,

		"installKubeletKubectlFromPkg": 45 * time.Second, // prod p99=44.51s
		"installKubeletKubectlFromURL": 16 * time.Second,
		"extractKubeBinaries":          16 * time.Second,

		"installCredentialProviderFromUrl": 3 * time.Second,
		"installCredentialProviderFromPkg": 9 * time.Second, // prod p99=8.57s
		"downloadCredentialProvider":       3 * time.Second,

		"configureNodeExporter": 61 * time.Second, // prod p99=60.68s
		"ubuntuSnapshotUpdate":  2 * time.Second,
	},
}

// CSE performance thresholds for Azure Linux V3 (cached path).
// Derived from production telemetry (GuestAgentGenericLogs, FA/azcore, ~1K samples per task over 10 minutes).
// AzureLinux uses RPM packages, not apt/deb — no holdWALinuxAgent or installDebPackageFromFile tasks.
// Only includes tasks that are actually emitted by Azure Linux V3 CSE (no Ubuntu-specific tasks).
var cachedCSEThresholdsAzureLinuxV3 = CSETimingThresholds{
	TotalCSEThreshold:    60 * time.Second,
	DefaultTaskThreshold: 45 * time.Second,
	TaskThresholds: map[string]time.Duration{
		// Core kubelet/containerd install (RPM-based, no apt lock contention)
		"configureKubeletAndKubectl":   34 * time.Second, // prod p50=4.56s  p95=33.57s p99=47.93s
		"ensureContainerd":             2 * time.Second,  // prod p50=0.81s  p95=1.22s  p99=1.59s
		"ensureKubelet":                5 * time.Second,  // prod p50=2.47s  p95=4.85s  p99=9.31s
		"installKubeletKubectlFromPkg": 52 * time.Second, // prod p50=29.03s p95=51.86s p99=65.20s

		// Networking and node configuration
		"configureNodeExporter":       10 * time.Second, // prod p50=1.60s p95=9.84s  p99=42.35s
		"ensureNoDupOnPromiscuBridge": 14 * time.Second, // prod p50=0.70s p95=7.59s  p99=13.30s
	},
}

// CSE performance thresholds for Azure Linux V3 (full install path).
// Only includes tasks that are actually emitted by Azure Linux V3 CSE.
var fullInstallCSEThresholdsAzureLinuxV3 = CSETimingThresholds{
	TotalCSEThreshold:    180 * time.Second,
	DefaultTaskThreshold: 60 * time.Second,
	TaskThresholds: map[string]time.Duration{
		"installContainerRuntime":      60 * time.Second,
		"configureKubeletAndKubectl":   48 * time.Second, // prod p99=47.93s
		"ensureContainerd":             3 * time.Second,  // prod p99=1.59s
		"ensureKubelet":                10 * time.Second, // prod p99=9.31s
		"installKubeletKubectlFromPkg": 66 * time.Second, // prod p99=65.20s

		"configureNodeExporter":       43 * time.Second, // prod p99=42.35s
		"ensureNoDupOnPromiscuBridge": 14 * time.Second, // prod p99=13.30s
		"enableLocalDNS":              24 * time.Second, // prod p50=0s p95=12.85s p99=23.16s
	},
}

// Select package versions from the manifest instead of pinning a patch that Renovate can rotate out.
func cachedKubeletNBCMutator(distro, release string) func(context.Context, *Cluster, *datamodel.NodeBootstrappingConfiguration) error {
	return func(_ context.Context, cluster *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) error {
		version, err := components.GetCachedKubernetesVersion(distro, release, *cluster.Model.Properties.CurrentKubernetesVersion)
		if err != nil {
			return err
		}
		nbc.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion = version
		nbc.AgentPoolProfile.KubernetesConfig.CustomKubeBinaryURL = ""
		return nil
	}
}

func cachedKubeletAKSNodeConfigMutator(distro, release string) func(context.Context, *Cluster, *aksnodeconfigv1.Configuration) error {
	return func(_ context.Context, cluster *Cluster, cfg *aksnodeconfigv1.Configuration) error {
		version, err := components.GetCachedKubernetesVersion(distro, release, *cluster.Model.Properties.CurrentKubernetesVersion)
		if err != nil {
			return err
		}
		cfg.KubernetesVersion = version
		cfg.KubeBinaryConfig.KubeBinaryUrl = ""
		return nil
	}
}

func validateCachedKubePackageTimings(ctx context.Context, s *Scenario, thresholds CSETimingThresholds, extractionTask string) error {
	report, err := ValidateCSETimings(ctx, s, thresholds)
	if err != nil {
		return err
	}
	provisionLog, err := getFileContent(ctx, s, "/var/log/azure/cluster-provision.log")
	if err != nil {
		return err
	}
	if err := validateCachedKubePackagePath(report, provisionLog, extractionTask); err != nil {
		return fmt.Errorf("Kubernetes %s requires a VHD with cached kubelet/kubectl packages: %w", s.GetK8sVersion(), err)
	}
	return nil
}

func validateCachedKubePackagePath(report *CSETimingReport, provisionLog, extractionTask string) error {
	if report.GetTask("AKS.CSE.configureKubeletAndKubectl.installKubeletKubectlFromPkg") == nil {
		return fmt.Errorf("installKubeletKubectlFromPkg did not run")
	}
	for _, packageName := range []string{"kubelet", "kubectl"} {
		for _, format := range []string{"deb", "rpm"} {
			if strings.Contains(provisionLog, "Did not find cached "+format+" file, downloading "+packageName+" version ") {
				return fmt.Errorf("%s was downloaded from PMC instead of using the VHD package cache", packageName)
			}
		}
		taskName := "AKS.CSE.install" + packageName + "." + extractionTask
		if report.GetTask(taskName) == nil {
			return fmt.Errorf("%s did not run; package extraction was expected instead of a binary fallback", taskName)
		}
	}
	return nil
}

var _ = Register(&Scenario{
	Name: "Ubuntu2204_PreinstalledBinaries_PMCInstall",
	Description: "Validates CSE timing on the golden image (cached) path where binaries are pre-installed on VHD. " +
		"Forces the PMC deb package install path (installKubeletKubectlFromPkg → extractDebBinaryFromFile) " +
		"with a shared cached kubelet/kubectl version and rejects PMC downloads.",
	Config: Config{
		Cluster:                         ClusterKubenet,
		VHD:                             config.VHDUbuntu2204Gen2Containerd,
		EagerCSETimingExtraction:        true,
		SkipDefaultValidation:           true,
		BootstrapConfigMutatorWithError: cachedKubeletNBCMutator("ubuntu", "r2204"),
		AKSNodeConfigMutatorWithError:   cachedKubeletAKSNodeConfigMutator("ubuntu", "r2204"),
		VMConfigMutator: func(vmss *armcompute.VirtualMachineScaleSet) {
			if vmss.Tags == nil {
				vmss.Tags = map[string]*string{}
			}
			// Force the PMC deb package install path even on the E2E cluster.
			// Without this, the CSE would fall back to the URL path which doesn't exercise
			// installKubeletKubectlFromPkg.
			vmss.Tags["ShouldEnforceKubePMCInstall"] = to.Ptr("true")
		},
		Validator: func(ctx context.Context, s *Scenario) error {
			return validateCachedKubePackageTimings(ctx, s, cachedCSEThresholds, "extractDebBinaryFromFile")
		},
	},
})

var _ = Register(&Scenario{
	Name: "Ubuntu2204_FullInstall_SkipBinaryCleanup",
	Description: "Validates CSE timing on the full install path where all dependencies are installed from scratch. " +
		"Uses SkipBinaryCleanup VMSS tag to force FULL_INSTALL_REQUIRED=true.",
	Config: Config{
		Cluster:                  ClusterKubenet,
		VHD:                      config.VHDUbuntu2204Gen2Containerd,
		EagerCSETimingExtraction: true,
		SkipDefaultValidation:    true,
		VMConfigMutator: func(vmss *armcompute.VirtualMachineScaleSet) {
			if vmss.Tags == nil {
				vmss.Tags = map[string]*string{}
			}
			vmss.Tags["SkipBinaryCleanup"] = to.Ptr("true")
		},
		Validator: func(ctx context.Context, s *Scenario) error {
			_, err := ValidateCSETimings(ctx, s, fullInstallCSEThresholds)
			return err
		},
	},
})

// --- Ubuntu 24.04 CSE Performance Tests ---

var _ = Register(&Scenario{
	Name: "Ubuntu2404_PreinstalledBinaries_PMCInstall",
	Description: "Validates CSE timing on the golden image (cached) path for Ubuntu 24.04. " +
		"Forces cached kubelet/kubectl deb extraction and rejects PMC downloads.",
	Config: Config{
		Cluster:                         ClusterKubenet,
		VHD:                             config.VHDUbuntu2404Gen2Containerd,
		EagerCSETimingExtraction:        true,
		SkipDefaultValidation:           true,
		BootstrapConfigMutatorWithError: cachedKubeletNBCMutator("ubuntu", "r2404"),
		AKSNodeConfigMutatorWithError:   cachedKubeletAKSNodeConfigMutator("ubuntu", "r2404"),
		VMConfigMutator: func(vmss *armcompute.VirtualMachineScaleSet) {
			if vmss.Tags == nil {
				vmss.Tags = map[string]*string{}
			}
			vmss.Tags["ShouldEnforceKubePMCInstall"] = to.Ptr("true")
		},
		Validator: func(ctx context.Context, s *Scenario) error {
			return validateCachedKubePackageTimings(ctx, s, cachedCSEThresholdsUbuntu2404, "extractDebBinaryFromFile")
		},
	},
})

var _ = Register(&Scenario{
	Name: "Ubuntu2404_FullInstall_SkipBinaryCleanup",
	Description: "Validates CSE timing on the full install path for Ubuntu 24.04. " +
		"Uses SkipBinaryCleanup VMSS tag to force FULL_INSTALL_REQUIRED=true.",
	Config: Config{
		Cluster:                  ClusterKubenet,
		VHD:                      config.VHDUbuntu2404Gen2Containerd,
		EagerCSETimingExtraction: true,
		SkipDefaultValidation:    true,
		VMConfigMutator: func(vmss *armcompute.VirtualMachineScaleSet) {
			if vmss.Tags == nil {
				vmss.Tags = map[string]*string{}
			}
			vmss.Tags["SkipBinaryCleanup"] = to.Ptr("true")
		},
		Validator: func(ctx context.Context, s *Scenario) error {
			_, err := ValidateCSETimings(ctx, s, fullInstallCSEThresholdsUbuntu2404)
			return err
		},
	},
})

// --- Ubuntu 26.04 minimal CSE Performance Tests ---

var _ = Register(&Scenario{
	Name: "Ubuntu2604Minimal_PreinstalledBinaries_PMCInstall",
	Description: "Validates CSE timing on the golden image (cached) path for Ubuntu 26.04 minimal. " +
		"Forces cached kubelet/kubectl deb extraction and rejects PMC downloads.",
	Config: Config{
		Cluster:                         ClusterLatestKubernetesVersionKubenet,
		VHD:                             config.VHDUbuntu2604MinimalGen2Containerd,
		EagerCSETimingExtraction:        true,
		SkipDefaultValidation:           true,
		BootstrapConfigMutatorWithError: cachedKubeletNBCMutator("ubuntu", "r2604"),
		AKSNodeConfigMutatorWithError:   cachedKubeletAKSNodeConfigMutator("ubuntu", "r2604"),
		VMConfigMutator: func(vmss *armcompute.VirtualMachineScaleSet) {
			if vmss.Tags == nil {
				vmss.Tags = map[string]*string{}
			}
			vmss.Tags["ShouldEnforceKubePMCInstall"] = to.Ptr("true")
		},
		Validator: func(ctx context.Context, s *Scenario) error {
			return validateCachedKubePackageTimings(ctx, s, cachedCSEThresholdsUbuntu2604Minimal, "extractDebBinaryFromFile")
		},
	},
})

var _ = Register(&Scenario{
	Name: "Ubuntu2604Minimal_FullInstall_SkipBinaryCleanup",
	Description: "Validates CSE timing on the full install path for Ubuntu 26.04 minimal. " +
		"Uses SkipBinaryCleanup VMSS tag to force FULL_INSTALL_REQUIRED=true.",
	Config: Config{
		Cluster:                  ClusterLatestKubernetesVersionKubenet,
		VHD:                      config.VHDUbuntu2604MinimalGen2Containerd,
		EagerCSETimingExtraction: true,
		SkipDefaultValidation:    true,
		VMConfigMutator: func(vmss *armcompute.VirtualMachineScaleSet) {
			if vmss.Tags == nil {
				vmss.Tags = map[string]*string{}
			}
			vmss.Tags["SkipBinaryCleanup"] = to.Ptr("true")
		},
		Validator: func(ctx context.Context, s *Scenario) error {
			_, err := ValidateCSETimings(ctx, s, fullInstallCSEThresholdsUbuntu2604Minimal)
			return err
		},
	},
})

// --- Azure Linux V3 CSE Performance Tests ---

var _ = Register(&Scenario{
	Name: "AzureLinuxV3_PreinstalledBinaries",
	Description: "Validates CSE timing on the golden image (cached) path for Azure Linux V3. " +
		"Forces cached kubelet/kubectl RPM extraction and rejects PMC downloads.",
	Config: Config{
		Cluster:                         ClusterKubenet,
		VHD:                             config.VHDAzureLinuxV3Gen2,
		EagerCSETimingExtraction:        true,
		SkipDefaultValidation:           true,
		BootstrapConfigMutatorWithError: cachedKubeletNBCMutator("azurelinux", "v3.0"),
		AKSNodeConfigMutatorWithError:   cachedKubeletAKSNodeConfigMutator("azurelinux", "v3.0"),
		VMConfigMutator: func(vmss *armcompute.VirtualMachineScaleSet) {
			if vmss.Tags == nil {
				vmss.Tags = map[string]*string{}
			}
			vmss.Tags["ShouldEnforceKubePMCInstall"] = to.Ptr("true")
		},
		Validator: func(ctx context.Context, s *Scenario) error {
			return validateCachedKubePackageTimings(ctx, s, cachedCSEThresholdsAzureLinuxV3, "extractBinaryFromRPM")
		},
	},
})
