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

# ACL base image versions

ACL pipelines default both architecture versions to `latest` in
[acl-image-versions.yaml](../../.pipelines/templates/acl-image-versions.yaml).
For new builds, each job resolves its highest numeric production ACG version
published before pipeline start and available in the final build region, including
the CVM override and production's `eastus` override. The concrete version is reused
for build retries and publishing metadata.
Lookup failures or no available version fail the job without falling back to an old pin.

This follows publishing as-is, without filtering tags or `excludeFromLatest`.
Official rebuilds reuse the image definition's recorded version from
`vhdbuilder/publisher_base_image_version.json` when present. Explicit versions
bypass both restoration and resolution. Restore a numeric architecture pin or
revert this change to roll back; deleting or hiding a version is not a rollback
mechanism here.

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

# WALinuxAgent HostGAPlugin preference

Ubuntu and Mariner/Azure Linux images built with `copyPackerFiles` install
`/opt/azure/containers/aks-waagent-prefer-hostgaplugin.py` and run it as an
`ExecStartPre=-` drop-in of `walinuxagent.service` (Ubuntu) and `waagent.service`
(elsewhere). The hook exits immediately unless custom data enables
`PREFER_HOSTGAPLUGIN`: either the `/opt/azure/containers/prefer_hostgaplugin` marker
(traditional custom data) or the `PREFER_HOSTGAPLUGIN=true` line in
`enabled_features.sh` (scriptless). AKS RP sets it for network isolated clusters,
where direct downloads from storage are blocked.

When enabled, the hook changes the initial `HostPluginProtocol.is_default_channel`
from `False` to `True` in the installed agent and in the pinned agent egg under
`/var/lib/waagent`. WALinuxAgent then downloads the artifacts profile, manifests,
and extension packages through HostGAPlugin (168.63.129.16:32526) first, instead of
waiting for each agent process's direct download to fail. Each file is replaced
atomically, and failures are logged without blocking the agent start. This is a
temporary workaround that depends on a private agent field. Replace it with a
native option once supported by the shipped agent versions; see
[WALinuxAgent #3317](https://github.com/Azure/WALinuxAgent/issues/3317).
Host-first still allows fallback to direct storage. Confirm support for this
workaround with the WALinuxAgent owners before rollout.

ACL and OSGuard do not ship the hook. Their agents live under immutable `/usr`
and neither image has a pinned egg. The VHD content test checks that the patch
pattern still matches every agent copy baked into the image, so a WALinuxAgent bump
that renames the field fails the test instead of silently disabling the hook.
Turning the RP toggle off only affects new nodes; existing nodes keep their patched
agent until they are reimaged. Before PIS capture, `generalize --keep-agent`
clears both opt-in signals without rewriting the live handler's egg. On the
clone, `ExecStartPre` applies the clone's own preference before the agent starts,
reverting only AKS-tagged patches when the clone has not opted in.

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
