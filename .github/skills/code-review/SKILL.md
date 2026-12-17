---
name: code-review
description: Review AgentBaker pull requests and diffs for simplicity, code reuse, long-term maintainability, production regressions, backward compatibility, security, and cross-OS VHD build and node provisioning failures.
---

# AgentBaker Code Review

Prioritize correctness, simplicity, code reuse, and long-term maintainability.

Look for opportunities to remove unnecessary code, reuse existing implementations, and simplify the design before suggesting new code.

Consider the cost of your recommendations. Additional complexity should solve a concrete problem and be proportionate to its impact. Prefer fixing the cause over adding defensive logic.

Distinguish real risks from hypothetical ones. Explain the impact and the evidence behind your concerns. For a failure, show the input or configuration and the step that fails. Avoid speculative improvements and personal preferences.

Review broadly, but be selective in what you report. A review with no comments is a valid outcome.

## Old VHDs

Use "How changes reach nodes" in `AGENTS.md`. Flag:

- Rendered output that old VHD scripts or the old ANC parser cannot use, such as a removed or renamed CSE variable or AKSNodeConfig field.
- A CSE script that calls a binary, file, or function that old legacy-mode VHDs do not have.
- Windows staging scripts that need a template or `windowscsehelper.ps1` change from the same PR.
- Compatibility code that no old VHD needs.
- On `official/*` branches: removal of an ANC hotfix entry (`aks-node-controller-hotfix.json`, the `hotfix-scripts` block in `nodecustomdata.yml`) while nodes can still use the affected VHD; confirm with the PR owner. Also a hotfix for code that runs before the hotfix is acquired, such as early `init-aks-cloud.sh`; it needs a new VHD.

Don't flag a feature or fix that works only on new VHDs, or missing feature detection, fallbacks, or version gates, unless an old VHD fails without them. Flag settings that CSE applies but that do not survive a reboot.

## Other checks

- Differences between Linux distributions, including the distro variants (`ubuntu/`, `mariner/`, `azlosguard/`, `acl/`, `flatcar/`).
- If a shared change or bug fix also applies to Windows, missing or broken Windows behavior, even when no Windows file changed. Skip Linux-only mechanisms (systemd, apt and tdnf, cloud-init, ANC) and PRs that say why Windows is not affected or where the Windows change is.
- New downloads that break the `components.json` rule in `AGENTS.md`.
- Credential exposure, privilege escalation, and insecure defaults.
- Missing tests, only when a concrete behavior has no effective validation.
- Fail-open handling of an optional step that logs its error and continues like similar steps is not a finding by itself. Flag a regression in the step or its fallback, and a failure that no one can see.
- For `components.json` or `.github/renovate.json`, follow the `/renovate` skill (`.github/skills/renovate/SKILL.md`).
