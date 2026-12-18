# Azure Local OSGuard experiment (build only)

Enable only `buildAzureLocalEdge` in `.pipelines/.vsts-vhd-builder-release.yaml`.
This branch uses the AKS OSGuard amd64 MCR image, Image Customizer, containerd
unit and systemd-sysext redirect. No Core package feed or AKS CSE is required.
The output is `azurelocal.vhdx.zip`, not a SIG or SFS release.

On an amd64 Linux host with privileged Docker and the AgentBaker build tools:

```bash
export IMG_CUSTOMIZER_CONTAINER=mcr.microsoft.com/azurelinux/imagecustomizer
export IMG_CUSTOMIZER_VERSION=0.17.0
make -f packer.mk run-imagecustomizer-edge
```

The builder verifies `build/azurelocal/image.vhdx` against the pinned MCR layer
digest. Update the digest with the OSGuard tag. The output retains the OSGuard
disk layout and read-only `/usr`. It is not the Core 200G layout.

`/opt/kubernetes/layout` contains `osguard-v1`. Each version in `azurelocal.yml`
has a verified kubeadm, kubelet and kubectl under `/opt/kubernetes/<version>/bin`.
The separate Azure Local bootstrap overlay must select a version by setting
`/opt/kubernetes/current` before starting kubelet. `/opt/bin` and the OSGuard
`/usr/local/bin` redirect expose those binaries. The kubelet unit uses kubeadm
configuration, not AKS credentials or metadata services.

This intermediate image does not include the private bootstrap, offline
container cache or edge agents. Validate NoCloud, CNI, runtime compatibility
and node provisioning on a disposable VM before considering deployment.
