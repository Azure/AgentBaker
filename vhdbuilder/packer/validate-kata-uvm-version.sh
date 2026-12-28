#!/bin/bash
set -euo pipefail

# The AzL3 guest is built separately. Validate once the host RPMs are installed (ACL has them in its base image).
if [ "${IMG_OFFER:-}" != "azure-linux-3" ] && [ "${OS_SKU:-}" != "AzureContainerLinux" ]; then
  exit 0
fi
case "${FEATURE_FLAGS:-}" in
  *kata*) ;;
  *) exit 0 ;;
esac

read_host_version() {
  if [ "${OS_SKU:-}" = "AzureContainerLinux" ]; then
    # ACL has no rpm command; tdnf reads the same database. Drop the epoch to match the rpm query.
    host_version=$(tdnf -q --disablerepo='*' list installed kata-containers |
      awk '$1 ~ /^kata-containers\./ { sub(/^[0-9]+:/, "", $2); print $2 }') || host_version=""
  else
    host_version=$(rpm -q --queryformat '%{VERSION}-%{RELEASE}\n' kata-containers) || host_version=""
  fi
  if [ -z "$host_version" ]; then
    echo "Cannot determine installed kata-containers host RPM version" >&2
    exit 1
  fi
}

# With KATA_HOST_VERSION_FILE set, only write the host version, so that the guest can be chosen to match it.
if [ -n "${KATA_HOST_VERSION_FILE:-}" ]; then
  read_host_version
  echo "Kata host RPM: $host_version"
  printf '%s\n' "$host_version" > "$KATA_HOST_VERSION_FILE"
  exit 0
fi

version_file=${1:-/home/packer/kata-containers-version.txt}
if [ ! -s "$version_file" ]; then
  echo "Missing Kata UVM version file: $version_file. Rebuild pipeline 417429 with version metadata." >&2
  exit 1
fi
guest_version=$(cat "$version_file")
case "$guest_version" in
  ''|*[!a-zA-Z0-9._+~^-]*)
    echo "Invalid Kata UVM version in $version_file" >&2
    exit 1
    ;;
esac
read_host_version

echo "Kata host RPM: $host_version; UVM tools RPM: $guest_version"
if [ "$host_version" != "$guest_version" ]; then
  echo "Kata host/UVM version mismatch: host=$host_version, guest=$guest_version. Rebuild the UVM and VHD with matching Kata packages." >&2
  if [ -n "${SYSTEM_COLLECTIONURI:-}" ] && [ -n "${SYSTEM_TEAMPROJECTID:-}" ]; then
    echo "Run the Kata UVM build pipeline: ${SYSTEM_COLLECTIONURI%/}/${SYSTEM_TEAMPROJECTID}/_build?definitionId=417429" >&2
  else
    echo "Run the Kata UVM build pipeline (definition 417429)." >&2
  fi
  echo "After it succeeds with matching Kata packages, rerun this VHD build." >&2
  if [ "${OS_SKU:-}" = "AzureContainerLinux" ]; then
    echo "On ACL the host package comes from the base image. If the host version is the older one, build from a newer ACL Kata base image instead." >&2
  fi
  exit 1
fi
