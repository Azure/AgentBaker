#!/bin/bash

# shellcheck disable=SC2329

Describe 'addMarinerNvidiaRepo'
    setup() {
        TEST_DIR=$(mktemp -d)
        eval "$(sed -n '/^addMarinerNvidiaRepo()/,/^}/p' './vhdbuilder/scripts/linux/mariner/tool_installs_mariner.sh' | sed "s|/etc/yum.repos.d|${TEST_DIR}|g")"
    }

    cleanup() {
        rm -rf "$TEST_DIR"
    }

    BeforeEach 'setup'
    AfterEach 'cleanup'

    Describe 'Azure Linux 3'
        Parameters
            x86_64
            aarch64
        End

        It "leaves architecture substitution to the package manager on $1"
            OS_VERSION=3.0
            basearch="$1"

            When call addMarinerNvidiaRepo

            The status should be success
            The contents of file "${TEST_DIR}/azurelinux-nvidia.repo" should include "name=Azure Linux Official Nvidia 3.0 \$basearch"
            The contents of file "${TEST_DIR}/azurelinux-nvidia.repo" should include "baseurl=https://packages.microsoft.com/azurelinux/3.0/prod/nvidia/\$basearch/"
            The contents of file "${TEST_DIR}/azurelinux-nvidia.repo" should include 'gpgcheck=1'
            The contents of file "${TEST_DIR}/azurelinux-nvidia.repo" should include 'repo_gpgcheck=1'
            The contents of file "${TEST_DIR}/azurelinux-nvidia.repo" should include 'sslverify=1'
            The path "${TEST_DIR}/mariner-nvidia.repo" should not be exist
        End
    End

    It 'preserves the Mariner 2 repository'
        OS_VERSION=2.0

        When call addMarinerNvidiaRepo

        The status should be success
        The contents of file "${TEST_DIR}/mariner-nvidia.repo" should include 'baseurl=https://packages.microsoft.com/cbl-mariner/2.0/prod/nvidia/x86_64'
        The path "${TEST_DIR}/azurelinux-nvidia.repo" should not be exist
    End
End
Describe 'excludeTdnfLockedPackagesFromDNFAutomatic'
    setup() {
        TEST_DIR=$(mktemp -d)
        eval "$(sed -n '/^excludeTdnfLockedPackagesFromDNFAutomatic()/,/^}/p' './vhdbuilder/scripts/linux/mariner/tool_installs_mariner.sh' | sed "s|/etc/|${TEST_DIR}/etc/|g")"
        mkdir -p "${TEST_DIR}/etc/dnf" "${TEST_DIR}/etc/tdnf/locks.d"
        # Shape of the Azure Linux 3 dnf-automatic default.
        printf '[commands]\napply_updates = no\n\n[base]\n# This section overrides dnf.conf\n\ndebuglevel = 1\n' > "${TEST_DIR}/etc/dnf/automatic.conf"
    }

    cleanup() {
        rm -rf "$TEST_DIR"
    }

    BeforeEach 'setup'
    AfterEach 'cleanup'

    It 'excludes every tdnf-locked package once under [base]'
        printf 'node-problem-detector-kubernetes\nnode-problem-detector-aks-config\n' > "${TEST_DIR}/etc/tdnf/locks.d/node-problem-detector.conf"
        printf '# held for KMPP\n\nkmpp-containers\nnode-problem-detector-aks-config\n' > "${TEST_DIR}/etc/tdnf/locks.d/kmpp.conf"

        When call excludeTdnfLockedPackagesFromDNFAutomatic

        The status should be success
        The contents of file "${TEST_DIR}/etc/dnf/automatic.conf" should include '[base]
excludepkgs = kmpp-containers node-problem-detector-aks-config node-problem-detector-kubernetes
'
    End

    It 'replaces a previous exclude instead of adding another'
        printf 'kmpp-containers\n' > "${TEST_DIR}/etc/tdnf/locks.d/kmpp.conf"
        excludeTdnfLockedPackagesFromDNFAutomatic
        printf 'node-problem-detector-aks-config\n' > "${TEST_DIR}/etc/tdnf/locks.d/node-problem-detector.conf"

        When call excludeTdnfLockedPackagesFromDNFAutomatic

        The status should be success
        The output should equal ''
        The contents of file "${TEST_DIR}/etc/dnf/automatic.conf" should include 'excludepkgs = kmpp-containers node-problem-detector-aks-config
'
        The value "$(grep -c '^excludepkgs' "${TEST_DIR}/etc/dnf/automatic.conf")" should equal 1
    End

    It 'leaves dnf-automatic unchanged without tdnf locks'
        rmdir "${TEST_DIR}/etc/tdnf/locks.d"

        When call excludeTdnfLockedPackagesFromDNFAutomatic

        The status should be success
        The contents of file "${TEST_DIR}/etc/dnf/automatic.conf" should not include 'excludepkgs'
    End

    It 'leaves dnf-automatic unchanged when locks.d has no lock files'
        When call excludeTdnfLockedPackagesFromDNFAutomatic

        The status should be success
        The contents of file "${TEST_DIR}/etc/dnf/automatic.conf" should not include 'excludepkgs'
    End

    It 'only replaces the exclude in [base]'
        printf 'kmpp-containers\n' > "${TEST_DIR}/etc/tdnf/locks.d/kmpp.conf"
        sed -i '/^\[commands\]/a excludepkgs = unrelated' "${TEST_DIR}/etc/dnf/automatic.conf"

        When call excludeTdnfLockedPackagesFromDNFAutomatic

        The status should be success
        The contents of file "${TEST_DIR}/etc/dnf/automatic.conf" should include '[commands]
excludepkgs = unrelated
'
        The contents of file "${TEST_DIR}/etc/dnf/automatic.conf" should include '[base]
excludepkgs = kmpp-containers
'
    End

    It 'fails when dnf-automatic is not installed'
        printf 'kmpp-containers\n' > "${TEST_DIR}/etc/tdnf/locks.d/kmpp.conf"
        rm "${TEST_DIR}/etc/dnf/automatic.conf"

        When call excludeTdnfLockedPackagesFromDNFAutomatic

        The status should be failure
        The stderr should include 'automatic.conf'
    End
End
