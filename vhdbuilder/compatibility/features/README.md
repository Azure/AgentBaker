# Node image feature compatibility

These JSON files define the feature-support matrix used to build the **tagging
goal for official AKS node image releases**: the desired feature compatibility
tags for images published to the Shared Image Gallery (Azure Compute Gallery).
Each file describes one feature across the image definitions in scope.

Compatibility describes what an image can support, not whether a feature is
enabled by default. Other requirements, such as VM size, Kubernetes version,
network configuration, or feature registration, still apply.

## File format

Filenames are the lowercase feature names, such as `httpproxy.json`. Each file
contains:

- `tagName`: the feature's tag name with its original casing, such as `httpProxy`,
  `localDNS`, or `gpuMIGProfiles`.
- `isEnum`: `true` when `compatibility` contains per-setting mappings for an
  enum-valued feature; `false` when it directly maps image definitions to booleans.
- `compatibility`: support by gallery image definition, using the exact,
  case-sensitive definition names rather than Distro names or pipeline job names.

Boolean features map image definitions directly to boolean values. For example,
this abbreviated excerpt from `httpproxy.json` shows:

```json
{
    "tagName": "httpProxy",
    "isEnum": false,
    "compatibility": {
        "2204gen2containerd": true,
        "windows-2022-containerd": false
    }
}
```

Enum features keep a separate mapping for each setting within the same file.
For example, an abbreviated `gpudevicepluginmode.json`:

```json
{
    "tagName": "gpuDevicePluginMode",
    "isEnum": true,
    "compatibility": {
        "devicePlugin": {
            "2204gen2containerd": true,
            "windows-2022-containerd": false
        },
        "dra": {
            "2204gen2containerd": true,
            "windows-2022-containerd": false
        }
    }
}
```

Unlike these excerpts, every actual mapping must include **every image definition
in scope**, including each setting of an enum feature. Use `false` for unsupported
combinations; do not omit them or use an implicit default.

## BYO CNI

`networkPlugin.none` indicates compatibility with AKS's bring-your-own-CNI
(BYO CNI) configuration. It does not certify compatibility with any particular
customer-installed CNI. That plugin's OS, kernel, architecture, and security-mode
requirements still apply.

All image definitions currently in scope, including Windows, declare support
for this mode. This does not guarantee that the image or provisioned node contains
no CNI binaries or configuration: Windows provisioning still installs and
configures Azure CNI assets.

## Cilium and ACNS Performance

`ciliumDataplane` represents at least Cilium legacy host-routing support, not
support for every Cilium feature. It remains a separate boolean feature in
`ciliumdataplane.json` so ownership can be assigned independently; do not add a
`cilium` enum setting to `networkplugin.json`.

All images that support Cilium legacy host routing also support Cilium network
policy. Keep the `ciliumdataplane.json` compatibility block and the `cilium`
compatibility block in `networkpolicy.json` identical, including image ordering.
Neither declaration requires BPF LSM: that is an additional requirement for
eBPF host routing. Ubuntu 22.04 supports legacy host routing but not eBPF host
routing, so its Cilium entries remain `true` while
`networkAccelerationMode.bpfVeth` is `false`.

`networkAccelerationMode.bpfVeth` separately represents ACNS Performance / eBPF
host routing; a duplicate `acns-performance-suite` tag is not needed. It requires
a supported kernel with BPF LSM enabled. Eligible OS families are Ubuntu 24.04,
Ubuntu 26.04, and Azure Linux 3, excluding CVM, Kata, and OSGuard variants. ACL
and Windows are also excluded. OSGuard's build explicitly skips BPF-LSM
enablement because it uses a signed UKI.

Ubuntu 20.04 entries are `false` in both Cilium mappings rather than advertising
unconditional compatibility: RP blocks Cilium on Ubuntu 20.04 for Kubernetes
1.34 and newer. This does not imply that older Kubernetes/Cilium combinations
never supported Ubuntu 20.04.

## Building the tagging goal

These files provide the compatibility data for the goal; publishing and applying
the resulting tags are separate release operations. Changing a matrix does not
itself retag previously published images or enable a feature on running nodes.
A missing image entry is an incomplete matrix, not an indication of support or
lack of support.

The matrix is an input for tagging new releases, not a declaration that every
historical version of an image definition has the same capabilities. Historical
tagging must use evidence for the specific image version, not today's matrix.
Image-version requirements still apply: current RP ACNS Performance validation
requires node image version `202508.06.0` or newer in addition to its OS/variant
checks. A definition-level `true` does not bypass that requirement or other
Kubernetes/Cilium-version and feature-specific constraints.

## Keeping image coverage current

**Adding images or removing support for older images requires updating all matrix
files together.** This includes changes to which build jobs are enabled by default
in either the [Linux VHD release pipeline](../../../.pipelines/.vsts-vhd-builder-release.yaml)
or the [Windows VHD release pipeline](../../../.pipelines/.vsts-vhd-builder-release-windows.yaml).
Review the corresponding gallery image definitions whenever these defaults change;
do not update only the matrix for the feature that motivated the pipeline change.

- **Add an image:** add its exact gallery definition to every feature mapping and
  every enum-setting mapping, with the corresponding feature support explicitly
  set to `true` or `false`. Do not assume it inherits support from a similar image.
- **Retire an image from the matrix's scope:** remove its definition from every
  mapping. This differs from removing one feature's support for an image that
  remains in scope: in that case, keep the image and set that feature to `false`.
- **Add a feature or enum setting:** include the complete current set of image
  definitions, not just the supported ones.

Keep the image-definition keys in the same sorted order across all mappings.
Before submitting changes, check that every mapping has the same image-definition
set and that the support values reflect the applicable implementation constraints.
