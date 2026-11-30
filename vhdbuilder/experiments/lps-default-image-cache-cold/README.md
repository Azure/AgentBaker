# Test-only selected-image-cold recipe

This isolated Ubuntu 24.04 amd64 experiment starts at qualified source
`afb75d2ca61acbc9296f4e2520744357fd586204` (normal VHD build `193768187`).
It ports only the selected-repository exclusion and metadata observation
approach from `fef8335e0d19ea608a577fca06438fa5fb109e6a`; the subsequent
`b6b35693c7032c03b89a52ec42c0cbfdae44fef6` experiment is historical evidence,
not the source base.

`prepare.py` records the seven exact references from the three-cluster
2026-11-30 16:33:27 UTC inventory. Its metadata-only entrypoint resolves
linux/amd64 manifests/configs and computes unpack chain IDs; it never
downloads layer blobs or contacts a runtime. `expected-inventory.json` freezes
those graphs, not a second producer inventory. Live LPS inventory remains
authoritative: drift requires new admission, never silently changing tags.

`cache-input-record.json` binds the original and filtered components hashes
and exact removed entries. All versions of selected repositories and known
legacy aliases are omitted from image caching, generated binary prefetch
inputs, and the GPU/OCI component paths. Every unrelated dependency,
including sandbox/system images, is preserved. No runtime/cache purge exists.

## Observation and acceptance

The bounded read-only observer is called at the two proven hook positions:

1. `before-prefetch`: after containerd is active, **before worker dispatch and
   before kubelet access**. This is the single cold-at-start baseline.
   It runs in `nodePrep`, outside the launch-acknowledgement event, so cold
   instrumentation does not change that event's bounded contract.
2. `before-kubelet`: immediately before kubelet starts, after any sandbox
   import. This is diagnostic only: content the independent worker has
   already fetched/unpacked is expected success, not a rejected cold baseline.

Require a valid cold baseline with no complete native selected graph and no
final committed selected unpack chain in any namespace. Graph absence is
proved by missing descriptors; presence is conservatively treated as
potentially complete, not claimed hash-verified. Blob sizes are stat-only.
Shared layers are retained and reported per image and as deduplicated bytes;
selected-image-cold does **not** mean an empty store or zero shared bytes.
Snapshots contain boot ID and monotonic start/finish times. Compare baseline
finish with the native worker and kubelet timestamps during later admission.
Missing, timed-out, partial, mismatched, or overwritten evidence is not a pass.
Retries never replace the first observation. Effective runtime configuration
is obtained by read-only `containerd config dump`, honoring imported settings.
Snapshotter selection follows both current CRI image-plugin/runtime-platform
settings and legacy CRI configuration. Current v4 dumps omit the gRPC address,
so raw/imported addresses are checked as well as the actual query socket.
Unknown roots/sockets/snapshotters fail evidence qualification, not provisioning.

There is no new worker or feature gate. Canonical `imageCache`/`image-cache`,
default best-effort async dispatch, concurrency ten, JSON/NBC/both selection,
independent bounded systemd lifecycle, and registry implementation stay at the
qualified base. The observer adds bounded measurement overhead, not a wait for
prefetch completion. Do not compare timing as if observation overhead were zero.

Runtime readiness and the read-only scan share each hook's existing 20-second
deadline plus two-second kill grace. A failed runtime or timeout invalidates
the evidence while provisioning continues. The independent prefetch unit also
checks containerd readiness within its unchanged launch/start limits; neither
guard waits for image downloads. Bootstrap provenance remains supplied by the
separately admitted RP fixture; this observer does not overwrite that proof.

The existing provenance export fix is unchanged. The four experiment inputs
use normal Packer uploads and root-owned installation. The installed-provenance
enumeration also covers the observer directory's Python, shell and JSON files,
binding the scripts, selected inventory and exclusion record after final image
cleanup. Installed source/binary/input hashes are additionally recorded alongside
the hooks. An independent build can resolve a different
containerd package: do not infer equality with normal build
`2.3.7-ubuntu24.04u6` or silently pin/change dependencies.

## Focused offline validation

Set `COLD_TEST_WORKDIR` to an existing task-owned directory under the project:

```sh
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover \
  -s spec/vhdbuilder -p lps_default_image_cache_cold_test.py -v
bash -n vhdbuilder/experiments/lps-default-image-cache-cold/hooks.sh
shellcheck vhdbuilder/experiments/lps-default-image-cache-cold/hooks.sh
```

Final image/BOM/runtime admission and fresh-node observations remain required
after publication and image construction. Source/offline tests alone do not
prove the future VHD's cold state.
