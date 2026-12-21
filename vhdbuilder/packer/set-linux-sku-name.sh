#!/bin/bash
set -euo pipefail

: "${FEATURE_FLAGS:?must be non-empty to set SKU name}"
: "${OS_VERSION:?must be non-empty to set SKU name}"
: "${HYPERV_GENERATION:?must be non-empty to set SKU name}"
: "${ARCHITECTURE:?must be non-empty to set SKU name}"
: "${ENABLE_FIPS:?must be non-empty to set SKU name}"
: "${OS_SKU:?must be non-empty to set SKU name}"
: "${TRUSTED_LAUNCH_SUPPORTED:?must be non-empty to set SKU name}"

SKU_NAME="${OS_VERSION//./}"

# shellcheck disable=SC3010
if [[ "$FEATURE_FLAGS" == *minimal* ]]; then
    SKU_NAME+="minimal"
fi
if [[ "${HYPERV_GENERATION,,}" = "v2" ]]; then
    SKU_NAME+="gen2"
fi
if [[ "${ARCHITECTURE,,}" = "arm64" ]]; then
    SKU_NAME+="arm64"
fi
# shellcheck disable=SC3010
if [[ "$FEATURE_FLAGS" == *NVIDIA_GB* ]]; then
    SKU_NAME+="gb"
fi
if [[ "${ENABLE_FIPS,,}" = "true" ]]; then
    SKU_NAME+="fips"
fi
# shellcheck disable=SC3010
if [[ "$FEATURE_FLAGS" == *cvm* ]]; then
    SKU_NAME+="CVM"
fi

case "$OS_SKU" in
    AzureContainerLinux)
        # for now we continue to include "TL" within the SKU name of Azure Conainer Linux images
        # TODO: revisit this for existing images - new ACL images shouldn't include "TL" in their SKU names
        if [[ "${TRUSTED_LAUNCH_SUPPORTED}" == "True" ]]; then
            SKU_NAME+="TL"
        fi
        ;;
    CBLMariner|AzureLinux|AzureLinuxOSGuard|Flatcar) ;;
    *) SKU_NAME+="containerd" ;;
esac

echo "##vso[task.setvariable variable=SKU_NAME]$SKU_NAME"
echo "##vso[task.setvariable variable=SKU_NAME;isOutput=true]$SKU_NAME"
echo "Set SKU_NAME to $SKU_NAME"
