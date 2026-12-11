package scenario

import (
	"context"
	"fmt"
	"time"

	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"

	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/e2e/logging"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v8"
)

const arm64KubeletDiskVMSize = "Standard_D2pds_V5"

var _ = Register(&Scenario{
	Name:        "Ubuntu2404_NonTemporaryKubeletDisk",
	Description: "Validates kubelet directory permissions on an Ubuntu 24.04 x64 non-Temporary disk before and after reboot",
	Config: Config{
		Cluster:                ClusterKubenet,
		VHD:                    config.VHDUbuntu2404Gen2Containerd,
		WaitForSSHAfterReboot:  10 * time.Minute,
		BootstrapConfigMutator: EmptyBootstrapConfigMutator,
		AKSNodeConfigMutator: func(_ *Cluster, cfg *aksnodeconfigv1.Configuration) {
			cfg.KubeletConfig.KubeletDiskType = aksnodeconfigv1.KubeletDisk_KUBELET_DISK_OS_DISK
		},
		Validator: validateNonTemporaryKubeletDiskAfterReboot,
	},
})

var _ = Register(&Scenario{
	Name:        "Ubuntu2404_ARM64_NonTemporaryKubeletDisk",
	Description: "Validates kubelet directory permissions on an Ubuntu 24.04 ARM64 non-Temporary disk before and after reboot",
	Config: Config{
		Cluster:               ClusterKubenet,
		VHD:                   config.VHDUbuntu2404ArmContainerd,
		WaitForSSHAfterReboot: 10 * time.Minute,
		VMConfigMutator: func(vm *armcompute.VirtualMachine) {
			setVMSize(vm, arm64KubeletDiskVMSize)
		},
		BootstrapConfigMutator: func(_ *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) {
			setARM64KubeletDiskVMSize(nbc)
		},
		AKSNodeConfigMutator: func(_ *Cluster, cfg *aksnodeconfigv1.Configuration) {
			cfg.VmSize = arm64KubeletDiskVMSize
			cfg.KubeletConfig.KubeletDiskType = aksnodeconfigv1.KubeletDisk_KUBELET_DISK_OS_DISK
		},
		Validator: validateNonTemporaryKubeletDiskAfterReboot,
	},
})

var _ = Register(&Scenario{
	Name:        "Ubuntu2404_TemporaryKubeletDisk",
	Description: "Validates kubelet directory permissions on an Ubuntu 24.04 x64 Temporary disk before and after reboot",
	SkipIf:      skipTemporaryKubeletDiskOnDefaultBranchImage,
	Config: Config{
		Cluster:               ClusterKubenet,
		VHD:                   config.VHDUbuntu2404Gen2Containerd,
		WaitForSSHAfterReboot: 10 * time.Minute,
		BootstrapConfigMutator: func(_ *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) {
			setTemporaryKubeletDisk(nbc)
		},
		AKSNodeConfigMutator: func(_ *Cluster, cfg *aksnodeconfigv1.Configuration) {
			cfg.KubeletConfig.KubeletDiskType = aksnodeconfigv1.KubeletDisk_KUBELET_DISK_TEMP_DISK
		},
		Validator: validateTemporaryKubeletDiskAfterReboot,
	},
})

var _ = Register(&Scenario{
	Name:        "Ubuntu2404_ARM64_TemporaryKubeletDisk",
	Description: "Validates kubelet directory permissions on an Ubuntu 24.04 ARM64 Temporary disk before and after reboot",
	SkipIf:      skipTemporaryKubeletDiskOnDefaultBranchImage,
	Config: Config{
		Cluster:               ClusterKubenet,
		VHD:                   config.VHDUbuntu2404ArmContainerd,
		WaitForSSHAfterReboot: 10 * time.Minute,
		VMConfigMutator: func(vm *armcompute.VirtualMachine) {
			setVMSize(vm, arm64KubeletDiskVMSize)
		},
		BootstrapConfigMutator: func(_ *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) {
			setARM64KubeletDiskVMSize(nbc)
			setTemporaryKubeletDisk(nbc)
		},
		AKSNodeConfigMutator: func(_ *Cluster, cfg *aksnodeconfigv1.Configuration) {
			cfg.VmSize = arm64KubeletDiskVMSize
			cfg.KubeletConfig.KubeletDiskType = aksnodeconfigv1.KubeletDisk_KUBELET_DISK_TEMP_DISK
		},
		Validator: validateTemporaryKubeletDiskAfterReboot,
	},
})

var _ = Register(&Scenario{
	Name:        "AzureLinuxV3_NonTemporaryKubeletDisk",
	Description: "Validates kubelet directory permissions on an Azure Linux 3 x64 non-Temporary disk before and after reboot",
	Config: Config{
		Cluster:                ClusterKubenet,
		VHD:                    config.VHDAzureLinuxV3Gen2,
		WaitForSSHAfterReboot:  10 * time.Minute,
		BootstrapConfigMutator: EmptyBootstrapConfigMutator,
		AKSNodeConfigMutator: func(_ *Cluster, cfg *aksnodeconfigv1.Configuration) {
			cfg.KubeletConfig.KubeletDiskType = aksnodeconfigv1.KubeletDisk_KUBELET_DISK_OS_DISK
		},
		Validator: validateNonTemporaryKubeletDiskAfterReboot,
	},
})

var _ = Register(&Scenario{
	Name:        "AzureLinuxV3_ARM64_NonTemporaryKubeletDisk",
	Description: "Validates kubelet directory permissions on an Azure Linux 3 ARM64 non-Temporary disk before and after reboot",
	Config: Config{
		Cluster:               ClusterKubenet,
		VHD:                   config.VHDAzureLinuxV3Gen2Arm64,
		WaitForSSHAfterReboot: 10 * time.Minute,
		VMConfigMutator: func(vm *armcompute.VirtualMachine) {
			setVMSize(vm, arm64KubeletDiskVMSize)
		},
		BootstrapConfigMutator: func(_ *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) {
			setARM64KubeletDiskVMSize(nbc)
		},
		AKSNodeConfigMutator: func(_ *Cluster, cfg *aksnodeconfigv1.Configuration) {
			cfg.VmSize = arm64KubeletDiskVMSize
			cfg.KubeletConfig.KubeletDiskType = aksnodeconfigv1.KubeletDisk_KUBELET_DISK_OS_DISK
		},
		Validator: validateNonTemporaryKubeletDiskAfterReboot,
	},
})

var _ = Register(&Scenario{
	Name:        "AzureLinuxV3_TemporaryKubeletDisk",
	Description: "Validates kubelet directory permissions on an Azure Linux 3 x64 Temporary disk before and after reboot",
	SkipIf:      skipTemporaryKubeletDiskOnDefaultBranchImage,
	Config: Config{
		Cluster:               ClusterKubenet,
		VHD:                   config.VHDAzureLinuxV3Gen2,
		WaitForSSHAfterReboot: 10 * time.Minute,
		BootstrapConfigMutator: func(_ *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) {
			setTemporaryKubeletDisk(nbc)
		},
		AKSNodeConfigMutator: func(_ *Cluster, cfg *aksnodeconfigv1.Configuration) {
			cfg.KubeletConfig.KubeletDiskType = aksnodeconfigv1.KubeletDisk_KUBELET_DISK_TEMP_DISK
		},
		Validator: validateTemporaryKubeletDiskAfterReboot,
	},
})

var _ = Register(&Scenario{
	Name:        "AzureLinuxV3_ARM64_TemporaryKubeletDisk",
	Description: "Validates kubelet directory permissions on an Azure Linux 3 ARM64 Temporary disk before and after reboot",
	SkipIf:      skipTemporaryKubeletDiskOnDefaultBranchImage,
	Config: Config{
		Cluster:               ClusterKubenet,
		VHD:                   config.VHDAzureLinuxV3Gen2Arm64,
		WaitForSSHAfterReboot: 10 * time.Minute,
		VMConfigMutator: func(vm *armcompute.VirtualMachine) {
			setVMSize(vm, arm64KubeletDiskVMSize)
		},
		BootstrapConfigMutator: func(_ *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) {
			setARM64KubeletDiskVMSize(nbc)
			setTemporaryKubeletDisk(nbc)
		},
		AKSNodeConfigMutator: func(_ *Cluster, cfg *aksnodeconfigv1.Configuration) {
			cfg.VmSize = arm64KubeletDiskVMSize
			cfg.KubeletConfig.KubeletDiskType = aksnodeconfigv1.KubeletDisk_KUBELET_DISK_TEMP_DISK
		},
		Validator: validateTemporaryKubeletDiskAfterReboot,
	},
})

func skipTemporaryKubeletDiskOnDefaultBranchImage(context.Context) string {
	if laneResolvedDefaultBranchImage() {
		return fmt.Sprintf(
			"this lane selected a default-branch image (%s=%s), which may predate the kubelet disk permission fix baked into the VHD; run against the PR's VHD build to exercise it",
			config.Config.SIGVersionTagName,
			config.Config.SIGVersionTagValue,
		)
	}
	return ""
}

func setARM64KubeletDiskVMSize(nbc *datamodel.NodeBootstrappingConfiguration) {
	nbc.ContainerService.Properties.AgentPoolProfiles[0].VMSize = arm64KubeletDiskVMSize
	nbc.AgentPoolProfile.VMSize = arm64KubeletDiskVMSize
	nbc.IsARM64 = true
}

func setTemporaryKubeletDisk(nbc *datamodel.NodeBootstrappingConfiguration) {
	nbc.ContainerService.Properties.AgentPoolProfiles[0].KubeletDiskType = datamodel.TempDisk
	nbc.AgentPoolProfile.KubeletDiskType = datamodel.TempDisk
}

func validateNonTemporaryKubeletDiskAfterReboot(ctx context.Context, s *Scenario) error {
	return validateKubeletDiskAfterReboot(ctx, s, false)
}

func validateTemporaryKubeletDiskAfterReboot(ctx context.Context, s *Scenario) error {
	return validateKubeletDiskAfterReboot(ctx, s, true)
}

func validateKubeletDiskAfterReboot(ctx context.Context, s *Scenario, temporary bool) error {
	diskType := "non-Temporary"
	if temporary {
		diskType = "Temporary"
	}
	if err := validateKubeletDisk(ctx, s, temporary); err != nil {
		return fmt.Errorf("validate %s disk before reboot: %w", diskType, err)
	}
	if err := RebootVMAndWaitForSSH(ctx, s); err != nil {
		return fmt.Errorf("reboot VM: %w", err)
	}
	if err := waitForKubeletAfterReboot(ctx, s); err != nil {
		return err
	}
	if err := validateKubeletDisk(ctx, s, temporary); err != nil {
		return fmt.Errorf("validate %s disk after reboot: %w", diskType, err)
	}
	return nil
}

// Kubelet can start before the containerd CRI is ready after a reboot, exit within
// a second and stay "activating" for RestartSec=2. Require the same kubelet
// process to stay active across consecutive checks so that a short-lived kubelet
// process does not pass the wait.
const waitForKubeletAfterRebootScript = `set -eux
attempt=0
stable=0
last_pid=""
while [ "${attempt}" -lt 60 ]; do
    if systemctl is-active --quiet kubelet; then
        pid="$(systemctl show -p MainPID --value kubelet)"
        if [ "${pid}" = "${last_pid}" ]; then
            stable=$((stable + 1))
        else
            stable=1
            last_pid="${pid}"
        fi
        if [ "${stable}" -ge 5 ]; then
            exit 0
        fi
    else
        stable=0
        last_pid=""
    fi
    attempt=$((attempt + 1))
    sleep 2
done
systemctl --no-pager -n 20 status kubelet || true
exit 1`

func waitForKubeletAfterReboot(ctx context.Context, s *Scenario) error {
	_, err := execScriptOnVMForScenarioValidateExitCode(
		ctx,
		s,
		waitForKubeletAfterRebootScript,
		0,
		"kubelet did not become active within 2 minutes after reboot",
	)
	if err != nil {
		return fmt.Errorf("wait for kubelet after reboot: %w", err)
	}
	return nil
}

func validateKubeletDisk(ctx context.Context, s *Scenario, temporary bool) error {
	mountAssertion := ""
	diskType := "non-Temporary"
	if temporary {
		mountAssertion = "mountpoint -q /var/lib/kubelet"
		diskType = "Temporary"
	}

	result, err := execScriptOnVMForScenarioValidateExitCode(
		ctx,
		s,
		fmt.Sprintf(`set -eux
%s
findmnt -T /var/lib/kubelet
stat -c '%%U:%%G %%a' /var/lib/kubelet
test "$(stat -c '%%U:%%G' /var/lib/kubelet)" = "root:root"
test -z "$(find /var/lib/kubelet -maxdepth 0 -perm /022 -print -quit)"
if sudo -u nobody touch /var/lib/kubelet/e2e-unprivileged-write-test; then
    sudo rm -f /var/lib/kubelet/e2e-unprivileged-write-test
    exit 1
fi
systemctl is-active kubelet`, mountAssertion),
		0,
		"kubelet directory permissions are unsafe or kubelet is not active",
	)
	if err != nil {
		return err
	}
	logging.Logf(ctx, "kubelet %s disk validation:\n%s", diskType, result.stdout)
	return nil
}
