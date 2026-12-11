#!/bin/bash
lsb_release() {
    echo "mock lsb_release"
}

readPackage() {
    local packageName=$1
    package=$(jq ".Packages" "spec/parts/linux/cloud-init/artifacts/test_components.json" | jq ".[] | select(.name == \"$packageName\")")
    echo "$package"
}

readContainerImage() {
    local containerImageName=$1
    containerImage=$(jq ".ContainerImages" "spec/parts/linux/cloud-init/artifacts/test_components.json" | jq ".[] | select(.downloadURL | contains(\"$containerImageName\"))")
    echo "$containerImage"
}

Describe 'cse_helpers.sh and build helpers'
    Include "./parts/linux/cloud-init/artifacts/cse_helpers.sh"
    Include "./vhdbuilder/scripts/linux/tool_installs.sh"

    Describe 'isAzureLinuxArm64BaseImage'
        Parameters
            "AZURELINUX" "arm64" ""        0
            "UBUNTU"     "arm64" ""        1
            "AZURELINUX" "amd64" ""        1
            "AZURELINUX" "arm64" "OSGUARD" 1
        End

        It "returns $4 for OS=$1 arch=$2 variant=$3"
            When call isAzureLinuxArm64BaseImage "$1" "$2" "$3"

            The status should equal "$4"
        End
    End

    Describe 'systemctlDisableAndStop'
        systemctl() {
            [ "$1" = "cat" ] && [ "${UNIT_EXISTS:-true}" = "true" ]
        }

        systemctl_stop() {
            [ "${STOP_SUCCEEDS:-true}" = "true" ]
        }

        systemctl_disable() {
            DISABLE_CALLED="true"
            [ "${DISABLE_SUCCEEDS:-true}" = "true" ]
        }

        It 'succeeds when the unit does not exist'
            UNIT_EXISTS="false"
            When call systemctlDisableAndStop missing.service
            The status should be success
        End

        It 'still disables the unit but reports failure when stopping fails'
            STOP_SUCCEEDS="false"
            When call systemctlDisableAndStop sshd.service
            The output should equal "sshd.service could not be stopped"
            The variable DISABLE_CALLED should equal "true"
            The status should be failure
        End

        It 'reports failure when disabling fails'
            DISABLE_SUCCEEDS="false"
            When call systemctlDisableAndStop sshd.service
            The output should equal "sshd.service could not be disabled"
            The status should be failure
        End
    End

    Describe 'updatePackageVersions'
        It 'returns downloadURIs.ubuntu.r2204.versionsV2 of package pkgVersionsV2 for UBUNTU 22.04'
            package=$(readPackage "pkgVersionsV2")
            When call updatePackageVersions "$package" "UBUNTU" "22.04"
            The variable PACKAGE_VERSIONS[@] should equal "dummyVersion1 dummyVersion0.9"
        End
        It 'returns downloadURIs.ubuntu.r2004.versionsV2 of package pkgVersionsV2 for UBUNTU 20.04'
            package=$(readPackage "pkgVersionsV2")
            When call updatePackageVersions "$package" "UBUNTU" "20.04"
            The variable PACKAGE_VERSIONS[@] should equal "dummyVersion2"
        End
        It 'returns downloadURIs.mariner.current.versionsV2 of package pkgVersionsV2 for MARINER current'
            package=$(readPackage "pkgVersionsV2")
            When call updatePackageVersions "$package" "MARINER" "current"
            The variable PACKAGE_VERSIONS[@] should equal "dummyVersion5 dummyVersion6.1 dummyVersion6.0"
        End
        It 'returns the ACL-specific version for Azure Container Linux'
            package=$(readPackage "pkgVersionsV2")
            When call updatePackageVersions "$package" "AZURECONTAINERLINUX" "3.0"
            The variable PACKAGE_VERSIONS[@] should equal "dummyVersionACL"
        End
        It 'returns the ACL-specific version for the Azure Linux ACL variant'
            package=$(readPackage "pkgVersionsV2")
            When call updatePackageVersions "$package" "AZURELINUX" "3.0" "AZURECONTAINERLINUX"
            The variable PACKAGE_VERSIONS[@] should equal "dummyVersionACL"
        End
        It 'falls back to the Flatcar version when no ACL-specific version exists'
            package=$(readPackage "pkgVersionsV2" | jq 'del(.downloadURIs.azurecontainerlinux)')
            When call updatePackageVersions "$package" "AZURECONTAINERLINUX" "3.0"
            The variable PACKAGE_VERSIONS[@] should equal "dummyVersionFlatcar"
        End
        It 'returns <SKIP> if there is a <SKIP> in latestVersion'
            package=$(readPackage "pkgVersionsV2")
            When call updatePackageVersions "$package" "MARINERKATA" "current"
            The variable PACKAGE_VERSIONS[@] should equal "<SKIP>"
        End
        It 'returns downloadURIs.default.current.versionsV2 of package pkgVersionsV2 for unknown OS distro'
            package=$(readPackage "pkgVersionsV2")
            When call updatePackageVersions "$package" "unknownOS" "some_mariner_version"
            The variable PACKAGE_VERSIONS[@] should equal "dummyVersion7"
        End
        It 'returns downloadURIs.ubuntu.current.versionsV2 of package pkgVersionsV2 for UBUNTU unkown release'
            package=$(readPackage "pkgVersionsV2")
            When call updatePackageVersions "$package" "UBUNTU" "unknown_release"
            The variable PACKAGE_VERSIONS[@] should equal "dummyVersionCurrent"
        End
        It 'returns downloadURIs.default.current.versionsV2 of package fake-runc for MARINER unkown release'
            package=$(readPackage "fake-runc")
            When call updatePackageVersions "$package" "MARINER" "unknown_release"
            The variable PACKAGE_VERSIONS[@] should be undefined
        End
        It 'returns downloadURIs.default.current.versions of package pkgVersions for default.current as a fallback case'
            package=$(readPackage "pkgVersions")
            When call updatePackageVersions "$package" "default" "current"
            The variable PACKAGE_VERSIONS[@] should equal "dummyVersionFallback1.1 dummyVersionFallback1.0"
        End
    End

    Describe 'updatePackageDownloadURL'
        It 'returns downloadURIs.ubuntu.r2204.downloadURL of package pkgVersionsV2 for ubuntu.r2204'
            package=$(readPackage "pkgVersionsV2")
            When call updatePackageDownloadURL "$package" "UBUNTU" "22.04"
            The variable PACKAGE_DOWNLOAD_URL should equal "https://dummypath/v\${version}/dummy_\${version}_linux_\${CPU_ARCH}.tar.gz"
        End
        It 'returns downloadURIs.ubuntu.current.downloadURL of package pkgVersionsV2 for ubuntu unknown release'
            package=$(readPackage "pkgVersionsV2")
            When call updatePackageDownloadURL "$package" "UBUNTU" "dummy_release"
            The variable PACKAGE_DOWNLOAD_URL should equal "https://dummydefaultcurrentpath/v\${version}/dummy_\${version}_linux_\${CPU_ARCH}.tar.gz"
        End
        It 'returns the ACL-specific download URL for Azure Container Linux'
            package=$(readPackage "pkgVersionsV2")
            When call updatePackageDownloadURL "$package" "AZURECONTAINERLINUX" "3.0"
            The variable PACKAGE_DOWNLOAD_URL should equal "https://dummypath/dummy-acl.rpm"
        End
    End

    Describe 'evalPackageDownloadURL'
        It 'returns empty string for empty downloadURL'
            When call evalPackageDownloadURL ""
            The output should equal ""
        End
        It 'returns evaluated downloadURL of package dummypath'
            version="0.0.1"
            CPU_ARCH="amd64"
            When call evalPackageDownloadURL "https://dummypath/v\${version}/binaries/dummypath-linux-\${CPU_ARCH}-v\${version}.tgz"
            The output should equal 'https://dummypath/v0.0.1/binaries/dummypath-linux-amd64-v0.0.1.tgz'
        End
    End

    Describe 'update_base_url'
        It 'updates base url to packages.aks.azure.com when PACKAGE_DOWNLOAD_BASE_URL is packages.aks.azure.com and base url is acs-mirror.azureedge.net'
            PACKAGE_DOWNLOAD_BASE_URL="packages.aks.azure.com"
            When call update_base_url "https://acs-mirror.azureedge.net/azure-cni/v1.1.8/binaries/azure-vnet-cni-linux-amd64-v1.1.8.tgz"
            The output should equal "https://packages.aks.azure.com/azure-cni/v1.1.8/binaries/azure-vnet-cni-linux-amd64-v1.1.8.tgz"
        End
        It 'updates base url to acs-mirror.azureedge.net when PACKAGE_DOWNLOAD_BASE_URL is acs-mirror.azureedge.net and base url is packages.aks.azure.com'
            PACKAGE_DOWNLOAD_BASE_URL="acs-mirror.azureedge.net"
            When call update_base_url "https://packages.aks.azure.com/azure-cni/v1.1.8/binaries/azure-vnet-cni-linux-amd64-v1.1.8.tgz"
            The output should equal "https://acs-mirror.azureedge.net/azure-cni/v1.1.8/binaries/azure-vnet-cni-linux-amd64-v1.1.8.tgz"
        End
        It 'does not change URL when base is not acs-mirror.azureedge.net or packages.aks.azure.com'
            PACKAGE_DOWNLOAD_BASE_URL="packages.aks.azure.com"
            When call update_base_url "mcr.microsoft.com/oss/binaries/kubernetes/kubernetes-node:v1.27.102-akslts-linux-arm64"
            The output should equal "mcr.microsoft.com/oss/binaries/kubernetes/kubernetes-node:v1.27.102-akslts-linux-arm64"
        End
    End

    Describe 'resolve_packages_source_url'
        It 'sets PACKAGE_DOWNLOAD_BASE_URL to packages.aks.azure.com when run locally'
            # Mock the curl command to simulate a successful response instead of making an actual network call
            curl() {
                echo 200
            }
            When call resolve_packages_source_url
            The output should equal "Established connectivity to packages.aks.azure.com."
            The variable PACKAGE_DOWNLOAD_BASE_URL should equal "packages.aks.azure.com"
        End
    End

    Describe 'getPackageJSON'
        It 'with pkgVersionsV2 against UBUNTU 20.04 returns JSON for OS release "r2004"'
            package=$(readPackage "pkgVersionsV2")
            os="UBUNTU"
            osVersion="20.04"
            osVariant=""
            When call getPackageJSON "$package" "$os" "$osVersion" "$osVariant"
            The output should equal '{"versionsV2":[{"renovateTag":"name=pkgVersionsV2, os=ubuntu, release=20.04","latestVersion":"dummyVersion2"}]}'
        End
        It 'with pkgVersionsV2 against Mariner unknown_release returns JSON for OS release "current"'
            package=$(readPackage "pkgVersionsV2")
            os="MARINER"
            osVersion="unknown_release"
            osVariant=""
            When call getPackageJSON "$package" "$os" "$osVersion" "$osVariant"
            The output should equal '{"versionsV2":[{"renovateTag":"<DO_NOT_UPDATE>","latestVersion":"dummyVersion5"},{"renovateTag":"<DO_NOT_UPDATE>","latestVersion":"dummyVersion6.1","previousLatestVersion":"dummyVersion6.0"}]}'
        End
    End

    Describe 'updateMultiArchVersions'
        It 'returns multiArchVersionsV2 for containerImage mcr.microsoft.com/dummyImageWithMultiArchVersionsV2'
            containerImage=$(readContainerImage "mcr.microsoft.com/dummyImageWithMultiArchVersionsV2")
            When call updateMultiArchVersions "$containerImage"
            The variable MULTI_ARCH_VERSIONS[@] should equal "dummyVersion1.1 dummyVersion1 dummyVersion2.1 dummyVersion2"
        End
        It 'returns multiArchVersions for containerImage mcr.microsoft.com/dummyImageWithOldMultiArchVersions'
            containerImage=$(readContainerImage "mcr.microsoft.com/dummyImageWithOldMultiArchVersions")
            When call updateMultiArchVersions "$containerImage"
            The variable MULTI_ARCH_VERSIONS[@] should equal "dummyVersion3 dummyVersion4 dummyVersion5"
        End
        It 'returns multiArchVersions for containerImage mcr.microsoft.com/windows/nanoserver'
            containerImage=$(readContainerImage "mcr.microsoft.com/windows/windowstestimage")
            When call updateMultiArchVersions "$containerImage"
            The variable MULTI_ARCH_VERSIONS[@] should be undefined
        End
    End

    Describe 'getLatestPkgVersionFromK8sVersion'
    COMPONENTS_FILEPATH="spec/parts/linux/cloud-init/artifacts/test_components.json"

        It 'returns correct latestVersion for Ubuntu'
            k8sVersion="1.32.3"
            OS="UBUNTU"
            OS_VERSION="22.04"
            When call getLatestPkgVersionFromK8sVersion "$k8sVersion" "fake-azure-acr-credential-provider" "$OS" "$OS_VERSION" "$OS_VARIANT"
            The output should equal "1.32.3-ubuntu22.04u4"
        End
        It 'returns correct latestVersion for AzureLinux'
            k8sVersion="1.32.3"
            OS="AZURELINUX"
            OS_VERSION="3.0"
            When call getLatestPkgVersionFromK8sVersion "$k8sVersion" "fake-azure-acr-credential-provider" "$OS" "$OS_VERSION" "$OS_VARIANT"
            The output should equal '1.32.3-4.azl3'
        End
        It 'returns highest latestVersion for Ubuntu if no matching k8s version'
            k8sVersion="1.34.0"
            OS="UBUNTU"
            OS_VERSION="22.04"
            When call getLatestPkgVersionFromK8sVersion "$k8sVersion" "fake-azure-acr-credential-provider" "$OS" "$OS_VERSION" "$OS_VARIANT"
            The output should equal "1.32.3-ubuntu22.04u4"
        End
        It 'returns highest latestVersion for AzureLinux if no matching k8s version'
            k8sVersion="1.34.0"
            OS="AZURELINUX"
            OS_VERSION="3.0"
            When call getLatestPkgVersionFromK8sVersion "$k8sVersion" "fake-azure-acr-credential-provider" "$OS" "$OS_VERSION" "$OS_VARIANT"
            The output should equal '1.32.3-4.azl3'
        End
    End

    Describe 'getCredentialProviderVersion metadata compatibility'
        BeforeEach 'setup_credential_provider_metadata'
        AfterEach 'cleanup_credential_provider_metadata'

        setup_credential_provider_metadata() {
            COMPONENTS_FILEPATH=$(mktemp)
            PACKAGE_VERSION=""
            provider_metadata='{"Packages":[{
                "name":"azure-acr-credential-provider",
                "downloadURIs":{
                    "ubuntu":{"r2204":{"versionsV2":[{"latestVersion":"1.33.20"}]}},
                    "azurelinux":{"v3.0":{"versionsV2":[{"latestVersion":"1.33.20"}]}},
                    "flatcar":{"current":{"versionsV2":[{"latestVersion":"v1.34.16-1-azlinux3"}]}}
                }
            }]}'
            legacy_provider='{
                "name":"azure-acr-credential-provider",
                "downloadURIs":{
                    "default":{"current":{
                        "versionsV2":[{"latestVersion":"v1.33.7"}],
                        "downloadURL":"mcr.microsoft.com/oss/binaries/kubernetes/azure-acr-credential-provider:${version}-linux-${CPU_ARCH}"
                    }},
                    "ubuntu":{"r2604":{"versionsV2":[]}},
                    "flatcar":{"current":{"versionsV2":[]}}
                }
            }'
        }

        cleanup_credential_provider_metadata() {
            rm -f "$COMPONENTS_FILEPATH"
        }

        resolve_provider_version() {
            printf '%s\n' "$provider_metadata" > "$COMPONENTS_FILEPATH"
            getCredentialProviderVersion "$@"
        }

        Describe 'supported platforms'
            Parameters
                "UBUNTU" "22.04" "" "1.33.0" "1.33.20"
                "AZURELINUX" "3.0" "" "1.33.0" "1.33.20"
                "AZURELINUX" "3.0" "OSGUARD" "1.33.0" "1.33.20"
                "FLATCAR" "current" "" "1.34.0" "v1.34.16-1-azlinux3"
                "AZURECONTAINERLINUX" "3.0" "" "1.34.0" "v1.34.16-1-azlinux3"
                "AZURELINUX" "3.0" "AZURECONTAINERLINUX" "1.34.0" "v1.34.16-1-azlinux3"
            End

            It "resolves canonical packages for $1 $2 $3"
                When call resolve_provider_version "$4" "$1" "$2" "$3"
                The status should be success
                The output should equal "$5"
                The variable PACKAGE_VERSION should equal "$5"
            End

            It "uses historical PMC metadata rather than legacy canonical metadata for $1 $2 $3"
                provider_metadata=$(jq --argjson legacy "$legacy_provider" '
                    .Packages[0].name = "azure-acr-credential-provider-pmc" |
                    .Packages += [$legacy]
                ' <<< "$provider_metadata")
                When call resolve_provider_version "$4" "$1" "$2" "$3"
                The status should be success
                The output should equal "$5"
                The variable PACKAGE_VERSION should equal "$5"
            End
        End

        It 'prefers canonical packages when historical PMC metadata is also present'
            provider_metadata=$(jq '
                .Packages += [(.Packages[0] |
                    .name = "azure-acr-credential-provider-pmc" |
                    .downloadURIs.ubuntu.r2204.versionsV2[0].latestVersion = "1.33.99")]
            ' <<< "$provider_metadata")
            When call resolve_provider_version "1.33.0" "UBUNTU" "22.04"
            The status should be success
            The output should equal "1.33.20"
        End

        It 'resolves modern packages alongside the renamed legacy entry'
            provider_metadata=$(jq --argjson legacy "$legacy_provider" '
                .Packages += [($legacy | .name = "azure-acr-credential-provider-legacy")]
            ' <<< "$provider_metadata")
            When call resolve_provider_version "1.33.0" "UBUNTU" "22.04"
            The status should be success
            The output should equal "1.33.20"
            The variable PACKAGE_VERSION should equal "1.33.20"
        End

        Describe 'unchanged repository metadata'
            Parameters
                "UBUNTU" "20.04" "" "1.33.0"
                "UBUNTU" "22.04" "" "1.33.0"
                "UBUNTU" "24.04" "" "1.34.0"
                "UBUNTU" "26.04" "" "1.36.0"
                "AZURELINUX" "3.0" "" "1.33.0"
                "AZURELINUX" "3.0" "OSGUARD" "1.33.0"
            End

            It "preserves the existing PMC version selection for $1 $2 $3"
                jq '{Packages: [.Packages[] | select(
                    .name == "azure-acr-credential-provider" or
                    .name == "azure-acr-credential-provider-pmc"
                )]}' parts/common/components.json > "$COMPONENTS_FILEPATH"
                getLatestPkgVersionFromK8sVersion "$4" "azure-acr-credential-provider-pmc" "$1" "$2" "$3" > /dev/null
                expected_version="$PACKAGE_VERSION"
                PACKAGE_VERSION=""

                When call getCredentialProviderVersion "$4" "$1" "$2" "$3"
                The status should be success
                The output should equal "$expected_version"
                The variable PACKAGE_VERSION should equal "$expected_version"
                The variable PACKAGE_VERSION should not equal ""
            End
        End

        It 'does not use legacy OCI versions when no native package metadata exists'
            provider_metadata=$(jq -n --argjson legacy "$legacy_provider" '{Packages: [$legacy]}')
            When call resolve_provider_version "1.33.0" "UBUNTU" "22.04"
            The status should be success
            The output should include 'package versions array is either empty'
            The variable PACKAGE_VERSION should equal ""
        End

        It 'does not resolve native packages for unsupported distros'
            When call resolve_provider_version "1.33.0" "MARINER" "2.0"
            The status should be success
            The output should include 'package versions array is either empty'
            The variable PACKAGE_VERSION should equal ""
        End

        It 'preserves explicit empty platform versions without falling back to historical metadata'
            provider_metadata=$(jq '
                .Packages += [(.Packages[0] | .name = "azure-acr-credential-provider-pmc")] |
                .Packages[0].downloadURIs.ubuntu.r2204.versionsV2 = []
            ' <<< "$provider_metadata")
            When call resolve_provider_version "1.33.0" "UBUNTU" "22.04"
            The status should be success
            The output should include 'package versions array is either empty'
            The variable PACKAGE_VERSION should equal ""
        End

        It 'reports malformed metadata'
            provider_metadata='{invalid'
            When call resolve_provider_version "1.33.0" "UBUNTU" "22.04"
            The status should be failure
            The stderr should include 'parse error'
        End

        It 'reports unreadable metadata'
            rm -f "$COMPONENTS_FILEPATH"
            When call getCredentialProviderVersion "1.33.0" "UBUNTU" "22.04"
            The status should be failure
            The stderr should include 'Could not open file'
        End
    End

    Describe 'addKubeletNodeLabel'
        It 'should perform a no-op when the specified label already exists within the label string'
            KUBELET_NODE_LABELS="kubernetes.azure.com/nodepool-type=VirtualMachineScaleSets,kubernetes.azure.com/kubelet-serving-ca=cluster,kubernetes.azure.com/agentpool=wp0"
            When call addKubeletNodeLabel kubernetes.azure.com/kubelet-serving-ca=cluster
            The stdout should include 'kubelet node label kubernetes.azure.com/kubelet-serving-ca=cluster is already present, nothing to add'
            The variable KUBELET_NODE_LABELS should equal 'kubernetes.azure.com/nodepool-type=VirtualMachineScaleSets,kubernetes.azure.com/kubelet-serving-ca=cluster,kubernetes.azure.com/agentpool=wp0'
        End

        It 'should append the label when it does not already exist within the label string'
            KUBELET_NODE_LABELS="kubernetes.azure.com/nodepool-type=VirtualMachineScaleSets,kubernetes.azure.com/agentpool=wp0"
            When call addKubeletNodeLabel "kubernetes.azure.com/kubelet-serving-ca=cluster"
            The stdout should not include 'kubelet node label kubernetes.azure.com/kubelet-serving-ca=cluster is already present, nothing to add'
            The variable KUBELET_NODE_LABELS should equal 'kubernetes.azure.com/nodepool-type=VirtualMachineScaleSets,kubernetes.azure.com/agentpool=wp0,kubernetes.azure.com/kubelet-serving-ca=cluster'
        End
    End

    Describe 'removeKubeletNodeLabel'
        It 'should remove the specified label when it exists within kubelet node labels'
            KUBELET_NODE_LABELS="kubernetes.azure.com/nodepool-type=VirtualMachineScaleSets,kubernetes.azure.com/kubelet-serving-ca=cluster,kubernetes.azure.com/agentpool=wp0"
            When call removeKubeletNodeLabel kubernetes.azure.com/kubelet-serving-ca=cluster
            The variable KUBELET_NODE_LABELS should equal 'kubernetes.azure.com/nodepool-type=VirtualMachineScaleSets,kubernetes.azure.com/agentpool=wp0'
        End

        It 'should remove the specified label when it is the first label within kubelet node labels'
            KUBELET_NODE_LABELS="kubernetes.azure.com/kubelet-serving-ca=cluster,kubernetes.azure.com/nodepool-type=VirtualMachineScaleSets,kubernetes.azure.com/agentpool=wp0"
            When call removeKubeletNodeLabel kubernetes.azure.com/kubelet-serving-ca=cluster
            The variable KUBELET_NODE_LABELS should equal 'kubernetes.azure.com/nodepool-type=VirtualMachineScaleSets,kubernetes.azure.com/agentpool=wp0'
        End

        It 'should remove the specified label when it is the last label within kubelet node labels'
            KUBELET_NODE_LABELS="kubernetes.azure.com/nodepool-type=VirtualMachineScaleSets,kubernetes.azure.com/agentpool=wp0,kubernetes.azure.com/kubelet-serving-ca=cluster"
            When call removeKubeletNodeLabel kubernetes.azure.com/kubelet-serving-ca=cluster
            The variable KUBELET_NODE_LABELS should equal 'kubernetes.azure.com/nodepool-type=VirtualMachineScaleSets,kubernetes.azure.com/agentpool=wp0'
        End

        It 'should not alter kubelet node labels if the target label does not exist'
            KUBELET_NODE_LABELS="kubernetes.azure.com/nodepool-type=VirtualMachineScaleSets,kubernetes.azure.com/agentpool=wp0"
            When call removeKubeletNodeLabel kubernetes.azure.com/kubelet-serving-ca=cluster
            The variable KUBELET_NODE_LABELS should equal 'kubernetes.azure.com/nodepool-type=VirtualMachineScaleSets,kubernetes.azure.com/agentpool=wp0'
        End

        It 'should return an empty string if the only label within kubelet node labels is the target'
            KUBELET_NODE_LABELS="kubernetes.azure.com/kubelet-serving-ca=cluster"
            When call removeKubeletNodeLabel kubernetes.azure.com/kubelet-serving-ca=cluster
            The variable KUBELET_NODE_LABELS should equal ''
        End
    End

    Describe 'assert_refresh_token'
        # Helper function to create a mock JWT token
        # Usage: create_mock_jwt_token '{"permissions":{"actions":["read","pull"]}}'
        create_mock_jwt_token() {
            local payload="$1"
            # JWT format: header.payload.signature
            # We only care about the payload for this test
            local header='{"alg":"none","typ":"JWT"}'
            local encoded_header=$(printf '%s' "$header" | base64 -w0 | tr '+/' '-_' | tr -d '=')
            local encoded_payload=$(printf '%s' "$payload" | base64 -w0 | tr '+/' '-_' | tr -d '=')
            local signature="mock_signature"
            printf '%s.%s.%s' "$encoded_header" "$encoded_payload" "$signature"
        }

        It 'should fail for no read RBAC token'
            # Create a token with permissions but without "read"
            local token=$(create_mock_jwt_token '{"permissions":{"actions":["delete"]}}')
            When run assert_refresh_token "$token" "read"
            The status should equal 212  # ERR_ORAS_PULL_UNAUTHORIZED
            The stdout should include "Required action 'read' not found in token permissions"
        End

        It 'should pass read RBAC token'
            # Create a token with permissions including "read"
            local token=$(create_mock_jwt_token '{"permissions":{"actions":["read", "delete"]}}')
            When run assert_refresh_token "$token" "read"
            The status should be success
            The stdout should include "Token validation passed"
        End

        It 'should pass ABAC token'
            # Create a token without permissions field (ABAC token)
            local token=$(create_mock_jwt_token '{"sub":"test@example.com","exp":1234567890}')
            When run assert_refresh_token "$token" "read"
            The status should be success
            The stdout should include "No permissions field found in token. Assuming ABAC token, skipping permission validation"
        End
    End

    Describe 'oras_login_with_kubelet_identity'
        It 'should return if client_id or tenant_id is empty'
            local acr_url="unneeded.azurecr.io"
            local client_id=""
            local tenant_id=""
            When run oras_login_with_kubelet_identity $acr_url $client_id $tenant_id
            The status should be success
            The stdout should include "client_id or tenant_id are not set. Oras login is not possible, proceeding with anonymous pull"
        End
        It 'should fail if access token fails for all endpoints'
            retrycmd_can_oras_ls_acr_anonymously() {
                return 1
            }
            retrycmd_get_aad_access_token(){
                echo "failed to retrieve kubelet identity token from IMDS, http code: 400, msg: {\"error\":\"invalid_request\",\"error_description\":\"Identity not found\"}"
                return $ERR_ORAS_PULL_UNAUTHORIZED
            }

            local acr_url="unneeded.azurecr.io"
            local client_id="failureClient"
            local tenant_id="mytenantID"
            When run oras_login_with_kubelet_identity $acr_url $client_id $tenant_id
            The status should be failure
            The stdout should include "failed to get access token with endpoint"
            The stdout should include "failed to obtain tokens with all endpoints"
        End
        It 'should fail if refresh token is an error for all endpoints'
            retrycmd_can_oras_ls_acr_anonymously() {
                return 1
            }
            retrycmd_get_aad_access_token(){
                echo "{\"access_token\":\"myAccessToken\"}"
            }
            retrycmd_get_refresh_token_for_oras(){
                echo "{\"error\":\"invalid_request\",\"error_description\":\"Identity not found\"}"
            }
            local acr_url="unneeded.azurecr.io"
            local client_id="myclientID"
            local tenant_id="failureID"
            When run oras_login_with_kubelet_identity $acr_url $client_id $tenant_id
            The status should be failure
            The stdout should include "failed to retrieve refresh token with endpoint"
            The stdout should include "failed to obtain tokens with all endpoints"
        End
        It 'should fallback to ARM endpoint when ACR endpoint fails access token'
            retrycmd_can_oras_ls_acr_anonymously() {
                return 1
            }
            retrycmd_get_aad_access_token(){
                url=$3
                # Use the URL to distinguish which endpoint is being called (subshell-safe)
                if echo "$url" | grep -q "containerregistry.azure.net"; then
                    echo "failed for acr endpoint"
                    return $ERR_ORAS_PULL_UNAUTHORIZED
                fi
                echo "{\"access_token\":\"armAccessToken\"}"
            }
            retrycmd_get_refresh_token_for_oras(){
                echo "{\"refresh_token\":\"myRefreshToken\"}"
            }
            retrycmd_oras_login(){
                return 0
            }
            local acr_url="fallback.azurecr.io"
            local client_id="myclientID"
            local tenant_id="mytenantID"
            When run oras_login_with_kubelet_identity $acr_url $client_id $tenant_id
            The status should be success
            The stdout should include "failed to get access token with endpoint https://containerregistry.azure.net"
            The stdout should include "successfully obtained acr refresh tokens with endpoint: https://management.azure.com/"
            The stdout should include "successfully logged in to acr '$acr_url' with identity token"
            The stderr should be present
        End
        It 'should fallback to ARM endpoint when ACR endpoint fails refresh token'
            retrycmd_can_oras_ls_acr_anonymously() {
                return 1
            }
            retrycmd_get_aad_access_token(){
                url=$3
                # Return different tokens based on endpoint so refresh token mock can distinguish
                if echo "$url" | grep -q "containerregistry.azure.net"; then
                    echo "{\"access_token\":\"acrAccessToken\"}"
                else
                    echo "{\"access_token\":\"armAccessToken\"}"
                fi
            }
            retrycmd_get_refresh_token_for_oras(){
                access_token=$5
                # Use the access token value to distinguish which endpoint is being used
                if [ "$access_token" = "acrAccessToken" ]; then
                    echo "{\"error\":\"invalid_request\"}"
                    return 0
                fi
                echo "{\"refresh_token\":\"myRefreshToken\"}"
            }
            retrycmd_oras_login(){
                return 0
            }
            local acr_url="fallback.azurecr.io"
            local client_id="myclientID"
            local tenant_id="mytenantID"
            When run oras_login_with_kubelet_identity $acr_url $client_id $tenant_id
            The status should be success
            The stdout should include "failed to retrieve refresh token with endpoint https://containerregistry.azure.net"
            The stdout should include "successfully obtained acr refresh tokens with endpoint: https://management.azure.com/"
            The stdout should include "successfully logged in to acr '$acr_url' with identity token"
            The stderr should be present
        End
        It 'should succeed with ACR endpoint on first try'
            retrycmd_can_oras_ls_acr_anonymously() {
                return 1
            }
            retrycmd_get_aad_access_token(){
                echo "{\"access_token\":\"myAccessToken\"}"
            }
            retrycmd_get_refresh_token_for_oras(){
                echo "{\"refresh_token\":\"myRefreshToken\"}"
            }
            retrycmd_oras_login(){
                return 0
            }
            local acr_url="success.azurecr.io"
            local client_id="myclientID"
            local tenant_id="mytenantID"
            When run oras_login_with_kubelet_identity $acr_url $client_id $tenant_id
            The status should be success
            The stdout should include "successfully obtained acr refresh tokens with endpoint: https://containerregistry.azure.net"
            The stdout should include "successfully logged in to acr '$acr_url' with identity token"
            The stderr should be present
        End
        It 'should fail if oras cannot login'
            retrycmd_can_oras_ls_acr_anonymously() {
                return 1
            }
            retrycmd_get_aad_access_token(){
                echo "{\"access_token\":\"myAccessToken\"}"
            }
            retrycmd_get_refresh_token_for_oras(){
                echo "{\"refresh_token\":\"myRefreshToken\"}"
            }
            retrycmd_oras_login(){
                return 1
            }
            local acr_url="failed.azurecr.io"
            local client_id="myclientID"
            local tenant_id="mytenantID"
            When run oras_login_with_kubelet_identity $acr_url $client_id $tenant_id
            The status should be failure
            The stdout should include "failed to login to acr '$acr_url' with identity token"
        End
        It 'should fallback to ARM endpoint when refresh token retrieval returns non-zero for ACR endpoint'
            retrycmd_can_oras_ls_acr_anonymously() {
                return 1
            }
            retrycmd_get_aad_access_token(){
                url=$3
                if echo "$url" | grep -q "containerregistry.azure.net"; then
                    echo "{\"access_token\":\"acrAccessToken\"}"
                else
                    echo "{\"access_token\":\"armAccessToken\"}"
                fi
            }
            retrycmd_get_refresh_token_for_oras(){
                access_token=$5
                if [ "$access_token" = "acrAccessToken" ]; then
                    return $ERR_ORAS_PULL_NETWORK_TIMEOUT
                fi
                echo "{\"refresh_token\":\"myRefreshToken\"}"
            }
            retrycmd_oras_login(){
                return 0
            }
            local acr_url="fallback.azurecr.io"
            local client_id="myclientID"
            local tenant_id="mytenantID"
            When run oras_login_with_kubelet_identity $acr_url $client_id $tenant_id
            The status should be success
            The stdout should include "failed to retrieve refresh token with endpoint https://containerregistry.azure.net"
            The stdout should include "successfully obtained acr refresh tokens with endpoint: https://management.azure.com/"
            The stdout should include "successfully logged in to acr '$acr_url' with identity token"
            The stderr should be present
        End
    End

    Describe 'updateKubeBinaryRegistryURL'
        logs_to_events() {
            echo "mock logs to events calling with $1"
        }
        K8S_REGISTRY_REPO="oss/binaries/kubernetes"
        BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER="mcr.microsoft.com"
        CPU_ARCH="amd64"
        It 'returns KUBE_BINARY_URL if it is already registry url'
            KUBE_BINARY_URL="mcr.microsoft.com/oss/binaries/kubernetes/kubernetes-node:v1.30.0-linux-amd64"

            When call updateKubeBinaryRegistryURL
            The variable KUBE_BINARY_REGISTRY_URL should equal "$KUBE_BINARY_URL"
            The output line 1 should equal "KUBE_BINARY_URL is a registry url, will use it to pull the kube binary"
        End
        It 'returns expected output from KUBE_BINARY_URL'
            KUBE_BINARY_URL="https://packages.aks.azure.com/kubernetes/v1.30.0-hotfix20241209/binaries/kubernetes-nodes-linux-amd64.tar.gz"
            KUBERNETES_VERSION="1.30.0"

            When call updateKubeBinaryRegistryURL
            The variable KUBE_BINARY_REGISTRY_URL should equal "$BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER/oss/binaries/kubernetes/kubernetes-node:v1.30.0-hotfix20241209-linux-amd64"
            The output line 1 should equal "Extracted version: v1.30.0-hotfix20241209 from KUBE_BINARY_URL: $KUBE_BINARY_URL"
        End
        It 'returns expected output for moonckae acs-mirror'
            KUBE_BINARY_URL="https://acs-mirror.azureedge.cn/kubernetes/v1.30.0-alpha/binaries/kubernetes-nodes-linux-amd64.tar.gz"
            KUBERNETES_VERSION="1.30.0"

            When call updateKubeBinaryRegistryURL
            The variable KUBE_BINARY_REGISTRY_URL should equal "$BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER/oss/binaries/kubernetes/kubernetes-node:v1.30.0-alpha-linux-amd64"
            The output line 1 should equal "Extracted version: v1.30.0-alpha from KUBE_BINARY_URL: $KUBE_BINARY_URL"
        End
        It 'uses KUBENETES_VERSION if KUBE_BINARY_URL is invalid'
            KUBE_BINARY_URL="https://invalidpath/v1.30.0-lts100/binaries/kubernetes-nodes-linux-amd64.tar.gz"
            KUBERNETES_VERSION="1.30.0"

            When call updateKubeBinaryRegistryURL
            The variable KUBE_BINARY_REGISTRY_URL should equal "$BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER/oss/binaries/kubernetes/kubernetes-node:v1.30.0-linux-amd64"
            The output line 1 should equal "KUBE_BINARY_URL is formatted unexpectedly, will use the kubernetes version as binary version: v$KUBERNETES_VERSION"
        End
    End

    Describe 'isRegistryUrl'
        It 'returns true for valid registry url with tag'
            When call isRegistryUrl 'mcr.microsoft.com/component/binary:1.0'
            The status should be success
            The stdout should eq ''
            The stderr should eq ''
        End

        It 'returns false for url without tag'
            When call isRegistryUrl 'mcr.microsoft.com/component/binary'
            The status should be failure
            The stdout should eq ''
            The stderr should eq ''
        End

        It 'returns false for http url'
            When call isRegistryUrl 'https://example.com/file.tar.gz'
            The status should be failure
            The stdout should eq ''
            The stderr should eq ''
        End

        It 'returns true for registry url with complex tag'
            When call isRegistryUrl 'myrepo.azurecr.io/myimage:1.2.3-beta_4'
            The status should be success
            The stdout should eq ''
            The stderr should eq ''
        End

        It 'returns false for empty string'
            When call isRegistryUrl ''
            The status should be failure
            The stdout should eq ''
            The stderr should eq ''
        End
    End

    Describe 'extract_value_from_kubelet_flags'
        It 'extracts value for existing flag'
            KUBELET_FLAGS="--flag1=value1 --flag2=value2 --flag3=value3"
            When call extract_value_from_kubelet_flags "$KUBELET_FLAGS" "flag2"
            The output should eq "value2"
            The status should be success
        End

        It 'extracts value for existing flag with dash'
            KUBELET_FLAGS="--flag1=value1 --flag2=value2 --flag3=value3"
            When call extract_value_from_kubelet_flags "$KUBELET_FLAGS" "--flag1"
            The output should eq "value1"
            The status should be success
        End

        It 'returns empty string for non-existing flag'
            KUBELET_FLAGS="--flag1=value1 --flag2=value2 --flag3=value3"
            When call extract_value_from_kubelet_flags "$KUBELET_FLAGS" "flag4"
            The output should eq ""
            The status should be success
        End

        It 'handles flags without values'
            KUBELET_FLAGS="--flag1 --flag2=value2 --flag3"
            When call extract_value_from_kubelet_flags "$KUBELET_FLAGS" "flag1"
            The output should eq ""
            The status should be success
        End

        It 'handles empty KUBELET_FLAGS'
            KUBELET_FLAGS=""
            When call extract_value_from_kubelet_flags "$KUBELET_FLAGS" "flag1"
            The output should eq ""
            The status should be success
        End

        It 'handles flags with special characters in values'
            KUBELET_FLAGS="--flag1=value-with-dash --flag2=value_with_underscore --flag3=value.with.dot"
            When call extract_value_from_kubelet_flags "$KUBELET_FLAGS" "flag1"
            The output should eq "value-with-dash"
            The status should be success
        End
    End

    Describe 'get_sandbox_image'
        It 'get result from containerd config'
            get_sandbox_image_from_containerd_config(){
                echo "sandbox_image_from_containerd_config"
            }
            When call get_sandbox_image
            The output should eq "sandbox_image_from_containerd_config"
            The status should be success
        End

        It 'get result from kubelet flags if failed to get from containerd config'
            get_sandbox_image_from_containerd_config(){
                echo ""
            }
            extract_value_from_kubelet_flags(){
                echo "sandbox_image_from_kubelet_flags"
            }
            When call get_sandbox_image
            The output should eq "sandbox_image_from_kubelet_flags"
            The status should be success
        End


        It 'get result from kubelet flags when k8s < 1.35.0 if failed to get from containerd config'
            get_sandbox_image_from_containerd_config(){
                echo ""
            }
            extract_value_from_kubelet_flags(){
                echo "sandbox_image_from_kubelet_flags"
            }
            KUBERNETES_VERSION="1.34.0"
            When call get_sandbox_image
            The output should eq "sandbox_image_from_kubelet_flags"
            The status should be success
        End

        It 'should not try to read from kubelet flags when k8s >= 1.35.0'
            get_sandbox_image_from_containerd_config(){
                echo ""
            }
            extract_value_from_kubelet_flags(){
                echo "sandbox_image_from_kubelet_flags"
            }
            KUBERNETES_VERSION="1.35.0"
            When call get_sandbox_image
            The output should eq ""
            The status should be success
        End

        It 'returns empty string if both failed'
            get_sandbox_image_from_containerd_config(){
                echo ""
            }
            extract_value_from_kubelet_flags(){
                echo ""
            }
            When call get_sandbox_image
            The output should eq ""
            The status should be success
        End
    End

    Describe 'get_sandbox_image_from_containerd_config'
        It 'returns empty string if config file does not exist'
            When call get_sandbox_image_from_containerd_config "non_existing_file"
            The output should eq ""
            The status should be success
        End

        It 'get result from v1 containerd config'
            cat > existing_file << EOF
version = 2
oom_score = -999
[plugins."io.containerd.grpc.v1.cri"]
  sandbox_image = "sandbox_image_from_containerd_config"
[metrics]
  address = "0.0.0.0:10257"
EOF
            When call get_sandbox_image_from_containerd_config "existing_file"
            The output should eq "sandbox_image_from_containerd_config"
            The status should be success
			rm -f existing_file
        End

        It 'get result from v2 containerd config'
            cat > existing_file << EOF
version = 3
oom_score = -999
[plugins."io.containerd.grpc.v1.cri"]
  sandbox = "sandbox_image_from_containerd_config"
[metrics]
  address = "0.0.0.0:10257"
EOF
            When call get_sandbox_image_from_containerd_config "existing_file"
            The output should eq "sandbox_image_from_containerd_config"
            The status should be success
			rm -f existing_file
        End

        It 'fails from invalid containerd config'
            cat > existing_file << EOF
version = 2
oom_score = -999
[plugins."io.containerd.grpc.v1.cri"]
  sandbox_xxxx = "sandbox_image_from_containerd_config"
[metrics]
  address = "0.0.0.0:10257"
EOF
            When call get_sandbox_image_from_containerd_config "existing_file"
            The output should eq ""
            The status should be success
			rm -f existing_file
        End
    End

    Describe 'getSystemdArch'
        It 'returns x86-64 for amd64 architecture'
            # Mock getCPUArch to return amd64
            getCPUArch() {
                echo "amd64"
            }
            When call getSystemdArch
            The output should equal "x86-64"
        End

        It 'returns arm64 for arm64 architecture'
            # Mock getCPUArch to return arm64
            getCPUArch() {
                echo "arm64"
            }
            When call getSystemdArch
            The output should equal "arm64"
        End

        It 'returns the same value for unknown architectures'
            # Mock getCPUArch to return unknown architecture
            getCPUArch() {
                echo "unknown"
            }
            When call getSystemdArch
            The output should equal "unknown"
        End
    End

    Describe 'resolveKubeletReservedCgroups'
        It 'is a no-op when neither config-file mode nor flags carry the cgroup names'
            KUBELET_CONFIG_FILE_ENABLED="false"
            KUBELET_CONFIG_FILE_CONTENT=""
            KUBELET_FLAGS="--node-ip=10.0.0.1 --rotate-certificates=true"
            When call resolveKubeletReservedCgroups
            The variable KUBE_RESERVED_CGROUP should equal ""
            The variable SYSTEM_RESERVED_CGROUP should equal ""
            The status should be success
        End

        It 'extracts cgroup names from KUBELET_FLAGS in flag mode'
            KUBELET_CONFIG_FILE_ENABLED="false"
            KUBELET_CONFIG_FILE_CONTENT=""
            KUBELET_FLAGS="--kube-reserved-cgroup=/kubereserved.slice --system-reserved-cgroup=/system.slice --node-ip=10.0.0.1"
            When call resolveKubeletReservedCgroups
            The variable KUBE_RESERVED_CGROUP should equal "/kubereserved.slice"
            The variable SYSTEM_RESERVED_CGROUP should equal "/system.slice"
            The status should be success
        End

        It 'extracts cgroup names from KUBELET_CONFIG_FILE_CONTENT in config-file mode'
            KUBELET_CONFIG_FILE_ENABLED="true"
            KUBELET_CONFIG_FILE_CONTENT=$(cat spec/parts/linux/cloud-init/artifacts/kubelet_mocks/config_file/node_hardening_enabled.json | base64 -w 0)
            # Even though flags carry the values, config-file mode must win.
            KUBELET_FLAGS="--kube-reserved-cgroup=/wrong.slice --system-reserved-cgroup=/wrong.slice"
            When call resolveKubeletReservedCgroups
            The variable KUBE_RESERVED_CGROUP should equal "/kubereserved.slice"
            The variable SYSTEM_RESERVED_CGROUP should equal "/system.slice"
            The status should be success
        End

        It 'returns empty strings in config-file mode when the JSON does not opt into hardening'
            KUBELET_CONFIG_FILE_ENABLED="true"
            KUBELET_CONFIG_FILE_CONTENT=$(cat spec/parts/linux/cloud-init/artifacts/kubelet_mocks/config_file/server_tls_bootstrap_enabled.json | base64 -w 0)
            KUBELET_FLAGS=""
            When call resolveKubeletReservedCgroups
            The variable KUBE_RESERVED_CGROUP should equal ""
            The variable SYSTEM_RESERVED_CGROUP should equal ""
            The status should be success
        End
    End

    Describe 'ensureKubeletCgroupHierarchy'
        # Use a per-test temp directory and point the function's path overrides at
        # it so the slice unit file and drop-in are created in a sandbox rather
        # than under /etc/systemd. The cgroupv2 marker is similarly redirected to
        # a temp file so we can toggle its presence without touching the host.
        setup_paths() {
            ENSURE_CGROUP_TMPDIR=$(mktemp -d)
            export CGROUPV2_MARKER_PATH="${ENSURE_CGROUP_TMPDIR}/cgroup.controllers"
            export KUBE_RESERVED_SLICE_UNIT_PATH="${ENSURE_CGROUP_TMPDIR}/kubereserved.slice"
            export KUBELET_SERVICE_DROPIN_DIR="${ENSURE_CGROUP_TMPDIR}/kubelet.service.d"
            export CONTAINERD_SERVICE_DROPIN_DIR="${ENSURE_CGROUP_TMPDIR}/containerd.service.d"
            : > "${CGROUPV2_MARKER_PATH}" # cgroupv2 present by default
        }
        cleanup_paths() {
            [ -n "${ENSURE_CGROUP_TMPDIR:-}" ] && rm -rf "${ENSURE_CGROUP_TMPDIR}"
        }

        It 'is a no-op when neither cgroup is configured'
            KUBE_RESERVED_CGROUP=""
            SYSTEM_RESERVED_CGROUP=""
            When call ensureKubeletCgroupHierarchy
            The status should be success
            The output should equal ""
        End

        It 'rejects unsupported KUBE_RESERVED_CGROUP values'
            setup_paths
            KUBE_RESERVED_CGROUP="/custom.slice"
            SYSTEM_RESERVED_CGROUP=""
            When call ensureKubeletCgroupHierarchy
            cleanup_paths
            The status should be failure
            The output should include "unsupported KUBE_RESERVED_CGROUP=/custom.slice"
        End

        It 'rejects unsupported SYSTEM_RESERVED_CGROUP values'
            setup_paths
            KUBE_RESERVED_CGROUP=""
            SYSTEM_RESERVED_CGROUP="/custom.slice"
            When call ensureKubeletCgroupHierarchy
            cleanup_paths
            The status should be failure
            The output should include "unsupported SYSTEM_RESERVED_CGROUP=/custom.slice"
        End

        It 'fails when the cgroupv2 unified hierarchy is not detected'
            setup_paths
            rm -f "${CGROUPV2_MARKER_PATH}"
            KUBE_RESERVED_CGROUP="/kubereserved.slice"
            SYSTEM_RESERVED_CGROUP=""
            When call ensureKubeletCgroupHierarchy
            cleanup_paths
            The status should be failure
            The output should include "cgroupv2 unified hierarchy not detected"
        End

        It 'creates kubereserved.slice and the kubelet.service and containerd.service drop-ins'
            setup_paths
            systemctl() { return 0; }
            systemctlEnableAndStart() { return 0; }
            KUBE_RESERVED_CGROUP="/kubereserved.slice"
            SYSTEM_RESERVED_CGROUP="/system.slice"
            When call ensureKubeletCgroupHierarchy
            slice_contents=$(cat "${KUBE_RESERVED_SLICE_UNIT_PATH}" 2>/dev/null)
            dropin_contents=$(cat "${KUBELET_SERVICE_DROPIN_DIR}/10-kubereserved-slice.conf" 2>/dev/null)
            containerd_dropin_contents=$(cat "${CONTAINERD_SERVICE_DROPIN_DIR}/10-kubereserved-slice.conf" 2>/dev/null)
            cleanup_paths
            The status should be success
            The variable slice_contents should include "Description=Slice for kube-reserved enforcement"
            The variable slice_contents should include "WantedBy=slices.target"
            The variable dropin_contents should include "Wants=kubereserved.slice"
            The variable dropin_contents should include "After=kubereserved.slice"
            The variable dropin_contents should include "Slice=kubereserved.slice"
            The variable containerd_dropin_contents should include "Wants=kubereserved.slice"
            The variable containerd_dropin_contents should include "After=kubereserved.slice"
            The variable containerd_dropin_contents should include "Slice=kubereserved.slice"
        End

        It 'returns failure when systemctlEnableAndStart kubereserved.slice fails'
            setup_paths
            systemctl() { return 0; }
            systemctlEnableAndStart() { return 1; }
            KUBE_RESERVED_CGROUP="/kubereserved.slice"
            SYSTEM_RESERVED_CGROUP=""
            When call ensureKubeletCgroupHierarchy
            cleanup_paths
            The status should be failure
            The output should include "failed to enable and start kubereserved.slice"
        End
    End

    Describe 'checkEgressEndpoints'
        # Stub curl: hosts in FAIL_HOSTS time out, a --connect-to through the CDN alias counts as that
        # host, and MCR discovery redirects to a signed regional data endpoint URL.
        curl() {
            # Real curl is a binary that writes no xtrace, so the stub silences its own trace.
            { set +x; } 2>/dev/null
            local target=${*: -1} host arg
            host=${target#https://}
            host=${host%%/*}
            for arg in "$@"; do
                case $arg in *:443:mcr-0001.mcr-msedge.net:443) host=mcr-0001.mcr-msedge.net ;; esac
            done
            if [ "${RECORD_ALIAS_ARGS:-}" = "1" ] && [ "$host" = "mcr-0001.mcr-msedge.net" ]; then
                printf 'args=%s|NO_PROXY=%s|no_proxy=%s\n' "$*" "${NO_PROXY-<unset>}" "${no_proxy-<unset>}" > "${ALIAS_ARGS_FILE}"
            fi
            if [ -n "${ALL_CURL_ARGS_FILE:-}" ]; then
                printf '%s\n' "$*" >> "${ALL_CURL_ARGS_FILE}"
            fi
            case " ${FAIL_HOSTS:-} " in *" ${host} "*) printf '%s\n' "${CURL_ERR:-curl: (28) Connection timed out}" >&2; return "${CURL_EXIT:-28}" ;; esac
            case "$*" in *redirect_url*) printf '%s|%s' "${MCR_DISCOVERY_CODE:-307}" "${MCR_DISCOVERY_REDIRECT-https://eastus.data.mcr.microsoft.com/blob?sig=SECRET}" ;; esac
            return 0
        }
        # Runs the check for the given cloud against a sandboxed events directory, then prints its event.
        run_check() {
            local root
            root=$(mktemp -d)
            EVENTS_LOGGING_DIR="${root}/events/"
            checkEgressEndpoints "$1" || echo "unexpected failure"
            jq -c '{level: .EventLevel, task: .TaskName, message: (.Message | fromjson)}' "${root}"/events/*.json
            rm -rf "${root}"
        }
        # Runs the check with a specific MCR_REPOSITORY_BASE and prints the event plus discovery curl args.
        run_check_with_mcr_base() {
            local args_file out
            args_file=$(mktemp)
            out=$(MCR_REPOSITORY_BASE="$1" ALL_CURL_ARGS_FILE="$args_file" run_check "$2")
            printf '%s\n' "$out"
            grep 'v2/oss/kubernetes/pause' "$args_file" || true
            rm -f "$args_file"
        }

        It 'records an informational event when every public cloud endpoint is reachable'
            FAIL_HOSTS=""
            When call run_check AzurePublicCloud
            The status should be success
            The output should include '"level":"Informational","task":"AKS.CSE.egressCheck"'
            The output should include '"https://mcr-0001.mcr-msedge.net","https://mcr.microsoft.com"'
            The output should include '"https://eastus.data.mcr.microsoft.com"'
            The output should include '"Blocked":[],"Skipped":false,"Incomplete":[]'
        End

        It 'records a blocked MCR data endpoint by host only, without tracing the signed query'
            FAIL_HOSTS="eastus.data.mcr.microsoft.com"
            # Trace with set -x, but in a subshell so tracing cannot leak into ShellSpec and hang it.
            When call eval '( set -x; run_check AzurePublicCloud )'
            The output should include '"level":"Error"'
            The output should include '"Blocked":["https://eastus.data.mcr.microsoft.com: curl exit 28"]'
            The output should not include 'SECRET'
            The output should not include 'sig='
            The stderr should not include 'SECRET'
            The stderr should not include 'sig='
        End

        It 'skips clouds without a public endpoint list'
            FAIL_HOSTS="mcr.microsoft.com"
            When call run_check USNatCloud
            The status should be success
            The output should include '"Checked":[],"Blocked":[],"Skipped":true'
        End

        It 'records a blocked CDN alias under its own name, not mcr.microsoft.com'
            FAIL_HOSTS="mcr-0001.mcr-msedge.net"
            When call run_check AzurePublicCloud
            The status should be success
            The output should include '"level":"Error"'
            The output should include '"Blocked":["https://mcr-0001.mcr-msedge.net: curl exit 28"]'
        End

        It 'does not leak proxy credentials from curl stderr on failure'
            FAIL_HOSTS="mcr.microsoft.com"
            CURL_EXIT=5
            CURL_ERR="curl: (5) Could not resolve proxy: http://proxyuser:SuperSecretProxyPass@bad-proxy:8080"
            When call run_check AzurePublicCloud
            The status should be success
            The output should include '"level":"Error"'
            The output should include '"Blocked":["https://mcr.microsoft.com: curl exit 5"]'
            The output should not include 'SuperSecretProxyPass'
            The output should not include 'proxyuser'
            The stderr should not include 'SuperSecretProxyPass'
        End

        It 'records a single bounded exit code entry for multiline TLS diagnostics'
            FAIL_HOSTS="mcr.microsoft.com"
            CURL_EXIT=60
            CURL_ERR=$'curl: (60) SSL certificate problem: unable to get local issuer certificate\nMore details here: https://curl.se/docs/sslcerts.html\n\ncurl failed to verify the legitimacy of the server.'
            When call run_check AzurePublicCloud
            The status should be success
            The output should include '"level":"Error"'
            The output should include '"Blocked":["https://mcr.microsoft.com: curl exit 60"]'
            The output should not include 'unable to get local issuer certificate'
        End

        It 'does not pass --proxy-insecure to curl'
            run_check_recording_args() {
                local args_file args_out
                args_file=$(mktemp)
                ALL_CURL_ARGS_FILE="$args_file" run_check AzurePublicCloud >/dev/null
                args_out=$(cat "$args_file")
                rm -f "$args_file"
                printf '%s\n' "$args_out"
            }
            FAIL_HOSTS=""
            When call run_check_recording_args
            The status should be success
            The output should include 'https://mcr.microsoft.com'
            The output should not include '--proxy-insecure'
        End

        It 'probes mcr.azure.cn in Azure China cloud'
            FAIL_HOSTS="mcr.azure.cn"
            When call run_check AzureChinaCloud
            The status should be success
            The output should include '"level":"Error"'
            The output should include '"https://mcr.azure.cn","https://mcr.azk8s.cn"'
            The output should include '"Blocked":["https://mcr.azure.cn: curl exit 28"]'
        End

        It 'strips a trailing slash from MCR_REPOSITORY_BASE for public MCR and data discovery'
            FAIL_HOSTS=""
            When call run_check_with_mcr_base "mcr.microsoft.com/" AzurePublicCloud
            The status should be success
            The output should include '"https://mcr-0001.mcr-msedge.net","https://mcr.microsoft.com"'
            The output should include 'https://mcr.microsoft.com/v2/oss/kubernetes/pause/blobs/'
            The output should not include 'https://mcr.microsoft.com//v2/'
        End

        It 'uses a custom MCR_REPOSITORY_BASE for registry and data discovery and skips the public CDN alias'
            FAIL_HOSTS=""
            MCR_DISCOVERY_REDIRECT="https://westus.data.mcr.custom.example/blob?sig=SECRET"
            When call run_check_with_mcr_base "mcr.custom.example/" AzurePublicCloud
            The status should be success
            The output should include '"https://mcr.custom.example"'
            The output should include '"https://westus.data.mcr.custom.example"'
            The output should include 'https://mcr.custom.example/v2/oss/kubernetes/pause/blobs/'
            The output should not include 'mcr-0001.mcr-msedge.net'
            The output should not include 'SECRET'
        End

        It 'avoids duplicating mcr.azure.cn when MCR_REPOSITORY_BASE is set on Azure China cloud'
            FAIL_HOSTS=""
            When call run_check_with_mcr_base "mcr.azure.cn/" AzureChinaCloud
            The status should be success
            The output should include '"Checked":["https://mcr.azure.cn","https://mcr.azk8s.cn"'
            The output should not include 'v2/oss/kubernetes/pause'
        End

        It 'records MCR data discovery as incomplete when a proxy rejects the blob request without a redirect'
            FAIL_HOSTS=""
            MCR_DISCOVERY_CODE="403"
            MCR_DISCOVERY_REDIRECT=""
            When call run_check AzurePublicCloud
            The status should be success
            The output should include '"level":"Informational"'
            The output should include '"Blocked":[],"Skipped":false'
            The output should include '"Incomplete":["https://*.data.mcr.microsoft.com: HTTP 403 without https redirect"]'
            The output should not include 'eastus.data.mcr.microsoft.com'
        End

        It 'records MCR data discovery as incomplete when curl fails or returns a non-HTTP status'
            FAIL_HOSTS="mcr.microsoft.com"
            When call run_check AzurePublicCloud
            The status should be success
            The output should include '"level":"Error"'
            The output should include '"Incomplete":["https://*.data.mcr.microsoft.com: curl exit 28"]'
        End

        It 'records MCR data discovery as incomplete without leaking query secrets on non-HTTPS, unexpected, or invalid redirects'
            FAIL_HOSTS=""
            MCR_DISCOVERY_CODE="invalid"
            MCR_DISCOVERY_REDIRECT="http://eastus.data.mcr.microsoft.com/blob?sig=SECRET"
            When call eval '( set -x; run_check AzurePublicCloud )'
            The status should be success
            The output should include '"Incomplete":["https://*.data.mcr.microsoft.com: no https redirect"]'
            The output should not include 'SECRET'
            The output should not include 'sig='
            The stderr should not include 'SECRET'
            The stderr should not include 'sig='
        End

        It 'records unexpected MCR redirect hosts as incomplete without leaking query secrets'
            FAIL_HOSTS=""
            MCR_DISCOVERY_CODE="307"
            MCR_DISCOVERY_REDIRECT="https://proxy.example.com/login?sig=SECRET"
            When call eval '( set -x; run_check AzurePublicCloud )'
            The status should be success
            The output should include '"Incomplete":["https://*.data.mcr.microsoft.com: unexpected redirect host"]'
            The output should not include 'proxy.example.com'
            The output should not include 'SECRET'
            The output should not include 'sig='
            The stderr should not include 'SECRET'
            The stderr should not include 'sig='
        End

        It 'records invalid MCR regional labels as incomplete without leaking query secrets'
            FAIL_HOSTS=""
            MCR_DISCOVERY_CODE="307"
            MCR_DISCOVERY_REDIRECT="https://bad_host.data.mcr.microsoft.com/blob?sig=SECRET"
            When call eval '( set -x; run_check AzurePublicCloud )'
            The status should be success
            The output should include '"Incomplete":["https://*.data.mcr.microsoft.com: invalid redirect host"]'
            The output should not include 'bad_host.data.mcr.microsoft.com'
            The output should not include 'SECRET'
            The output should not include 'sig='
            The stderr should not include 'SECRET'
            The stderr should not include 'sig='
        End

        # Runs checkEgressEndpoints with explicit NO_PROXY/no_proxy settings and prints the curl arguments
        # and proxy-bypass environment observed by the MCR CDN alias probe.
        run_alias_noproxy() {
            local args_file out
            args_file=$(mktemp)
            (
                unset NO_PROXY no_proxy
                [ "$1" = "<unset>" ] || export NO_PROXY="$1"
                [ "$2" = "<unset>" ] || export no_proxy="$2"
                RECORD_ALIAS_ARGS=1 ALIAS_ARGS_FILE="$args_file" run_check AzurePublicCloud >/dev/null
            )
            out=$(cat "$args_file")
            rm -f "$args_file"
            printf '%s\n' "$out"
        }

        It 'bypasses the proxy for the MCR CDN alias when NO_PROXY matches the alias'
            FAIL_HOSTS=""
            When call run_alias_noproxy "mcr-0001.mcr-msedge.net" "<unset>"
            The status should be success
            The output should include '--connect-to mcr.microsoft.com:443:mcr-0001.mcr-msedge.net:443'
            The output should include '--noproxy mcr.microsoft.com'
        End

        It 'matches comma-delimited domain-suffix NO_PROXY entries with surrounding horizontal whitespace against the MCR CDN alias'
            FAIL_HOSTS=""
            When call run_alias_noproxy $'localhost,\t.mcr-msedge.net \t, example.com' "<unset>"
            The status should be success
            The output should include '--connect-to mcr.microsoft.com:443:mcr-0001.mcr-msedge.net:443'
            The output should include '--noproxy mcr.microsoft.com'
        End

        It 'does not treat space-delimited NO_PROXY entries without commas as matching the MCR CDN alias'
            FAIL_HOSTS=""
            When call run_alias_noproxy "localhost .mcr-msedge.net" "<unset>"
            The status should be success
            The output should include '--connect-to mcr.microsoft.com:443:mcr-0001.mcr-msedge.net:443'
            The output should not include '--noproxy mcr.microsoft.com'
        End

        It 'matches literal wildcard NO_PROXY="*"'
            FAIL_HOSTS=""
            When call run_alias_noproxy "*" "<unset>"
            The status should be success
            The output should include '--connect-to mcr.microsoft.com:443:mcr-0001.mcr-msedge.net:443'
            The output should include '--noproxy mcr.microsoft.com'
        End

        It 'does not treat a comma-combined wildcard in NO_PROXY as matching the MCR CDN alias'
            FAIL_HOSTS=""
            When call run_alias_noproxy "localhost,*" "<unset>"
            The status should be success
            The output should include '--connect-to mcr.microsoft.com:443:mcr-0001.mcr-msedge.net:443'
            The output should not include '--noproxy mcr.microsoft.com'
        End

        It 'clears NO_PROXY for the MCR CDN alias probe when only mcr.microsoft.com is in NO_PROXY'
            FAIL_HOSTS=""
            When call run_alias_noproxy "mcr.microsoft.com" "<unset>"
            The status should be success
            The output should include '--connect-to mcr.microsoft.com:443:mcr-0001.mcr-msedge.net:443'
            The output should include '|NO_PROXY=<unset>|no_proxy=<unset>'
            The output should not include '--noproxy mcr.microsoft.com'
        End

        It 'does not bypass the proxy for port-qualified or partial-label NO_PROXY entries'
            FAIL_HOSTS=""
            When call run_alias_noproxy "mcr-0001.mcr-msedge.net:443,msedge.net" "<unset>"
            The status should be success
            The output should include '--connect-to mcr.microsoft.com:443:mcr-0001.mcr-msedge.net:443'
            The output should not include '--noproxy mcr.microsoft.com'
        End

        It 'gives non-empty lowercase no_proxy precedence over NO_PROXY'
            FAIL_HOSTS=""
            When call run_alias_noproxy "mcr-0001.mcr-msedge.net" "localhost"
            The status should be success
            The output should include '--connect-to mcr.microsoft.com:443:mcr-0001.mcr-msedge.net:443'
            The output should not include '--noproxy mcr.microsoft.com'
        End

        It 'falls back to NO_PROXY when lowercase no_proxy is empty, matching libcurl'
            FAIL_HOSTS=""
            When call run_alias_noproxy "mcr-0001.mcr-msedge.net" ""
            The status should be success
            The output should include '--connect-to mcr.microsoft.com:443:mcr-0001.mcr-msedge.net:443'
            The output should include '--noproxy mcr.microsoft.com'
        End

        It 'clears NO_PROXY when lowercase no_proxy is empty and NO_PROXY matches only mcr.microsoft.com'
            FAIL_HOSTS=""
            When call run_alias_noproxy "mcr.microsoft.com" ""
            The status should be success
            The output should include '--connect-to mcr.microsoft.com:443:mcr-0001.mcr-msedge.net:443'
            The output should include '|NO_PROXY=<unset>|no_proxy=<unset>'
            The output should not include '--noproxy mcr.microsoft.com'
        End
    End
End

Describe 'GPU driver image reference resolution'
    # Both references are computed when cse_helpers.sh is sourced, so each case re-sources the
    # script in a clean child shell with the environment the RP would supply.
    resolve_driver_refs() {
        env -u NVIDIA_DRIVER_IMAGE -u NVIDIA_DRIVER_IMAGE_PULL_REF -u MCR_REPOSITORY_BASE "$@" bash -c \
            'source ./parts/linux/cloud-init/artifacts/cse_helpers.sh >/dev/null 2>&1; echo "$NVIDIA_DRIVER_IMAGE $NVIDIA_DRIVER_IMAGE_PULL_REF"'
    }

    It 'uses public MCR for both references when MCR_REPOSITORY_BASE is unset'
        When call resolve_driver_refs GPU_DRIVER_TYPE=grid
        The status should be success
        The output should eq "mcr.microsoft.com/aks/aks-gpu-grid mcr.microsoft.com/aks/aks-gpu-grid"
    End

    It 'uses public MCR for both references when MCR_REPOSITORY_BASE is empty'
        When call resolve_driver_refs MCR_REPOSITORY_BASE= GPU_DRIVER_TYPE=grid
        The status should be success
        The output should eq "mcr.microsoft.com/aks/aks-gpu-grid mcr.microsoft.com/aks/aks-gpu-grid"
    End

    It 'pulls from the sovereign MCR endpoint and strips the trailing slash'
        When call resolve_driver_refs MCR_REPOSITORY_BASE=mcr.microsoft.scloud/ GPU_DRIVER_TYPE=grid
        The status should be success
        The output should eq "mcr.microsoft.com/aks/aks-gpu-grid mcr.microsoft.scloud/aks/aks-gpu-grid"
    End

    It 'pulls from the sovereign MCR endpoint supplied without a trailing slash'
        When call resolve_driver_refs MCR_REPOSITORY_BASE=mcr.microsoft.eaglex.ic.gov GPU_DRIVER_TYPE=grid
        The status should be success
        The output should eq "mcr.microsoft.com/aks/aks-gpu-grid mcr.microsoft.eaglex.ic.gov/aks/aks-gpu-grid"
    End

    It 'applies the cloud-aware base to every driver type'
        When call resolve_driver_refs MCR_REPOSITORY_BASE=mcr.azure.cn/ GPU_DRIVER_TYPE=cuda-lts
        The status should be success
        The output should eq "mcr.microsoft.com/aks/aks-gpu-cuda-lts mcr.azure.cn/aks/aks-gpu-cuda-lts"
    End

    # Regression guard: the VHD bakes aks-gpu-cuda-lts under its mcr.microsoft.com name and
    # configGPUDrivers matches it exactly, so a cloud-specific value here would break every
    # sovereign CUDA node's cache hit.
    It 'keeps the cache-facing reference on public MCR regardless of cloud'
        When call resolve_driver_refs MCR_REPOSITORY_BASE=mcr.microsoft.scloud/ GPU_DRIVER_TYPE=cuda-lts
        The status should be success
        The output should start with "mcr.microsoft.com/aks/aks-gpu-cuda-lts "
    End
End
