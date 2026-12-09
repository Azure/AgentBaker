The workflow becomes complicated as we add more VHDs. Here is a quick description of the current VHD build workflow:

# gen1
MarketplaceImage->(func/packer) -> VHD in classic SA
## gen1 mariner:
external-vhd->(func/init:internal-vhd)->(func/packer) -> VHD in classic SA

# sig:
MarketplaceImage->(func/init: ensure dest gallery/definition)->(func/packer: managed image)->dest SIG

# gen2:
MarketplaceImage->(func/init: ensure dest existing/static gallery/definition)->(func/packer: managed image)->dest SIG->(func/convert: sig->disk) -> VHD in classic SA

## gen2 mariner:
external-vhd-src->(func/init: ensure dest existing/static gallery/definition, internal-vhd->image; )->source SIG->(func/packer: managed image)->dest SIG->(func/convert: sig->disk) -> VHD in classic SA

# Roadmap
Goal1: remove mariner workflow so things will be simplified.

# Shared Windows Gen2 staging definitions

The Windows build template sets `trustedLaunchSupported` for every Gen2 image.
Ordinary WS2022 and WS2025 Gen2 images advertise `TrustedLaunchSupported`, so the
same image can serve Standard and Trusted Launch virtual machines. Gen1 is unchanged.
New staging definitions are created with that capability directly, without a follow-up
capability update or `startsAtVersion` boundary because they have no old versions.
Dedicated Trusted Launch builds and their metadata precedence are unchanged.
This image capability does not change AKS RP's OS eligibility checks.

An existing Standard definition is updated in place, preserving unrelated features
and setting `startsAtVersion` to the current build version. Azure CLI performs the
update and waits for completion; the builder checks the returned capability and
boundary. Already-capable definitions with an absent or null boundary are reused
without a write or boundary backfill.
An explicit boundary must be valid and at or below the current build version.

# Linux build steps

The pipeline's `Build Go binaries` step runs `make -f packer.mk -j4 build-tools`
to install the latest supported Microsoft Go toolchain, generate the prefetch
script, and build the target-architecture binaries. The following VHD step runs
in the same job and reuses those files. For local builds, run `build-tools` before
`run-packer` or `run-imagecustomizer`.

# Opt-in ACL 4.0 sources

The shared ACL source template defaults to `MAJOR_VERSION: '3.0'`; all existing
jobs keep their current definitions and pins. A future regular Gen2 ACL build
can explicitly include `.pipelines/templates/.acl-base-image-vars.yaml` with
`MAJOR_VERSION: '4.0'`, `ACL_BASE_IMAGE_SOURCE: acg`, and `VARIANT: amd64` or
`arm64`. This is source selection only, not AKS's 4.0 provisioning, SKU, job
matrix or E2E onboarding. FIPS, CVM and other variant mappings come later.
The images must be signed before this signed-source build path is used.

Control Tower hands off to ACL's pipeline, which writes to the gallery. Control
Tower's dedicated worker uses a separate app per deployment, federated only to that
deployment's service account. Building delivers the ACL 4.0 image name.
These and the production definitions below are decisions; deployment and consumer
access still require verification.

| Input | Value | Source and verification |
|---|---|---|
| Gallery | `ae6ab47f-1fc9-4b67-8f82-4636119119c9-ACL` | Current ACL source template; ACL infrastructure owners verify deployment and access. |
| Definitions | `acl-4.0-amd64`, `acl-4.0-arm64` | Decided production names, following `acl-3.0-{amd64,arm64}`; not evidence the definitions or images exist yet. |
| Regions | `westus2 centralus eastus westus westus3 westeurope` | ACL 3.0 production replica set; AKS owners confirm final pool regions. |
| Policy | Explicit `4.0.YYYYMMDDNN` version pinned in a PR for both architectures | Pass the same `SIG_SOURCE_IMAGE_VERSION_OVERRIDE` to both jobs, as for 3.0; no automatic discovery or new rollback behavior. |
| Consumer access | Existing `VHD_ARM_SERVICE_CONNECTION`, `SUBSCRIPTION_ID` or active Azure account, and `acl` sharing | Existing shared builder/settings code. Concrete consumer IDs are not checked in; AKS owners confirm each environment and ACL infrastructure owners confirm sharing. |

Both definitions use Control Tower's release version `4.0.YYYYMMDDNN` unchanged.
Pin the same version in a PR for both architecture jobs. Each existing source-template
call passes the approved release explicitly, for example:

```yaml
MAJOR_VERSION: '4.0'
SIG_SOURCE_IMAGE_VERSION_OVERRIDE: '4.0.2026120801'
```

Empty, `latest`, malformed or missing pins fail without discovering a replacement.
Each build reads that exact version on both definitions in its final region;
missing/mismatched responses and API failures stop the build without fallback.
No listing or visibility-based selection occurs.
The source template records the pin before checkout; `.builder-release-template.yaml`
resolves it afterward. The same pin and definition are revalidated immediately
before Packer starts, and publishing metadata records the definition/version.
Final regions follow the settings script, including production's `eastus`
override. Pools/VNets, replication and cross-tenant access still require approved
live validation. ACL 3.0 defaults/pins are unchanged. No new 4.0 rollback is
implemented; later rollback follows whatever the 3.0 rollback work settles.

# Ubuntu BCC build

Ubuntu BCC remains pinned to v0.29.0, fetched with a shallow tag clone, and built
with at most eight parallel make jobs. Check build-VM peak memory before raising
this limit, since BCC installation overlaps container-image caching.

# MGLRU default

Ubuntu, Mariner/Azure Linux (including OSGuard), and Azure Container Linux (ACL)
images install `/etc/tmpfiles.d/aks-mglru.conf` to disable Multi-Gen LRU at each boot.
`systemd-tmpfiles-setup.service` applies the rule during system initialization,
before kubelet starts. The boot-only `w!` rule writes `0` to
`/sys/kernel/mm/lru_gen/enabled` if it exists; kernels without MGLRU are skipped.
Installation is gated by OS family, not OS or build-kernel version. The rule is
retained even when the build kernel lacks MGLRU, since the image may boot a
different supported kernel later. On the current Ubuntu 20.04/22.04 and
Mariner/Azure Linux 2 kernels without MGLRU, it is a no-op; if a later kernel
introduces the interface, the same rule disables it at boot.

This preserves traditional reclaim behavior in response to the kubelet
memory-accounting regression reported in
[kubernetes/kubernetes#127844](https://github.com/kubernetes/kubernetes/issues/127844).
It is an image default, not a new Custom Node Configuration API.
Flatcar images remain excluded. ACL AMD64 and ARM64 Packer templates upload the
same rule; the generated ACL CVM template inherits it from the AMD64 template.
ACL stores the rule under writable `/etc`, without modifying immutable `/usr`.
The rule works independently of script-based/ANC provisioning and PIS base-prep markers.
Existing nodes need a node-image upgrade to receive it; changing CSE alone does
not retrofit the rule onto an older VHD.

The Linux VHD content test checks both the installed rule and the effective
disabled state after boot (without applying the rule in the test). Roll out new
images through the normal canary stages and validate memory-sensitive workloads,
reclaim CPU, latency, memory pressure, and evictions before broad deployment.

# Azure Linux networkd recovery

Azure Linux 3.0 images (AMD64, ARM64, and CVM; excluding OSGuard) enable
`aks-networkd-recovery.timer`. Every five minutes it queries eth0's networkd
`AdministrativeState` over D-Bus. If the state is `failed`, it immediately requests
`networkctl reconfigure` for that interface only. Detection takes up to roughly
five minutes; existing routes can continue working while networkd is failed, so
route presence is not used as a health check.

This mitigates the failed-interface recovery issue described in
[systemd/systemd#29246](https://github.com/systemd/systemd/issues/29246) until
the complete backport in
[microsoft/azurelinux#19686](https://github.com/microsoft/azurelinux/pull/19686)
is delivered. It is not a general connectivity repair mechanism.

The oneshot service waits for `provision.complete`, so it does not run during VHD
building or unfinished PIS base preparation. It can run after a bake completes;
image generalization removes the marker before capture. It is enabled but not
started on the build VM.
The check is stateless: a persistently failed interface is retried every five
minutes without an hourly cap. Each D-Bus query is bounded to five seconds and
each reconfiguration request to twenty seconds. Query errors and recovery
requests are journaled; query errors never trigger recovery. Non-failed states
are left alone. Missing interfaces, query errors, unexpected states, and failed
or timed-out reconfiguration requests are logged but exit successfully so this
best-effort check does not leave the systemd unit failed. The next timer tick
checks again. Request acceptance is not proof of connectivity recovery.

Inspect with `journalctl -u aks-networkd-recovery.service` and
`systemctl list-timers aks-networkd-recovery.timer`. Disable the mitigation with
`systemctl disable --now aks-networkd-recovery.timer` (an already-running oneshot
may finish). Reconfiguration can briefly disrupt connectivity; validate live
link-flap recovery on a canary before broad rollout. Existing nodes need a
node-image upgrade. OSGuard, Ubuntu, Mariner 2.0, and ACL are unchanged.

# Linux CSE configuration modules

`parts/linux/cloud-init/artifacts/cse_config.sh` is installed as
`/opt/azure/containers/provision_configs.sh`. Its modules use the same runtime naming:

- `cse_config_gpu.sh` -> `provision_configs_gpu.sh` (NVIDIA and AMD)
- `cse_config_localdns.sh` -> `provision_configs_localdns.sh`
- `cse_config_kubelet.sh` -> `provision_configs_kubelet.sh`
- `cse_config_network.sh` -> `provision_configs_network.sh`
- `cse_config_chrony.sh` -> `provision_configs_chrony.sh`

`cse_cmd.sh` and the ANC parser provide their paths through
`CSE_CONFIG_GPU_FILEPATH`, `CSE_CONFIG_LOCALDNS_FILEPATH`,
`CSE_CONFIG_KUBELET_FILEPATH`, `CSE_CONFIG_NETWORK_FILEPATH`, and
`CSE_CONFIG_CHRONY_FILEPATH`; the parent sources each explicitly.
If a variable is unset or empty, its path defaults to the corresponding sibling
of the sourced parent (`provision_configs_*.sh` on-node, `cse_config_*.sh` in the
source tree). Explicit paths take precedence.

Always package all modules, including images without GPU or LocalDNS enabled, with
the same `0744` permissions as the parent. Each Linux Packer JSON template that
copies the parent must upload the modules to `/home/packer/`; `copyPackerFiles`
in `packer_source.sh` installs them in `/opt/azure/containers/`. OSGuard's
`imagecustomizer/azlosguard/azlosguard.yml` installs them directly.

Traditional CustomData delivers the same files through
`parts/linux/cloud-init/nodecustomdata.yml` and `pkg/agent`'s source constants,
variables and template functions. Flatcar and ACL reuse those entries through
the Ignition archive conversion. Scriptless CustomData relies on the baked files
unless a hotfix explicitly selects an override.

Rendered shell payloads are minified with the `mvdan.cc/sh/v3/syntax` Bash parser
before gzip and base64 encoding. Trailing `#HELPERSEOF` and `#EOF` delivery markers
are preserved. VHD source scripts and non-shell payloads are not minified.

The Go unit-test workflow uploads `cse-minification-diffs` for review. To generate
the same artifacts locally, run from the repository root with an absolute output
directory:

```bash
CSE_SCRIPT_DIFF_DIR="$(mktemp -d)" \
  go test ./pkg/agent -run '^TestCSEScriptMinificationArtifacts$' -count=1 -v
```

Each OS/cloud fixture contains `before/` (after comment stripping and template
rendering), `after/` (decoded production payload scripts), and `diff/` (unmodified
Git diffs). The baseline is not reformatted with the minifier. These synthetic
fixtures cover six OS variants, public/custom cloud, and LocalDNS enabled; all
discovered scripts are exported, including ones not delivered by that fixture's
OS/cloud. The test checks Bash syntax without executing provisioning scripts.
Artifact inspection is not proof of semantic equivalence or dependency safety.

When adding a module, also register its source-to-variable mapping in
`hotfix/hotfix_generate.py`. The current keys are `provisionConfigsGPU`,
`provisionConfigsLocalDNS`, `provisionConfigsKubelet`, `provisionConfigsNetwork`,
and `provisionConfigsChrony`. Each module can be
hotfixed independently; delivering this split to an older VHD requires the
updated parent and all new modules together. Keep the immutable VHD baseline so
subsequent hotfix payloads remain cumulative.
