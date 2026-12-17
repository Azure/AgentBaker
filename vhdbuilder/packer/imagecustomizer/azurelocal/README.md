# Azure Local edge node image (build-only POC)

The opt-in `azurelocal` Image Customizer config starts from the x86_64 Azure
Linux 3.0 **Core** VHDX, not OSGuard. It expands the disk to a 200G GPT/EFI
layout with `/usr` on the root filesystem. It retains Core's cloud-init
modules, selects NoCloud, enables SSH and containerd, and stages one offline
RPM repository per version in `K8S_VERSIONS` in `azurelocal.yml`.

This is not a deployable AKS Arc release. The production first-boot selector,
container image cache and edge agents are not included. The AKS CSE installer
and its `/opt/bin/kubelet` service are not used. To exercise a repository on
a disposable booted node, select one version explicitly, for example:

```bash
sudo tdnf --disablerepo '*' --enablerepo k8s-1.35.8 install kubelet kubeadm kubectl
```

## Pipeline

In `.pipelines/.vsts-vhd-builder-release.yaml`, enable `buildAzureLocalEdge`
and explicitly disable the other build flags for an isolated run. Set
`azureLocalCoreFeed` to `project/feed` in the pipeline's Azure DevOps organization.
`UniversalPackages@0` stages `core_vhdx-3.0-stable` version `3.0.20261207` in
`build/azurelocal` before Image Customizer verifies the VHDX digest. The build
identity needs access to the hosting project and Feed Reader permissions.

The job verifies the Core VHDX SHA-256, generates a dynamic VHDX, logs the
virtual capacity and file sizes, and checks the ZIP before uploading
`azurelocal.vhdx.zip` as `vhd-azurelocal-edge-*`. It does not publish to SIG
or SFS. A successful ZIP check is not a boot test.

## Local build

Use an amd64 Linux host with privileged Docker, the AgentBaker build tools,
and network access to the Azure Linux package repositories. For automatic
download, sign in with Azure CLI and install the Azure DevOps extension.
Alternatively, put the verified `core-3.0.20261207.vhdx` in `build/azurelocal/`.
The builder ignores old `image.vhdx` files. Update the version and digest
together in `../scripts/build-imagecustomizer-image.sh` when refreshing Core.

```bash
export IMG_CUSTOMIZER_CONTAINER=mcr.microsoft.com/azurelinux/imagecustomizer
export IMG_CUSTOMIZER_VERSION=0.17.0
export AZURELOCAL_CORE_FEED=organization/project/feed
make -f packer.mk run-imagecustomizer-edge
```

The edge target writes `out/azurelocal.vhdx` by default. ZIP packaging is a
pipeline step. The shared builder retains its `OUTPUT_IMAGE_FORMAT` override
and fixed VHD default for regular AKS jobs.
