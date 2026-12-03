---
name: code-review
description: Review AgentBaker pull requests and diffs for production regressions, backward compatibility, security, and cross-OS VHD build and node provisioning failures.
---

# AgentBaker Code Review

Report a failure only when you can show its path: the input or configuration, and the step that fails. If you cannot show the path, ask one short question; do not ask for code. Suggest the smallest fix at the cause, not fallbacks, guards, retries, or version checks for states that the code cannot reach.

Comment on the line with the failure path and a fix.

## Old VHDs

Use "How changes reach nodes" in `AGENTS.md`. Flag:

- Rendered output that old VHD scripts or the old ANC parser cannot use, such as a removed or renamed CSE variable or AKSNodeConfig field.
- A CSE script that calls a binary, file, or function that old legacy-mode VHDs do not have.
- Windows staging scripts that need a template or `windowscsehelper.ps1` change from the same PR.
- On `official/*` branches: removal of an ANC hotfix entry (`aks-node-controller-hotfix.json`, the `hotfix-scripts` block in `nodecustomdata.yml`) while nodes can still use the affected VHD; confirm with the PR owner. Also a hotfix for code that runs before the hotfix is acquired, such as early `init-aks-cloud.sh`; it needs a new VHD.

Don't flag a feature or fix that works only on new VHDs, or missing feature detection, fallbacks, or version gates, unless an old VHD fails without them. Don't flag rerun or reboot handling in CSE code, because CSE runs once per VM; flag it only for code that runs on every boot, such as systemd units.

## Other checks

- Changed function contracts, exit codes, variables, or paths that break callers in other files or in `vhdbuilder/packer/`. CI runs ShellCheck and ShellSpec, so do not report syntax or lint issues.
- Ubuntu and Azure Linux differences in the `ubuntu/` and `mariner/` variants.
- If a shared change or bug fix also applies to Windows, missing or broken Windows behavior, even when no Windows file changed. Skip Linux-only mechanisms (systemd, apt and tdnf, cloud-init, ANC) and PRs that say why Windows is not affected or where the Windows change is. If you are not sure, ask.
- New downloads that break the `components.json` rule in `AGENTS.md`.
- Unneeded complexity, duplicated logic, and compatibility code that no old VHD needs.
- Credential exposure, privilege escalation, and insecure defaults.
- Missing tests, only when a concrete behavior has no effective validation.
- Fail-open handling of an optional step that logs its error and continues like similar steps is not a finding by itself. Flag a regression in the step or its fallback, and a failure that no one can see.
- For `components.json` or `.github/renovate.json`, follow the `/renovate` skill (`.github/skills/renovate/SKILL.md`).
