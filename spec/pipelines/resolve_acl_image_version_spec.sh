#!/bin/bash
# shellcheck disable=SC2329

Describe 'Resolve the ACL base image version'
  setup() {
    SCRIPT_PATH="${PWD}/.pipelines/scripts/resolve-acl-image-version.sh"
    TEST_DIR="${SHELLSPEC_WORKDIR}/acl-image-version.${SHELLSPEC_EXAMPLE_NO}"
    mkdir -p "${TEST_DIR}/vhdbuilder"
    export AZ_CALLS="${TEST_DIR}/az-calls" AZ_STATUS=0 AZ_REQUIRE_TENANT=false
    : > "$AZ_CALLS"
    export SYSTEM_PIPELINESTARTTIME='2026-12-03 00:00:00+00:00'
    export AZ_VERSIONS='[{"name":"20261202.10.10","excludeFromLatest":false,"publishedDate":"2026-12-02T00:00:00Z"}]'
    export SIG_SOURCE_GALLERY_UNIQUE_NAME=ae6ab47f-1fc9-4b67-8f82-4636119119c9-ACL
    export ACL_RESOLVED_RELEASE_ID=10
    export ACL_RESOLVED_AMD64_VERSION=20261202.10.10 ACL_RESOLVED_ARM64_VERSION=20261202.10.10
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
      *' --output tsv '*)
        case "$AZ_VERSIONS" in
          \[*) jq -r '.[] | [.name, .publishedDate] | @tsv' <<< "$AZ_VERSIONS" ;;
          *) printf '%s\n' "$AZ_VERSIONS" ;;
        esac ;;
      *) printf '%s\n' "$AZ_VERSIONS" ;;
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

    It "validates the frozen $1 version for $4 in $5"
      SIG_SOURCE_IMAGE_NAME="acl-3.0-$1" FEATURE_FLAGS="$2" CVM_PACKER_BUILD_LOCATION="$3" ENVIRONMENT="$4"

      When call resolve_version
      The status should be success
      The output should include '##vso[task.setvariable variable=SIG_SOURCE_IMAGE_VERSION]20261202.10.10'
      The output should include "acl-3.0-$1/20261202.10.10 in $5"
      The contents of file "$AZ_CALLS" should include '<list-shared>'
      The contents of file "$AZ_CALLS" should include "<acl-3.0-$1>"
      The contents of file "$AZ_CALLS" should include "<$5>"
    End
  End

  Describe 'pipeline start cutoff'
    Parameters
      before 2026-12-03T00:00:00.1234566Z 0
      at 2026-12-03T00:00:00.1234567+00:00 1
      after 2026-12-03T00:00:00.1234568Z 1
    End

    It "validates the frozen version published $1 pipeline start"
      SYSTEM_PIPELINESTARTTIME='2026-12-03 01:00:00.1234567+01:00'
      AZ_VERSIONS='[{"name":"20261202.10.10","excludeFromLatest":false,"publishedDate":"'"$2"'"}]'

      When call resolve_version
      The status should equal "$3"
      if [ "$3" -eq 0 ]; then
        The output should include '##vso[task.setvariable variable=SIG_SOURCE_IMAGE_VERSION]20261202.10.10'
      else
        The output should include 'The frozen ACL release version was not published before pipeline start.'
        The output should not include 'task.setvariable'
      fi
    End
  End

  It 'fails when the frozen image was published after pipeline start'
    AZ_VERSIONS='[{"name":"20261202.10.10","excludeFromLatest":false,"publishedDate":"2026-12-04T00:00:00Z"}]'

    When call resolve_version
    The status should be failure
    The output should include 'The frozen ACL release version was not published before pipeline start.'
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
    AZ_VERSIONS='[{"name":"20261202.10.10","excludeFromLatest":false,"publishedDate":"not-a-date"}]'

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

  It 'preserves latest lookup for the separate development source'
    SIG_SOURCE_GALLERY_UNIQUE_NAME=035db282-f1c8-4ce7-b78f-2a7265d5398c-ACLDEVEL
    SIG_SOURCE_IMAGE_NAME=acldevel ACL_RESOLVED_RELEASE_ID=
    AZ_VERSIONS=$'0.20261202.9\t2026-12-02T00:00:00Z\n0.20261202.10\t2026-12-02T00:00:00Z'

    When call resolve_version
    The status should be success
    The output should include '##vso[task.setvariable variable=SIG_SOURCE_IMAGE_VERSION]0.20261202.10'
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

  Describe 'a frozen release that is unavailable in the build region'
    Parameters
      absent '[]'
      hidden '[{"name":"20261202.10.10","excludeFromLatest":true}]'
      unknown-visibility '[{"name":"20261202.10.10"}]'
      null-visibility '[{"name":"20261202.10.10","excludeFromLatest":null}]'
      newer-only '[{"name":"20261202.10.11","excludeFromLatest":false}]'
    End

    It "fails without reselecting or publishing an output variable for '$1'"
      AZ_VERSIONS="$2"

      When call resolve_version
      The status should be failure
      The output should include '##vso[task.logissue type=error]The frozen ACL release version is not present and explicitly unhidden'
      The output should not include 'task.setvariable'
    End
  End

  It 'does not independently select a newer release that appeared after the pair was frozen'
    AZ_VERSIONS='[
      {"name":"20261202.10.10","excludeFromLatest":false,"publishedDate":"2026-12-02T00:00:00Z"},
      {"name":"20261203.99.0","excludeFromLatest":false,"publishedDate":"2026-12-04T00:00:00Z"}
    ]'

    When call resolve_version
    The status should be success
    The output should include '##vso[task.setvariable variable=SIG_SOURCE_IMAGE_VERSION]20261202.10.10'
    The output should not include '20261203.99.0'
  End

  It 'fails before lookup when the resolver job supplied no release ID'
    ACL_RESOLVED_RELEASE_ID=

    When call resolve_version
    The status should be failure
    The output should include '##vso[task.logissue type=error]The frozen ACL release ID is missing or invalid.'
    The output should not include 'task.setvariable'
    The contents of file "$AZ_CALLS" should equal ''
  End

  It 'fails before lookup when the frozen architecture version is missing'
    ACL_RESOLVED_AMD64_VERSION=

    When call resolve_version
    The status should be failure
    The output should include '##vso[task.logissue type=error]No numeric ACL image version'
    The output should not include 'task.setvariable'
    The contents of file "$AZ_CALLS" should equal ''
  End

  It 'fails explicitly when the gallery lookup fails'
    AZ_STATUS=3

    When call resolve_version
    The status should be failure
    The error should include 'mock Azure CLI lookup failed'
    The output should include '##vso[task.logissue type=error]Failed to list ACL image versions'
    The output should not include 'task.setvariable'
  End

  It 'rejects a frozen version from a different release before lookup'
    ACL_RESOLVED_AMD64_VERSION=20261202.11.10

    When call resolve_version
    The status should be failure
    The output should include 'The frozen ACL version does not match the release ID.'
    The output should not include 'task.setvariable'
    The contents of file "$AZ_CALLS" should equal ''
  End

  It 'includes resolver-only changes in the Linux VHD PR trigger'
    When call sed -n '/^  paths:/,/^    exclude:/p' .pipelines/.vsts-vhd-builder.yaml
    The output should include '    - .pipelines/scripts/resolve-acl-image-version.sh'
  End
End
