#!/bin/bash

# Preserve the pre-e16274fa66 caller and marker check to exercise old VHD behavior.
set +o pipefail
ERR_VHD_FILE_NOT_FOUND=65
ERR_CLEANUP_CONTAINER_IMAGES=214
VHD_LOGS_FILEPATH=/opt/azure/vhd-install.complete

if [ -f /opt/azure/containers/provision.complete ]; then
    echo "already provisioned"
    exit 0
fi
if [ -f /opt/azure/containers/base_prep.complete ]; then
    echo "skipping completed basePrep"
    exit 0
fi

getInstallModeAndCleanupContainerImages() {
    local IS_VHD=$2
    if [ ! -f "$VHD_LOGS_FILEPATH" ] && [ "${IS_VHD,,}" = "true" ]; then
        echo "Using VHD distro but file $VHD_LOGS_FILEPATH not found"
        exit $ERR_VHD_FILE_NOT_FOUND
    fi
    if [ -f "$VHD_LOGS_FILEPATH" ]; then
        echo false
    else
        echo true
    fi
}

FULL_INSTALL_REQUIRED=$(getInstallModeAndCleanupContainerImages false "$IS_VHD" | tail -1)
if [ "$?" -ne 0 ]; then
    echo "Failed to get the install mode and cleanup container images"
    exit "$ERR_CLEANUP_CONTAINER_IMAGES"
fi
printf 'baked install mode=%s\n' "$FULL_INSTALL_REQUIRED"
