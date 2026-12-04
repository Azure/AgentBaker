# AKS Node Controller

## Overview

AKS Node Controller is a go binary that is responsible for bootstrapping AKS nodes. The controller expects a predefined contract from the client of type [`aksnodeconfigv1.Configuration`](pkg/gen/aksnodeconfig/v1).

AKS Node Controller relies on two Azure mechanisms for injecting the necessary bootstrap data during provisioning: [`Custom Script Extension (CSE)`](https://learn.microsoft.com/en-us/azure/virtual-machines/extensions/custom-script-linux) and [`Custom Data`](https://learn.microsoft.com/en-us/azure/virtual-machines/custom-data}). The bootstrapper should use `GetNodeBootstrapping` which returns the corresponding `CustomData` and `CSE` based on the given `AKSNodeConfig`. For guidance on populating the config, please refer to this [doc](https://github.com/Azure/AgentBaker/tree/master/aks-node-controller/proto).

### Repository hotfix acquisition telemetry

ANC keeps its local `slog` logs and adds guest-agent events through the existing
Custom Script Extension events directory and WALA upload infrastructure. No new
uploader or Azure Monitor Agent is required. Task names use the prefix
`AKS.AKSNodeController.`:

| Task suffix | Meaning |
| --- | --- |
| `RepositoryDownloadRetry` | A second attempt starts for the actual repository file, with the previous attempt's error and elapsed time. |
| `RepositoryDownloadFallback` | Fast-path acquisition failed; package-manager fallback starts. `reason` is `integrity` or `unavailable`, not a claim of tampering or a network root cause. |
| `RepositoryDownloadOutcome` | One final outcome after staging: `success` or `failed`, via `fastpath` or `packageManager` (apt/dnf/tdnf). Version-gated skips do not emit acquisition events. |

Messages contain a JSON object followed by the existing EventLogger timing suffix.
Fields include `target`, `file` (raw download URL, distinguishing packages from
InRelease/Packages/RPM metadata), `attempt` (the attempt starting), `maxAttempts`,
`error`, `route`, `outcome`, `reason`, and `durationMs` where applicable. Retry duration
covers the preceding attempt; fallback duration covers the failed fast path; final
duration covers the entire acquisition including fallback and staging. Messages stay
below 3 KiB including timing; strings may be truncated. The `file` field retains the
raw URL without path extraction or redaction. Error diagnostics retain URLs, with
query strings and fragments redacted before guest-agent emission.

Unit tests validate local event files only. End-to-end guest-agent/Kusto ingestion has
not yet been validated and requires a rebuilt VHD containing this ANC binary.

## Usage

### Experimental custom node settings

RP's public `experimentalSettings` maps are converted to explicit internal fields
in `KubeletConfigFileConfig`, `SysctlConfig`, and `ContainerdConfig`, not passed to
ANC as maps or JSON fragments. RP owns allowlisting, string-to-type conversion, explicit typed-alias
conflict checks, and the complete effective configuration for both direct and NBC
builders. RP must enable kubelet configuration-file mode and remove competing
command-line flags, which otherwise override file values.

RP must reject values that cannot fit the destination proto type: integer parse
errors, fractional integers, integer overflow, and invalid boolean text. It must
not truncate, substitute zero, or drop failed conversions. String fields stay
strings; using a string proto does not require duration, enum, or sysctl-vector
validation. Optional scalars preserve explicit zero/false versus omission.
Omitted fields retain baseline behavior, including the existing sysctl
port-reservation handling. The swap policy does not provision host swap.

ANC does not add range, enum, dependency, capacity, or runtime-compatibility
validation for these experimental settings. Kubelet/kernel application failures
remain failures. Existing containerd timeout validation remains unchanged.
String-valued sysctls reject CR/LF to prevent additional directives.
RP preserves public strings for GET and implements omission,
replacement, reset, eligibility, and rollout semantics.
RP must gate each setting on an image containing an ANC version that supports
its proto fields. Older ANC binaries discard unknown fields and can provision
successfully without applying them; unsupported fields are not reliably rejected.

### CustomData-only cloud-config-archive delivery

With `CustomDataOnlyProvisioning` enabled, Ubuntu CustomData uses
`#cloud-config-archive`: a `text/cloud-boothook` Bash script followed by a
`text/cloud-config` part with `datasource.Azure.experimental_skip_ready_report: true`.
The flag is read before provisioning by cloud-init datasource. The script
hands WALinuxAgent reporting to ANC and retains the provisioning-complete guard.

Use only Ubuntu 24.04/26.04 images carrying both the runtime override and its
schema fix. This PR does not change cloud-init packages or image builds. Stock
cloud-init and the old boothook-marker patch are insufficient. Non-CustomData-only
MIME delivery and AgentBaker's oversized CSE fallback are unchanged.

### Phase 3 through AgentBaker

Set `NodeBootstrappingConfiguration.EnableScriptlessAKSNodeConfig = true` and supply
the serialized AKSNodeConfig in `AKSNodeConfigJSON` when calling `GetNodeBootstrapping`.
This opt-in mode takes precedence over `EnableScriptlessNBCCSECmd` and
`EnableScriptlessCSECmd`: AgentBaker never renders or delivers `nbc-cmd.sh`.
The launcher receives only the config file and invokes ANC with `--provision-config`,
without NBC execution or Phase 2.5 comparison.

AgentBaker rejects empty, whitespace-only, malformed, or non-object JSON before
generating artifacts. The caller remains responsible for the AKSNodeConfig schema
and supported version; the serialized input is passed through unchanged.
Windows and `PreProvisionOnly` are not supported in this mode.

Existing boothook and Ignition delivery, supporting files, and CSE `provision-wait`
are retained. `ScriptlessCSEProvisionMode` selects CSE delivery instead of embedding
the provisioning config in CustomData; the automatic size fallback uses the same
config-only payload. Leaving the new flag false preserves legacy, Phase 2, and
Phase 2.5 behavior.

### Azure cloud initialization

The VHD launcher calls `init-cloud` before acquiring a hotfix, so custom and
sovereign clouds can reach RepoDepot. ANC uses the NBC command when present,
otherwise AKSNodeConfig, and records successful initialization with an empty
`/run/aks/init-aks-cloud.done` marker so provisioning does not run
`init-aks-cloud.sh` again. Older NBC commands that do not support this marker
retain the previous hotfix ordering. On failure, no marker is written, the
launcher skips acquisition, and provisioning runs `init-aks-cloud.sh` as before.

With NBC, `init-cloud` runs `init-aks-cloud.sh`. With AKSNodeConfig alone, it runs
the native initialization below instead. Either way, early initialization runs the
VHD binary before hotfix acquisition, so it is not hotfixable: fixes require
rebuilding the VHD, and a hotfix does not rerun initialization after it succeeded.
Detecting hotfixes that change initialization, and safely rerunning it after
acquisition, are left to follow-up changes.

#### Native Azure cloud initialization

When provisioning with `--provision-config` alone, `init-cloud` initializes Azure
cloud certificates and RepoDepot in Go and does not execute `init-aks-cloud.sh`.
NBC takes precedence when `--nbc-cmd` is supplied, so Phase 2, Phase 2.5, and
traditional CSE retain their existing shell initialization. The shell artifact is
still delivered for those paths, older VHDs, and the fallback above; this change
does not remove it from AgentBaker CustomData. As in the shell, certificates are
installed first, then repositories are configured, then certificate refresh is
scheduled. Legacy Mariner is not supported by this native path.

Regions starting with `ussec` or `usnat` use the legacy certificate endpoint.
Other regions check WireServer's root-certificate opt-in before downloading root
and intermediate certificates. Certificate handling retains the shell behavior:
only a JSON boolean `true` enables opt-in; malformed or non-true opt-in responses
skip installation, while failed or empty opt-in requests stop initialization.
Individual operation-certificate download failures are logged and skipped; the
remaining `.crt` files are installed. Missing operation lists and an absence of
installable certificates fail the opted-in path. Legacy certificate retrieval
errors still fail, but legacy trust-store installation errors are logged without
blocking repository initialization or refresh scheduling.

WireServer helpers retrieve legacy certificate packages and RCV1P root/intermediate
operation groups. Requests preserve the shell's `comp=acmspackage&type=...&ext=...`
parameter order and raw values without additional URL escaping. WireServer's
special-character decoding contract is not verified. Request/retry bounds, flat
download caching, and per-certificate download skipping are preserved.

RCV1P manifests are decoded as JSON from `OperationsInfo[].ResouceFileName`;
the field's misspelling is part of the protocol. JSON whitespace does not affect
parsing, and same-named fields at other levels are ignored. Invalid JSON or an
incompatible `OperationsInfo` structure returns an error rather than falling back
to text matching.

HTTP 2xx responses must also be read without errors. Detectable transfer
truncation, such as a body shorter than `Content-Length`, is retried rather than
returning partial certificate bytes, unlike the shell's status-only success
check. This is not certificate-content validation: a close-delimited response
without a length or chunk-framing error can still contain incomplete content.

Downloaded payloads are passed to the system trust-store tools without additional
PEM/X.509 validation. Refresh clears all files, including hidden files, in the flat
certificate staging directory, not existing certificates in the system trust store. Raw certificate
responses are never logged; `AKS_CLOUD_LOG_CERTIFICATES=true` enables diagnostics
containing re-encoded public certificates only. Diagnostic parsing errors do not
block installation.

Eligible nodes require a nonempty region and register a daily 19:00 certificate
refresh using the running ANC binary, which is the VHD binary because
initialization runs before hotfix acquisition. Ubuntu and Azure Linux use cron;
Flatcar and Azure Container Linux use the existing
`azure-ca-refresh.service` and timer. Existing shell refresh entries are replaced,
and a later `init-aks-cloud.sh` fallback likewise replaces the native entry, so
only one refresh job remains.
As in the shell, an unreadable crontab is treated as empty. Unexpected read errors
and cron installation failures are logged without stopping initialization;
context cancellation and systemd refresh failures still stop initialization.
The refresh command takes the location explicitly and does not configure
repositories or reinstall its schedule:

```sh
/opt/azure/containers/aks-node-controller refresh-cloud-certificates --location westus2
```

RepoDepot initialization is independent of certificate opt-in and runs only when
a repository endpoint is configured. Ubuntu sources, Microsoft keyrings, and
Azure Linux repositories retain their existing roles;
immutable Flatcar/ACL images do not configure package repositories. Cache refreshes
retry up to ten times and report exhausted failures in logs and repository events
without blocking provisioning, matching the shell's best-effort handling. The
cache operation still reports failure; repository configuration errors and
context cancellation still stop initialization. Native initialization honors
the configured CSE timeout, with 30-second HTTP requests and two-minute command
timeouts. Like the shell, package-cache refreshes (`apt-get update`,
`dnf makecache`) are bounded only by that initialization deadline, so a slow
refresh is not killed and restarted on every attempt. Periodic certificate
refresh has a 15-minute budget.

Cloud commands run in their own process groups with a two-minute timeout
(except package-cache refreshes, as above), or the caller's earlier
cancellation. Cancellation kills the entire group. A
five-second `WaitDelay` bounds output draining after cancellation or command
exit, including when a descendant leaves the group but retains an output pipe.

Native initialization and periodic refresh emit guest-agent events through
`EventLogger` using `CloudInitialization`, `CloudRepositoryInitialization`, and
`CloudCertificateRefresh` task suffixes, alongside the existing ANC logs.

##### Real-VM validation

The [native cloud-initialization E2E gate](../e2e/README.md#native-cloud-initialization-integration-gate)
runs on Ubuntu 22.04 and Azure Linux 3, with the PR-built ANC installed as both
the VHD binary that runs `init-cloud` and the provisioning hotfix, and actual
provisioning through Node Ready. The temporary-root/mock-command tests in this
module remain unit/component coverage, not VM acceptance. The production
WireServer default is unchanged and VM provisioning uses the real Azure endpoint.

### Validating and normalizing AKSNodeConfig

Before serializing a typed config, producers such as RP should call:

```go
if err := nodeconfigutils.Validate(config); err != nil {
    return err
}
payload, err := nodeconfigutils.MarshalConfigurationV1(config)
```

`Validate` checks required fields, then updates the config in place; it is
idempotent. It validates the
contract version, transparent-huge-page values, and (when kubelet settings are
present) Kubernetes version and command-line feature-gate syntax. It removes
obsolete kubelet flags, normalizes version-dependent feature gates and serving
certificate rotation, selects the reserved cgroup slices, and removes
`streamingConnectionIdleTimeout` for Kubernetes 1.34+. Both command-line and
config-file settings are handled, with command-line enforcement taking precedence.
This is provisioning-settings validation, not exhaustive validation of every
AKSNodeConfig field.

ANC invokes `Validate` after decoding `--provision-config` and before
rendering. Invalid serialized input is rejected; unknown protobuf fields remain
allowed for forward compatibility. NBC execution is unchanged. Phase 2.5 still
executes NBC and compares against the normalized AKSNodeConfig path.
The root AgentBaker module does not depend on ANC.

Phase 2.5 accepts comparison differences for `GPU_IMAGE_SHA`, `SUBNET`
(`SubnetName`), `ROUTE_TABLE` (`RouteTableName`), and `VM_TYPE`, including variables present
only in NBC. This suppresses comparison diffs; it does not correct source values
or change rendering. Variables present only in provision-config are still reported.

### Direct config delivery

Here is an example of how to retrieve node bootstrapping parameters and use the returned `CSE` and `CustomData` for creating a Virtual Machine Scale Set (VMSS) instance via the CRP API.

```go
config := &aksnodeconfigv1.Configuration{
    Version: "v1",
    // fill in the rest of the fields
}
customData, err := nodeconfigutils.CustomData(config)
if err != nil {
    return err
}

cse := nodeconfigutils.CSE

model := armcompute.VirtualMachineScaleSet{
    Properties: &armcompute.VirtualMachineScaleSetProperties{
        VirtualMachineProfile: &armcompute.VirtualMachineScaleSetVMProfile{
            OSProfile: &armcompute.VirtualMachineScaleSetOSProfile{
                CustomData: &customData,
            },
            ExtensionProfile: &armcompute.VirtualMachineScaleSetExtensionProfile{
                Extensions: []*armcompute.VirtualMachineScaleSetExtension{
                    {
                        Name: to.Ptr("vmssCSE"),
                        Properties: &armcompute.VirtualMachineScaleSetExtensionProperties{
                            Publisher:               to.Ptr("Microsoft.Azure.Extensions"),
                            Type:                    to.Ptr("CustomScript"),
                            TypeHandlerVersion:      to.Ptr("2.0"),
                            AutoUpgradeMinorVersion: to.Ptr(true),
                            Settings:                map[string]interface{}{},
                            ProtectedSettings: map[string]interface{}{
                                "commandToExecute": cse,
                            },
                        },
                    },
                },
            },
        },
    },
}
```

### Extracting Provision Status

The provision status can be extracted from the CSE response. CSE takes the stdout from the bootstrap scripts which contains information in the form [`datamodel.CSEStatus`](https://github.com/Azure/AgentBaker/blob/dev/pkg/agent/datamodel/types.go#L2189).

Here is an example response return by CSE:
```
[stdout]
{
    "ExitCode": "0",
    "Output": "+ [[ ubuntu != \\a\\z\\u\\r\\e\\l\\i\\n\\u\\x ]]\n++ date\n+ echo 'Recreating man-db auto-update flag file and kicking off man-db update process at Tue Nov 12 17:24:23 UTC 2024....endcustomscript\n+ exit 0",
    "Error": "",
    "ExecDuration": "18",
    "KernelStartTime": "Tue 2024-11-12 17:23:33 UTC",
    "CloudInitLocalStartTime": "Tue 2024-11-12 17:23:35 UTC",
    "CloudInitStartTime": "Tue 2024-11-12 17:23:39 UTC",
    "CloudFinalStartTime": "Tue 2024-11-12 17:24:05 UTC",
    "NetworkdStartTime": "Tue 2024-11-12 17:23:37 UTC",
    "CSEStartTime": "Tue Nov 12 17:24:06 UTC 2024",
    "GuestAgentStartTime": "Tue 2024-11-12 17:23:53 UTC",
    "SystemdSummary": "",
    "BootDatapoints": {
        "KernelStartTime": "Tue 2024-11-12 17:23:33 UTC",
        "CSEStartTime": "Tue Nov 12 17:24:06 UTC 2024",
        "GuestAgentStartTime": "Tue 2024-11-12 17:23:53 UTC",
        "KubeletStartTime": "Tue 2024-11-12 17:24:20 UTC"
    }
}
[stderr]
```

### Provisioning Flow

Here is an indepth explanation of the provisioning flow. Upon first startup, CustomData is made available to the VM, after which cloud-init is able to process the content, in this case, writing the bootstrap config to disk. The binary is triggered by a systemd unit, [`aks-node-controller.service`](https://github.com/Azure/AgentBaker/blob/dev/parts/linux/cloud-init/artifacts/aks-node-controller.service) which is automatically run once cloud-init is complete. In this way, we are ensuring the bootstrapping config is present on the node and can proceeed to run the go binary to start the bootstrapping process.

Clients need to provide CSE and Custom Data. [nodeconfigutils](pkg/nodeconfigutils) module contains helpers for generating these values.

1. Custom Data: Contains base64 encoded bootstrap configuration of type [aksnodeconfigv1.Configuration](pkg/gen/aksnodeconfig/v1) in json format which is placed on the node through cloud-init write directive.

    Format:
    ```yaml
    #cloud-config
    write_files:
    - path: /opt/azure/containers/aks-node-controller-config.json
    permissions: "0755"
    owner: root
    content: !!binary |
    {{ encodedAKSNodeConfig }}`
    ```

2. CSE: Script used to poll bootstrap status and return exit status once complete.

   CSE script: `/opt/azure/containers/aks-node-controller provision-wait`


#### Provisioning flow diagram:

```mermaid
sequenceDiagram
    participant Client as Client
    participant AgentBaker as Versioned AgentBaker Services<br/>(Deprecated)
    participant ARM as Azure Resource Manager<br/>(ARM)
    participant VM as Virtual Machine<br/>(VM)

    Client -x AgentBaker: ~~Request artifacts for<br/> node provisioning~~ (deprecated)
    note over Client, AgentBaker: Scriptless no longer needs the 26+ absvc pods.<br/> Instead it uses one AgentBaker service that keeps<br/> providing the latest SIG images list (not shown).

    AgentBaker-->>Client: ~~Provide "CSE command<br/> & provisioning scripts"~~ (deprecated)

    Client->>ARM: Request to create VM<br/>with CustomData & CSE<br/>(using AgentBaker artifacts)
    ARM->>VM: Deploy config.json<br/>(CustomData)
    note over VM: cloud-init handles<br/>config.json deployment

    note over VM: cloud-boothook writes config.json early
    note over VM: cloud-boothook starts aks-node-controller.service<br/>once config is on disk
    VM->>VM: Run aks-node-controller<br/>(Go binary) in provision mode<br/>using config.json

    ARM->>VM: Initiate aks-node-controller (Go binary)<br/>in provision-wait mode via CSE

    loop Monitor provisioning status
        VM->>VM: Check /opt/azure/containers/provision.complete
    end

    VM-->>Client: Return CSE status with<br/>/var/log/azure/aks/provision.json content
```

Key components:

1. `aks-node-controller.service`: systemd unit that can be started directly by cloud-boothook as soon as the config file is written, while remaining enabled on the VHD as a fallback boot hook.
2. `aks-node-controller` go binary with two modes:

- **provision**: Parses the node configuration and starts the bootstrap sequence.
    - When `/var/lib/waagent/experimental_skip_ready_report` marks an active readiness handoff, ANC reports provisioning status directly in Go (`goal_state.go`), without a Python script. It writes Hyper-V KVP diagnostics and sends a GoalState health report to Azure wireserver: `Ready` on success, or `NotReady` with `ProvisioningFailed` on failure, including failures before the provisioning command starts. HTTP reporting uses three attempts with five-second retry delays and 30-second request timeouts, without a proxy. KVP and HTTP reporting errors are logged without replacing the original provisioning result, and dry runs do not send reports.
    - Failure descriptions include the structured CSE JSON emitted by the current command, including `Output` and boot-timing fields. If no matching CSE JSON was emitted, ANC reports its captured `ExitCode`, `Error`, and `Output` instead. WireServer descriptions are limited to 4,096 bytes after XML escaping: oversized output retains its tail and sets `OutputTruncated`; oversized metadata also sets `DetailsTruncated` and falls back to the core result fields. The complete captured output remains in ANC's local logs. Hyper-V KVP diagnostics retain their existing smaller limits.
    - The controller performs a tolerant (forward‑compatible) parse of `aksnodeconfigv1.Configuration`: unknown fields, additional enum values, or future‑version knobs are ignored (and may be logged) so that a newer control‑plane can talk to an older VHD image.
    - If the config cannot be safely interpreted (e.g. unsupported `Version`, malformed required field, or incompatible schema change), the controller fails fast. It writes the sentinel file `provision.complete` early so the `provision-wait` process stops polling and can surface an error instead of hanging indefinitely.
    - In a fail‑fast path the normal bootstrap scripts never run, therefore `provision.json` (which would contain the serialized `CSEStatus`) is never created. A typical error looks like:
        ```
        failed to read provision.json: open /var/log/azure/aks/provision.json: no such file or directory. One reason could be that AKSNodeConfig is not properly set.
        ```
        This indicates the controller exited before emitting `provision.json`. Most commonly the rendered AKSNodeConfig was missing, had the wrong `Version` (expected `v1`), or was written to the wrong path (`/opt/azure/containers/aks-node-controller-config.json`). Fix the config generation, redeploy, and the bootstrap scripts will then populate `provision.json`.
- **provision-wait**: waits for `provision.complete` to be present and reads `provision.json` which contains the provision output of type `CSEStatus` and is returned by CSE through capturing stdout.

### Generalizing a VM for image capture

`aks-node-controller generalize` is the single Linux generalization step for every
image capture path. Windows is not supported. The command reads `/etc/os-release`, runs
the steps below in order, and stops at the first failed step.

| Step | Image mode | `--keep-agent` |
| --- | --- | --- |
| Download the WALinuxAgent version pinned in `components.json`, before any change (skipped on Flatcar, ACL, and OSGuard) | yes | no |
| Disable and stop containerd | yes | no |
| Remove VHD build leftovers (`buildArtifactPaths`, and boot-loader copies of the systemd NvPCR anchor) | yes | no |
| Empty `/etc/machine-id` in place | yes | yes |
| Remove per-node outputs (`provision.complete`, `provision.json`, AKSNodeConfig, `nbc-cmd.sh`, boothook scripts) | yes | yes |
| ACL only: restore the UKI `firstboot.addon.efi` and create `/boot/flatcar/first_boot`, so clones run Ignition | yes | yes |
| `waagent -force -deprovision+user` | yes | no |
| Install the downloaded WALinuxAgent | yes | no |
| `sync` | yes | yes |

- **Image mode** (no flag) is for Packer and Azure Image Builder builds. Packer runs
  the command as its last step. AIB templates (`vhdbuilder/prefetch/templates/optimize.json`
  and the aks-rp hotfix prefetch template) write `/tmp/DeprovisioningScript.sh`, which
  runs this command. AIB runs that file in place of its default deprovision.
  AIB uploads its default file as the SSH user before customizers run, and
  `fs.protected_regular` stops root from writing to that file in `/tmp`. Thus the
  templates remove the file before they write it.
- **`--keep-agent`** is for capture through RunCommand (VHD caching/PIS). RunCommand
  reports its status through WALinuxAgent, so the command does not stop or deprovision
  the agent. It keeps `/var/lib/waagent/provisioned`: on a clone, the agent detects the
  changed VM ID and cleans its own state.

Both modes keep basePrep outputs, so clones skip basePrep. The command writes logs only
to stderr, so no log file goes into the image.

### Provisioning script hotfix payloads

Patched ANC binaries can embed selected Linux provisioning scripts generated from
`parts/linux/cloud-init/artifacts/`. At the start of `provision`, ANC writes the
rendered nodecustomdata matching the local platform to
`/opt/azure/containers/embedded-nodecustomdata.yml` (mode `0600` on creation)
and calls the existing `applyNodeCustomData` function before constructing the
normal CSE command. This file is retained for debugging, separate from the legacy
`nodecustomdata.yml`. It contains the most recently written payload, including
when application fails; the `applied embedded hotfix payload` log confirms
successful application. If no payload is selected, any previously retained file
is left untouched. Application errors are logged and provisioning continues.

The embedded nodecustomdata coordinator distinguishes these script hotfixes from
updates to the ANC binary itself. The generated files live under
`aks-node-controller/generated/` as
`rendered_nodecustomdata_<platform>.yml`. The generator selects only changed
hotfixable entries from `nodecustomdata.yml`, then renders only Ubuntu and
standard Azure Linux variants through AgentBaker's production Go-template
functions. Azure Linux retains the `mariner` payload filename; the legacy
`ID=mariner` OS is no longer supported. OS Guard, ACL, and Flatcar are explicitly skipped during embedded
application, including variants that share the `azurelinux` OS ID. Their
distro-specific source changes do not trigger payload generation.

The repository keeps a README placeholder so `go:embed` builds without any
script hotfix payloads. Generation omits any rendered YAML with no `write_files`
entries (including missing, null, or empty lists) and logs the skipped platform.
If all platforms are empty, it writes a README placeholder to keep `go:embed` valid.
This does not add support for non-distro template conditions.
ANC skips application when the local platform's YAML is absent; no separate
activation flag is needed. Other payload read errors are logged.

When a PR has no new script hotfix, generation leaves the existing rendered
payload unchanged. The active ANC version pointer is likewise retained until it
is retired explicitly.

The existing applier writes entries sequentially and creates missing destination
files and parent directories. There is no transactional rollback: if an entry
fails, earlier writes remain. Generation selects by distro only; hotfix authors
must separately account for non-distro template conditions such as custom-image
exclusions.

`cse_start.sh` (`provision_start.sh` on the node) is excluded from embedded
hotfixes to preserve custom-image wrappers. Generation fails explicitly if this
script differs from the VHD baseline, even when other scripts also changed.
Wrapper fixes require a new node image until runtime eligibility is available.

Script hotfix delivery is package-only. The existing base-to-version hotfix map
selects the ANC package for the node's baked `YYYYMM.DD` version base; the package
contains its corresponding rendered scripts. If the package cannot be installed,
provisioning fails open to the original VHD scripts. The operational fallback is
to upgrade the node image.
