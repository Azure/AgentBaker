package scenario

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"
	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v8"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armresources/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCVMSystemPoolIgnoresDefaultVMSKU(t *testing.T) {
	oldDefault := config.Config.DefaultVMSKU
	oldVHD, oldRG, oldIdentity := CachedPrepareVHD, CachedEnsureResourceGroup, CachedCreateVMManagedIdentity
	t.Cleanup(func() {
		config.Config.DefaultVMSKU = oldDefault
		CachedPrepareVHD, CachedEnsureResourceGroup, CachedCreateVMManagedIdentity = oldVHD, oldRG, oldIdentity
	})
	config.Config.DefaultVMSKU = "Standard_D2ds_v5"
	CachedPrepareVHD = func(context.Context, GetVHDRequest) (config.VHDResourceID, error) {
		return "fixture-image", nil
	}
	CachedEnsureResourceGroup = func(context.Context, string) (armresources.ResourceGroup, error) {
		return armresources.ResourceGroup{}, nil
	}
	CachedCreateVMManagedIdentity = func(context.Context, string) (string, error) {
		return "fixture-identity", nil
	}

	s := newCVMScenario("Standard_DC2ads_v7", false)
	stop := errors.New("stop before cluster creation")
	var request ClusterRequest
	s.Cluster = func(_ context.Context, r ClusterRequest) (*Cluster, error) {
		request = r
		return nil, stop
	}
	require.ErrorIs(t, runScenario(t.Context(), s.Name, s), stop)

	model := getKubenetClusterModel("cvm-system-pool", request.Location, request.K8sSystemPoolSKU)
	require.Equal(t, "Standard_D2ds_v6", *model.Properties.AgentPoolProfiles[0].VMSize)
	previousModel := getKubenetClusterModel("cvm-system-pool", request.Location, config.Config.VMSKU())
	assert.NotEqual(t, hash(previousModel), hash(model), "a different system-pool SKU must get a separate shared cluster")

	vmss := &armcompute.VirtualMachineScaleSet{}
	s.VMConfigMutator(vmss)
	assert.Equal(t, "Standard_DC2ads_v7", *vmss.SKU.Name)
}

func TestRegisteredCVMScenarios(t *testing.T) {
	expected := map[string]bool{}
	for _, family := range []string{"DCals", "DCalds", "DCas", "DCads", "ECas", "ECads"} {
		for _, size := range []int{2, 4, 8, 16, 32, 48, 64, 96, 128, 160} {
			expected[fmt.Sprintf("Standard_%s%d%s_v7", family[:2], size, family[2:])] = strings.Contains(family[2:], "d")
		}
	}
	expected["Standard_EC160ias_v7"] = false
	expected["Standard_EC160iads_v7"] = true

	managed := map[string]bool{}
	ephemeral := map[string]bool{}
	for _, s := range List() {
		if !s.Tags.CVM {
			continue
		}
		supportsEphemeral, ok := expected[s.VMSize]
		require.True(t, ok, "unexpected CVM scenario %s on %s", s.Name, s.VMSize)
		require.Equal(t, config.VHDUbuntu2604MinimalCVMGen2Containerd, s.VHD)
		require.Equal(t, "southcentralus", s.Location)
		require.True(t, s.UseNVMe)
		require.False(t, s.SkipDefaultValidation)
		require.NotNil(t, s.Validator)
		require.Empty(t, s.SkipReason)
		require.Nil(t, s.SkipIf)

		nbc, err := baseTemplateLinux(s.Location, "1.36.5", "amd64")
		require.NoError(t, err)
		s.BootstrapConfigMutator(nil, nbc)
		cfg, err := createAKSNodeConfig(nodeConfigTestCluster("1.36.5"), s.VHD,
			func(cluster *Cluster, cfg *aksnodeconfigv1.Configuration) error {
				s.AKSNodeConfigMutator(cluster, cfg)
				return nil
			})
		require.NoError(t, err)
		require.Equal(t, s.VMSize, nbc.AgentPoolProfile.VMSize)
		require.Equal(t, s.VMSize, cfg.VmSize)

		vmss := &armcompute.VirtualMachineScaleSet{}
		s.VMConfigMutator(vmss)
		require.Equal(t, s.VMSize, *vmss.SKU.Name)
		profile := vmss.Properties.VirtualMachineProfile
		require.Equal(t, armcompute.SecurityTypesConfidentialVM, *profile.SecurityProfile.SecurityType)
		require.True(t, *profile.SecurityProfile.UefiSettings.SecureBootEnabled)
		require.True(t, *profile.SecurityProfile.UefiSettings.VTpmEnabled)
		require.False(t, *profile.SecurityProfile.EncryptionAtHost)
		osDisk := profile.StorageProfile.OSDisk
		require.Equal(t, armcompute.SecurityEncryptionTypesDiskWithVMGuestState,
			*osDisk.ManagedDisk.SecurityProfile.SecurityEncryptionType)
		if osDisk.DiffDiskSettings != nil {
			assert.Equal(t, armcompute.CachingTypesReadOnly, *osDisk.Caching)
			require.True(t, supportsEphemeral, "%s does not support ephemeral OS disks", s.VMSize)
			require.False(t, ephemeral[s.VMSize], "duplicate ephemeral scenario for %s", s.VMSize)
			ephemeral[s.VMSize] = true
			assert.Equal(t, armcompute.DiffDiskOptionsLocal, *osDisk.DiffDiskSettings.Option)
			assert.Equal(t, armcompute.DiffDiskPlacementNvmeDisk, *osDisk.DiffDiskSettings.Placement)
			assert.Equal(t, "Ubuntu2604Minimal_CVM_SNP_EphemeralOS_"+s.VMSize, s.Name)
		} else {
			require.False(t, managed[s.VMSize], "duplicate managed scenario for %s", s.VMSize)
			managed[s.VMSize] = true
			assert.Equal(t, "Ubuntu2604Minimal_CVM_SNP_ManagedOS_"+s.VMSize, s.Name)
		}
	}
	require.Len(t, managed, 62)
	require.Len(t, ephemeral, 31)
	for sku, supportsEphemeral := range expected {
		assert.True(t, managed[sku], "missing managed case for %s", sku)
		assert.Equal(t, supportsEphemeral, ephemeral[sku], "ephemeral coverage for %s", sku)
	}
}

func TestConfigureConfidentialVM(t *testing.T) {
	for _, encryptionType := range []armcompute.SecurityEncryptionTypes{
		armcompute.SecurityEncryptionTypesVMGuestStateOnly,
		armcompute.SecurityEncryptionTypesDiskWithVMGuestState,
	} {
		t.Run(string(encryptionType), func(t *testing.T) {
			osProfile := &armcompute.VirtualMachineScaleSetOSProfile{}
			vmss := &armcompute.VirtualMachineScaleSet{
				Properties: &armcompute.VirtualMachineScaleSetProperties{
					VirtualMachineProfile: &armcompute.VirtualMachineScaleSetVMProfile{OSProfile: osProfile},
				},
			}

			const sku = "Standard_DC2ads_v7"
			configureConfidentialVM(vmss, sku, encryptionType)
			require.Equal(t, sku, *vmss.SKU.Name)
			profile := vmss.Properties.VirtualMachineProfile
			assert.Same(t, osProfile, profile.OSProfile)
			assert.Equal(t, armcompute.SecurityTypesConfidentialVM, *profile.SecurityProfile.SecurityType)
			assert.True(t, *profile.SecurityProfile.UefiSettings.SecureBootEnabled)
			assert.True(t, *profile.SecurityProfile.UefiSettings.VTpmEnabled)
			assert.Equal(t, encryptionType != armcompute.SecurityEncryptionTypesDiskWithVMGuestState, *profile.SecurityProfile.EncryptionAtHost)
			assert.Equal(t, encryptionType, *profile.StorageProfile.OSDisk.ManagedDisk.SecurityProfile.SecurityEncryptionType)
		})
	}
}

func TestCVMManagedAndEphemeralNVMeModels(t *testing.T) {
	previous := config.Config.E2ELoggingDir
	config.Config.E2ELoggingDir = t.TempDir()
	t.Cleanup(func() { config.Config.E2ELoggingDir = previous })
	for _, ephemeral := range []bool{false, true} {
		t.Run(fmt.Sprint(ephemeral), func(t *testing.T) {
			s := newCVMScenario("Standard_DC2ads_v7", ephemeral)
			model := armcompute.VirtualMachineScaleSet{Location: new(s.Location)}
			s.VMConfigMutator(&model)
			require.NoError(t, configureNVMeStorage(&model))
			storage := model.Properties.VirtualMachineProfile.StorageProfile
			storage.ImageReference = &armcompute.ImageReference{ID: new(cvmTestImageID)}
			observed := cvmModelTestScenario(t.Name(), &model)
			observed.Config = s.Config
			_, err := validateObservedCVMModel(observed, armcompute.SecurityEncryptionTypesDiskWithVMGuestState, ephemeral)
			require.NoError(t, err)
			_, err = validateObservedCVMModel(observed, armcompute.SecurityEncryptionTypesDiskWithVMGuestState, !ephemeral)
			require.ErrorContains(t, err, "vmss.ephemeralOS")
			storage.DiskControllerType = nil
			_, err = validateObservedCVMModel(observed, armcompute.SecurityEncryptionTypesDiskWithVMGuestState, ephemeral)
			require.ErrorContains(t, err, "vmss.diskController")
		})
	}
}
