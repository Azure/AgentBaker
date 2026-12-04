package scenario

import (
	"fmt"
	"time"

	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"
	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v8"
)

const (
	cvmLocation      = "southcentralus"
	cvmSystemPoolSKU = "Standard_D2ds_v6"
)

func init() {
	sizes := []int{2, 4, 8, 16, 32, 48, 64, 96, 128, 160}
	for _, series := range []struct {
		prefix      string
		suffix      string
		sizes       []int
		ephemeralOS bool
	}{
		{"DC", "als", sizes, false},
		{"DC", "alds", sizes, true},
		{"DC", "as", sizes, false},
		{"DC", "ads", sizes, true},
		{"EC", "as", sizes, false},
		{"EC", "ads", sizes, true},
		{"EC", "ias", []int{160}, false},
		{"EC", "iads", []int{160}, true},
	} {
		for _, size := range series.sizes {
			vmSize := fmt.Sprintf("Standard_%s%d%s_v7", series.prefix, size, series.suffix)
			Register(newCVMScenario(vmSize, false))
			if series.ephemeralOS {
				Register(newCVMScenario(vmSize, true))
			}
		}
	}
}

func newCVMScenario(vmSize string, ephemeralOS bool) *Scenario {
	diskMode := "ManagedOS"
	if ephemeralOS {
		diskMode = "EphemeralOS"
	}
	const securityEncryptionType = armcompute.SecurityEncryptionTypesDiskWithVMGuestState
	return &Scenario{
		Name:             fmt.Sprintf("Ubuntu2604Minimal_CVM_SNP_%s_%s", diskMode, vmSize),
		Description:      fmt.Sprintf("Tests Ubuntu 26.04 minimal on %s with %s, standard node validation, and SEV-SNP security and attestation checks", vmSize, diskMode),
		Location:         cvmLocation,
		K8sSystemPoolSKU: cvmSystemPoolSKU,
		Tags: Tags{
			CVM:                  true,
			VMSeriesCoverageTest: true,
		},
		Config: Config{
			Cluster: ClusterLatestKubernetesVersionKubenet,
			VHD:     config.VHDUbuntu2604MinimalCVMGen2Containerd,
			VMSize:  vmSize,
			UseNVMe: true,
			BootstrapConfigMutator: func(_ *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) {
				nbc.AgentPoolProfile.VMSize = vmSize
			},
			AKSNodeConfigMutator: func(_ *Cluster, cfg *aksnodeconfigv1.Configuration) {
				cfg.VmSize = vmSize
			},
			VMConfigMutator: func(vmss *armcompute.VirtualMachineScaleSet) {
				configureConfidentialVM(vmss, vmSize, securityEncryptionType)
				osDisk := vmss.Properties.VirtualMachineProfile.StorageProfile.OSDisk
				osDisk.Caching = to.Ptr(armcompute.CachingTypesNone)
				osDisk.DiffDiskSettings = nil
				if ephemeralOS {
					osDisk.Caching = to.Ptr(armcompute.CachingTypesReadOnly)
					osDisk.DiffDiskSettings = &armcompute.DiffDiskSettings{
						Option:    to.Ptr(armcompute.DiffDiskOptionsLocal),
						Placement: to.Ptr(armcompute.DiffDiskPlacementNvmeDisk),
					}
				}
			},
			Validator:         validateCVM(cvmPlatformSEVSNP, securityEncryptionType, ephemeralOS),
			ValidationTimeout: 12 * time.Minute,
		},
	}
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
	profile.SecurityProfile.EncryptionAtHost = new(securityEncryptionType != armcompute.SecurityEncryptionTypesDiskWithVMGuestState)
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
