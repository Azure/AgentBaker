package scenario

import (
	"context"
	"errors"
	"time"

	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"
	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v8"
)

const (
	cvmLocation = "westus"
	cvmSNPSKU   = "Standard_DC2ads_v5"
	cvmTDXSKU   = "Standard_DC2eds_v6"
	// Ubuntu 20.04 CVM uses cgroup v1, which kubelet rejects by default from 1.35.
	cvmUbuntu2004KubernetesVersion = "1.34.11"
)

var (
	_ = Register(newCVMScenario(
		"Ubuntu2004_CVM_SNP",
		"Tests that an Ubuntu 20.04 Confidential VM node passes standard node validation and CVM security and attestation checks",
		config.VHDUbuntu2004CVMGen2Containerd,
		ClusterKubenet,
		cvmSNPSKU,
		cvmPlatformSEVSNP,
		false,
		armcompute.SecurityEncryptionTypesVMGuestStateOnly,
	))
	_ = Register(newCVMScenario(
		"Ubuntu2404_CVM_SNP",
		"Tests that an Ubuntu 24.04 Confidential VM node passes standard node validation and CVM security and attestation checks",
		config.VHDUbuntu2404CVMGen2Containerd,
		ClusterKubenet,
		cvmSNPSKU,
		cvmPlatformSEVSNP,
		false,
		armcompute.SecurityEncryptionTypesVMGuestStateOnly,
	))
	_ = Register(newCVMScenario(
		"AzureLinuxV3_CVM_SNP",
		"Tests that an Azure Linux V3 Confidential VM node passes standard node validation and CVM security and attestation checks",
		config.VHDAzureLinuxV3CVMGen2,
		ClusterKubenet,
		cvmSNPSKU,
		cvmPlatformSEVSNP,
		false,
		armcompute.SecurityEncryptionTypesVMGuestStateOnly,
	))
	_ = Register(newCVMScenario(
		"AzureContainerLinux_CVM_SNP",
		"Tests that an Azure Container Linux Confidential VM node can be provisioned and pass standard node validation",
		config.VHDACLCVMGen2,
		ClusterKubenet,
		cvmSNPSKU,
		cvmPlatformSEVSNP,
		false,
		armcompute.SecurityEncryptionTypesVMGuestStateOnly,
	))
	_ = Register(newCVMScenario(
		"AzureContainerLinux_CVM_FIPS_SNP",
		"Tests that an Azure Container Linux FIPS Confidential VM node can be provisioned, pass standard node validation, and run in FIPS mode",
		config.VHDACLCVMGen2FIPS,
		ClusterKubenet,
		cvmSNPSKU,
		cvmPlatformSEVSNP,
		false,
		armcompute.SecurityEncryptionTypesVMGuestStateOnly,
	))
	_ = Register(newCVMScenario(
		"Ubuntu2604Minimal_CVM_SNP",
		"Tests that an Ubuntu 26.04 minimal SEV-SNP node passes standard node validation and CVM security and attestation checks",
		config.VHDUbuntu2604MinimalCVMGen2Containerd,
		ClusterLatestKubernetesVersionKubenet,
		cvmSNPSKU,
		cvmPlatformSEVSNP,
		false,
		armcompute.SecurityEncryptionTypesDiskWithVMGuestState,
	))
	_ = Register(newCVMScenario(
		"Ubuntu2604Minimal_CVM_TDX",
		"Tests that an Ubuntu 26.04 minimal TDX node passes standard node validation and CVM security and attestation checks",
		config.VHDUbuntu2604MinimalCVMGen2Containerd,
		ClusterLatestKubernetesVersionKubenet,
		cvmTDXSKU,
		cvmPlatformTDX,
		true,
		armcompute.SecurityEncryptionTypesDiskWithVMGuestState,
	))
)

func newCVMScenario(
	name string,
	description string,
	vhd *config.Image,
	cluster func(context.Context, ClusterRequest) (*Cluster, error),
	vmSize string,
	platform cvmPlatform,
	useNVMe bool,
	securityEncryptionType armcompute.SecurityEncryptionTypes,
) *Scenario {
	s := &Scenario{
		Name:        name,
		Description: description,
		Location:    cvmLocation,
		Tags: Tags{
			CVM: true,
		},
		Config: Config{
			Cluster: cluster,
			VHD:     vhd,
			UseNVMe: useNVMe,
			BootstrapConfigMutator: func(_ *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) {
				nbc.AgentPoolProfile.VMSize = vmSize
				if vhd.UnsupportedLocalDns {
					nbc.AgentPoolProfile.LocalDNSProfile = nil
				}
				if vhd.Distro == datamodel.AKSUbuntuContainerd2004CVMGen2 {
					nbc.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion = cvmUbuntu2004KubernetesVersion
				}
			},
			AKSNodeConfigMutator: func(_ *Cluster, cfg *aksnodeconfigv1.Configuration) {
				cfg.VmSize = vmSize
				if vhd.UnsupportedLocalDns {
					cfg.LocalDnsProfile = nil
				}
				if vhd.Distro == datamodel.AKSUbuntuContainerd2004CVMGen2 {
					cfg.KubernetesVersion = cvmUbuntu2004KubernetesVersion
				}
			},
			VMConfigMutator: func(vmss *armcompute.VirtualMachineScaleSet) {
				configureConfidentialVM(vmss, vmSize, securityEncryptionType)
			},
		},
	}
	// ACL retains standard validation until the collector supports its immutable OS.
	switch vhd.Distro {
	case datamodel.AKSACLCVMGen2:
	case datamodel.AKSACLCVMGen2FIPS:
		s.Validator = func(ctx context.Context, s *Scenario) error {
			return errors.Join(
				ValidateACLFIPSEnabled(ctx, s),
				ValidateFIPSProvider(ctx, s),
			)
		}
	default:
		s.Validator = validateCVM(platform, securityEncryptionType)
		s.ValidationTimeout = 12 * time.Minute
	}
	return s
}

func configureConfidentialVM(
	vmss *armcompute.VirtualMachineScaleSet,
	vmSize string,
	securityEncryptionType armcompute.SecurityEncryptionTypes,
) {
	if vmss.SKU == nil {
		vmss.SKU = &armcompute.SKU{}
	}
	vmss.SKU.Name = to.Ptr(vmSize)

	if vmss.Properties == nil {
		vmss.Properties = &armcompute.VirtualMachineScaleSetProperties{}
	}
	if vmss.Properties.VirtualMachineProfile == nil {
		vmss.Properties.VirtualMachineProfile = &armcompute.VirtualMachineScaleSetVMProfile{}
	}
	profile := vmss.Properties.VirtualMachineProfile
	if profile.SecurityProfile == nil {
		profile.SecurityProfile = &armcompute.SecurityProfile{}
	}
	profile.SecurityProfile.SecurityType = to.Ptr(armcompute.SecurityTypesConfidentialVM)
	profile.SecurityProfile.EncryptionAtHost = to.Ptr(true)
	if profile.SecurityProfile.UefiSettings == nil {
		profile.SecurityProfile.UefiSettings = &armcompute.UefiSettings{}
	}
	profile.SecurityProfile.UefiSettings.SecureBootEnabled = to.Ptr(true)
	profile.SecurityProfile.UefiSettings.VTpmEnabled = to.Ptr(true)

	if profile.StorageProfile == nil {
		profile.StorageProfile = &armcompute.VirtualMachineScaleSetStorageProfile{}
	}
	if profile.StorageProfile.OSDisk == nil {
		profile.StorageProfile.OSDisk = &armcompute.VirtualMachineScaleSetOSDisk{}
	}
	if profile.StorageProfile.OSDisk.ManagedDisk == nil {
		profile.StorageProfile.OSDisk.ManagedDisk = &armcompute.VirtualMachineScaleSetManagedDiskParameters{}
	}
	if profile.StorageProfile.OSDisk.ManagedDisk.SecurityProfile == nil {
		profile.StorageProfile.OSDisk.ManagedDisk.SecurityProfile = &armcompute.VMDiskSecurityProfile{}
	}
	profile.StorageProfile.OSDisk.ManagedDisk.SecurityProfile.SecurityEncryptionType =
		to.Ptr(securityEncryptionType)
}
