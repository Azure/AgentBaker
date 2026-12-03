# AgentBaker

AgentBaker builds AKS node images (VHDs) and generates the data that provisions nodes.

- [vhdbuilder](./vhdbuilder/): Packer builds VHDs for Ubuntu, Azure Linux/Mariner and Windows. [windows-vhd-configuration.ps1](./vhdbuilder/packer/windows/windows-vhd-configuration.ps1) configures the Windows VHD, including cached images.
- [apiserver](./apiserver/): a Go service that generates CSE and CustomData and returns the latest Linux VHD versions.
- [parts](./parts/): shared by the service and the VHD build. Packer configs in `vhdbuilder/packer` map and rename `parts` files per OS and version.
- Windows: the CSE comes from [kuberneteswindowssetup.ps1.template](./parts/windows/kuberneteswindowssetup.ps1.template). The scripts in [staging/cse/windows](./staging/cse/windows/) are too large for CustomData, so each Windows VHD caches them as a zip.

## How changes reach nodes

- [Pipelines](./.pipelines/) build VHDs. AgentBaker tags (`v0.YYYYMMDD.PATCH`) and Linux VHDs (`YYYYMM.DD.PATCH`) release weekly; [linux_sig_version.json](./pkg/agent/datamodel/linux_sig_version.json) maps each tag to its VHD. Windows VHDs release on Patch Tuesday.
- The RP renders CustomData and the CSE command with the AgentBaker version vendored in its release, for all nodes, including nodes on old VHDs. That version also gives the default Linux VHD version (toggles can override it), and it reaches production only when the RP rolls out.
- Linux VHDs from 202602.25.0 run the CSE scripts from the VHD (from 202604.20.0, through aks-node-controller (ANC) on the VHD), so script changes reach only new VHDs. The CSE command variables and AKSNodeConfig must still work with old VHDs. Older Linux VHDs get the RP's CSE scripts in CustomData and run them with their old binaries.
- Windows VHD versions come from an RP toggle, so the template and the staging scripts on the VHD can be older or newer than each other.
- CSE runs only once, on the first boot of each VM; `provision.complete` stops later runs. A change reaches an existing node only through a new or reimaged VM.
- CSE runs `basePrep` then `nodePrep` (`BasePrep`/`NodePrep` on Windows). PIS captures an image after `basePrep` and reuses it on many VMs, so `basePrep` installs only static components (including packages selected by CustomData) and does no VM-specific work. `nodePrep` handles per-node, secret, and expiring data from live inputs.

## Rules

- Write simple code for long-term maintainability.
- Do not break old VHDs, but new changes do not need to reach them. Add compatibility paths or fallbacks only for a case that occurs, and note when they can be removed.
- Keep behavior consistent across OS versions and test affected variants. If a Linux change also applies to Windows, change Windows too or say in the PR why not.
- Do not regress VHD build time or node provisioning time.
- Check whether changed code runs during VHD build, provisioning, or both. For example, `configure-windows-vhd.ps1` runs only during VHD build; CSE scripts such as `cse_helpers.sh` run in both.
- List every dependency that VHD build or provisioning downloads (binary, package, or container image) in `parts/common/components.json`, so that the VHD caches it and Renovate updates it. At CSE run time, download only from packages.aks.azure.com or other allowed sources.
- Shell scripts: keep them portable across Ubuntu and Azure Linux. Do not rely on variables declared inside another function.
- Use build flags only for system calls, not for OS-specific logic.
- PR head branches must be in `Azure/AgentBaker`, not in a fork.
