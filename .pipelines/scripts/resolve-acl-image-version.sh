#!/bin/bash
set -euo pipefail

if [ "${SIG_SOURCE_IMAGE_VERSION:?}" != latest ]; then
    exit 0
fi

# Official branches record base versions by gallery image definition.
publisher_versions="${PUBLISHER_BASE_IMAGE_VERSION_JSON:-./vhdbuilder/publisher_base_image_version.json}"
version=
if [ -s "$publisher_versions" ]; then
    # jq 1.5 accepts truncated input without a value; require one JSON document.
    if ! version=$(jq -sr --arg key "${SIG_SOURCE_IMAGE_NAME:?}" \
        'if length == 1 then .[0][$key] // empty else error("Expected one JSON document") end' "$publisher_versions"); then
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
    if ! versions=$(az sig image-version list-shared \
        --gallery-unique-name "${SIG_SOURCE_GALLERY_UNIQUE_NAME:?}" \
        --gallery-image-definition "${SIG_SOURCE_IMAGE_NAME:?}" \
        --location "$location" \
        --shared-to tenant \
        --query '[].name' --output tsv); then
        echo '##vso[task.logissue type=error]Failed to list ACL image versions.'
        exit 1
    fi

    # Publish currently excludes every ACL version from Azure's latest alias.
    version=$(printf '%s\n' "$versions" | sort -V | tail -n 1)
fi

# shellcheck disable=SC3010
if [[ ! "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    echo '##vso[task.logissue type=error]No numeric ACL image version is available in the build region.'
    exit 1
fi

echo "ACL base image resolved: ${SIG_SOURCE_GALLERY_UNIQUE_NAME}/${SIG_SOURCE_IMAGE_NAME}/${version} in ${location}"
echo "##vso[task.setvariable variable=SIG_SOURCE_IMAGE_VERSION]${version}"
