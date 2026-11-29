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

# Signed Windows PowerShell scripts

Signing pipeline YAML lives in the `aks-rp` repository under `.pipelines/agentbaker`.
Production signing uses pipeline 491013 (`powershell-script-signing.yaml`,
OneBranch Official). Test signing uses pipeline 491023
(`powershell-script-signing-test.yaml`, OneBranch NonOfficial). Both entry points
use `templates/.powershell-script-signing-stages.yaml` with the same
`external_distribution` profile, signing inputs, and artifact layout.

For manual runs, both signing pipelines expose an `agentbakerBranch` parameter
that defaults to `main`. Enter the branch name without `refs/heads/`, for example
`dev` or `windows/vYYYYMMDD`. Automated VHD builds still pin the repository
resource to the parent build's exact branch and commit.

The PR build entry point always uses test signing, even on release branches.
The release entry point has a `SIG_FOR_PRODUCTION` boolean parameter, defaulting
to `False`. Set it to `True` to request production signing for non-PR, non-dry-run builds
on `windows/vYYYYMMDD` branches and TME release candidates with publishing info
enabled. Test mode (`SIG_FOR_PRODUCTION=False`) forces a dry run so the VHD build
cannot subsequently promote a test-signed image to production. Other runs use
test signing. The Windows build queues the selected
PowerShell signing pipeline using the Pipelines Runs API. Its `agentbaker`
repository resource is pinned to the parent build's AgentBaker branch and commit;
the signing pipeline's own `aks-rp` YAML uses its definition's default branch.
The parent rejects a successful signing run if its AgentBaker resource commit
does not match the requested commit.
Each VHD build downloads the CSE ZIP and signed Packer scripts directly from that
signing run. Before invoking Packer, `windows_build_vhd.sh` replaces the non-test
PowerShell scripts under `vhdbuilder/packer/windows` with their signed copies.
Missing or empty copies fail the build; unsigned checkout files are not a fallback.
All PowerShell provisioners use `binary: true` so Packer preserves signed bytes
without converting CRLF line endings to LF during upload.
For local builds, set `WINDOWS_SIGNED_POWERSHELL_SCRIPTS_DIR` to the downloaded
artifact's `signed-powershell-scripts` directory, which preserves repository paths.

Runtime CSE `.ps1` scripts and `.psm1` modules are signed before ZIP creation and
also published individually under `signed-powershell-scripts` in the artifact.

Packer uploads the signed `expand-volume.ps1` to `C:\k`. VHD configuration copies
it unchanged into `C:\aks-tools` for the startup task, preserving its signature
instead of generating an unsigned script. Package-provided WCN scripts are unchanged.
Classify pipeline 491013 as Production and pipeline 491023 as Non-Production in
Product Catalog. Restrict production pipeline queue/edit permissions and authorize
only the intended production branches in OneBranch; YAML routing is not an
authorization boundary.

After OneBranch publishes `windows-cse-package`, the production signing pipeline
runs a dependent validation job. It downloads that artifact from the current run
and uses `aks-rp/.pipelines/agentbaker/tests/windows-powershell-artifact-test.ps1`
to validate every `.ps1` and
`.psm1` in both `signed-powershell-scripts` and the extracted CSE ZIP. Missing
files or script/module payloads, extraction errors, and any Authenticode status
other than `Valid` fail the signing run, so the parent VHD build cannot consume it.
The test signing pipeline does not run this validation. The VHD cache test no
longer checks PowerShell signatures; its executable-signature checks are unchanged.

## Moving the ADO signing definitions to aks-rp

Publishing the YAML does not change an existing ADO definition's repository.
Coordinate this cutover with the AgentBaker caller changes; pause and drain Windows VHD
builds during the transition so old callers do not queue AgentBaker commits
as revisions of `aks-rp`.

1. Publish the new `.pipelines/agentbaker` signing files and validator in `aks-rp`
   on the branch intended for these definitions, normally `master` after merge.
2. Reconfigure the existing definitions in `msazure/CloudNativeCompute` to use
   the Azure Repos Git repository `aks-rp`, keeping their definition IDs:
   production 491013 uses `.pipelines/agentbaker/powershell-script-signing.yaml`;
   test 491023 uses `.pipelines/agentbaker/powershell-script-signing-test.yaml`.
   Set their default branch to the branch containing the new YAML, not an
   AgentBaker branch. If new definitions are necessary, update the IDs in
   `Get-WindowsSigningPipelineId` and its tests together.
3. Authorize both definitions to use the existing `github.com_Azure (5)` GitHub
   service connection (`636beecb-0e71-4756-951a-536b4ef58f19`) for `Azure/AgentBaker`.
   Keep production queue/edit and branch authorization restricted. Confirm the
   definitions' Product Catalog classifications; repository migration alone is
   not proof of production classification.
   Review authorization for the external AgentBaker resource as well: the
   pipeline's `aks-rp` YAML branch is no longer the branch of the scripts being signed.
4. Publish the AgentBaker caller changes and removal of the old signing YAMLs.
   Validate a test run and an authorized production run, including the exact
   AgentBaker resource commit and artifact downloads, before resuming VHD builds.

For a standalone run, select the AgentBaker repository resource version in ADO's
Run pipeline resource picker. Automated VHD builds supply both `refName` and
`version` explicitly and do not fall back to the current AgentBaker branch tip.

## OneBranch public test certificate

`test/TestAzureEngBuildCodeSign.cer` contains only the public, DER-encoded
OneBranch test certificate. It is self-signed, so there are no intermediates.
It was exported from the authenticated Azure DevOps package for
`onebranch.pipeline.signing` version `1.0.141360`, not from a script being tested.

| Property | Value |
| --- | --- |
| Subject and issuer | `CN=TestAzureEngBuildCodeSign` |
| Expires (UTC) | `2030-07-17 00:04:09` |
| SHA-1 thumbprint | `E8BBB9E04C7DD3682DC75960C247FAF310C94465` |
| SHA-256 of the `.cer` file | `9d3f269b10584be3d9730504ae3b6b144b4c42bf2fe7a9ef1a29c62cb0ce43a2` |

The certificate is retained for local investigation of test-signed artifacts;
neither signing pipeline nor the VHD cache test installs it. Do not install test
trust in production validation or in the built VHD. Production artifact validation
uses the production signing certificate chain, not this certificate.

### Replacing the certificate

Replace it when OneBranch rotates its test certificate or before it expires.

1. Check the [OneBranch test-signing documentation](https://aka.ms/OneBranch/TestSign)
   and identify the signing task version used by the non-production signing run.
2. Download that version's task ZIP from your organization's authenticated
   Azure DevOps task API using the relative path:
   `/_apis/distributedtask/tasks/c28c17b6-a490-448b-8354-01a8ec5210af/<version>?api-version=7.1-preview.1`.
   Obtain the organization endpoint and access instructions from internal
   OneBranch documentation.
   Replace `<version>` with the exact version, for example `1.0.141360`.
   For API authentication, Azure CLI can acquire a bearer token for resource
   `499b84ac-1321-427f-aa17-267ca6975798`; do not print or commit the token.
3. Extract the ZIP into a temporary directory. The current package contains
   `tools/TestAzureEngBuildCodeSign.pfx`; its test password is the
   `process.env.TestSignPwd` string in `sign_runner.js`. Read the value without
   executing the bundled JavaScript. If the package layout or certificate chain
   changes, consult OneBranch rather than trusting a certificate from the payload.
4. On Windows, export only the public certificate. Adjust the PFX path below and
   enter the package's password at the prompt. `EphemeralKeySet` keeps the private
   key out of persistent key storage; this does not install certificate trust.

   ```powershell
   $pfxPath = 'C:\temp\onebranch-signing-task\tools\TestAzureEngBuildCodeSign.pfx'
   $password = Read-Host 'TestSignPwd from the downloaded task' -AsSecureString
   $certificate = $null
   try {
       $certificate = [System.Security.Cryptography.X509Certificates.X509Certificate2]::new(
           $pfxPath, $password,
           [System.Security.Cryptography.X509Certificates.X509KeyStorageFlags]::EphemeralKeySet)
       $certificate | Format-List Subject, Issuer, Thumbprint, NotBefore, NotAfter
       Export-Certificate -Cert $certificate -Type CERT -ErrorAction Stop `
           -FilePath 'C:\temp\TestAzureEngBuildCodeSign.replacement.cer'
       Get-FileHash 'C:\temp\TestAzureEngBuildCodeSign.replacement.cer' -Algorithm SHA256
   }
   finally {
       if ($null -ne $certificate) { $certificate.Dispose() }
       $password.Dispose()
   }
   ```

5. Verify the replacement's identity, code-signing usage, validity period, and
   chain against the official task package and current OneBranch guidance.
   Replace `test/TestAzureEngBuildCodeSign.cer` and update the version, identity,
   expiry, and hashes above in the same reviewed commit. Verify signatures on
   files from that signing task using an isolated validation VM before rollout.
6. Delete the temporary task ZIP, extracted PFX, and other extraction files.
   Never commit a PFX, private key, or password, and never automatically trust a
   signer certificate extracted from a script under test.

# Linux build steps

The pipeline's `Build Go binaries` step runs `make -f packer.mk -j4 build-tools`
to install the latest supported Microsoft Go toolchain, generate the prefetch
script, and build the target-architecture binaries. The following VHD step runs
in the same job and reuses those files. For local builds, run `build-tools` before
`run-packer` or `run-imagecustomizer`.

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
