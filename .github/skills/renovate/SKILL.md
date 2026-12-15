---
name: renovate
description: Review, triage, or configure AgentBaker Renovate and package updates, including components.json version bumps, renovate.json rules, onboarding components, and missing Renovate PRs.
---

# Renovate

Use this skill to review Renovate PRs that change `parts/common/components.json`, to change `.github/renovate.json`, to onboard a component, or to find why Renovate does not open a PR.

`components.json` lists what VHD builds cache. `renovate.json` defines how Renovate updates those entries: package rules (update types, auto-merge, owners), custom managers (regex parsers that read `renovateTag`), and custom datasources (MCR, PMC, Azure Linux RPM repos).

Read these files when you need details:

- [components.md](components.md): `renovateTag` formats, version fields, OS variants, onboarding.
- [troubleshooting.md](troubleshooting.md): missing PRs, lookup failures, stuck PRs, testing in a fork, inspecting branches with git.
- `.github/README-RENOVATE.md`: the configuration in depth. `parts/linux/cloud-init/artifacts/README-COMPONENTS.md` and `schemas/components.cue`: the `components.json` schema.

## Rules

- Every version bump can break production nodes, and VHDs stay in production for a long time. Do not approve without evidence.
- Research upstream: GitHub releases, changelogs, commits between tags, and registry metadata (MCR tags: `https://mcr.microsoft.com/v2/<image-path>/tags/list`). Try several sources before you report that no information exists.
- Check every OS variant. Flag a bump that changes some variants but not others, unless the component does not exist on the others.
- Never merge before all PR gates pass, even for a revision bump. Gates have caught versions published for amd64 but not arm64, for Ubuntu but not Azure Linux, and for one OS release but not another.

## Review a Renovate PR

1. From the diff, list the component, the old and new version for each OS variant, the variants not updated, and whether `previousLatestVersion` rotated correctly.
2. Classify the update: major, minor, patch, or revision. A revision is a rebuild of the same upstream version, such as the `u3` in `1.34.0-ubuntu24.04u3` or the `3` in `1.34.0-3.azl3`.
3. Read the upstream changes between the two versions, and give each change a risk.
4. Rate criticality. Critical: node boot (kubelet, containerd, runc, azure-cni, aks-node-controller) and GPU (NVIDIA driver, container toolkit, dcgm-exporter, device plugin). Important: networking and security (cilium, azure-vnet, ip-masq-agent, credential provider). Standard: monitoring and utilities.
5. Check that the update does not change CLI flags, config formats, defaults, or systemd behavior that `parts/linux/cloud-init/artifacts/`, `staging/cse/windows/`, or `vhdbuilder/packer/` use.
6. Check that `downloadURL` and `downloadURIs` still resolve (especially packages.aks.azure.com), that artifact names did not change, and that OCI tags still match `extractVersion`.
7. Check AKS-RP coordination, then decide and write the report.

```
## Package Update Analysis: <component>
Version change: X.Y.Z → A.B.C (<major|minor|patch|revision>)
Criticality: Critical | Important | Standard
OS variants updated: <list>
OS variants not updated: <list, or "None">

| Change | Description | Risk |
|--------|-------------|------|

Overall risk: Low | Medium | High
Justification: <1-2 sentences>
Recommendation: Approve | Request more info | Flag for manual testing
```

## Merge decision

Do not merge when:

- A PR gate fails: `Agentbaker E2E`, `Agentbaker Windows E2E`, `AKS Linux VHD Build - PR check-in gate`, or `AKS Windows VHD Build - PR check-in gate`.
- The update is major, the upstream changelog mentions breaking changes (even in a patch), or the update removes a CLI flag or config option that CSE uses.
- A download URL fails or its pattern changed.
- The owner in `packageRules` (`assignees`, `reviewers`) has not approved. The owner can know that a version is bad even when CI passes. If the component has no owner, find the responsible team before merge and report the missing rule.
- A VHD release is in progress and the version is not tested.

Merge with a stated caveat:

- Minor updates, especially of critical components. Check whether CSE scripts or systemd units depend on changed defaults.
- Partial OS coverage. Confirm that it is intentional.
- Fragile components: GPU drivers, networking (azure-cni, cilium), credential providers.
- Deprecations in the changelog, or a large VHD size increase.

Flag for manual testing (high risk): minor updates or partial OS coverage of critical components.

Approve after the gates pass (low risk): patch or revision updates with only fixes, full OS coverage, no config changes, and no AKS-RP gap.

Merge CVE fixes first. Patch updates of components with `automerge: true` in `packageRules` merge automatically after the gates pass.

## AKS-RP coordination

Most entries cache `latestVersion` and `previousLatestVersion` (n and n-1). A bump moves `latestVersion` to `previousLatestVersion` only when the entry has `previousLatestVersion`; otherwise the old version is removed at once. Compare the version that the RP requests with the versions that remain after the bump. AKS-RP releases on its own schedule. If the RP still requests a dropped version, every new node downloads it during provisioning. CI still passes, but provisioning is slower.

- Find the version that the RP requests in aks-rp production code (not testdata), including toggle overrides such as the RP flag `runc-version`. Use the latest aks-rp `master` or the ADO code search.
- If the RP does not reference the exact version (including the revision suffix) and no toggle sets it, the bump is safe for coordination.
- Several bumps of the same component in a short time, or an RP that pins an older version (for example during a release freeze), can leave the RP without its version.
- A cache miss matters most for kubelet, containerd, and networking.
- Components that CSE takes only from the VHD (it skips installation when the binary exists, such as `kubernetes-cri-tools`) need no coordination.
- If you cannot check aks-rp, say so and ask the component owner. Do not assume.

## renovate.json changes

- Later `packageRules` override earlier ones for the same package. Put narrow rules after broad rules, or check the result ([config-help#684](https://github.com/renovatebot/config-help/issues/684)).
- Do not combine `matchUpdateTypes` and `allowedVersions` in one rule; Renovate rejects it (#8420).
- Minor updates are off by default and on only through narrow rules. Keep `separateMinorPatch` at `true` at the root.
- Keep the Renovate template tokens (`{{{newValue}}}`, `{{#if depType}}`, `{{/if}}`) and the `depType` block in `autoReplaceStringTemplate`, which rotates `previousLatestVersion`.
- Each component must match exactly one custom manager.
- Set `"ignoreUnstable": false` for versions that Renovate treats as unstable, such as Azure Linux `-1.azl3` RPMs and timestamped GPU images. Otherwise Renovate skips them.
- Keep `assignees` and `reviewers` the same across grouped rules. `team:<slug>` handles must exist in the AKS org with read access to AgentBaker.
- Keep `recreateWhen` at `"auto"`. `"never"` blocks every closed PR permanently, including newer versions.
- Renovate reads only the default branch, so a config change has an effect only after merge. Test it in a fork first.
