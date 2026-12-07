#!/bin/bash
# shellcheck disable=SC2329

Describe 'create_windows_storage_account'
  Include './vhdbuilder/packer/produce-packer-settings-functions.sh'

  setup() {
    TEST_DIR="${SHELLSPEC_WORKDIR}/windows-storage.${SHELLSPEC_EXAMPLE_NO}"
    mkdir -p "${TEST_DIR}"
    STORAGE_ACCOUNT_NAME="aksimagestest"
    AZURE_RESOURCE_GROUP_NAME="test-rg"
    AZURE_LOCATION="eastus"
    CREATE_TIME="1234567890"
    NAME_AVAILABLE="true"
  }
  BeforeEach 'setup'

  az() {
    case "$1 $2 $3" in
      'storage account check-name')
        printf '{"nameAvailable":%s}\n' "${NAME_AVAILABLE}"
        ;;
      'storage account create')
        printf '%s\n' "$@" > "${TEST_DIR}/account-args"
        ;;
      'storage container create')
        printf '%s\n' "$@" > "${TEST_DIR}/container-args"
        ;;
      *)
        echo "Unexpected az command: $*" >&2
        return 1
        ;;
    esac
  }

  It 'explicitly disables anonymous blob access and keeps authenticated container creation'
    When call create_windows_storage_account
    The status should be success
    The output should include "creating new storage account ${STORAGE_ACCOUNT_NAME}"
    The contents of file "${TEST_DIR}/account-args" should include "$(printf '%s\n' --allow-blob-public-access false)"
    The contents of file "${TEST_DIR}/account-args" should include "$(printf '%s\n' --allow-shared-key-access false)"
    The contents of file "${TEST_DIR}/account-args" should include "$(printf '%s\n' --min-tls-version TLS1_2)"
    The contents of file "${TEST_DIR}/container-args" should include "$(printf '%s\n' --auth-mode login)"
  End

  It 'does not recreate an existing storage account or container'
    NAME_AVAILABLE="false"

    When call create_windows_storage_account
    The status should be success
    The output should equal "storage account ${STORAGE_ACCOUNT_NAME} already exists."
    The file "${TEST_DIR}/account-args" should not be exist
    The file "${TEST_DIR}/container-args" should not be exist
  End
End
