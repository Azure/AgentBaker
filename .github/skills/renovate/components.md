# components.json for Renovate

## renovateTag

`renovateTag` must come immediately before `latestVersion`, with no key between them, because the custom manager regex depends on it. Keep the key order shown here.

- Container images (MCR): `registry=https://mcr.microsoft.com, name=<image-path>`. The name has no leading slash, for example `name=oss/kubernetes/autoscaler/addon-resizer`.
- Ubuntu packages (PMC): `name=<pkg>, repository=production, os=ubuntu, release=<22.04>`. Add one entry for each Ubuntu release; each release has its own PMC datasource.
- OCI artifacts (MAR): `OCI_registry=https://mcr.microsoft.com, name=<artifact-path>`. The datasource is `docker`. Add `extractVersion` in `packageRules` when tags have architecture or distribution suffixes.
- Azure Linux RPMs: `RPM_registry=https://packages.microsoft.com/azurelinux/3.0/prod/<category>/x86_64/repodata, name=<pkg>, os=azurelinux, release=3.0`. For Mariner 2.0, use `cbl-mariner/2.0` in the URL and `os=mariner, release=2.0`.
  - Do not use the Ubuntu key `repository=production`. Renovate then finds no versions and opens no PR.
  - The category (`base`, `cloud-native`, `ms-oss`, `extended`) must be the repo that publishes the package, or the lookup returns `no-result`. Check `repodata/repomd.xml` → `primary.xml.gz` for `<name><pkg></name>`. For example, `azure-acr-credential-provider`, `dcgm-exporter`, `containernetworking-plugins`, and `kubernetes-cri-tools` for Azure Linux 3.0 are in `cloud-native`, not `ms-oss`.
- `<DO_NOT_UPDATE>`: Renovate ignores the entry for all future versions. To reject one version, close its PR instead.

## Version fields

- `latestVersion` (required): the version to cache.
- `previousLatestVersion` (optional): the prior version, kept for rollback. Renovate moves `latestVersion` here on each bump.
- `k8sVersion` (optional): ties the entry to a Kubernetes minor version.

## OS variants in downloadURIs

`#DownloadURIs` and the `*OSDistro` definitions in `schemas/components.cue` list the OS and release keys. `default.current` applies to every OS without a specific entry.

## Special cases

- Dalec images (`oss/v2/*`) use tags `vMAJOR.MINOR.PATCH-REVISION`. A wildcard package rule with `"versioning": "regex:^v(?<major>\\d+)\\.(?<minor>\\d+)\\.(?<patch>\\d+)-(?<prerelease>\\d+)$"` covers new images.
- Renovate treats Azure Linux RPM versions such as `0.18.0-1.azl3` as unstable. Minor updates need `"ignoreUnstable": false`.

## Onboard a component

The full guide is in `.github/README-RENOVATE.md`.

1. Add the entry to `components.json` with the correct `renovateTag`. Reuse an existing custom manager in `.github/renovate.json`: MCR images, MAR OCI artifacts, PMC Ubuntu packages, Azure Linux and Mariner RPMs, NVIDIA feeds (`repository=nvidia`), or GitHub releases (`github-releases=<owner>/<repo>`). Add a new manager and datasource only when none fits.
2. Add a `packageRules` entry with `assignees` and `reviewers`. `matchPackageNames` must be the package name that the custom manager extracts: the apt package name, or the image path without a leading slash.
3. For minor updates, add a narrow rule with `"matchUpdateTypes": ["minor"], "enabled": true`, and `"ignoreUnstable": false` for RPMs.
4. Test: set `latestVersion` to an older version, then run `npx renovate --platform=local --dry-run=true` or use a fork (see [troubleshooting.md](troubleshooting.md)).
