#!/bin/bash
set -euo pipefail

if [ "${SIG_SOURCE_IMAGE_VERSION:?}" != latest ]; then
    exit 0
fi

# Official branches record base versions by gallery image definition.
publisher_versions="${PUBLISHER_BASE_IMAGE_VERSION_JSON:-./vhdbuilder/publisher_base_image_version.json}"
version=
if [ -e "$publisher_versions" ]; then
    # jq 1.5 accepts truncated input without a value; require one JSON object.
    if ! version=$(jq -sr --arg key "${SIG_SOURCE_IMAGE_NAME:?}" \
        'if length != 1 or (.[0] | type) != "object" then error("Expected one JSON object")
         elif (.[0] | has($key)) then
             .[0][$key] | if type == "string" and . != "" then . else error("Expected a nonempty version string") end
         else empty end' "$publisher_versions"); then
        echo '##vso[task.logissue type=error]Failed to read recorded ACL image versions.'
        exit 1
    fi
fi

location="${PACKER_BUILD_LOCATION:?}"
case "${FEATURE_FLAGS:-}" in
    *cvm*) location="${CVM_PACKER_BUILD_LOCATION:-$location}" ;;
esac

# Match produce-packer-settings.sh's final Linux production region override.
case "${ENVIRONMENT:-}" in
    [Pp][Rr][Oo][Dd]) location=eastus ;;
esac

if [ -z "$version" ]; then
    # Freeze publication eligibility for every job in this pipeline run.
    if [ -z "${SYSTEM_PIPELINESTARTTIME:-}" ] ||
        ! pipeline_start=$(date -d "$SYSTEM_PIPELINESTARTTIME" +%s%N); then
        echo "##vso[task.logissue type=error]Invalid or missing pipeline start time: '${SYSTEM_PIPELINESTARTTIME:-}'."
        exit 1
    fi

    if ! versions=$(az sig image-version list-shared \
        --gallery-unique-name "${SIG_SOURCE_GALLERY_UNIQUE_NAME:?}" \
        --gallery-image-definition "${SIG_SOURCE_IMAGE_NAME:?}" \
        --location "$location" \
        --shared-to tenant \
        --query '[].[name, publishedDate]' --output tsv); then
        echo '##vso[task.logissue type=error]Failed to list ACL image versions.'
        exit 1
    fi

    eligible_versions=
    while IFS=$'\t' read -r candidate published_date; do
        [ -n "$candidate" ] || continue
        if [ -z "$published_date" ] ||
            ! published_at=$(date -d "$published_date" +%s%N); then
            echo "##vso[task.logissue type=error]Invalid ACL image publication date for ${candidate}: '${published_date}'."
            exit 1
        fi
        if [ "$published_at" -lt "$pipeline_start" ]; then
            eligible_versions+="${candidate}"$'\n'
        fi
    done <<< "$versions"

    # Publish currently excludes every ACL version from Azure's latest alias.
    version=$(printf '%s' "$eligible_versions" | sort -V | tail -n 1)
fi

# shellcheck disable=SC3010
if [[ ! "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    echo "##vso[task.logissue type=error]No numeric ACL image version for ${SIG_SOURCE_IMAGE_NAME} in ${location}: '${version}' (possible saved source: ${publisher_versions})."
    exit 1
fi

echo "ACL base image resolved: ${SIG_SOURCE_GALLERY_UNIQUE_NAME}/${SIG_SOURCE_IMAGE_NAME}/${version} in ${location}"
echo "##vso[task.setvariable variable=SIG_SOURCE_IMAGE_VERSION]${version}"
