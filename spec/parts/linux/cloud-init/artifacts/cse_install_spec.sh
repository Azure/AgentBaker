#!/bin/bash
lsb_release() {
    echo "mock lsb_release"
}

readPackage() {
    local packageName=$1
    package=$(jq ".Packages" "spec/parts/linux/cloud-init/artifacts/test_components.json" | jq ".[] | select(.name == \"$packageName\")")
    echo "$package"
}

Describe 'cse_install.sh'
    Include "./parts/linux/cloud-init/artifacts/cse_install.sh"
    Include "./parts/linux/cloud-init/artifacts/cse_helpers.sh"

    Describe 'installContainerRuntime'
        logs_to_events() {
            echo "mock logs to events calling with $1"
        }
        COMPONENTS_FILEPATH="spec/parts/linux/cloud-init/artifacts/test_components.json"
        It 'returns expected output for successful installation of fake containerd in UBUNTU 20.04'
            UBUNTU_RELEASE="20.04"
            containerdPackage=$(readPackage "containerd")
            When call installContainerRuntime
            The variable packageVersion should equal "1.2.3"
            The output line 3 should equal "mock logs to events calling with AKS.CSE.installContainerRuntime.installStandaloneContainerd"
            The output line 4 should equal "in installContainerRuntime - CONTAINERD_VERSION = 1.2.3"
        End
        It 'returns expected output for successful installation of containerd in Mariner'
            UBUNTU_RELEASE="" # mocking Mariner doesn't have command `lsb_release -cs`
            OS="MARINER"
            containerdPackage=$(readPackage "containerd")
            When call installContainerRuntime
            The variable packageVersion should equal "1.2.3-5.fake"
            The output line 3 should equal "mock logs to events calling with AKS.CSE.installContainerRuntime.installStandaloneContainerd"
            The output line 4 should equal "in installContainerRuntime - CONTAINERD_VERSION = 1.2.3-5.fake"
        End
        # TODO(mheberling): In a ~month this will probably be removed when we use the standard containerd.
        It 'skips the containerd installation for Mariner with Kata'
            UBUNTU_RELEASE="" # mocking Mariner doesn't have command `lsb_release -cs`
            OS="MARINER"
            containerdPackage=$(readPackage "containerd")
            IS_KATA="true"
            When call installContainerRuntime
            The output line 3 should equal "INFO: containerd package versions array is either empty or the first element is <SKIP>. Skipping containerd installation."
        End
        # TODO(mheberling): In a ~month this will probably be removed when we use the standard containerd.
        It 'skips the containerd installation for AzureLinux with Kata'
            UBUNTU_RELEASE="" # mocking Mariner doesn't have command `lsb_release -cs`
            OS="AZURELINUX"
            containerdPackage=$(readPackage "containerd")
            IS_KATA="true"
            When call installContainerRuntime
            The output line 3 should equal "INFO: containerd package versions array is either empty or the first element is <SKIP>. Skipping containerd installation."
        End
        It 'returns expected output for successful installation of containerd in AzureLinux'
            UBUNTU_RELEASE="" # mocking AzureLinux doesn't have command `lsb_release -cs`
            OS="AZURELINUX"
            containerdPackage=$(readPackage "containerd")
            When call installContainerRuntime
            The variable packageVersion should equal "2.0.0-1.fake"
            The output line 3 should equal "mock logs to events calling with AKS.CSE.installContainerRuntime.installStandaloneContainerd"
            The output line 4 should equal "in installContainerRuntime - CONTAINERD_VERSION = 2.0.0-1.fake"
        End
        It 'skips validation if components.json file is not found'
            COMPONENTS_FILEPATH="non_existent_file.json"
            installContainerdWithManifestJson() {
                echo "mock installContainerdWithManifestJson calling"
            }
            When call installContainerRuntime
            The output line 2 should equal "Package \"containerd\" does not exist in $COMPONENTS_FILEPATH."
            The output line 3 should equal "mock installContainerdWithManifestJson calling"
        End
    End

    Describe 'getInstallModeAndCleanupContainerImages'
        logs_to_events() {
            echo "mock logs to events calling with $1"
        }
        exit() {
            echo "mock exit calling with $1"
        }
        VHD_LOGS_FILEPATH="non_existent_file.txt"
        setup() {
            touch "$VHD_LOGS_FILEPATH"
        }
        cleanup() {
            VHD_LOGS_FILEPATH="non_existent_file.txt"
            rm -f "$VHD_LOGS_FILEPATH"
        }

        BeforeEach 'setup'
        AfterEach 'cleanup'
        It 'should skip binary cleanup if SKIP_BINARY_CLEANUP is true'
            SKIP_BINARY_CLEANUP="true"
            IS_VHD="false"
            When call getInstallModeAndCleanupContainerImages $SKIP_BINARY_CLEANUP $IS_VHD
            The output line 1 should equal "binaries will not be cleaned up"
            The output line 2 should equal "true"
        End
        It 'should cleanup container images if SKIP_BINARY_CLEANUP is false and VHD_LOGS_FILEPATH exists'
            SKIP_BINARY_CLEANUP="false"
            IS_VHD="false"
            cleanUpContainerImages() {
                echo "mock cleanUpContainerImages calling"
            }
            When call getInstallModeAndCleanupContainerImages $SKIP_BINARY_CLEANUP $IS_VHD
            The output line 1 should equal "detected golden image pre-install"
            The output line 2 should equal "mock logs to events calling with AKS.CSE.cleanUpContainerImages"
            The output line 3 should equal "false"
        End
        It 'should error if IS_VHD is true and VHD_LOGS_FILEPATH does not exist'
            SKIP_BINARY_CLEANUP="false"
            IS_VHD="true"
            VHD_LOGS_FILEPATH="dummy-not-existant-file.txt"
            When call getInstallModeAndCleanupContainerImages $SKIP_BINARY_CLEANUP $IS_VHD
            The output line 1 should equal "Using VHD distro but file $VHD_LOGS_FILEPATH not found"
            The output line 2 should equal "mock exit calling with 65"
        End
        It 'should return true if VHD_LOGS_FILEPATH does not exist and IS_VHD is false'
            SKIP_BINARY_CLEANUP="false"
            IS_VHD="false"
            VHD_LOGS_FILEPATH="dummy-not-existant-file.txt"
            When call getInstallModeAndCleanupContainerImages $SKIP_BINARY_CLEANUP $IS_VHD
            The output line 1 should equal "the file $VHD_LOGS_FILEPATH does not exist and IS_VHD is "${IS_VHD,,}", full install requred"
            The output line 2 should equal "true"
        End
    End

    Describe 'extractKubeBinaries'
        k8s_version="1.31.5"
        is_private_url="false"
        k8s_downloads_dir="/opt/kubernetes/downloads"
        ORAS_REGISTRY_CONFIG_FILE=/etc/oras/config.yaml
        CPU_ARCH="amd64"
        KUBE_BINARY_URL=""

        cleanup() {
            #clean up $k8s_tgz_tmp if it exists
            if [ -f "$k8s_tgz_tmp" ]; then
                rm -f "$k8s_tgz_tmp"
            fi
        }

        # mock extractKubeBinariesToOptBin as we don't really want to extract the binaries
        extractKubeBinariesToOptBin() {
            echo "mock extractKubeBinariesToOptBin calling with $1 $2 $3 $4"
        }

        # Mock retrycmd_get_tarball_from_registry_with_oras as we don't really want to download the tarball
        # The real download is tested in e2e test.
        retrycmd_get_tarball_from_registry_with_oras() {
            echo "mock retrycmd_get_tarball_from_registry_with_oras calling with $1 $2 $3 $4"
            # create a fake tarball
            touch "$k8s_tgz_tmp"
        }

        # mock retrycmd_get_tarball as we don't really want to download the tarball
        retrycmd_get_tarball() {
            echo "mock retrycmd_get_tarball calling with $1 $2 $3 $4 $5"
            touch "$k8s_tgz_tmp"
        }

        logs_to_events() {
            echo "mock logging $1 $2"
        }

        export -f cleanup
        export -f extractKubeBinariesToOptBin
        export -f retrycmd_get_tarball_from_registry_with_oras
        export -f retrycmd_get_tarball
        export -f logs_to_events

        AfterEach 'cleanup'
        It 'should use retrycmd_get_tarball_from_registry_with_oras to download kube binaries'
            kube_binary_url="mcr.microsoft.com/oss/binaries/kubernetes/kubernetes-node:FakeTag"
            When call extractKubeBinaries $k8s_version $kube_binary_url $is_private_url $k8s_downloads_dir
            The status should be success
            The output line 2 should include "detect kube_binary_url"
            The output line 3 should include "mock retrycmd_get_tarball_from_registry_with_oras calling"
            The output line 4 should include "mock extractKubeBinariesToOptBin calling"
        End
        It 'should use retrycmd_get_tarball to download kube binaries'
            kube_binary_url="https://acs-mirror.azureedge.net/kubernetes/v1.31.5/binaries/Fakefile"
            When call extractKubeBinaries $k8s_version $kube_binary_url $is_private_url $k8s_downloads_dir
            The status should be success
            The output line 2 should include "mock retrycmd_get_tarball calling"
            The output line 3 should include "mock extractKubeBinariesToOptBin calling"
        End
        It 'should use a pre-cached private kube binary if available (this is an unavailable case)'
            is_private_url="true"
            K8S_PRIVATE_PACKAGES_CACHE_DIR="/opt/kubernetes/downloads/private-packages"
            kube_binary_url="https://acs-mirror.azureedge.net/kubernetes/fake/binaries/kubernetes-node-linux-amd64.tar.gz"
            When call extractKubeBinaries $k8s_version $kube_binary_url $is_private_url $k8s_downloads_dir
            The status should be failure
            The output line 2 should include "cached package /opt/kubernetes/downloads/private-packages/kubernetes-node-linux-amd64.tar.gz not found"
        End
    End

    Describe 'installSecureTLSBootstrapClient'
        SECURE_TLS_BOOTSTRAP_CLIENT_BIN_DIR="bin"
        SECURE_TLS_BOOTSTRAP_CLIENT_DOWNLOAD_DIR="downloads"
        CUSTOM_SECURE_TLS_BOOTSTRAPPING_CLIENT_DOWNLOAD_URL="https://packages/custom-client-binary-url.tar.gz"

        sudo() {
            echo "sudo $@"
        }
        chmod() {
            echo "chmod $@"
        }
        tar() {
            echo "tar $@"
        }
        mv() {
            echo "mv $@"
        }

        It 'should cleanup binary installation and return when secure TLS bootstrapping is disabled'
            ENABLE_SECURE_TLS_BOOTSTRAPPING="false"
            When call installSecureTLSBootstrapClient
            The output line 1 should equal "secure TLS bootstrapping is disabled, will remove secure TLS bootstrap client binary installation"
            The status should be success
        End

        It 'should return with a no-op if CUSTOM_SECURE_TLS_BOOTSTRAPPING_CLIENT_DOWNLOAD_URL is not set'
            ENABLE_SECURE_TLS_BOOTSTRAPPING="true"
            CUSTOM_SECURE_TLS_BOOTSTRAPPING_CLIENT_DOWNLOAD_URL=""
            When call installSecureTLSBootstrapClient
            The output line 1 should equal "secure TLS bootstrapping is enabled but no custom client download URL was provided, nothing to download"
            The status should be success
        End

        It 'should download the secure TLS bootstrap client from the provided custom URL if set'
            retrycmd_get_tarball() {
                echo "retrycmd_get_tarball $@"
                touch "${SECURE_TLS_BOOTSTRAP_CLIENT_DOWNLOAD_DIR}/custom-client-binary-url.tar.gz"
            }

            ENABLE_SECURE_TLS_BOOTSTRAPPING="true"
            When call installSecureTLSBootstrapClient
            The output should include "installing aks-secure-tls-bootstrap-client from: https://packages/custom-client-binary-url.tar.gz"
            The output should include "retrycmd_get_tarball 120 5 60 downloads/custom-client-binary-url.tar.gz https://packages/custom-client-binary-url.tar.gz 300"
            The output should include "tar -xvzf downloads/custom-client-binary-url.tar.gz -C downloads/"
            The output should include "mv downloads/aks-secure-tls-bootstrap-client bin"
            The output should include "chmod 755 bin/aks-secure-tls-bootstrap-client"
            The output should include "aks-secure-tls-bootstrap-client installed successfully"
            The status should be success
        End

        It 'should remove sysext and refresh on ACL when secure TLS bootstrapping is disabled'
            ENABLE_SECURE_TLS_BOOTSTRAPPING="false"
            OS="AZURECONTAINERLINUX"
            OS_VARIANT=""
            ACL_OS_NAME="AZURECONTAINERLINUX"
            ACL_OS_VARIANT="AZURECONTAINERLINUX"
            FLATCAR_OS_NAME="FLATCAR"
            rm() {
                echo "mock rm $*" >&2
            }
            systemd-sysext() {
                echo "mock systemd-sysext $*" >&2
            }
            # systemd-sysext refresh is backgrounded; wait so its output is captured.
            installAndWait() {
                installSecureTLSBootstrapClient
                wait
            }
            When call installAndWait
            The output should include "secure TLS bootstrapping is disabled"
            The error should include "mock rm -f /etc/extensions/aks-secure-tls-bootstrap-client.raw"
            The error should include "mock systemd-sysext --no-reload refresh"
            The error should not include "WARNING: systemd-sysext refresh failed"
            The status should be success
        End

        It 'should log a warning if systemd-sysext refresh fails on ACL when secure TLS bootstrapping is disabled'
            ENABLE_SECURE_TLS_BOOTSTRAPPING="false"
            OS="AZURECONTAINERLINUX"
            OS_VARIANT=""
            ACL_OS_NAME="AZURECONTAINERLINUX"
            ACL_OS_VARIANT="AZURECONTAINERLINUX"
            FLATCAR_OS_NAME="FLATCAR"
            rm() {
                echo "mock rm $*" >&2
            }
            systemd-sysext() {
                return 1
            }
            installAndWait() {
                installSecureTLSBootstrapClient
                wait
            }
            When call installAndWait
            The output should include "WARNING: systemd-sysext refresh failed after removing aks-secure-tls-bootstrap-client sysext"
            The error should include "mock rm -f /etc/extensions/aks-secure-tls-bootstrap-client.raw"
            The status should be success
        End

        It 'should be a no-op on ACL when secure TLS bootstrapping is enabled and no custom URL'
            ENABLE_SECURE_TLS_BOOTSTRAPPING="true"
            CUSTOM_SECURE_TLS_BOOTSTRAPPING_CLIENT_DOWNLOAD_URL=""
            OS="AZURECONTAINERLINUX"
            OS_VARIANT=""
            ACL_OS_NAME="AZURECONTAINERLINUX"
            ACL_OS_VARIANT="AZURECONTAINERLINUX"
            FLATCAR_OS_NAME="FLATCAR"
            When call installSecureTLSBootstrapClient
            The output should include "secure TLS bootstrapping is enabled but no custom client download URL was provided, nothing to download"
            The status should be success
        End
    End

    Describe 'installKubeletKubectlFromBootstrapProfileRegistry'
        logs_to_events() {
            echo "logs_to_events $1 $2"
            # Execute the actual function that was passed
            eval "$2"
        }

        exit() {
            echo "mock exit calling with $1"
        }

        installToolFromBootstrapProfileRegistry() {
            echo "installToolFromBootstrapProfileRegistry"
        }

        installKubeletKubectlFromURL() {
            echo "installKubeletKubectlFromURL"
        }

        BeforeEach 'setup'
        setup() {
            BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER="myregistry.azurecr.io"
            KUBERNETES_VERSION="1.34.0"
        }

        It 'should call installKubeletKubectlFromBootstrapProfileRegistry'
            When call installKubeletKubectlFromBootstrapProfileRegistry $BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER $KUBERNETES_VERSION
            The status should be success
            The output should include "installToolFromBootstrapProfileRegistry"
            The output should not include "installKubeletKubectlFromURL"
        End

        It 'should call installKubeletKubectlFromURL if installToolFromBootstrapProfileRegistry fails'
            installToolFromBootstrapProfileRegistry() {
                echo "installToolFromBootstrapProfileRegistry fails"
                return 1
            }
            When call installKubeletKubectlFromBootstrapProfileRegistry $BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER $KUBERNETES_VERSION
            The status should be success
            The output line 1 should include "installToolFromBootstrapProfileRegistry fails"
            The output line 2 should include "installKubeletKubectlFromURL"
        End

        It 'should not call installKubeletKubectlFromURL if installToolFromBootstrapProfileRegistry fails for k8s >= 1.35.0'
            installToolFromBootstrapProfileRegistry() {
                echo "installToolFromBootstrapProfileRegistry fails"
                return 1
            }
            KUBERNETES_VERSION="1.35.8"
            When call installKubeletKubectlFromBootstrapProfileRegistry $BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER $KUBERNETES_VERSION
            The output line 1 should include "installToolFromBootstrapProfileRegistry fails"
            The output line 2 should include "Failed to install kubelet 1.35.8 from bootstrap profile registry"
            The output line 3 should include "mock exit calling with 207"
            The output should not include "installKubeletKubectlFromURL"
        End

        It 'should not call installKubeletKubectlFromURL if installToolFromBootstrapProfileRegistry fails for k8s 1.35.0'
            installToolFromBootstrapProfileRegistry() {
                echo "installToolFromBootstrapProfileRegistry fails"
                return 1
            }
            KUBERNETES_VERSION="1.35.0"
            When call installKubeletKubectlFromBootstrapProfileRegistry $BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER $KUBERNETES_VERSION
            The output line 2 should include "Failed to install kubelet 1.35.0 from bootstrap profile registry"
            The output should not include "installKubeletKubectlFromURL"
        End
    End

    Describe 'enableNvidiaPersistenceMode'
        setup() {
            TEST_TMP_DIR=$(mktemp -d)
            NVIDIA_PERSISTENCED_SERVICE_FILE_PATH="${TEST_TMP_DIR}/nvidia-persistenced.service"
            NVIDIA_CC_MODPROBE_CONF_PATH="${TEST_TMP_DIR}/nvidia-cc-lkca.conf"
            NVIDIA_PERSISTENCED_RUN_DIR="${TEST_TMP_DIR}/run-nvidia-persistenced"
        }
        cleanup() {
            rm -rf "${TEST_TMP_DIR}"
        }
        BeforeEach 'setup'
        AfterEach 'cleanup'
        systemctl() { echo "systemctl $*"; return 0; }
        modprobe() { echo "modprobe $*"; return 0; }
        retrycmd_if_failure() { echo "retrycmd_if_failure $*"; return 0; }

        It 'uses standard --verbose flag on non-confidential VMs'
            isConfidentialVM() { return 1; }
            When call enableNvidiaPersistenceMode
            The status should be success
            The contents of file "${NVIDIA_PERSISTENCED_SERVICE_FILE_PATH}" should include "ExecStart=/usr/bin/nvidia-persistenced --verbose"
            The contents of file "${NVIDIA_PERSISTENCED_SERVICE_FILE_PATH}" should not include "--uvm-persistence-mode"
            The path "${NVIDIA_CC_MODPROBE_CONF_PATH}" should not be exist
            The output should include "systemctl enable nvidia-persistenced.service"
            The output should include "systemctl restart nvidia-persistenced.service"
        End

        It 'configures LKCA prereqs and --uvm-persistence-mode on confidential VMs'
            isConfidentialVM() { return 0; }
            When call enableNvidiaPersistenceMode
            The status should be success
            The contents of file "${NVIDIA_PERSISTENCED_SERVICE_FILE_PATH}" should include "ExecStart=/usr/bin/nvidia-persistenced --uvm-persistence-mode --verbose"
            The contents of file "${NVIDIA_CC_MODPROBE_CONF_PATH}" should include "softdep nvidia pre: ecdsa_generic ecdh"
            The path "${NVIDIA_PERSISTENCED_RUN_DIR}" should be directory
            The output should include "modprobe ecdh"
            The output should include "retrycmd_if_failure 120 5 25 nvidia-modprobe -u -c0"
            The output should include "systemctl enable nvidia-persistenced.service"
            The output should include "systemctl restart nvidia-persistenced.service"
        End
    End
End
