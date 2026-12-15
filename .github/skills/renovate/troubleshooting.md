# Renovate troubleshooting

## Test configuration changes

The official Renovate app reads only the default branch, so you know whether a change works only after merge. To test before merge:

1. Fork `Azure/AgentBaker` to your account, and install the Renovate app on the fork through https://developer.mend.io/. This does not affect the official repo.
2. Merge the change in the fork, then check the Mend.io dashboard or the PRs that Renovate opens.
3. Keep only the components and rules that you test in `components.json` and `renovate.json`, to remove noise.

For a local dry run, use `npx renovate --platform=local --dry-run=true` with `LOG_LEVEL=trace`. The hosted app has no dry run.

The Mend.io dashboard for AgentBaker (https://developer.mend.io/github/Azure/AgentBaker) shows detected dependencies, run logs up to DEBUG, lookup results, rate limits, and configuration errors.

## "Renovate failed to look up ... no-result"

The datasource returned no releases. Find the cause before you change anything:

1. Configuration bug: the package is not at the configured location. Fetch the feed and search for the package:
   - Ubuntu and NVIDIA: use the `defaultRegistryUrlTemplate` of the matching `customDatasources` entry in `.github/renovate.json`. The content is binary: decode it as UTF-8, or gunzip it if it starts with `1f 8b`. Then grep `^Package: <name>`.
   - Azure Linux: `<RPM_registry>/repomd.xml` → `primary.xml.gz`, then grep `<name><pkg></name>`. The most common bug is the wrong category in `RPM_registry`.
2. Temporary feed error: the large PMC and NVIDIA feeds sometimes fail during a run, so a scattered subset of packages shows `no-result`. The next run fixes it.

If you can fetch the version and the failures are scattered across datasources, wait for the next run. If one package fails on every run, fix its configuration.

## Renovate does not open a PR

1. Check the `renovateTag` format and key order (see [components.md](components.md)), and that `renovateTag` comes directly before `latestVersion`.
2. Run Renovate locally with trace logging.
3. For versions that Renovate treats as unstable, add `"ignoreUnstable": false`.
4. Check whether a broader or later package rule disables the update type.
5. Check that the package exists in the datasource; for Azure Linux, in the correct category.
6. Minor updates are off by default and need a narrow rule.

## Common issues

- Two custom managers match one component: make each `renovateTag` format unique.
- `previousLatestVersion` does not rotate: check the `{{#if depType}}` block in `autoReplaceStringTemplate`.
- "This branch is out-of-date with the base branch": tick the rebase/retry checkbox in the PR description. Do not click GitHub's `Update branch`, because Renovate then stops managing the branch.
- A PR stays on an old version: rename the PR title, then close the PR. Renovate opens a new PR with the latest version.
- Do not rename a closed Renovate PR that you want to stay ignored. Renovate matches its PRs by branch and title, so it opens a new PR (renaming closed #8501 created #8892).
- A closed PR never comes back, even for newer versions: `recreateWhen` is `"never"`. Use `"auto"`.
- Entries that share one `renovateTag` and `groupName` come as one PR, for example the CoreDNS lines for each Kubernetes version. To change one line, take over the branch and set the versions yourself (do not tick rebase), or split the rules with `matchCurrentVersion`, `allowedVersions`, and separate `groupName`s. A split hardcodes version lines that you must update later, and `allowedVersions` cannot be combined with `matchUpdateTypes`.

## Inspect Renovate branches with git

Use this when the GitHub API is not available:

```bash
git ls-remote origin "refs/heads/renovate/*"
git fetch origin renovate/patch-runc-containerd --quiet
git diff origin/HEAD...origin/renovate/patch-runc-containerd -- parts/common/components.json
# Version lines only:
git diff origin/HEAD...origin/renovate/patch-runc-containerd -- parts/common/components.json | grep -i -E '^[+-].*latest'
```

From the full diff, get the component, the old and new versions, the OS variants, and the `previousLatestVersion` rotation. A branch with no diff is stale. A version downgrade is a Renovate bug.
