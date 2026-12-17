#!/bin/bash
# shellcheck disable=SC2329

Describe 'Resolve the ACL base image version'
  setup() {
    SCRIPT_PATH="${PWD}/.pipelines/scripts/resolve-acl-image-version.sh"
    TEST_DIR="${SHELLSPEC_WORKDIR}/acl-image-version.${SHELLSPEC_EXAMPLE_NO}"
    mkdir -p "${TEST_DIR}/vhdbuilder"
    export AZ_CALLS="${TEST_DIR}/az-calls" AZ_STATUS=0 AZ_REQUIRE_TENANT=false
    : > "$AZ_CALLS"
    export AZ_VERSIONS=$'20261202.9.9\t2026-12-02T00:00:00Z'
    AZ_VERSIONS+=$'\n20261130.999999.0\t2026-11-30T00:00:00Z'
    AZ_VERSIONS+=$'\n20261202.10.10\t2026-12-02T00:00:00Z'
    AZ_VERSIONS+=$'\n20261202.10.2\t2026-12-02T00:00:00Z'
    export SYSTEM_PIPELINESTARTTIME='2026-12-03 00:00:00+00:00'
    export SIG_SOURCE_GALLERY_UNIQUE_NAME=shared-acl-gallery
    export SIG_SOURCE_IMAGE_NAME=acl-3.0-amd64 SIG_SOURCE_IMAGE_VERSION=latest
    export PACKER_BUILD_LOCATION=westus3 CVM_PACKER_BUILD_LOCATION=westeurope FEATURE_FLAGS=None ENVIRONMENT=tme
    unset PUBLISHER_BASE_IMAGE_VERSION_JSON
  }
  BeforeEach 'setup'

  az() {
    printf '<%s>\n' "$@" >> "$AZ_CALLS"
    if [ "$AZ_STATUS" -ne 0 ]; then
      echo 'mock Azure CLI lookup failed' >&2
      return "$AZ_STATUS"
    fi
    if [ "$AZ_REQUIRE_TENANT" = true ]; then
      case " $* " in
        *' --shared-to tenant '*) ;;
        *)
          echo 'mock tenant-shared gallery requires tenant visibility' >&2
          return 3
          ;;
      esac
    fi
    case " $* " in
      *' --query [].name '*) printf '%s\n' "$AZ_VERSIONS" | cut -f1 ;;
      *' --query [].[name, publishedDate] '*) printf '%s\n' "$AZ_VERSIONS" ;;
      *) echo 'mock received an unexpected gallery query' >&2; return 2 ;;
    esac
  }

  resolve_version() (
    cd "$TEST_DIR" || exit 1
    export -f az
    bash "$SCRIPT_PATH"
  )

  Describe 'latest versions'
    Parameters
      amd64 None westeurope tme westus3
      arm64 None westeurope tme westus3
      amd64 cvm westeurope tme westeurope
      amd64 other,cvm westeurope tme westeurope
      amd64 cvm '' tme westus3
      amd64 None westeurope prod eastus
      arm64 None westeurope prod eastus
      amd64 cvm westeurope prod eastus
      amd64 other,cvm westeurope PrOd eastus
    End

    It "resolves $1 for $4 in $5 to a concrete version using numeric ordering"
      SIG_SOURCE_IMAGE_NAME="acl-3.0-$1" FEATURE_FLAGS="$2" CVM_PACKER_BUILD_LOCATION="$3" ENVIRONMENT="$4"

      When call resolve_version
      The status should be success
      The output should include '##vso[task.setvariable variable=SIG_SOURCE_IMAGE_VERSION]20261202.10.10'
      The output should include "shared-acl-gallery/acl-3.0-$1/20261202.10.10 in $5"
      The contents of file "$AZ_CALLS" should include '<list-shared>'
      The contents of file "$AZ_CALLS" should include "<acl-3.0-$1>"
      The contents of file "$AZ_CALLS" should include "<$5>"
    End
  End

  Describe 'pipeline start cutoff'
    Parameters
      before 2026-12-03T00:00:00.1234566Z 20261203.1.0
      at 2026-12-03T00:00:00.1234567+00:00 20261202.10.10
      after 2026-12-03T00:00:00.1234568Z 20261202.10.10
    End

    It "selects the right version when a release is published $1 pipeline start"
      SYSTEM_PIPELINESTARTTIME='2026-12-03 01:00:00.1234567+01:00'
      AZ_VERSIONS+=$'\n20261203.1.0\t'"$2"

      When call resolve_version
      The status should be success
      The output should include "##vso[task.setvariable variable=SIG_SOURCE_IMAGE_VERSION]$3"
    End
  End

  It 'fails when no image was published before pipeline start'
    AZ_VERSIONS=$'20261204.1.0\t2026-12-04T00:00:00Z'

    When call resolve_version
    The status should be failure
    The output should include '##vso[task.logissue type=error]No numeric ACL image version'
    The output should not include 'task.setvariable'
  End

  It 'fails rather than using the current time when pipeline start is missing'
    unset SYSTEM_PIPELINESTARTTIME

    When call resolve_version
    The status should be failure
    The output should include '##vso[task.logissue type=error]Invalid or missing pipeline start time'
    The output should not include 'task.setvariable'
  End

  It 'fails when pipeline start cannot be parsed'
    SYSTEM_PIPELINESTARTTIME=not-a-date

    When call resolve_version
    The status should be failure
    The error should include 'invalid date'
    The output should include '##vso[task.logissue type=error]Invalid or missing pipeline start time'
    The output should not include 'task.setvariable'
  End

  It 'fails when an image publication date cannot be parsed'
    AZ_VERSIONS=$'20261203.1.0\tnot-a-date'

    When call resolve_version
    The status should be failure
    The error should include 'invalid date'
    The output should include '##vso[task.logissue type=error]Invalid ACL image publication date'
    The output should not include 'task.setvariable'
  End

  It 'resolves a gallery shared with the build tenant'
    AZ_REQUIRE_TENANT=true

    When call resolve_version
    The status should be success
    The output should include '##vso[task.setvariable variable=SIG_SOURCE_IMAGE_VERSION]20261202.10.10'
  End

  It 'leaves an explicit pin or source override unchanged without querying Azure'
    SIG_SOURCE_IMAGE_VERSION=20261116.1258825.0 AZ_STATUS=1 ENVIRONMENT=prod
    unset SYSTEM_PIPELINESTARTTIME

    When call resolve_version
    The status should be success
    The output should equal ''
    The contents of file "$AZ_CALLS" should equal ''
  End

  Describe 'recorded official builds'
    setup_official() {
      export BUILD_SOURCEBRANCH=refs/heads/official/20261116
      unset SYSTEM_PIPELINESTARTTIME
      AZ_STATUS=3
      printf '%s\n' '{"acl-3.0-amd64":"20261116.1258825.0","acl-3.0-arm64":"20261116.1258830.0"}' \
        > "${TEST_DIR}/vhdbuilder/publisher_base_image_version.json"
    }
    BeforeEach 'setup_official'

    Describe 'architecture records'
      Parameters
        amd64 None 20261116.1258825.0 0
        arm64 None 20261116.1258830.0 0
        amd64 cvm 20261116.1258825.0 3
      End

      It "restores $1/$2 to $3 without querying Azure"
        SIG_SOURCE_IMAGE_NAME="acl-3.0-$1" FEATURE_FLAGS="$2" AZ_STATUS="$4"

        When call resolve_version
        The status should be success
        The output should include "##vso[task.setvariable variable=SIG_SOURCE_IMAGE_VERSION]$3"
        The contents of file "$AZ_CALLS" should equal ''
      End
    End

    It 'preserves an explicit numeric override over the recorded version'
      SIG_SOURCE_IMAGE_VERSION=20261013.1223148.0

      When call resolve_version
      The status should be success
      The output should equal ''
      The contents of file "$AZ_CALLS" should equal ''
    End

    It 'honors the configured release metadata path'
      export PUBLISHER_BASE_IMAGE_VERSION_JSON="${TEST_DIR}/recorded.json"
      mv "${TEST_DIR}/vhdbuilder/publisher_base_image_version.json" "$PUBLISHER_BASE_IMAGE_VERSION_JSON"

      When call resolve_version
      The status should be success
      The output should include '##vso[task.setvariable variable=SIG_SOURCE_IMAGE_VERSION]20261116.1258825.0'
      The contents of file "$AZ_CALLS" should equal ''
    End

    It 'rejects a nonnumeric record without publishing a version or querying Azure'
      printf '%s\n' '{"acl-3.0-amd64":"latest"}' > "${TEST_DIR}/vhdbuilder/publisher_base_image_version.json"

      When call resolve_version
      The status should be failure
      The output should include '##vso[task.logissue type=error]No numeric ACL image version'
      The output should not include 'task.setvariable'
      The contents of file "$AZ_CALLS" should equal ''
    End

    Describe 'malformed release metadata'
      Parameters
        incomplete-object '{'
        incomplete-array '['
        incomplete-value '{"acl-3.0-amd64":'
        multiple-documents '{}{}'
        whitespace ' '
        empty-file ''
        null-document 'null'
        null-entry '{"acl-3.0-amd64":null}'
        false-entry '{"acl-3.0-amd64":false}'
        numeric-entry '{"acl-3.0-amd64":42}'
        empty-entry '{"acl-3.0-amd64":""}'
      End

      It "fails on malformed release metadata ($1) without querying Azure"
        AZ_STATUS=0
        printf '%s' "$2" > "${TEST_DIR}/vhdbuilder/publisher_base_image_version.json"

        When call resolve_version
        The status should be failure
        The error should include 'error'
        The output should include '##vso[task.logissue type=error]Failed to read recorded ACL image versions.'
        The output should not include 'task.setvariable'
        The contents of file "$AZ_CALLS" should equal ''
      End
    End
  End

  Describe 'release metadata without a version for this image'
    Parameters
      missing '{}'
    End

    It "resolves latest for a $1 entry"
      printf '%s\n' "$2" > "${TEST_DIR}/vhdbuilder/publisher_base_image_version.json"

      When call resolve_version
      The status should be success
      The output should include '##vso[task.setvariable variable=SIG_SOURCE_IMAGE_VERSION]20261202.10.10'
      The contents of file "$AZ_CALLS" should include '<list-shared>'
    End
  End

  Describe 'unusable gallery results'
    Parameters
      ''
      None
      20261202.invalid.0
    End

    It "fails without a fallback or output variable for '$1'"
      AZ_VERSIONS="$1"
      if [ -n "$AZ_VERSIONS" ]; then
        AZ_VERSIONS+=$'\t2026-12-02T00:00:00Z'
      fi

      When call resolve_version
      The status should be failure
      The output should include '##vso[task.logissue type=error]No numeric ACL image version'
      The output should not include 'task.setvariable'
    End
  End

  It 'fails explicitly when the gallery lookup fails'
    AZ_STATUS=3

    When call resolve_version
    The status should be failure
    The error should include 'mock Azure CLI lookup failed'
    The output should include '##vso[task.logissue type=error]Failed to list ACL image versions'
    The output should not include 'task.setvariable'
  End

  It 'includes resolver-only changes in the Linux VHD PR trigger'
    When call sed -n '/^  paths:/,/^    exclude:/p' .pipelines/.vsts-vhd-builder.yaml
    The output should include '    - .pipelines/scripts/resolve-acl-image-version.sh'
  End
End
