package config

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"strings"
	"sync"

	"github.com/Azure/agentbaker/e2e/logging"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
)

const (
	noSelectionTagName = "abe2e-ignore"
)

type Gallery struct {
	SubscriptionID    string
	ResourceGroupName string
	Name              string
}

type OS string

var (
	OSWindows    OS = "windows"
	OSUbuntu     OS = "ubuntu"
	OSMariner    OS = "mariner"
	OSAzureLinux OS = "azurelinux"
	OSFlatcar    OS = "flatcar"
	OSACL        OS = "azurecontainerlinux"
)

var (
	VHDUbuntu2004CVMGen2Containerd = &Image{
		Name:                "2004gen2CVMcontainerd",
		OS:                  OSUbuntu,
		Arch:                "amd64",
		Distro:              datamodel.AKSUbuntuContainerd2004CVMGen2,
		Gallery:             &Config.GalleryLinux,
		UnsupportedLocalDns: true,
	}

	VHDUbuntu2204Gen2Arm64Containerd = &Image{
		Name:    "2204gen2arm64containerd",
		OS:      OSUbuntu,
		Arch:    "arm64",
		Distro:  datamodel.AKSUbuntuArm64Containerd2204Gen2,
		Gallery: &Config.GalleryLinux,
	}

	VHDUbuntu2204Gen2Containerd = &Image{
		Name:    "2204gen2containerd",
		OS:      OSUbuntu,
		Arch:    "amd64",
		Distro:  datamodel.AKSUbuntuContainerd2204Gen2,
		Gallery: &Config.GalleryLinux,
	}

	VHDUbuntu2204Gen2TLContainerd = &Image{
		Name:    "2204gen2TLcontainerd",
		OS:      OSUbuntu,
		Arch:    "amd64",
		Distro:  datamodel.AKSUbuntuContainerd2204TLGen2,
		Gallery: &Config.GalleryLinux,
	}

	VHDUbuntu2004FIPSGen2Containerd = &Image{
		Name:                  "2004gen2fipscontainerd",
		OS:                    OSUbuntu,
		Arch:                  "amd64",
		Distro:                datamodel.AKSUbuntuFipsContainerd2004Gen2,
		Gallery:               &Config.GalleryLinux,
		UnsupportedLocalDns:   true,
		SkipOldVHDValidations: true,
	}

	VHDUbuntu2204FIPSContainerd = &Image{
		Name:                "2204fipscontainerd",
		OS:                  OSUbuntu,
		Arch:                "amd64",
		Distro:              datamodel.AKSUbuntuFipsContainerd2204,
		Gallery:             &Config.GalleryLinux,
		UnsupportedLocalDns: true,
		UnsupportedGen2:     true,
	}

	VHDUbuntu2204Gen2FIPSContainerd = &Image{
		Name:                "2204gen2fipscontainerd",
		OS:                  OSUbuntu,
		Arch:                "amd64",
		Distro:              datamodel.AKSUbuntuFipsContainerd2204Gen2,
		Gallery:             &Config.GalleryLinux,
		UnsupportedLocalDns: true,
	}

	VHDUbuntu2204Gen2FIPSTLContainerd = &Image{
		Name:                "2204gen2fipsTLcontainerd",
		OS:                  OSUbuntu,
		Arch:                "amd64",
		Distro:              datamodel.AKSUbuntuFipsContainerd2204TLGen2,
		Gallery:             &Config.GalleryLinux,
		UnsupportedLocalDns: true,
	}

	VHDAzureLinuxV2Gen2 = &Image{
		Name:                  "V2gen2",
		OS:                    OSAzureLinux,
		Arch:                  "amd64",
		Distro:                datamodel.AKSAzureLinuxV2Gen2,
		Version:               datamodel.FrozenCBLMarinerV2AndAzureLinuxV2SIGImageVersion,
		Gallery:               &Config.GalleryLinux,
		SkipOldVHDValidations: true,
	}

	VHDAzureLinuxV3Gen2 = &Image{
		Name:    "AzureLinuxV3gen2",
		OS:      OSAzureLinux,
		Arch:    "amd64",
		Distro:  datamodel.AKSAzureLinuxV3Gen2,
		Gallery: &Config.GalleryLinux,
	}

	VHDAzureLinuxV3CVMGen2 = &Image{
		Name:    "V3gen2CVM",
		OS:      OSAzureLinux,
		Arch:    "amd64",
		Distro:  datamodel.AKSAzureLinuxV3CVMGen2,
		Gallery: &Config.GalleryLinux,
	}

	// VHDAzureLinuxV3Gen2Kata is the AzureLinux V3 Gen2 VHD built with FEATURE_FLAGS=kata.
	// The image definition name mirrors the SIG_IMAGE_NAME produced by the VHD builder for
	// OS_VERSION=V3kata + HYPERV_GENERATION=V2 (SKU_NAME=V3katagen2, prefixed with "AzureLinux").
	// See .pipelines/.vsts-vhd-builder-release.yaml (buildAzureLinuxV3gen2kata) and
	// vhdbuilder/packer/produce-packer-settings-functions.sh (ensure_sig_image_name_linux).
	VHDAzureLinuxV3Gen2Kata = &Image{
		Name:    "AzureLinuxV3katagen2",
		OS:      OSAzureLinux,
		Arch:    "amd64",
		Distro:  datamodel.AKSAzureLinuxV3Gen2Kata,
		Gallery: &Config.GalleryLinux,
	}

	VHDAzureLinuxV3Gen2FIPS = &Image{
		Name:                "AzureLinuxV3gen2fips",
		OS:                  OSAzureLinux,
		Arch:                "amd64",
		Distro:              datamodel.AKSAzureLinuxV3Gen2FIPS,
		Gallery:             &Config.GalleryLinux,
		UnsupportedLocalDns: true,
	}

	VHDUbuntu2404Gen1Containerd = &Image{
		Name:            "2404containerd",
		OS:              OSUbuntu,
		Arch:            "amd64",
		Distro:          datamodel.AKSUbuntuContainerd2404,
		Gallery:         &Config.GalleryLinux,
		UnsupportedGen2: true,
	}

	VHDUbuntu2404Gen2Containerd = &Image{
		Name:    "2404gen2containerd",
		OS:      OSUbuntu,
		Arch:    "amd64",
		Distro:  datamodel.AKSUbuntuContainerd2404Gen2,
		Gallery: &Config.GalleryLinux,
	}

	VHDUbuntu2404CVMGen2Containerd = &Image{
		Name:    "2404gen2CVMcontainerd",
		OS:      OSUbuntu,
		Arch:    "amd64",
		Distro:  datamodel.AKSUbuntuContainerd2404CVMGen2,
		Gallery: &Config.GalleryLinux,
	}

	VHDUbuntu2404ArmContainerd = &Image{
		Name:    "2404gen2arm64containerd",
		OS:      OSUbuntu,
		Arch:    "arm64",
		Distro:  datamodel.AKSUbuntuArm64Containerd2404Gen2,
		Gallery: &Config.GalleryLinux,
	}

	VHDUbuntu2604MinimalGen2Containerd = &Image{
		Name:    "2604minimalgen2containerd",
		OS:      OSUbuntu,
		Arch:    "amd64",
		Distro:  datamodel.AKSUbuntuMinimalContainerd2604Gen2,
		Gallery: &Config.GalleryLinux,
	}

	VHDUbuntu2604MinimalCVMGen2Containerd = &Image{
		Name:    "2604minimalgen2CVMcontainerd",
		OS:      OSUbuntu,
		Arch:    "amd64",
		Distro:  datamodel.AKSUbuntuMinimalContainerd2604CVMGen2,
		Gallery: &Config.GalleryLinux,
	}

	VHDUbuntu2604MinimalArm64Gen2Containerd = &Image{
		Name:    "2604minimalgen2arm64containerd",
		OS:      OSUbuntu,
		Arch:    "arm64",
		Distro:  datamodel.AKSUbuntuMinimalArm64Containerd2604Gen2,
		Gallery: &Config.GalleryLinux,
	}

	VHDAzureLinuxV3Gen2Arm64 = &Image{
		Name:         "azurelinuxv3gen2arm64",
		OS:           OSAzureLinux,
		Arch:         "arm64",
		Distro:       datamodel.AKSAzureLinuxV3Arm64Gen2,
		Gallery:      &Config.GalleryLinux,
		OSDiskSizeGB: 60,
	}

	VHDACLGen2TL = &Image{
		Name:         "aclgen2TL",
		OS:           OSACL,
		Arch:         "amd64",
		Distro:       datamodel.AKSACLGen2TL,
		Gallery:      &Config.GalleryLinux,
		Flatcar:      true,
		OSDiskSizeGB: 60,
	}

	VHDACLCVMGen2 = &Image{
		Name:         "aclgen2CVM",
		OS:           OSACL,
		Arch:         "amd64",
		Distro:       datamodel.AKSACLCVMGen2,
		Gallery:      &Config.GalleryLinux,
		Flatcar:      true,
		OSDiskSizeGB: 60,
	}

	VHDACLCVMGen2FIPS = &Image{
		Name:                "aclgen2fipsCVM",
		OS:                  OSACL,
		Arch:                "amd64",
		Distro:              datamodel.AKSACLCVMGen2FIPS,
		Gallery:             &Config.GalleryLinux,
		Flatcar:             true,
		OSDiskSizeGB:        60,
		UnsupportedLocalDns: true,
	}

	VHDACLArm64Gen2TL = &Image{
		Name:         "aclgen2arm64TL",
		OS:           OSACL,
		Arch:         "arm64",
		Distro:       datamodel.AKSACLArm64Gen2TL,
		Gallery:      &Config.GalleryLinux,
		Flatcar:      true,
		OSDiskSizeGB: 60,
	}

	VHDACLGen2FIPSTL = &Image{
		Name:                "aclgen2fipsTL",
		OS:                  OSACL,
		Arch:                "amd64",
		Distro:              datamodel.AKSACLGen2FIPSTL,
		Gallery:             &Config.GalleryLinux,
		Flatcar:             true,
		OSDiskSizeGB:        60,
		UnsupportedLocalDns: true,
	}

	VHDACLArm64Gen2FIPSTL = &Image{
		Name:                "aclgen2arm64fipsTL",
		OS:                  OSACL,
		Arch:                "arm64",
		Distro:              datamodel.AKSACLArm64Gen2FIPSTL,
		Gallery:             &Config.GalleryLinux,
		Flatcar:             true,
		OSDiskSizeGB:        60,
		UnsupportedLocalDns: true,
	}

	VHDWindows2022Containerd = &Image{
		Name:            "windows-2022-containerd",
		OS:              "windows",
		Arch:            "amd64",
		Distro:          datamodel.AKSWindows2022Containerd,
		Gallery:         &Config.GalleryWindows,
		UnsupportedGen2: true,
	}

	VHDWindows2022ContainerdGen2 = &Image{
		Name:    "windows-2022-containerd-gen2",
		OS:      OSWindows,
		Arch:    "amd64",
		Distro:  datamodel.AKSWindows2022ContainerdGen2,
		Gallery: &Config.GalleryWindows,
	}

	VHDWindows2025 = &Image{
		Name:            "windows-2025",
		OS:              OSWindows,
		Arch:            "amd64",
		Distro:          datamodel.AKSWindows2025,
		Gallery:         &Config.GalleryWindows,
		UnsupportedGen2: true,
	}

	VHDWindows2025Gen2 = &Image{
		Name:    "windows-2025-gen2",
		OS:      OSWindows,
		Arch:    "amd64",
		Distro:  datamodel.AKSWindows2025Gen2,
		Gallery: &Config.GalleryWindows,
	}

	VHDWindows2025Gen2TL = &Image{
		Name:    "windows-2025-gen2-tl",
		OS:      OSWindows,
		Arch:    "amd64",
		Distro:  datamodel.AKSWindows2025Gen2TL,
		Gallery: &Config.GalleryWindows,
	}
)

var ErrNotFound = fmt.Errorf("not found")

type vhdMetadataEntry struct {
	ResourceID VHDResourceID `json:"resourceId"`
	Version    string        `json:"version"`
	Regions    []string      `json:"regions"`
}

type perLocationVHDCache struct {
	vhd  VHDResourceID
	err  error
	once *sync.Once
}

type Image struct {
	Arch                                string
	Distro                              datamodel.Distro
	Name                                string
	OS                                  OS
	SharedGalleryImageID                VHDResourceID
	Version                             string
	Gallery                             *Gallery
	UnsupportedKubeletNodeIP            bool
	UnsupportedLocalDns                 bool
	UnsupportedNVMe                     bool
	UnsupportedGen2                     bool
	IgnoreFailedCgroupTelemetryServices bool
	Flatcar                             bool
	SkipOldVHDValidations               bool
	// OSDiskSizeGB overrides the default OS disk size (50 GB) when set.
	OSDiskSizeGB int32
}

func (i *Image) String() string {
	// a starter for a string for debugging.
	return fmt.Sprintf("%s %s %s %s", i.OS, i.Name, i.Version, i.Arch)
}

func (i *Image) SupportsScriptless() bool {
	return !i.Flatcar && !i.Distro.IsWindowsDistro() && i.Distro != datamodel.AKSAzureLinuxV2Gen2
}

func GetVHDResourceID(ctx context.Context, i Image, location string) (VHDResourceID, error) {
	if i.Version == "" && Config.vhdMetadata != nil {
		vhd, err := getVHDResourceIDFromMetadata(ctx, Config.vhdMetadata, i, location)
		if err != nil {
			return "", err
		}
		logging.Logf(ctx, "Got image from E2E VHD metadata: %s", vhd)
		return vhd, nil
	}

	switch {
	case i.Version != "":
		vhd, err := Azure.EnsureSIGImageVersion(ctx, &i, location)
		if err != nil {
			return "", fmt.Errorf("failed to ensure image version %s: %w", i.Version, err)
		}
		logging.Logf(ctx, "Got image by version: %s", i.azurePortalImageVersionUrl())
		return vhd, nil
	default:
		vhd, err := Azure.LatestSIGImageVersionByTag(ctx, &i, Config.SIGVersionTagName, Config.SIGVersionTagValue, location)
		if err != nil {
			return "", fmt.Errorf("failed to get latest image by tag %s=%s: %w", Config.SIGVersionTagName, Config.SIGVersionTagValue, err)
		}
		if vhd != "" {
			logging.Logf(ctx, "got version by tag %s=%s: %s", Config.SIGVersionTagName, Config.SIGVersionTagValue, i.azurePortalImageVersionUrl())
		} else {
			logging.Logf(ctx, "Could not find version by tag %s=%s: %s", Config.SIGVersionTagName, Config.SIGVersionTagValue, i.azurePortalImageUrl())
		}
		return vhd, nil
	}
}

func loadVHDMetadata(path string) (map[string]vhdMetadataEntry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	metadata := make(map[string]vhdMetadataEntry)
	if err := json.Unmarshal(data, &metadata); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if len(metadata) == 0 {
		return nil, fmt.Errorf("%s contains no VHD metadata", path)
	}
	for imageName, entry := range metadata {
		if imageName == "" || entry.ResourceID == "" || len(entry.Regions) == 0 {
			return nil, fmt.Errorf("%s contains incomplete metadata for image %q", path, imageName)
		}
	}
	return metadata, nil
}

func getVHDResourceIDFromMetadata(ctx context.Context, metadata map[string]vhdMetadataEntry, image Image, location string) (VHDResourceID, error) {
	var entry vhdMetadataEntry
	var found bool
	for imageName, candidate := range metadata {
		if strings.EqualFold(imageName, image.Name) {
			entry = candidate
			found = true
			break
		}
	}
	if !found {
		return "", fmt.Errorf("%w: image %s is not present in E2E VHD metadata", ErrNotFound, image.Name)
	}
	for _, region := range entry.Regions {
		if strings.EqualFold(region, location) {
			return entry.ResourceID, nil
		}
	}
	// Metadata describes build-time replicas, not every region a scenario may need.
	id, err := arm.ParseResourceID(string(entry.ResourceID))
	if err != nil {
		return "", fmt.Errorf("parse E2E VHD metadata resource ID for %s: %w", image.Name, err)
	}
	if !strings.EqualFold(id.ResourceType.String(), "Microsoft.Compute/galleries/images/versions") ||
		id.SubscriptionID == "" || id.ResourceGroupName == "" || !strings.EqualFold(id.Parent.Name, image.Name) {
		return "", fmt.Errorf("E2E VHD metadata resource ID %s is not a gallery version of %s", entry.ResourceID, image.Name)
	}
	image.Gallery = &Gallery{
		SubscriptionID:    id.SubscriptionID,
		ResourceGroupName: id.ResourceGroupName,
		Name:              id.Parent.Parent.Name,
	}
	image.Name = id.Parent.Name
	image.Version = id.Name
	if _, err := Azure.EnsureSIGImageVersion(ctx, &image, location); err != nil {
		return "", fmt.Errorf("ensure E2E VHD metadata image %s in %s: %w", entry.ResourceID, location, err)
	}
	return entry.ResourceID, nil
}

func (i *Image) azurePortalImageUrl() string {
	return fmt.Sprintf("https://ms.portal.azure.com/#@microsoft.onmicrosoft.com/resource/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Compute/galleries/%s/images/%s/overview",
		i.Gallery.SubscriptionID,
		i.Gallery.ResourceGroupName,
		i.Gallery.Name,
		i.Distro,
	)
}

func (i *Image) azurePortalImageVersionUrl() string {
	return fmt.Sprintf("https://ms.portal.azure.com/#@microsoft.onmicrosoft.com/resource/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Compute/galleries/%s/images/%s/versions/%s/overview",
		i.Gallery.SubscriptionID,
		i.Gallery.ResourceGroupName,
		i.Gallery.Name,
		i.Distro,
		i.Version,
	)
}

// VHDResourceID represents a resource ID pointing to a VHD in Azure. This could be theoretically
// be the resource ID of a managed image or SIG image version, though for now this will always be a SIG image version.
type VHDResourceID string

func (id VHDResourceID) Short() string {
	sep := "Microsoft.Compute/galleries/"
	str := string(id)
	if strings.Contains(str, sep) && !strings.HasSuffix(str, sep) {
		return strings.Split(str, sep)[1]
	}
	return str
}

func GetRandomLinuxAMD64VHD() *Image {
	// List of VHDs to use for generic tests, this could be expanded in the future to support a map of VHD and compatible VM Skus
	vhds := []*Image{
		VHDUbuntu2404Gen2Containerd,
		VHDUbuntu2204Gen2Containerd,
		VHDAzureLinuxV3Gen2,
	}

	// Return a random VHD from the list
	return vhds[rand.Intn(len(vhds))]
}
