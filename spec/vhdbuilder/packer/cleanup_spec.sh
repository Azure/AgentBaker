#!/bin/bash
# shellcheck disable=SC2329

Describe 'Windows production SIG cleanup'
  setup_environment() {
    export MODE="windowsVhdMode"
    export SIG_FOR_PRODUCTION="True"
    export DRY_RUN="False"
    export SIG_IMAGE_NAME="windows-2022-containerd"
    export SIG_IMAGE_VERSION="261207.120000.1234"
    export SIG_GALLERY_NAME="PackerSigGalleryEastUS"
    export AZURE_RESOURCE_GROUP_NAME="aksvhdtmebuildrg"
    export TEST_VM_RESOURCE_GROUP_NAME="cleanup-test-rg"
    export PKR_RG_NAME="" IMAGE_NAME="" IMPORTED_IMAGE_NAME="" SA_NAME=""
    export PERFORMANCE_DATA_FILE=""
    FAIL_AZ_COMMAND=""
  }
  BeforeEach 'setup_environment'

  az() {
    case "$*" in
      "group show --name cleanup-test-rg") ;;
      "storage account list -g aksvhdtmebuildrg") echo '[]' ;;
      "sig image-version list "*)
        echo '[{"name":"261207.120000.1234"},{"name":"261207.110000.5678"}]'
        ;;
      "sig image-version show "*|"sig image-definition show "*)
        echo '{"id":"mock-image-id"}'
        ;;
      "sig image-version delete "*|"sig image-version wait "*|"sig image-definition delete "*|"sig image-definition wait "*)
        echo "az $*"
        if [ "$3" = "$FAIL_AZ_COMMAND" ]; then
          echo "mock Azure $3 failure" >&2
          return 1
        fi
        ;;
      *)
        echo "Unexpected az call: $*" >&2
        return 1
        ;;
    esac
  }

  run_cleanup() {
    . ./vhdbuilder/packer/cleanup.sh
  }

  It 'deletes only its own version while preserving an overlapping candidate and the shared definition'
    When run run_cleanup
    The status should be success
    The output should include 'az sig image-version delete -e 261207.120000.1234 -i windows-2022-containerd -r PackerSigGalleryEastUS -g aksvhdtmebuildrg'
    The output should include 'az sig image-version wait --deleted --timeout 300 -e 261207.120000.1234 -i windows-2022-containerd -r PackerSigGalleryEastUS -g aksvhdtmebuildrg'
    The output should not include 'az sig image-version delete -e 261207.110000.5678'
    The output should not include 'az sig image-definition delete'
    The stderr should not include 'Unexpected az call'
  End

  It 'fails without deleting images when the build version is missing'
    unset SIG_IMAGE_VERSION
    When run run_cleanup
    The status should be failure
    The stderr should include 'SIG_IMAGE_VERSION must be set for Windows production cleanup'
    The output should not include 'az sig image-version delete'
    The output should not include 'az sig image-definition delete'
  End

  Parameters
    'delete'
    'wait'
  End

  It 'fails when Azure deletion or its wait fails'
    FAIL_AZ_COMMAND="$1"
    When run run_cleanup
    The status should be failure
    The stderr should include "mock Azure $1 failure"
    The output should not include 'Packer cleanup successfully completed'
  End
End
