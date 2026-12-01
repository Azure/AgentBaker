#!/bin/bash
# shellcheck disable=SC2034,SC2329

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
End
