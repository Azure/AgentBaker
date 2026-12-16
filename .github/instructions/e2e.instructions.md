---
applyTo: "e2e/**"
---

# E2E

Report bugs in `e2e/**`, not missing test coverage.

Scenarios:

- Extend an existing scenario's `Validator` when its node has the required settings; each scenario creates its own VMs. Add a scenario only for different required inputs (image, architecture, VM size, network, NBC/ANC settings, VHD caching) or a separate-node lifecycle, and say why in the PR.
- Before you add or rename a scenario, read [Writing and extending scenarios](../../e2e/README.md#writing-and-extending-scenarios) (names, renames, paired NBC and ANC mutators).
- Keep E2E unit tests few. Test behavior, not implementation details.

Artifacts:

- Prefer checked-in fixtures, VHD-cached files, or versioned CI artifacts to runtime downloads. If an expected artifact is missing, fail with its name and the required image or build; do not download a replacement.
- Fetch external data only when the scenario tests it, such as download or registry access. Say why, use approved sources, and pin versions.

Shared environment: scenarios from all branches run at the same time on shared AKS clusters and Azure infrastructure.

- Give each Kubernetes object a unique name, and run workloads only on the scenario node.
- Do not change or delete shared objects, other nodes, system pools, clusters, or infrastructure. Make no cluster-wide changes.
- Keep shared-infrastructure changes additive and idempotent, with new resource names. If a cluster configuration change can conflict across branches, rename the configured cluster to get a separate one.
