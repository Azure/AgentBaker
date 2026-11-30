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

  It 'rejects a non-dry-run release build from a non-release branch'
    IS_RELEASE_PIPELINE="True"
    When call configure_windows_build_mode
    The status should be failure
    The output should include "Please use a branch with the format windows/vYYYYMMDD"
  End
End

Describe 'prepare_windows_packer_template'
  WINDOWS_BUILD_SCRIPT="./.pipelines/scripts/windows_build_vhd.sh"
  BASE_TEMPLATE="./vhdbuilder/packer/windows/windows-vhd-builder-sig.json"

  BeforeAll "eval \"\$(sed -n '/^prepare_windows_packer_template()/,/^}/p' \"${WINDOWS_BUILD_SCRIPT}\")\""

  setup() {
    OUTPUT_DIR="${SHELLSPEC_WORKDIR}/windows-template.${SHELLSPEC_EXAMPLE_NO}"
    mkdir -p "${OUTPUT_DIR}"
    unset CONFIDENTIAL_VM_SUPPORTED
  }
  BeforeEach 'setup'

  It 'uses the base template unchanged without Confidential VM support'
    When call prepare_windows_packer_template "${BASE_TEMPLATE}" "${OUTPUT_DIR}"
    The status should be success
    The output should equal "${BASE_TEMPLATE}"
    The file "${OUTPUT_DIR}/windows-vhd-builder-sig.json" should not be exist
  End

  publishes_via_managed_image() {
    prepare_windows_packer_template "${BASE_TEMPLATE}" "${OUTPUT_DIR}" >/dev/null &&
      jq -e --slurpfile base "${BASE_TEMPLATE}" '
        (.builders[0].managed_image_name == "{{user `sig_image_name`}}-{{user `captured_sig_version`}}") and
        (.builders[0].managed_image_resource_group_name == "{{user `resource_group_name`}}") and
        (.builders[0] | del(.managed_image_name, .managed_image_resource_group_name)) == $base[0].builders[0] and
        .provisioners == $base[0].provisioners
      ' "${OUTPUT_DIR}/windows-vhd-builder-sig.json" >/dev/null
  }

  It 'publishes a Confidential VM capable image through a managed image'
    CONFIDENTIAL_VM_SUPPORTED="True"
    When call publishes_via_managed_image
    The status should be success
  End
End
