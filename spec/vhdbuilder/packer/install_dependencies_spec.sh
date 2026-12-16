#!/bin/bash
# shellcheck disable=SC2016
set -o pipefail

eval "$(sed -n '/^installAndConfigureArtifactStreaming() {/,/^}/p' vhdbuilder/packer/install-dependencies.sh)"

Describe 'installAndConfigureArtifactStreaming'
  setup_artifact_streaming() {
    ARTIFACT_STREAMING_CALLS="$(mktemp)"
    VHD_LOGS_FILEPATH="$(mktemp)"
    OS="UBUNTU"
    OS_VARIANT=""
  }
  cleanup_artifact_streaming() {
    command rm -f ./acr-mirror.rpm ./acr-mirror-arm64.rpm
    rm -f "$ARTIFACT_STREAMING_CALLS" "$VHD_LOGS_FILEPATH"
  }
  BeforeEach 'setup_artifact_streaming'
  AfterEach 'cleanup_artifact_streaming'

  isARM64() {
    echo "${TEST_ARM64:-0}"
  }
  isACL() {
    [ "$OS" = "AZURECONTAINERLINUX" ] ||
      { [ "$OS" = "AZURELINUX" ] && [ "$OS_VARIANT" = "AZURECONTAINERLINUX" ]; }
  }
  retrycmd_curl_file() {
    echo "retrycmd_curl_file $*" >> "$ARTIFACT_STREAMING_CALLS"
    : > "$4"
  }
  apt_get_install() {
    echo "apt_get_install $*" >> "$ARTIFACT_STREAMING_CALLS"
  }
  dnf_install() {
    echo "dnf_install $*" >> "$ARTIFACT_STREAMING_CALLS"
  }
  downloadSysextFromVersion() {
    echo "downloadSysextFromVersion $*" >> "$ARTIFACT_STREAMING_CALLS"
    return "${DOWNLOAD_RC:-0}"
  }
  rm() {
    echo "rm $*" >> "$ARTIFACT_STREAMING_CALLS"
    command rm "$@"
  }

  Describe 'caches the combined sysext without installing RPMs or rewriting OCI tags'
    Parameters
      "AZURECONTAINERLINUX" "" "x86-64" 0
      "AZURECONTAINERLINUX" "" "arm64" 1
      "AZURELINUX" "AZURECONTAINERLINUX" "x86-64" 0
      "AZURELINUX" "AZURECONTAINERLINUX" "arm64" 1
    End
    It "caches the $3 artifact for $1 $2"
      OS="$1"
      OS_VARIANT="$2"
      TEST_ARM64="$4"
      version=$(jq -r '.Packages[] | select(.name == "acr-mirror") | .downloadURIs.azurecontainerlinux.current.versionsV2[0].latestVersion' parts/common/components.json)
      url=$(jq -r '.Packages[] | select(.name == "acr-mirror") | .downloadURIs.azurecontainerlinux.current.downloadURL' parts/common/components.json)
      url=${url//\$\{version\}/$version}
      url=${url//\$\{SYSTEMD_ARCH\}/$3}
      When call installAndConfigureArtifactStreaming "$url" "$version"
      The contents of file "$ARTIFACT_STREAMING_CALLS" should equal "downloadSysextFromVersion artifact-streaming mcr.microsoft.com/azurecontainerregistry/v2/artifact-streaming-sysext:${version}-$3"
      The status should be success
    End
  End

  It 'fails when the combined sysext cannot be cached'
    OS="AZURECONTAINERLINUX"
    DOWNLOAD_RC=1
    When run installAndConfigureArtifactStreaming "mcr.microsoft.com/azurecontainerregistry/v2/artifact-streaming-sysext:v1.0.0-1-azlinux3-x86-64" "v1.0.0-1-azlinux3"
    The status should equal 1
  End
End

Describe 'extractAndCacheCoreDnsBinary'
  # Run under bash -eux with failure reporting, the same way Packer runs install-dependencies.sh.
  run_extract_coredns() {
    local dir="${SHELLSPEC_TMPBASE}/coredns"
    rm -rf "$dir" && mkdir -p "$dir"
    {
      echo '#!/bin/bash'
      echo 'set -euo pipefail'
      echo "source '${PWD}/vhdbuilder/scripts/linux/tool_installs.sh'"
      echo 'enablePackerFailureReporting'
      sed -n '/^extractAndCacheCoreDnsBinary() {/,/^}/p' "${PWD}/vhdbuilder/packer/install-dependencies.sh"
      echo "LOCALDNS_BINARY_PATH='${dir}/localdns'"
      echo "VHD_LOGS_FILEPATH='${dir}/vhd.log'"
      echo "MOUNT_FAILURES=$1"
      echo "FAIL_COPY=${2:-false}"
      echo "FAIL_SORT=${3:-false}"
      echo "MOUNT_DIR='${dir}/mnt'"
      echo 'sleep() { :; }'
      echo 'mktemp() { mkdir -p "$MOUNT_DIR" && echo "$MOUNT_DIR"; }'
      echo 'sort() { if [ "$FAIL_SORT" = true ]; then return 1; fi; command sort "$@"; }'
      echo 'cp() { if [ "$FAIL_COPY" = true ]; then return 1; fi; command cp "$@"; }'
      echo 'ctr() {'
      echo '  case "$3 $4" in'
      echo '    "images list") echo "mcr.microsoft.com/oss/kubernetes/coredns:v1.12.0-1" ;;'
      echo '    "images mount")'
      echo '      if [ "$MOUNT_FAILURES" -gt 0 ]; then MOUNT_FAILURES=$((MOUNT_FAILURES - 1)); return 1; fi'
      echo '      mkdir -p "$6/usr/bin" && echo coredns > "$6/usr/bin/coredns" ;;'
      echo '    "images unmount") echo "unmount $5" >> "$VHD_LOGS_FILEPATH" ;;'
      echo '  esac'
      echo '}'
      echo 'extractAndCacheCoreDnsBinary'
      echo 'echo "coredns: $(cat "$LOCALDNS_BINARY_PATH/coredns")"'
    } > "${dir}/step.sh"
    bash -eux "${dir}/step.sh"
  }

  It 'retries a failed mount instead of exiting on the retry counter'
    When run run_extract_coredns 1
    The status should eq 0
    The output should eq "coredns: coredns"
    The stderr should include "Failed to mount"
  End

  It 'stops after three failed mount attempts'
    When run run_extract_coredns 3
    The status should eq 1
    The output should start with "##vso[task.logissue type=error]step.sh failed with exit code 1 in extractAndCacheCoreDnsBinary"
    The stderr should include "after 3 attempts"
  End

  It 'reports one ADO error when it fails before a mount directory exists'
    When run run_extract_coredns 0 false true
    The status should eq 1
    The output should start with "##vso[task.logissue type=error]step.sh failed with exit code 1 in extractAndCacheCoreDnsBinary"
    The lines of output should eq 1
    The stderr should be present
  End

  It 'unmounts, removes the mount directory and reports one ADO error when the copy fails'
    When run run_extract_coredns 0 true
    The status should eq 1
    The output should start with "##vso[task.logissue type=error]step.sh failed with exit code 1 in extractAndCacheCoreDnsBinary"
    The lines of output should eq 1
    The stderr should include "Failed to copy coredns binary"
    The contents of file "${SHELLSPEC_TMPBASE}/coredns/vhd.log" should include "unmount ${SHELLSPEC_TMPBASE}/coredns/mnt"
    The path "${SHELLSPEC_TMPBASE}/coredns/mnt" should not be exist
  End
End
