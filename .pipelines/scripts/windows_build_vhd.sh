#!/bin/bash
set -euo pipefail
# Don't echo commands to the console, as this will cause Azure DevOps to do odd things with setvariable.
set +x

# This script builds a windows VHD. It has the following steps:
# 1. Validate the source branch. Releasable VHDs must be created from branches with the right name: windows/vYYYYMMDD
# 2. Set ENV vars for use later in the script
#
#
# The script uses and sets several environment variables:
# Uses:
# * DRY_RUN (will overwrite the value in the pipeline)
# * BRANCH - the git branch name
# * IS_RELEASE_PIPELINE
# * SIG_GALLERY_NAME (will overwrite the value in the pipeline)
# * SIG_IMAGE_NAME_PREFIX (will overwrite the value in the pipeline)
# * SIG_IMAGE_VERSION (will overwrite the value in the pipeline)
# * WINDOWS_SKU
# * USE_RELEASE_DATE
#
# Outputs:
# * MODE - the build mode. Is always set to "windowsVhdMode" as this is the windows pipeline.
# * SKIPVALIDATEREOFFERUPDATE - is always set to True
# * BUILD_DATE


# First we validate the branch. Production VHDs must be created from branches of the form
# windows/vYYYYMMDD. TME release-candidate builds are the only non-release builds allowed to
# run with DRY_RUN=False, since they also generate publishing info for later testing/promotion.
configure_windows_build_mode() {
  local environment="${ENVIRONMENT:-}"
  local generate_publishing_info="${GENERATE_PUBLISHING_INFO:-False}"
  local is_tme_release_candidate="False"
  if [ "${environment,,}" = "tme" ] && [ "${generate_publishing_info,,}" = "true" ]; then
    is_tme_release_candidate="True"
  fi

  echo "Checking SourceBranch: ${BRANCH}"

  if [ -z "${IS_RELEASE_PIPELINE:-}" ]; then
    if echo "${BRANCH}" | grep -E '^refs/heads/windows/v[[:digit:]]{8}$' > /dev/null; then
      echo "The branch ${BRANCH} is a release branch. Setting IS_RELEASE_PIPELINE to True."
      export IS_RELEASE_PIPELINE="True"
      echo "##vso[task.setvariable variable=IS_RELEASE_PIPELINE]True"
    else
      echo "The branch ${BRANCH} is not a release branch. Setting IS_RELEASE_PIPELINE to False."
      export IS_RELEASE_PIPELINE="False"
      echo "##vso[task.setvariable variable=IS_RELEASE_PIPELINE]False"
    fi
  fi

  if [ "${IS_RELEASE_PIPELINE}" = "True" ]; then
    if [ "${DRY_RUN}" = "True" ]; then
      echo "This is a test build triggered from the release pipeline"
      export SIG_FOR_PRODUCTION="False"
      echo "##vso[task.setvariable variable=SIG_FOR_PRODUCTION]False"
      return
    fi

    echo "This is a release build triggered from the release pipeline. DRY_RUN=${DRY_RUN}"
    if ! echo "${BRANCH}" | grep -E '^refs/heads/windows/v[[:digit:]]{8}$' > /dev/null; then
      echo "The branch ${BRANCH} is not a release branch. Please use a branch with the format windows/vYYYYMMDD."
      return 1
    fi
    # TME release candidates are tested from the builder gallery by AgentBaker E2E, so the
    # builder SIG image must not be deleted by cleanup. Builder gallery GC removes it later.
    if [ "${is_tme_release_candidate}" = "True" ]; then
      echo "This is a TME release-candidate build from a release branch. Retaining the builder SIG image."
      export SIG_FOR_PRODUCTION="False"
      echo "##vso[task.setvariable variable=SIG_FOR_PRODUCTION]False"
      return
    fi
    export SIG_FOR_PRODUCTION="True"
    echo "##vso[task.setvariable variable=SIG_FOR_PRODUCTION]True"
    return
  fi

  export SIG_FOR_PRODUCTION="False"
  echo "##vso[task.setvariable variable=SIG_FOR_PRODUCTION]False"

  if [ "${is_tme_release_candidate}" = "True" ]; then
    echo "This is a TME release-candidate build. Preserving DRY_RUN=${DRY_RUN} and retaining the builder SIG image."
    return
  fi

  echo "This is a test build triggered from the test pipeline"
  export DRY_RUN="True"
  echo "##vso[task.setvariable variable=DRY_RUN]${DRY_RUN}"
}

# Packer's WinRM file upload sends about 6 KB per command. The aks-node-controller binary took
# 15+ minutes and failed intermittently, so stage it in blob storage like vhd-scanning.sh does
# for Linux, and let the build VM download it with its managed identity.
# Uses CLASSIC_BLOB or BLOB_STORAGE_NAME, BUILD_ID, WINDOWS_SKU.
# Sets ANC_STORAGE_ACCOUNT_NAME, ANC_BLOB_NAME, AKS_NODE_CONTROLLER_URL.
ANC_CONTAINER_NAME="vhd-scans"
ANC_LOCAL_PATH="aks-node-controller/bin/aks-node-controller-windows-amd64.exe"
stage_aks_node_controller() {
  local blob_url_regex='^https://[^/]+\.blob\.core\.windows\.net/vhds?$'
  # shellcheck disable=SC3010
  if [[ "${CLASSIC_BLOB:-}" =~ $blob_url_regex ]]; then
    ANC_STORAGE_ACCOUNT_NAME="${CLASSIC_BLOB#https://}"
    ANC_STORAGE_ACCOUNT_NAME="${ANC_STORAGE_ACCOUNT_NAME%%.*}"
  elif [ -n "${BLOB_STORAGE_NAME:-}" ]; then
    ANC_STORAGE_ACCOUNT_NAME="${BLOB_STORAGE_NAME}"
  else
    echo "##vso[task.logissue type=error]Set the CLASSIC_BLOB or BLOB_STORAGE_NAME pipeline variable to stage aks-node-controller for the VHD build VM."
    return 1
  fi

  ANC_BLOB_NAME="aks-node-controller-${BUILD_ID}-${WINDOWS_SKU}.exe"
  echo "Uploading ${ANC_LOCAL_PATH} to ${ANC_STORAGE_ACCOUNT_NAME}/${ANC_CONTAINER_NAME}/${ANC_BLOB_NAME}"
  az storage blob upload --account-name "${ANC_STORAGE_ACCOUNT_NAME}" --container-name "${ANC_CONTAINER_NAME}" \
    --name "${ANC_BLOB_NAME}" --file "${ANC_LOCAL_PATH}" --overwrite --auth-mode login --only-show-errors
  export AKS_NODE_CONTROLLER_URL="https://${ANC_STORAGE_ACCOUNT_NAME}.blob.core.windows.net/${ANC_CONTAINER_NAME}/${ANC_BLOB_NAME}"
}

delete_staged_aks_node_controller() {
  if [ -n "${ANC_BLOB_NAME:-}" ]; then
    az storage blob delete --account-name "${ANC_STORAGE_ACCOUNT_NAME}" --container-name "${ANC_CONTAINER_NAME}" \
      --name "${ANC_BLOB_NAME}" --auth-mode login --only-show-errors || echo "Failed to delete staged blob ${ANC_BLOB_NAME}"
  fi
}

configure_windows_build_mode

export MODE="windowsVhdMode"
echo "Set build mode to $MODE"
echo "##vso[task.setvariable variable=MODE]$MODE"

echo "Original SIG_GALLERY_NAME: ${SIG_GALLERY_NAME:-}"
echo "Original SIG_IMAGE_NAME_PREFIX: ${SIG_IMAGE_NAME_PREFIX:-}"
echo "Original SIG_IMAGE_VERSION: ${SIG_IMAGE_VERSION:-}"

# -n is "not empty"
if [ -n "${SIG_GALLERY_NAME:-}" ] && [ -n "${SIG_IMAGE_NAME_PREFIX:-}" ] && [ -n "${SIG_IMAGE_VERSION:-}" ]; then
    echo "All of Name, Prefix, and Version have been set"
    export SIG_IMAGE_NAME="${SIG_IMAGE_NAME_PREFIX}-${WINDOWS_SKU}"
else
    echo "At least on of the name, prefix or version are empty. Overwriting all values. "
    export SIG_IMAGE_VERSION="$(date +"%y%m%d").$(date +"%H%M%S").$RANDOM"
    export SIG_IMAGE_NAME="windows-${WINDOWS_SKU}"
    export SIG_GALLERY_NAME="PackerSigGalleryEastUS"

    export WS_SKU=$(echo $WINDOWS_SKU | tr '-' '_')
fi

if [ "${USE_RELEASE_DATE:-}" = "False" ]; then
  echo "use current date as build date";  BUILD_DATE=$(date +"%y%m%d")
else
  echo "use release date as build date"
  echo "${RELEASE_DATE:-}" | grep -E '[[:digit:]]{6}'
  if (( $? != 0 )); then
    echo "The release date ${RELEASE_DATE} is not valid date. Release date format: YYMMDD."
    exit 1
  fi
  export BUILD_DATE=${RELEASE_DATE}
fi
echo "Default BUILD_DATE is $BUILD_DATE"
if [ -n "${CUSTOM_BUILD_DATE:-}" ]; then
  echo "set BUILD_DATE to ${CUSTOM_BUILD_DATE}"
  export BUILD_DATE=${CUSTOM_BUILD_DATE}
fi

echo "Modified SIG_IMAGE_VERSION: ${SIG_IMAGE_VERSION}"
echo "Modified SIG_IMAGE_NAME: ${SIG_IMAGE_NAME}"
echo "Modified SIG_GALLERY_NAME: ${SIG_GALLERY_NAME}"
echo "Set build date to $BUILD_DATE"
echo "Use CSE pacakge at URI: ${WINDOWS_CSE_PACKAGE_URI}"

trap delete_staged_aks_node_controller EXIT
stage_aks_node_controller

# Finally, we invoke packer to build the VHD.
packer init ./vhdbuilder/packer/packer-plugin.pkr.hcl
packer version
./vhdbuilder/packer/produce-packer-settings.sh
packer build -timestamp-ui -var-file=vhdbuilder/packer/settings.json vhdbuilder/packer/windows/windows-vhd-builder-sig.json | tee -a packer-output

export OS_DISK_URI="$(cat packer-output | grep -a "OSDiskUri:" | cut -d " " -f 2)"
export MANAGED_SIG_ID="$(cat packer-output | grep -a "ManagedImageSharedImageGalleryId:" | cut -d " " -f 2)"

echo "Found OS_DISK_URI: ${OS_DISK_URI}"
echo "Found MANAGED_SIG_ID: ${MANAGED_SIG_ID}"

# if bash is echoing the commands, then ADO processes both the echo of the command to set the variable and the command itself.
# This causes super odd behavior in ADO.
set +x
echo "##vso[task.setvariable variable=SIG_GALLERY_NAME]$SIG_GALLERY_NAME"
echo "##vso[task.setvariable variable=SIG_IMAGE_NAME]$SIG_IMAGE_NAME"
echo "##vso[task.setvariable variable=SIG_IMAGE_VERSION]$SIG_IMAGE_VERSION"
echo "##vso[task.setvariable variable=SKIPVALIDATEREOFFERUPDATE]True"
echo "##vso[task.setvariable variable=BUILD_DATE]$BUILD_DATE"
echo "##vso[task.setvariable variable=DRY_RUN]${DRY_RUN}"
echo "##vso[task.setvariable variable=WINDOWS_CSE_PACKAGE_URI]${WINDOWS_CSE_PACKAGE_URI}"
echo "##vso[task.setvariable variable=OS_DISK_URI]${OS_DISK_URI}"
echo "##vso[task.setvariable variable=MANAGED_SIG_ID]${MANAGED_SIG_ID}"
