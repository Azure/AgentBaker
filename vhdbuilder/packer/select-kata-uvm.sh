#!/bin/bash
set -euo pipefail

# Runs on the build agent after the ACL Kata build VM has written the version of its Kata host package.
# The pipeline downloads the newest Kata guest image (UVM). If that UVM was built from another
# kata-containers version, replace it with the newest UVM built from the host version.
host_version_file=${1:?Usage: select-kata-uvm.sh <host version file>}
uvm_image=kata-containers.img
uvm_version_file=kata-containers-version.txt
# Same source as the "Download Kata and Kata CC AzureLinux3_0 UVM artifact" step in
# .pipelines/templates/.builder-release-template.yaml.
uvm_project=CloudNativeCompute
uvm_pipeline=417429
uvm_branch=refs/heads/master
uvm_artifact=mariner-kata-3-0-uvm
max_runs=50

read_version() {
  local version
  version=$(cat "$1") || return 1
  case "$version" in
    ''|*[!a-zA-Z0-9._+~^-]*) return 1 ;;
  esac
  printf '%s\n' "$version"
}

if ! host_version=$(read_version "$host_version_file"); then
  echo "Missing or invalid Kata host version in $host_version_file" >&2
  exit 1
fi
if ! guest_version=$(read_version "$uvm_version_file"); then
  echo "Missing or invalid Kata UVM version in $uvm_version_file" >&2
  exit 1
fi
if [ "$guest_version" = "$host_version" ]; then
  echo "Kata UVM matches the host package: $host_version"
  exit 0
fi

echo "Kata host package $host_version differs from the newest Kata UVM $guest_version; looking for a UVM built from $host_version"
: "${SYSTEM_ACCESSTOKEN:?is needed to look up Kata UVM builds}"
: "${SYSTEM_COLLECTIONURI:?is needed to look up Kata UVM builds}"
api="${SYSTEM_COLLECTIONURI%/}/${uvm_project}/_apis/build"

ado_get() {
  curl -fsSL --retry 3 --retry-delay 5 --connect-timeout 30 \
    -H "Authorization: Bearer ${SYSTEM_ACCESSTOKEN}" "$@"
}

if ! runs=$(ado_get "${api}/builds?definitions=${uvm_pipeline}&branchName=${uvm_branch}&statusFilter=completed&resultFilter=succeeded&queryOrder=finishTimeDescending&\$top=${max_runs}&api-version=7.1" |
  jq -r '.value[] | "\(.id) \(.buildNumber)"'); then
  echo "Cannot list the runs of pipeline ${uvm_pipeline}" >&2
  exit 1
fi

trap 'rm -f "${uvm_image}.part"' EXIT
while read -r run_id build_number; do
  [ -n "$run_id" ] || continue
  if ! content_url=$(ado_get "${api}/builds/${run_id}/artifacts?artifactName=${uvm_artifact}&api-version=7.1" |
    jq -er '.resource.downloadUrl'); then
    echo "Skipping run ${run_id}: no ${uvm_artifact} artifact"
    continue
  fi
  content_url=${content_url%%\?*}
  if ! run_version=$(ado_get "${content_url}?format=file&subPath=%2F${uvm_version_file}"); then
    echo "Skipping run ${run_id}: no readable ${uvm_version_file}"
    continue
  fi
  [ "$run_version" = "$host_version" ] || continue

  ado_get -o "${uvm_image}.part" "${content_url}?format=file&subPath=%2F${uvm_image}"
  mv "${uvm_image}.part" "$uvm_image"
  printf '%s\n' "$host_version" > "$uvm_version_file"
  echo "Using the Kata UVM of pipeline ${uvm_pipeline} run ${run_id} (${build_number}), built from ${host_version}"
  echo "The newer Kata UVM ${guest_version} needs an ACL Kata base image with that host package"
  exit 0
done <<< "$runs"

echo "None of the last ${max_runs} successful ${uvm_branch#refs/heads/} runs of pipeline ${uvm_pipeline} has a Kata UVM built from ${host_version}." >&2
echo "Build the Kata UVM from ${host_version}, or build from an ACL Kata base image whose host package is ${guest_version}." >&2
exit 1
