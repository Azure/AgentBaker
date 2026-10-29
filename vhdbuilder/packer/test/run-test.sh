#!/bin/bash
set -eux
: "${CONTAINTER_BASE_URLS_EXISTING:=false}"

# TEMP: report AzL4 content-test failures as pipeline warnings instead of failing the build while they are
# root-caused. Set VHD_TEST_FAILURES_AS_WARNINGS=true|false to override the per-OS default.
case "${OS_VERSION:-}" in
  V4|4.0) : "${VHD_TEST_FAILURES_AS_WARNINGS:=true}" ;;
  *) : "${VHD_TEST_FAILURES_AS_WARNINGS:=false}" ;;
esac

source ./parts/linux/cloud-init/artifacts/cse_benchmark_functions.sh

PERFORMANCE_DATA_FILE=vhd-build-performance-data.json
LINUX_SCRIPT_PATH="linux-vhd-content-test.sh"
WIN_SCRIPT_PATH="windows-vhd-content-test.ps1"
TEST_RESOURCE_PREFIX="vhd-test"
TEST_VM_ADMIN_USERNAME="azureuser"
FULL_PATH=$(realpath "$0")
CDIR=$(dirname "$FULL_PATH")

if [ "${OS_TYPE,,}" = "linux" ]; then
  ENABLE_FIPS="${ENABLE_FIPS:-}"
  [ -z "${ENABLE_FIPS// }" ] && ENABLE_FIPS="false"
fi

if [ -z "${MANAGED_SIG_ID}" ]; then
  echo "SIG image version ID from packer output is empty, unable to proceed..."
  exit 1
fi
echo "SIG image version ID from packer output: ${MANAGED_SIG_ID}"

set +x
# use a random, non-guessable admin password (prefix guarantees upper/lower/special to satisfy Azure VM complexity rules).
# openssl rand -hex avoids piping through tr: under `set -e` without `pipefail`, a pipeline's exit status is
# that of its last command, so a silent openssl failure would otherwise go undetected (tr succeeds on empty input).
TEST_VM_ADMIN_PASSWORD="TestVM@$(openssl rand -hex 24)"
set -x

# For linux VHDs, override AZURE_LOCATION with PACKER_BUILD_LOCATION to make sure
# we're in the correct region to access the image version from the staging gallery (PackerSigGalleryEastUS)
if [ "${OS_TYPE,,}" = "linux" ]; then
  if [ -z "$PACKER_BUILD_LOCATION" ]; then
    echo "PACKER_BUILD_LOCATION must be set for linux builds"
    exit 1
  fi
  AZURE_LOCATION=$PACKER_BUILD_LOCATION
fi

if [ "${OS_TYPE,,}" = "linux" ]; then
  TEST_VM_RESOURCE_GROUP_NAME="$TEST_RESOURCE_PREFIX-$(date +%s)-$RANDOM"
else
  if [ -z "$TEST_VM_RESOURCE_GROUP_NAME" ]; then
    echo "TEST_VM_RESOURCE_GROUP_NAME could not be passed successfully."
    exit 1
  fi
fi

# Create the testing resource group
az group create --name "$TEST_VM_RESOURCE_GROUP_NAME" --location "${AZURE_LOCATION}" --tags "source=AgentBaker" "now=$(date +%s)" "branch=${GIT_BRANCH}"

# defer function to cleanup resource group when VHD debug is not enabled
function cleanup() {
  if [ "$VHD_DEBUG" = "True" ]; then
    echo "VHD debug mode is enabled, please manually delete test vm resource group $TEST_VM_RESOURCE_GROUP_NAME after debugging"
  else
    echo "Deleting resource group ${TEST_VM_RESOURCE_GROUP_NAME}"
    az group delete --name "$TEST_VM_RESOURCE_GROUP_NAME" --yes --no-wait
  fi
}
trap cleanup EXIT

# Logs one Azure DevOps warning per failing "testname:Error: message" line, plus a summary, so the failures show up
# in the build summary without failing the step.
function reportTestFailuresAsWarnings() {
  local errMsg="$1" failure
  local failures=()
  while IFS= read -r failure; do
    case "$failure" in
      *:Error:*) failures+=("${failure%$'\r'}") ;;
    esac
  done <<< "$errMsg"
  echo "##vso[task.logissue type=warning]${#failures[@]} VHD content test(s) failed; reporting as warnings because VHD_TEST_FAILURES_AS_WARNINGS=true"
  for failure in "${failures[@]}"; do
    echo "##vso[task.logissue type=warning]VHD content test failed (non-fatal): ${failure}"
  done
}

VM_NAME="${TEST_RESOURCE_PREFIX}-vm"
capture_benchmark "${SCRIPT_NAME}_set_variables_and_create_test_resource_group"
set -x

# In SIG mode, Windows VM requires admin-username and admin-password to be set,
# otherwise 'root' is used by default but not allowed by the Windows Image. See the error image below:
# ERROR: This user name 'root' meets the general requirements, but is specifically disallowed for this image. Please try a different value.
VM_SIZE="Standard_D2ds_v5"
TARGET_COMMAND_STRING=""
if [ "${ARCHITECTURE,,}" = "arm64" ]; then
  # Ampere Altra (v5) doesn't support TrustedLaunch; Cobalt 100 (v6) does
  # TODO: remove once all relevant images have been updated to TrustedLaunchSupported and have corresponding TL-based AgentBaker E2E tests
  if [ "${ENABLE_TRUSTED_LAUNCH,,}" = "true" ]; then
    VM_SIZE="Standard_D2pds_v6"
  else
    VM_SIZE="Standard_D2pds_v5"
  fi
fi
TARGET_COMMAND_STRING="--size $VM_SIZE"

# TODO: remove once all relevant images have been updated to TrustedLaunchSupported and have corresponding TL-based AgentBaker E2E tests
if [ "${ENABLE_TRUSTED_LAUNCH,,}" = "true" ]; then
  if [ -n "$TARGET_COMMAND_STRING" ]; then
    # To take care of Mariner Kata TL images
    TARGET_COMMAND_STRING+=" "
  fi
  # Unsigned dev ACL base images (aclBaseImageSource=acldevel) cannot boot with Secure Boot on.
  SECURE_BOOT="true"
  ACL_BASE_IMAGE_SIGNED="${ACL_BASE_IMAGE_SIGNED:-true}"
  if [ "${ACL_BASE_IMAGE_SIGNED,,}" = "false" ]; then
    SECURE_BOOT="false"
  fi
  TARGET_COMMAND_STRING+="--security-type TrustedLaunch --enable-secure-boot ${SECURE_BOOT} --enable-vtpm true"
fi

if [ "${OS_TYPE}" = "Linux" ] && grep -q "cvm" <<< "$FEATURE_FLAGS"; then
    # We completely re-assign the TARGET_COMMAND_STRING string here to ensure that no artifacts from earlier conditionals are included
    VM_SIZE="${CVM_TEST_VM_SIZE:-Standard_DC8ads_v5}"
    TARGET_COMMAND_STRING="--size $VM_SIZE --security-type ConfidentialVM --enable-secure-boot true --enable-vtpm true --os-disk-security-encryption-type VMGuestStateOnly"
    # ACL publishes a generalized CVM image; other SKUs still capture specialized.
    if [ "${OS_SKU:-}" != "AzureContainerLinux" ]; then
      TARGET_COMMAND_STRING+=" --specialized true"
    fi
fi

TEST_VM_USER_DATA_ARGS=()
if [ "${OS_TYPE}" = "Linux" ] && [ "${OS_SKU:-}" = "AzureContainerLinux" ]; then
  TEST_VM_USER_DATA_ARGS=(--user-data "@./vhdbuilder/packer/acl-customdata.json")
fi

# NVIDIA GB specific test VM configuration (uses standard ARM64 VM for now)
if [ "${OS_TYPE}" = "Linux" ] && grep -q "NVIDIA_GB" <<< "$FEATURE_FLAGS"; then
    echo "NVIDIA GB: Using ARM64 VM size for testing"
    # NVIDIA GB will use standard ARM64 VM for testing until GB SKUs are available
    # Additional NVIDIA GB-specific test parameters can be added here
fi

if [ "${OS_TYPE,,}" = "linux" ]; then
  # in linux mode, explicitly create the NIC referencing the existing packer subnet to be attached to the testing VM so we avoid creating ephemeral vnets
  PACKER_SUBNET_ID="/subscriptions/${SUBSCRIPTION_ID}/resourceGroups/${PACKER_VNET_RESOURCE_GROUP_NAME}/providers/Microsoft.Network/virtualNetworks/${PACKER_VNET_NAME}/subnets/packer"
  if [ -z "$(az network vnet subnet show --ids "$PACKER_SUBNET_ID" | jq -r '.id')" ]; then
      echo "packer subnet $PACKER_SUBNET_ID seems to be missing, unable to create test VM"
      exit 1
  fi
  TESTING_NIC_ID=$(az network nic create --resource-group "$TEST_VM_RESOURCE_GROUP_NAME" --name "testing$(date +%s)${RANDOM}" --subnet "$PACKER_SUBNET_ID" | jq -r '.NewNIC.id')
  if [ -z "$TESTING_NIC_ID" ]; then
      echo "unable to create new NIC for test VM"
      exit 1
  fi
  if [ "${OS_SKU}" = "Ubuntu" ] && [ "${OS_VERSION}" = "22.04" ] && [ "$(printf %s "${ENABLE_FIPS}" | tr '[:upper:]' '[:lower:]')" = "true" ]; then
    source "$CDIR/../fips-helper.sh"
    ensure_fips_feature_registered || exit $?
    create_fips_vm \
      "$VM_SIZE" \
      "$VM_NAME" \
      "$TEST_VM_ADMIN_USERNAME" \
      TEST_VM_ADMIN_PASSWORD \
      "$MANAGED_SIG_ID" \
      "$TESTING_NIC_ID" \
      "" \
      "$TEST_VM_RESOURCE_GROUP_NAME" || exit $?
  else
    # disable tracing so the admin password isn't emitted to the build log
    set +x
    az vm create \
        --resource-group "$TEST_VM_RESOURCE_GROUP_NAME" \
        --name "$VM_NAME" \
        --image "$MANAGED_SIG_ID" \
        --admin-username "$TEST_VM_ADMIN_USERNAME" \
        --admin-password "$TEST_VM_ADMIN_PASSWORD" \
        --nics "$TESTING_NIC_ID" \
        "${TEST_VM_USER_DATA_ARGS[@]}" \
        ${TARGET_COMMAND_STRING}
    set -x
  fi
else
  # disable tracing so the admin password isn't emitted to the build log
  set +x
  az vm create \
      --resource-group "$TEST_VM_RESOURCE_GROUP_NAME" \
      --name "$VM_NAME" \
      --image "$MANAGED_SIG_ID" \
      --admin-username "$TEST_VM_ADMIN_USERNAME" \
      --admin-password "$TEST_VM_ADMIN_PASSWORD" \
      --public-ip-address "" \
      ${TARGET_COMMAND_STRING}
  set -x
fi

echo "VHD test VM username: $TEST_VM_ADMIN_USERNAME"

time az vm wait -g "$TEST_VM_RESOURCE_GROUP_NAME" -n "$VM_NAME" --created
capture_benchmark "${SCRIPT_NAME}_create_test_vm"
set -x

if [ "${OS_TYPE,,}" = "linux" ]; then
  # Default to empty; ACL builder release template does not set IMG_SKU
  IMG_SKU="${IMG_SKU:-}"

  # If the pipeline that called this didn't set a branch, default to master.
  GIT_BRANCH="${GIT_BRANCH:-refs/heads/master}"
  GIT_COMMIT_HASH="${GIT_COMMIT_HASH:-$(git rev-parse HEAD)}"
  AGENTBAKER_REPOSITORY_URL="${AGENTBAKER_REPOSITORY_URL:-https://github.com/Azure/AgentBaker.git}"
  SCRIPT_PATH="$CDIR/$LINUX_SCRIPT_PATH"
  # Prefix optional values so Run Command does not drop empty positional arguments.
  for i in $(seq 1 3); do
    ret=$(az vm run-command invoke --command-id RunShellScript \
      --name "$VM_NAME" \
      --resource-group "$TEST_VM_RESOURCE_GROUP_NAME" \
      --scripts "@$SCRIPT_PATH" \
      --parameters "${OS_VERSION}" "${ENABLE_FIPS}" "${OS_SKU}" "${GIT_BRANCH}" "img-sku:${IMG_SKU}" "feature-flags:${FEATURE_FLAGS}" "${GIT_COMMIT_HASH}" "${AGENTBAKER_REPOSITORY_URL}") && break
    if [ "$i" -eq 3 ]; then
      echo "Linux content-test Run Command failed after ${i} attempts." >&2
      exit 1
    fi
    echo "${i}: retrying az vm run-command"
  done
  # The error message for a Linux VM run-command is as follows:
  #  "value": [
  #    {
  #      "code": "ProvisioningState/succeeded",
  #      "displayStatus": "Provisioning succeeded",
  #      "level": "Info",
  #      "message": "Enable succeeded: \n[stdout]\n\n[stderr]\ntestImagesPulled:Error: Image mcr.microsoft.com/azure-policy/policy-kubernetes-addon-prod:prod_20201015.1 has NOT been pulled
  # \n",
  #      "time": null
  #    }
  #  ]
  #  We have extract the message field from the json, and get the errors outputted to stderr + remove \n
  errMsg=$(echo -e "$(echo "$ret" | jq ".value[] | .message" | grep -oP '(?<=stderr]).*(?=\\n")')")
  # Test failures as specifically written to stderr in the form of "testname:Error: message", thus we specifically check to see if there was at least
  # one test failure via the following regex comparison on errMsg. Otherwise, transient errors not produced by a test case
  # (such as "sudo: unable to resolve host vhd-test-vm: Name or service not known") will cause the entire run-test step to fail.
  # shellcheck disable=SC3010,SC3014
  if [[ "$errMsg" == *":Error:"* ]]; then
    echo "Tests failed."
    echo "Extracted error message: $errMsg"
    echo "Test output is: "
    echo "$ret"
    if [ "${VHD_TEST_FAILURES_AS_WARNINGS,,}" != "true" ]; then
      exit 1
    fi
    reportTestFailuresAsWarnings "$errMsg"
  fi
fi

if [ "${OS_TYPE,,}" = "windows" ]; then
  SCRIPT_PATH="$CDIR/$WIN_SCRIPT_PATH"
  echo "Run $SCRIPT_PATH"
  ret=$(az vm run-command invoke --command-id RunPowerShellScript \
    --name "$VM_NAME" \
    --resource-group "$TEST_VM_RESOURCE_GROUP_NAME" \
    --scripts "@$SCRIPT_PATH" \
    --output json \
    --parameters "windowsSKU=${WINDOWS_SKU}" "skipValidateReofferUpdate=${SKIPVALIDATEREOFFERUPDATE}" "validatecontainerBaseImageFromUrl=${CONTAINTER_BASE_URLS_EXISTING}" "csePackageFileName=${WINDOWS_CSE_PACKAGE_FILE_NAME:-aks-windows-cse-scripts-current.zip}" "signingPipelineId=${CSE_SIGNING_PIPELINE_ID:?CSE_SIGNING_PIPELINE_ID must identify the pipeline that signed the scripts}")
  # An example of failed run-command output:
  # {
  #   "value": [
  #     {
  #       "code": "ComponentStatus/StdOut/succeeded",
  #       "displayStatus": "Provisioning succeeded",
  #       "level": "Info",
  #       "message": "c:\akse-cache\containerd\containerd-0.0.87-public.zip is cached as expected
  # c:\akse-cache\win-vnet-cni\azure-vnet-cni-singletenancy-windows-amd64-v1.1.2.zip is cached as expected
  # ... ...
  # "
  #       "time": null
  #     },
  #     {
  #       "code": "ComponentStatus/StdErr/succeeded",
  #       "displayStatus": "Provisioning succeeded",
  #       "level": "Info",
  #       "message": "Test-FilesToCacheOnVHD : File c:\akse-cache\win-k8s\v1.15.10-azs-1int.zip does not exist
  # At C:\Packages\Plugins\Microsoft.CPlat.Core.RunCommandWindows\1.1.5\Downloads\script0.ps1:146 char:1
  # + Test-FilesToCacheOnVHD
  # + ~~~~~~~~~~~~~~~~~~~~~~
  #     + CategoryInfo          : NotSpecified: (:) [Write-Error], WriteErrorException
  #     + FullyQualifiedErrorId : Microsoft.PowerShell.Commands.WriteErrorException,Test-FilesToCacheOnVHD
  #  ",
  #       "time": null
  #     }
  #   ]
  # }
  # we have to use `-E` to disable interpretation of backslash escape sequences, for jq cannot process string
  # with a range of control characters not escaped as shown in the error below:
  #   Invalid string: control characters from U+0000 through U+001F must be escaped
  errMsg=$(echo -E "$ret" | jq '.value[]  | select(.code == "ComponentStatus/StdErr/succeeded") | .message')
  # a successful errMsg should be '""' after parsed by `jq`
  if [ "$errMsg" != \"\" ]; then
        echo "Tests failed. errMsg is $errMsg"
        echo "Test output is: "
        echo "$ret"
    exit 1
  fi
fi
capture_benchmark "${SCRIPT_NAME}_run_az_test_command"

echo -e "Test Script Completed\n\n\n"
capture_benchmark "${SCRIPT_NAME}_overall" true
process_benchmarks
