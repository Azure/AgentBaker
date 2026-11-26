package scenario

import (
	"context"
	"os"

	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"
	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
)

// Each image requires a fresh node to capture its first boot.
func init() {
	if directory := os.Getenv("E2E_BOOT_TRACE_MATRIX_DIR"); directory != "" {
		if err := registerBootTraceMatrix(directory); err != nil {
			panic(err)
		}
		return
	}
	for _, trial := range []struct {
		name  string
		image *config.Image
	}{
		{"Ubuntu2604Minimal_BootTrace_ftrace", config.VHDUbuntu2604MinimalGen2Containerd},
		{"AzureLinuxV3_BootTrace_ftrace", config.VHDAzureLinuxV3Gen2},
	} {
		image := *trial.image
		image.Name += "-boot-trace-ftrace"
		Register(&Scenario{
			Name:        trial.name,
			Description: "Captures first-boot activity on a fresh node before workload validation",
			SkipIf: func(context.Context) string {
				if os.Getenv("E2E_BOOT_TRACE") != "true" {
					return "experimental boot tracing requires E2E_BOOT_TRACE=true"
				}
				if config.Config.TestPreProvision || config.Config.VHDMetadataFile == "" {
					return "boot tracing requires direct provisioning and exact VHD metadata"
				}
				return ""
			},
			Config: Config{
				Cluster:                ClusterLatestKubernetesVersionKubenet,
				VHD:                    &image,
				BootTraceBackend:       "ftrace",
				ExcludeFromNBCSampling: true,
				BootstrapConfigMutator: func(_ *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) {
					nbc.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion = "1.36.5"
				},
				AKSNodeConfigMutator: func(_ *Cluster, cfg *aksnodeconfigv1.Configuration) {
					cfg.KubernetesVersion = "1.36.5"
				},
			},
		})
	}
}
