#!/bin/bash

Describe 'configure_windows_build_mode'
  WINDOWS_BUILD_SCRIPT="./.pipelines/scripts/windows_build_vhd.sh"

  BeforeAll "eval \"\$(sed -n '/^configure_windows_build_mode()/,/^}/p' \"${WINDOWS_BUILD_SCRIPT}\")\""

  setup_environment() {
    BRANCH="refs/heads/main"
    DRY_RUN="False"
    ENVIRONMENT="test"
    GENERATE_PUBLISHING_INFO="False"
    unset IS_RELEASE_PIPELINE
    unset SIG_FOR_PRODUCTION
  }

  BeforeEach 'setup_environment'

  It 'keeps normal non-release builds in dry-run mode'
    When call configure_windows_build_mode
    The status should be success
    The variable IS_RELEASE_PIPELINE should eq "False"
    The variable SIG_FOR_PRODUCTION should eq "False"
    The variable DRY_RUN should eq "True"
    The output should be present
  End

  It 'allows TME release-candidate builds to generate publishing info without deleting the builder SIG'
    ENVIRONMENT="tme"
    GENERATE_PUBLISHING_INFO="True"
    When call configure_windows_build_mode
    The status should be success
    The variable IS_RELEASE_PIPELINE should eq "False"
    The variable SIG_FOR_PRODUCTION should eq "False"
    The variable DRY_RUN should eq "False"
    The output should include "TME release-candidate build"
  End

  It 'accepts the configured TME publishing mode values case-insensitively'
    ENVIRONMENT="tme"
    GENERATE_PUBLISHING_INFO="true"
    When call configure_windows_build_mode
    The status should be success
    The variable SIG_FOR_PRODUCTION should eq "False"
    The variable DRY_RUN should eq "False"
    The output should be present
  End

  It 'keeps TME builds in dry-run mode when publishing info is disabled'
    ENVIRONMENT="tme"
    When call configure_windows_build_mode
    The status should be success
    The variable SIG_FOR_PRODUCTION should eq "False"
    The variable DRY_RUN should eq "True"
    The output should be present
  End

  It 'marks a non-dry-run release-branch build for production'
    BRANCH="refs/heads/windows/v20260818"
    When call configure_windows_build_mode
    The status should be success
    The variable IS_RELEASE_PIPELINE should eq "True"
    The variable SIG_FOR_PRODUCTION should eq "True"
    The variable DRY_RUN should eq "False"
    The output should be present
  End

  It 'retains the builder SIG for TME release-candidate builds from a release branch'
    BRANCH="refs/heads/windows/v20261116"
    ENVIRONMENT="tme"
    GENERATE_PUBLISHING_INFO="True"
    When call configure_windows_build_mode
    The status should be success
    The variable IS_RELEASE_PIPELINE should eq "True"
    The variable SIG_FOR_PRODUCTION should eq "False"
    The variable DRY_RUN should eq "False"
    The output should include "Retaining the builder SIG image"
  End

  It 'rejects a TME release-candidate build from a non-release branch when IS_RELEASE_PIPELINE is set'
    IS_RELEASE_PIPELINE="True"
    ENVIRONMENT="tme"
    GENERATE_PUBLISHING_INFO="True"
    When call configure_windows_build_mode
    The status should be failure
    The output should include "Please use a branch with the format windows/vYYYYMMDD"
  End

  It 'rejects a non-dry-run release build from a non-release branch'
    IS_RELEASE_PIPELINE="True"
    When call configure_windows_build_mode
    The status should be failure
    The output should include "Please use a branch with the format windows/vYYYYMMDD"
  End
End

Describe 'stage_aks_node_controller'
  WINDOWS_BUILD_SCRIPT="./.pipelines/scripts/windows_build_vhd.sh"

  BeforeAll "eval \"\$(sed -n '/^ANC_CONTAINER_NAME=/,/^}/p' \"${WINDOWS_BUILD_SCRIPT}\")\""

  az() { echo "az $*"; }

  setup_stage_environment() {
    BUILD_ID="123"
    WINDOWS_SKU="2025-gen2"
    unset CLASSIC_BLOB BLOB_STORAGE_NAME AKS_NODE_CONTROLLER_URL
  }

  BeforeEach 'setup_stage_environment'

  It 'uses the storage account from CLASSIC_BLOB'
    CLASSIC_BLOB="https://winvhdbuilder.blob.core.windows.net/vhds"
    BLOB_STORAGE_NAME="ignored"
    When call stage_aks_node_controller
    The status should be success
    The output should include "--account-name winvhdbuilder --container-name vhd-scans --name aks-node-controller-123-2025-gen2.exe"
    The variable AKS_NODE_CONTROLLER_URL should eq "https://winvhdbuilder.blob.core.windows.net/vhd-scans/aks-node-controller-123-2025-gen2.exe"
  End

  It 'falls back to BLOB_STORAGE_NAME when CLASSIC_BLOB is not a vhd container URL'
    CLASSIC_BLOB="https://other.example.com/vhd"
    BLOB_STORAGE_NAME="vhdbuildertest"
    When call stage_aks_node_controller
    The status should be success
    The output should include "--account-name vhdbuildertest"
    The variable AKS_NODE_CONTROLLER_URL should eq "https://vhdbuildertest.blob.core.windows.net/vhd-scans/aks-node-controller-123-2025-gen2.exe"
  End

  It 'fails when no storage account is configured'
    When call stage_aks_node_controller
    The status should be failure
    The output should include "Set the CLASSIC_BLOB or BLOB_STORAGE_NAME pipeline variable"
    The variable AKS_NODE_CONTROLLER_URL should be undefined
  End
End
