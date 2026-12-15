#!/bin/bash
# shellcheck disable=SC2329

Describe 'configureUbuntuBuildSnapshot'
  BeforeAll "eval \"\$(sed -n '/^configureUbuntuBuildSnapshot()/,/^}/p' './vhdbuilder/packer/pre-install-dependencies.sh')\""

  setup_snapshot() {
    TEST_DIR=$(mktemp -d)
    APT_DIR="${TEST_DIR}/apt"
    SNAPSHOT_TIMESTAMP=20261201T000000Z
    mkdir -p "${APT_DIR}/sources.list.d"
  }

  cleanup_snapshot() {
    rm -rf "$TEST_DIR"
  }

  BeforeEach 'setup_snapshot'
  AfterEach 'cleanup_snapshot'

  Describe 'legacy sources'
    Parameters
      '22.04' 'jammy' 'http://azure.archive.ubuntu.com/ubuntu/'
      '22.04' 'jammy' 'http://ports.ubuntu.com/ubuntu-ports'
      '24.04' 'noble' 'https://archive.ubuntu.com/ubuntu'
      '26.04' 'resolute' 'http://us.archive.ubuntu.com/ubuntu/'
    End

    It "pins legacy sources for $1 using $3"
      printf 'deb [arch=amd64,arm64] %s %s main restricted\ndeb-src https://security.ubuntu.com/ubuntu/ %s-security main\n' \
        "$3" "$2" "$2" > "${APT_DIR}/sources.list"
      printf 'deb https://snapshot.ubuntu.com/ubuntu/%s %s-updates universe\n' \
        "$SNAPSHOT_TIMESTAMP" "$2" > "${APT_DIR}/sources.list.d/updates.list"

      When call configureUbuntuBuildSnapshot "$1" "$SNAPSHOT_TIMESTAMP" "$APT_DIR"

      The status should be success
      The contents of file "${APT_DIR}/sources.list" should equal "deb [arch=amd64,arm64] https://snapshot.ubuntu.com/ubuntu/${SNAPSHOT_TIMESTAMP} $2 main restricted
deb-src https://snapshot.ubuntu.com/ubuntu/${SNAPSHOT_TIMESTAMP} $2-security main"
      The contents of file "${APT_DIR}/sources.list.d/updates.list" should equal "deb https://snapshot.ubuntu.com/ubuntu/${SNAPSHOT_TIMESTAMP} $2-updates universe"
    End
  End

  Describe 'deb822 sources'
    Parameters
      '24.04' 'noble' 'amd64' 'http://azure.archive.ubuntu.com/ubuntu/'
      '24.04' 'noble' 'arm64' 'http://ports.ubuntu.com/ubuntu-ports/'
      '26.04' 'resolute' 'amd64' 'https://archive.ubuntu.com/ubuntu'
      '26.04' 'resolute' 'arm64' 'https://ports.ubuntu.com/ubuntu-ports'
    End

    It "pins deb822 sources for $1 $3 without changing other fields"
      cat > "${APT_DIR}/sources.list.d/ubuntu.sources" <<EOF
Types: deb deb-src
URIs: $4 https://security.ubuntu.com/ubuntu/
Suites: $2 $2-updates $2-security $2-backports
Components: main restricted universe multiverse
Architectures: $3
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg
EOF

      When call configureUbuntuBuildSnapshot "$1" "$SNAPSHOT_TIMESTAMP" "$APT_DIR"

      The status should be success
      The contents of file "${APT_DIR}/sources.list.d/ubuntu.sources" should equal "Types: deb deb-src
URIs: https://snapshot.ubuntu.com/ubuntu/${SNAPSHOT_TIMESTAMP} https://snapshot.ubuntu.com/ubuntu/${SNAPSHOT_TIMESTAMP}
Suites: $2 $2-updates $2-security $2-backports
Components: main restricted universe multiverse
Architectures: $3
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg"
    End
  End

  It 'repins existing snapshots and handles deb822 continuation lines'
    printf 'Types: deb\nURIs:\n https://snapshot.ubuntu.com/ubuntu/20261101T000000Z/\nSuites: noble\n' \
      > "${APT_DIR}/sources.list.d/ubuntu.sources"

    When call configureUbuntuBuildSnapshot '24.04' "$SNAPSHOT_TIMESTAMP" "$APT_DIR"

    The status should be success
    The contents of file "${APT_DIR}/sources.list.d/ubuntu.sources" should equal "Types: deb
URIs:
 https://snapshot.ubuntu.com/ubuntu/${SNAPSHOT_TIMESTAMP}
Suites: noble"
  End

  It 'preserves comments, third-party repositories, and Ubuntu Pro repositories'
    cat > "${APT_DIR}/sources.list" <<'EOF'
# deb http://archive.ubuntu.com/ubuntu/ noble main
deb https://packages.microsoft.com/ubuntu/24.04/prod noble main
deb https://esm.ubuntu.com/apps/ubuntu noble-apps-security main
deb https://esm.ubuntu.com/fips/ubuntu noble main
deb https://archive.ubuntu.com/ubuntu-extra noble main
EOF
    cp "${APT_DIR}/sources.list" "${TEST_DIR}/original"
    echo 'URIs: http://archive.ubuntu.com/ubuntu/' > "${APT_DIR}/sources.list.d/ubuntu.sources"

    When call configureUbuntuBuildSnapshot '24.04' "$SNAPSHOT_TIMESTAMP" "$APT_DIR"

    The status should be success
    The contents of file "${APT_DIR}/sources.list" should equal "$(cat "${TEST_DIR}/original")"
  End

  Describe 'builds without snapshot pinning'
    Parameters
      '22.04' ''
      '24.04' ''
      '26.04' ''
      '20.04' '20261201T000000Z'
    End

    It "leaves sources unchanged for release '$1' and timestamp '$2'"
      echo 'deb http://archive.ubuntu.com/ubuntu/ jammy main' > "${APT_DIR}/sources.list"

      When call configureUbuntuBuildSnapshot "$1" "$2" "$APT_DIR"

      The status should be success
      The contents of file "${APT_DIR}/sources.list" should equal 'deb http://archive.ubuntu.com/ubuntu/ jammy main'
    End
  End

  It 'rejects malformed timestamps without modifying sources'
    echo 'URIs: http://archive.ubuntu.com/ubuntu/' > "${APT_DIR}/sources.list.d/ubuntu.sources"

    When call configureUbuntuBuildSnapshot '26.04' '2026/12/01' "$APT_DIR"

    The status should be failure
    The stderr should include 'Invalid Ubuntu build snapshot timestamp'
    The contents of file "${APT_DIR}/sources.list.d/ubuntu.sources" should equal 'URIs: http://archive.ubuntu.com/ubuntu/'
  End

  Describe 'missing archive sources'
    Parameters
      ''
      '# deb http://archive.ubuntu.com/ubuntu/ noble main'
      'deb https://packages.microsoft.com/ubuntu/24.04/prod noble main'
    End

    It 'fails when no Ubuntu archive sources can be pinned'
      echo "$1" > "${APT_DIR}/sources.list"

      When call configureUbuntuBuildSnapshot '24.04' "$SNAPSHOT_TIMESTAMP" "$APT_DIR"

      The status should be failure
      The stderr should include 'No Ubuntu archive sources found'
    End
  End

  It 'fails when the source directory is absent'
    When call configureUbuntuBuildSnapshot '26.04' "$SNAPSHOT_TIMESTAMP" "${TEST_DIR}/missing"

    The status should be failure
    The stderr should include 'No Ubuntu archive sources found'
  End

  It 'propagates failures to rewrite sources'
    echo 'deb http://archive.ubuntu.com/ubuntu/ jammy main' > "${APT_DIR}/sources.list"
    sed() { return 1; }

    When call configureUbuntuBuildSnapshot '22.04' "$SNAPSHOT_TIMESTAMP" "$APT_DIR"

    The status should be failure
    The stderr should include 'Failed to pin Ubuntu APT sources'
  End
End

Describe 'snapshot initialization before build dependencies'
  setup_initialization() {
    OS=UBUNTU
    OS_VERSION=26.04
    VHD_BUILD_TIMESTAMP=20261201T000000Z
    MINIMAL_IMAGE=true
    SNAPSHOT_STATUS=0
    UPDATE_STATUS=0
  }
  BeforeEach 'setup_initialization'

  isUbuntu() { [ "$1" = UBUNTU ]; }
  isMinimalImage() { [ "$MINIMAL_IMAGE" = true ]; }
  configureUbuntuBuildSnapshot() { echo "snapshot $1 $2"; return "$SNAPSHOT_STATUS"; }
  apt_get_update() { echo apt-update; return "$UPDATE_STATUS"; }
  installJq() { echo install-jq; }
  installMinimalBuildDeps() { echo install-minimal-deps; }
  capture_benchmark() { :; }
  copyPackerFiles() { :; }

  run_initialization() {
    eval "$(sed -n '/^if isUbuntu .* && \[ -n/,/^# Update rsyslog configuration/p' './vhdbuilder/packer/pre-install-dependencies.sh')"
  }

  Describe 'pinned Ubuntu builds'
    Parameters
      '22.04' 'false'
      '24.04' 'false'
      '26.04' 'false'
      '26.04' 'true'
    End

    It "refreshes snapshot metadata before installing dependencies on $1 (minimal=$2)"
      OS_VERSION="$1"
      MINIMAL_IMAGE="$2"
      expected="snapshot $1 $VHD_BUILD_TIMESTAMP
apt-update
install-jq"
      if [ "$MINIMAL_IMAGE" = true ]; then
        expected="${expected}
install-minimal-deps"
      fi
      When run run_initialization
      The status should be success
      The output should equal "$expected"
    End
  End

  It 'does not initialize a snapshot when no timestamp is set'
    VHD_BUILD_TIMESTAMP=''
    When run run_initialization
    The status should be success
    The output should equal "install-jq
install-minimal-deps"
  End

  It 'does not initialize an Ubuntu snapshot for other distributions'
    OS=AZURELINUX
    When run run_initialization
    The status should be success
    The output should equal 'install-jq'
  End

  It 'stops before installing dependencies when snapshot configuration fails'
    SNAPSHOT_STATUS=1
    When run run_initialization
    The status should be failure
    The output should equal "snapshot $OS_VERSION $VHD_BUILD_TIMESTAMP"
  End

  It 'stops before installing dependencies when the metadata refresh fails'
    UPDATE_STATUS=1
    When run run_initialization
    The status should be failure
    The output should equal "snapshot $OS_VERSION $VHD_BUILD_TIMESTAMP
apt-update"
  End
End

Describe 'Trident ACL Agent startup'
  setup_agent_startup() {
    MOCK_ENABLE_STATUS=0
  }
  BeforeEach 'setup_agent_startup'

  isACL() {
    [ "$1" = 'AZURELINUX' ] && [ "$2" = 'AZURECONTAINERLINUX' ]
  }

  enableTridentACLAgent() {
    echo 'enableTridentACLAgent'
    return "$MOCK_ENABLE_STATUS"
  }

  capture_benchmark() {
    echo "benchmark $*"
  }

  run_agent_startup() (
    export OS="$1" OS_VARIANT="$2" SCRIPT_NAME=pre-install-dependencies
    # shellcheck disable=SC2016
    eval "$(sed -n '/^if isACL "\$OS" "\$OS_VARIANT"; then$/,/^fi$/p' './vhdbuilder/packer/pre-install-dependencies.sh')"
  )

  It 'activates the ACL startup trigger and records its benchmark'
    When call run_agent_startup AZURELINUX AZURECONTAINERLINUX
    The status should be success
    The output should equal "enableTridentACLAgent
benchmark pre-install-dependencies_enable_trident_acl_agent"
  End

  Parameters
    UBUNTU ''
    AZURELINUX ''
  End

  It 'leaves non-ACL startup unchanged'
    When call run_agent_startup "$1" "$2"
    The status should be success
    The output should equal ''
  End

  It 'fails the build when startup activation fails'
    MOCK_ENABLE_STATUS=7
    When call run_agent_startup AZURELINUX AZURECONTAINERLINUX
    The status should equal 1
    The output should equal 'enableTridentACLAgent'
  End
End

Describe 'installAzureLinuxArm64DualKernel'
  BeforeAll "eval \"\$(sed -n '/^installAzureLinuxArm64DualKernel()/,/^}/p' './vhdbuilder/packer/pre-install-dependencies.sh')\""

  setup_dual_kernel() {
    TEST_DIR=$(mktemp -d)
    BOOT_DIR="${TEST_DIR}/boot"
    GRUB_MODULE_SOURCE="${TEST_DIR}/grub-modules"
    MOCK_KERNEL_HWE_INSTALLED=false
    MOCK_GRUB_EFI_BINARY_VERSION="2.06-27.azl3"

    mkdir -p "$GRUB_MODULE_SOURCE" "$BOOT_DIR/grub2"
    echo "smbios" > "$GRUB_MODULE_SOURCE/smbios.mod"
  }

  cleanup_dual_kernel() {
    rm -rf "$TEST_DIR"
  }

  dnf_install() {
    echo "dnf_install $*"
    if [ "${*: -1}" = "kernel-hwe" ]; then
      MOCK_KERNEL_HWE_INSTALLED=true
    fi
  }

  rpm() {
    if [ "$1" = "-ql" ]; then
      echo "/boot/vmlinuz-$2"
      return 0
    fi
    if [ "$1" = "-q" ] && [ "$2" = "--queryformat" ]; then
      case "${*: -1}" in
        grub2-efi-binary) echo "$MOCK_GRUB_EFI_BINARY_VERSION" ;;
        grub2|grub2-efi) echo "2.06-27.azl3" ;;
      esac
      return 0
    fi
    if [ "$1" = "-q" ] && [ "$2" = "kernel-hwe" ] && [ "$MOCK_KERNEL_HWE_INSTALLED" != "true" ]; then
      return 1
    fi
    return 0
  }

  grub2-mkconfig() {
    echo "grub2-mkconfig $*"
    touch "$2"
  }

  BeforeEach 'setup_dual_kernel'
  AfterEach 'cleanup_dual_kernel'

  It 'installs HWE and package-owned GRUB modules without staging copies'
    When call installAzureLinuxArm64DualKernel "$BOOT_DIR" "$GRUB_MODULE_SOURCE"

    The status should be success
    The output should include "dnf_install 30 1 600 kernel-hwe"
    The output should include "dnf_install 30 1 600 grub2-efi"
    The output should include "grub2-mkconfig -o ${BOOT_DIR}/grub2/grub.cfg"
    The contents of file "${GRUB_MODULE_SOURCE}/smbios.mod" should equal "smbios"
    The path "${BOOT_DIR}/grub2/arm64-efi" should not be exist
  End

  Parameters
    "mismatched GRUB versions"  "GRUB package versions do not match"
    "missing SMBIOS module" "smbios.mod is missing"
  End

  It "rejects $1"
    case "$1" in
      "mismatched GRUB versions") MOCK_GRUB_EFI_BINARY_VERSION="2.06-28.azl3" ;;
      "missing SMBIOS module") rm "$GRUB_MODULE_SOURCE/smbios.mod" ;;
    esac

    When call installAzureLinuxArm64DualKernel "$BOOT_DIR" "$GRUB_MODULE_SOURCE"

    The status should be failure
    The error should include "$2"
    The output should not include "grub2-mkconfig"
    The path "${BOOT_DIR}/grub2/arm64-efi" should not be exist
  End
End
