#!/bin/bash
# shellcheck disable=SC2016,SC2034,SC2329

Describe 'tool_installs.sh'
    UBUNTU_OS_NAME="UBUNTU"
    Include "./vhdbuilder/scripts/linux/tool_installs.sh"

    Describe 'configureSSHService'
        systemctl() {
            case "$1" in
                "is-active")
                    if  [ "$3" = "ssh" ]; then
                        [ "${MOCK_SSH_SERVICE_ACTIVE:-false}" = "true" ] && return 0 || return 1
                    elif [ "$3" = "ssh.socket" ]; then
                        [ "${MOCK_SSH_SOCKET_ACTIVE:-false}" = "true" ] && return 0 || return 1
                    fi
                    ;;
                "is-enabled")
                    if  [ "$3" = "ssh.service" ]; then
                        [ "${MOCK_SSH_SERVICE_ENABLED:-false}" = "true" ] && return 0 || return 1
                    elif [ "$3" = "ssh.socket" ]; then
                        [ "${MOCK_SSH_SOCKET_ENABLED:-false}" = "true" ] && return 0 || return 1
                    fi
                    ;;
                "disable")
                    echo "systemctl disable called with: $*"
                    return 0
                    ;;
                *) return 0 ;;
            esac
        }

        systemctlEnableAndStart() {
            echo "systemctlEnableAndStart called with: $1"
            return 0
        }

        rm() {
            echo "rm called with: $1"
        }

        semverCompare() {
            # return 1 if MOCK_VERSION_COMPARE is 1, else return 0
            if [ "$MOCK_VERSION_COMPARE" = "1" ]; then
                return 1
            fi
            return 0
        }

        It 'handles non-Ubuntu OS correctly'
            When call configureSSHService "MARINER"
            The status should be success
        End

        It 'handles Ubuntu versions before 22.10 correctly'
            MOCK_VERSION_COMPARE=0
            When call configureSSHService "UBUNTU" "22.04"
            The status should be success
        End

        It 'handles Ubuntu 24.04 when service is already enabled'
            MOCK_VERSION_COMPARE=1
            MOCK_SSH_SERVICE_ENABLED="true"
            MOCK_SSH_SERVICE_ACTIVE="true"
            When call configureSSHService "UBUNTU" "24.04"
            The stdout should include "SSH service successfully reconfigured and started"
            The status should be success
        End

        It 'properly configures SSH for Ubuntu 24.04 with active socket'
            MOCK_VERSION_COMPARE=1
            MOCK_SSH_SOCKET_ACTIVE="true"
            MOCK_SSH_SERVICE_ENABLED="false"
            MOCK_SSH_SERVICE_ACTIVE="true"
            When call configureSSHService "UBUNTU" "24.04"
            The stdout should include "systemctlEnableAndStart called with: ssh"
            The status should be success
        End

        It 'returns error when SSH service fails to start'
            MOCK_VERSION_COMPARE=1
            MOCK_SSH_SOCKET_ACTIVE="true"
            MOCK_SSH_SERVICE_ENABLED="false"
            MOCK_SSH_SERVICE_ACTIVE="false"
            When call configureSSHService "UBUNTU" "24.04"
            The stdout should include "systemctlEnableAndStart called with: ssh"
            The status should equal 1
        End
    End

    Describe 'Packer failure reporting'
        # Run the script the same way Packer runs provisioner scripts.
        run_packer_script() {
            local script="${SHELLSPEC_TMPBASE}/packer-step.sh"
            {
                echo '#!/bin/bash'
                echo "source '${PWD}/vhdbuilder/scripts/linux/tool_installs.sh'"
                echo 'enablePackerFailureReporting'
                echo 'failInFunction() { echo before; false; echo after; }'
                echo 'exitInFunction() { echo "$1" | grep -q missing || exit 1; }'
                echo 'returnFromFunction() { return 1; }'
                printf '%s\n' "$1"
            } > "$script"
            bash -eux "$script"
        }

        It 'reports a set -e failure inside a function'
            When run run_packer_script 'failInFunction'
            The status should eq 1
            The line 1 of output should eq "before"
            The line 2 of output should eq "##vso[task.logissue type=error]packer-step.sh failed with exit code 1 in failInFunction (packer-step.sh), called from packer-step.sh:7: false"
            The lines of output should eq 2
            The stderr should not include "##vso"
        End

        It 'reports exit 1 inside a function'
            When run run_packer_script 'exitInFunction value'
            The status should eq 1
            The output should eq "##vso[task.logissue type=error]packer-step.sh failed with exit code 1 in exitInFunction (packer-step.sh), called from packer-step.sh:7: exit 1"
            The stderr should not include "##vso"
        End

        It 'reports the top-level call of a function that returns non-zero'
            When run run_packer_script 'returnFromFunction'
            The status should eq 1
            The output should eq "##vso[task.logissue type=error]packer-step.sh failed with exit code 1 at packer-step.sh:7: returnFromFunction"
            The stderr should not include "##vso"
        End

        It 'reports a failing top-level command and keeps its exit code'
            When run run_packer_script 'ls /nonexistent-packer-path'
            The status should be failure
            The output should start with "##vso[task.logissue type=error]packer-step.sh failed with exit code"
            The output should end with "at packer-step.sh:7: ls /nonexistent-packer-path"
            The stderr should include "No such file or directory"
        End

        It 'points to the trace for a top-level command that fails with || exit 1'
            When run run_packer_script 'false || exit 1'
            The status should eq 1
            The output should eq "##vso[task.logissue type=error]packer-step.sh failed with exit code 1 in packer-step.sh: exit 1 (see the output and '+' trace lines above for the cause)"
            The stderr should include "+ false"
        End

        It 'prints nothing when the script succeeds'
            When run run_packer_script 'echo done'
            The status should eq 0
            The output should eq "done"
            The stderr should not include "##vso"
        End
    End
End
