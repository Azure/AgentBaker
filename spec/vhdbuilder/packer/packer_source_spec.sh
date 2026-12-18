#!/bin/bash
# shellcheck disable=SC2329

Describe 'Azure Linux 3 Kata payload copies'
    Include './parts/linux/cloud-init/artifacts/cse_helpers.sh'
    Include './vhdbuilder/packer/packer_source.sh'

    setup() {
        TEST_ROOT=$(mktemp -d)
        export OS=azurelinux OS_VERSION=3.0 OS_VARIANT=''
        export UBUNTU_RELEASE=unused ENABLE_FIPS=false CPU_ARCH=amd64
        export FEATURE_FLAGS=kata,kata-cc
        SIGNED_FILES='kata-containers.img kata-containers-cc.img kata-containers-igvm.img kata-containers-igvm-debug.img igvm-measurement.cose reference-info-base64'
        ORDINARY_GUEST="$TEST_ROOT/usr/share/kata-containers/kata-containers.img"
        CONFIDENTIAL_DIR="$TEST_ROOT/opt/confidential-containers/share/kata-containers"
        mkdir -p "$TEST_ROOT/home/packer/kata-cc"
        printf 'ordinary guest\n' > "$TEST_ROOT/home/packer/kata-containers.img"
        local file
        for file in $SIGNED_FILES; do
            printf 'signed %s\n' "$file" > "$TEST_ROOT/home/packer/kata-cc/$file"
            chmod 0600 "$TEST_ROOT/home/packer/kata-cc/$file"
        done
    }

    cleanup() {
        rm -rf "$TEST_ROOT"
    }

    # Exercise the real copy helper against a temporary filesystem, skipping
    # unrelated VHD assets. Re-source in a subshell to avoid recursive mocking.
    cpAndMode() {
        case "$1:$2" in
            *kata*|*igvm*|*reference-info*)
                (
                    # shellcheck disable=SC1091
                    . ./vhdbuilder/packer/packer_source.sh
                    cpAndMode "$TEST_ROOT$1" "$TEST_ROOT$2" "$3"
                ) || exit "$?"
                ;;
        esac
    }


    signed_payload_is_intact() {
        local file
        for file in $SIGNED_FILES; do
            cmp "$TEST_ROOT/home/packer/kata-cc/$file" "$CONFIDENTIAL_DIR/$file" || return 1
            [ "$(stat -c '%a' "$CONFIDENTIAL_DIR/$file")" = 644 ] || return 1
        done
        printf 'intact\n'
    }

    ordinary_guest_mode() {
        stat -c '%a' "$ORDINARY_GUEST"
    }

    BeforeEach 'setup'
    AfterEach 'cleanup'

    It 'copies all six signed files with mode 0644 and preserves the ordinary guest'
        When run copyPackerFiles
        The status should be success
        The result of function signed_payload_is_intact should equal intact
        The contents of file "$ORDINARY_GUEST" should equal 'ordinary guest'
        The result of function ordinary_guest_mode should equal 755
    End

    It 'copies only the ordinary guest when confidential Kata is disabled'
        FEATURE_FLAGS=kata
        rm -rf "$TEST_ROOT/home/packer/kata-cc"
        When run copyPackerFiles
        The status should be success
        The contents of file "$ORDINARY_GUEST" should equal 'ordinary guest'
        The path "$CONFIDENTIAL_DIR" should not be exist
    End

    Describe 'missing required signed payload'
        Parameters
            kata-containers.img
            kata-containers-cc.img
            kata-containers-igvm.img
            kata-containers-igvm-debug.img
            igvm-measurement.cose
            reference-info-base64
        End

        It "fails when $1 is absent"
            rm "$TEST_ROOT/home/packer/kata-cc/$1"
            When run copyPackerFiles
            The status should equal 1
            The stderr should include "$TEST_ROOT/home/packer/kata-cc/$1"
        End
    End
End

Describe 'ACL Kata payload copies'
    Include './parts/linux/cloud-init/artifacts/cse_helpers.sh'
    Include './vhdbuilder/packer/packer_source.sh'

    setup() {
        TEST_ROOT=$(mktemp -d)
        GUEST="$TEST_ROOT/opt/aks-sysext/usr/share/kata-containers/kata-containers.img"
        SHIM_LINK="$TEST_ROOT/opt/aks-sysext-rw/usr/local/bin/containerd-shim-kata-v2-rs"
        mkdir -p "$TEST_ROOT/home/packer" "$TEST_ROOT/opt/aks-sysext-rw/usr/local/bin"
        printf 'guest\n' > "$TEST_ROOT/home/packer/kata-containers.img"
    }

    cleanup() {
        rm -rf "$TEST_ROOT"
    }

    # Exercise the real copy helper and ln against a temporary filesystem.
    # Re-source in a subshell to avoid recursive mocking.
    cpAndMode() {
        (
            # shellcheck disable=SC1091
            . ./vhdbuilder/packer/packer_source.sh
            cpAndMode "$TEST_ROOT$1" "$TEST_ROOT$2" "$3"
        ) || exit "$?"
    }

    ln() {
        command ln "$1" "$2" "$TEST_ROOT$3"
    }

    guest_mode() {
        stat -c '%a' "$GUEST"
    }

    shim_link_target() {
        readlink "$SHIM_LINK"
    }

    BeforeEach 'setup'
    AfterEach 'cleanup'

    It 'adds the guest image to the aks-sysext and links the kata-v2 shim from /usr/bin'
        When run copyACLKataFiles
        The status should be success
        The contents of file "$GUEST" should equal 'guest'
        The result of function guest_mode should equal 755
        The result of function shim_link_target should equal /usr/bin/containerd-shim-kata-v2-rs
    End

    It 'fails when the guest image is missing'
        rm "$TEST_ROOT/home/packer/kata-containers.img"
        When run copyACLKataFiles
        The status should equal 1
        The stderr should include "$TEST_ROOT/home/packer/kata-containers.img"
    End

    It 'fails when the writable aks-sysext bin directory is missing'
        rm -r "$TEST_ROOT/opt/aks-sysext-rw"
        When run copyACLKataFiles
        The status should equal 1
        The stderr should include 'containerd-shim-kata-v2-rs'
    End

    Describe 'selection in copyPackerFiles'
        # Only the Kata block of copyPackerFiles, with markers in place of the copies.
        kata_block() {
            # shellcheck disable=SC2016
            eval "$(sed -n '/^  if grep -q "kata" <<< "$FEATURE_FLAGS" && isACL "$OS" "$OS_VARIANT"; then$/,/^  fi$/p' \
                ./vhdbuilder/packer/packer_source.sh)"
        }

        copyACLKataFiles() {
            echo 'ACL Kata copies'
        }

        cpAndMode() {
            echo "copy to $2"
        }

        It 'uses the ACL copies on ACL'
            OS=AZURELINUX OS_VARIANT=AZURECONTAINERLINUX OS_VERSION=3.0.20261209 FEATURE_FLAGS=kata
            When run kata_block
            The status should be success
            The output should equal 'ACL Kata copies'
        End

        It 'keeps the Azure Linux 3 copies on Azure Linux'
            OS=AZURELINUX OS_VARIANT='' OS_VERSION=3.0 FEATURE_FLAGS=kata
            When run kata_block
            The status should be success
            The output should equal 'copy to /usr/share/kata-containers/kata-containers.img'
        End
    End
End
