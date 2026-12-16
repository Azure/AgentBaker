#!/bin/bash
set -euo pipefail

# Updates the Dalec-built Windows moby-containerd, hcsshim and kubernetes-cri-tools
# versions in parts/common/components.json to the newest patch/build available on
# packages.aks.azure.com. Each existing major.minor line is updated in place; minor
# versions are never bumped. With --build-only, only the build number is updated and the
# patch version stays the same.
#
# Prerequisites: curl and jq installed.
#
# Usage:
#   ./update_windows_containerd.sh [--dry-run] [--build-only]

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
COMPONENTS_FILE="${SCRIPT_DIR}/../../../parts/common/components.json"
BASE_URL="https://packages.aks.azure.com/dalec-packages"
# How far past the current patch/build to probe. Packages have no directory listing.
MAX_PATCH_AHEAD=5
MAX_BUILD=15
DRY_RUN=false

for arg in "$@"; do
	case "${arg}" in
	--dry-run) DRY_RUN=true ;;
	--build-only) MAX_PATCH_AHEAD=0 ;;
	*)
		echo "ERROR: unknown argument '${arg}'"
		exit 1
		;;
	esac
done

if [ ! -f "${COMPONENTS_FILE}" ]; then
	echo "ERROR: ${COMPONENTS_FILE} not found"
	exit 1
fi

# Echoes the newest "<patch version>-<build>" for the given package and current version, or nothing.
find_latest() {
	local package="$1" current="$2"
	local base="${current%-*}"
	local major_minor="${base%.*}"
	local patch="${base##*.}"
	local candidates=() p b
	for ((p = patch; p <= patch + MAX_PATCH_AHEAD; p++)); do
		for ((b = 1; b <= MAX_BUILD; b++)); do
			candidates+=("${major_minor}.${p}-${b}")
		done
	done
	# The single-quoted script is expanded by the inner sh, not by this shell.
	# shellcheck disable=SC2016
	printf '%s\n' "${candidates[@]}" |
		xargs -P 16 -I{} sh -c '
			v="$1"
			url="$2/${v%-*}/windows/amd64/$3_${v}_amd64.zip"
			[ "$(curl -s -o /dev/null -w "%{http_code}" -I "$url")" = "200" ] && echo "$v"
			true' _ {} "${BASE_URL}/${package}" "${package}" |
		sort -t- -k1,1V -k2,2n | tail -n1
}

changed=false

# component name in components.json -> package name on packages.aks.azure.com
for entry in "windows moby-containerd dalec:moby-containerd" "windows hcsshim dalec:hcsshim" "windows kubernetes-cri-tools dalec:kubernetes-cri-tools"; do
	component="${entry%%:*}"
	package="${entry##*:}"
	versions=$(jq -r --arg n "${component}" '.Packages[] | select(.name == $n) | .downloadURIs.windows.default.versionsV2[].latestVersion' "${COMPONENTS_FILE}")
	if [ -z "${versions}" ]; then
		echo "ERROR: no versions found for '${component}'"
		exit 1
	fi
	while read -r current; do
		latest=$(find_latest "${package}" "${current}")
		if [ -z "${latest}" ]; then
			echo "ERROR: no published version found for ${package} ${current}"
			exit 1
		fi
		if [ "${latest}" = "${current}" ]; then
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
done

if [ "${changed}" = false ]; then
	echo "Nothing to update"
elif [ "${DRY_RUN}" = true ]; then
	echo "Dry run: ${COMPONENTS_FILE} not modified"
else
	echo "Updated ${COMPONENTS_FILE}"
fi
