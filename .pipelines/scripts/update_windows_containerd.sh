#!/bin/bash
set -euo pipefail

# Updates one Dalec-built Windows package (for example moby-containerd, hcsshim or
# kubernetes-cri-tools) in parts/common/components.json. For each existing major.minor line, the newest
# stable patch spec is found in Azure/dalec-build-defs, its VERSION and REVISION are read,
# and one HEAD request on packages.aks.azure.com confirms the package is published. A version
# is only written if it is newer than the current one. Exactly one mode is required:
#   --build-only  update only the build number of the current patch
#   --patch       update the patch and build within the current minor
#   --minor       update to the newest stable minor of the same major version
#
# Prerequisites: curl, jq and an authenticated gh CLI (Azure/dalec-build-defs is private).
#
# Usage:
#   ./update_windows_containerd.sh [--dry-run] (--build-only | --patch | --minor) \
#       <components.json name> <package name> <spec dir in Dalec repo> <spec file prefix>
# Example:
#   ./update_windows_containerd.sh "windows hcsshim dalec" hcsshim specs/microsoft/hcsshim hcsshim

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
COMPONENTS_FILE="${SCRIPT_DIR}/../../parts/common/components.json"
BASE_URL="https://packages.aks.azure.com/dalec-packages"
DALEC_REPO="Azure/dalec-build-defs"
DRY_RUN=false
BUILD_ONLY=false
PATCH=false
MINOR=false

POSITIONAL=()
for arg in "$@"; do
	case "${arg}" in
	--dry-run) DRY_RUN=true ;;
	--build-only) BUILD_ONLY=true ;;
	--patch) PATCH=true ;;
	--minor) MINOR=true ;;
	-*)
		echo "ERROR: unknown argument '${arg}'"
		exit 1
		;;
	*) POSITIONAL+=("${arg}") ;;
	esac
done

if [ "${#POSITIONAL[@]}" -ne 4 ]; then
	echo "Usage: $0 [--dry-run] (--build-only | --patch | --minor) <components.json name> <package name> <spec dir> <spec file prefix>"
	exit 1
fi
component="${POSITIONAL[0]}"
package="${POSITIONAL[1]}"
spec_dir="${POSITIONAL[2]}"
spec_prefix="${POSITIONAL[3]}"

modes=0
for mode in "${BUILD_ONLY}" "${PATCH}" "${MINOR}"; do
	if [ "${mode}" = true ]; then
		modes=$((modes + 1))
	fi
done
if [ "${modes}" -ne 1 ]; then
	echo "ERROR: specify exactly one of --build-only, --patch or --minor"
	exit 1
fi

if [ ! -f "${COMPONENTS_FILE}" ]; then
	echo "ERROR: ${COMPONENTS_FILE} not found"
	exit 1
fi

# Reads one value (VERSION or REVISION) from the top-level args block of a Dalec spec.
spec_arg() {
	local path="$1" key="$2"
	gh api "repos/${DALEC_REPO}/contents/${path}" -H 'Accept: application/vnd.github.raw' |
		awk -v key="${key}" '
			/^args:/ { in_args = 1; next }
			/^[^[:space:]#]/ { in_args = 0 }
			in_args && $1 == key ":" { gsub(/"/, "", $2); print $2; exit }'
}

# Echoes the newest published "<patch version>-<build>" for the package line of the current
# version, or nothing if the Dalec repo has no newer, published build.
find_latest() {
	local package="$1" spec_dir="$2" spec_prefix="$3" current="$4"
	local base="${current%-*}"
	local major_minor="${base%.*}"
	# --minor accepts any minor of the same major version.
	local line="${major_minor//./\\.}"
	if [ "${MINOR}" = true ]; then
		line="${base%%.*}\\.[0-9]+"
	fi
	local spec_file

	if [ "${BUILD_ONLY}" = true ]; then
		spec_file="${spec_prefix}-${base}.yml"
	else
		# One spec file per patch release; the anchored pattern skips prerelease specs like 2.4.0~beta.0.
		local names
		names=$(gh api "repos/${DALEC_REPO}/contents/${spec_dir}" -q '.[].name') || return 1
		spec_file=$(printf '%s\n' "${names}" |
			grep -E "^${spec_prefix}-${line}\.[0-9]+\.yml$" | sort -V | tail -n1 || true)
	fi
	if [ -z "${spec_file}" ]; then
		return 0
	fi

	local version revision
	version=$(spec_arg "${spec_dir}/${spec_file}" VERSION) || return 1
	revision=$(spec_arg "${spec_dir}/${spec_file}" REVISION) || return 1
	if [ -z "${version}" ] || [ -z "${revision}" ]; then
		echo "ERROR: no VERSION/REVISION in ${spec_dir}/${spec_file}" >&2
		return 1
	fi
	if [ "${BUILD_ONLY}" = true ] && [ "${version}" != "${base}" ]; then
		return 0
	fi

	local candidate="${version}-${revision}"
	# Only write versions newer than the current one.
	if [ "$(printf '%s\n%s\n' "${current}" "${candidate}" | sort -t- -k1,1V -k2,2n | tail -n1)" != "${candidate}" ] || [ "${candidate}" = "${current}" ]; then
		return 0
	fi

	# Only a 404 means the package isn't published yet. Anything else, including a network error
	# (HTTP 000), fails the run so an outage isn't reported as "up to date".
	local url="${BASE_URL}/${package}/${version}/windows/amd64/${package}_${candidate}_amd64.zip"
	local code
	code=$(curl -s -o /dev/null --max-time 30 -w '%{http_code}' -I "${url}") || true
	case "${code}" in
	200) ;;
	404)
		echo "${package}: ${candidate} is in ${DALEC_REPO} but not published yet (HTTP 404)" >&2
		return 0
		;;
	*)
		echo "ERROR: checking ${url} returned HTTP ${code}" >&2
		return 1
		;;
	esac
	echo "${candidate}"
}

changed=false

versions=$(jq -r --arg n "${component}" '.Packages[] | select(.name == $n) | .downloadURIs.windows.default.versionsV2[].latestVersion' "${COMPONENTS_FILE}")
if [ -z "${versions}" ]; then
	echo "ERROR: no versions found for '${component}'"
	exit 1
fi
while read -r current; do
	latest=$(find_latest "${package}" "${spec_dir}" "${spec_prefix}" "${current}")
	if [ -z "${latest}" ]; then
		echo "${package}: ${current} is up to date"
		continue
	fi
	echo "${package}: ${current} -> ${latest}"
	changed=true
	if [ "${DRY_RUN}" = false ]; then
		# Edit in place with sed (not jq) to keep the file's formatting intact.
		sed "/\"name\": \"${component}\"/,/\"downloadURL\"/s/\"latestVersion\": \"${current}\"/\"latestVersion\": \"${latest}\"/" \
			"${COMPONENTS_FILE}" >"${COMPONENTS_FILE}.tmp"
		mv "${COMPONENTS_FILE}.tmp" "${COMPONENTS_FILE}"
	fi
done <<<"${versions}"

if [ "${changed}" = false ]; then
	echo "Nothing to update"
elif [ "${DRY_RUN}" = true ]; then
	echo "Dry run: ${COMPONENTS_FILE} not modified"
else
	echo "Updated ${COMPONENTS_FILE}"
fi
