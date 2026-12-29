#!/bin/bash
COMPONENTS_FILEPATH=/opt/azure/components.json
VHD_LOGS_FILEPATH=/opt/azure/vhd-install.complete
UBUNTU_OS_NAME="UBUNTU"
MARINER_OS_NAME="MARINER"
AZURELINUX_OS_NAME="AZURELINUX"
MARINER_KATA_OS_NAME="MARINERKATA"
AZURELINUX_KATA_OS_NAME="AZURELINUXKATA"
FLATCAR_OS_NAME="FLATCAR"
ACL_OS_VARIANT="AZURECONTAINERLINUX"

THIS_DIR="$(cd "$(dirname ${BASH_SOURCE[0]})" && pwd)"

OS_VERSION="$1"
ENABLE_FIPS="$2"
OS_SKU="$3"
GIT_BRANCH="$4"
# Strip transport prefixes while accepting legacy unprefixed arguments.
IMG_SKU="${5#img-sku:}"
FEATURE_FLAGS="${6#feature-flags:}"
GIT_COMMIT_HASH="$7"
AGENTBAKER_REPOSITORY_URL="${8:-https://github.com/Azure/AgentBaker.git}"

systemctl daemon-reload && systemctl restart containerd

# List of "ERROR/WARNING" message we want to ignore in the cloud-init.log
# 1. "Command ['hostname', '-f']":
#   Running hostname -f will fail on current AzureLinux AKS image. We don't not have active plan to resolve
#   this for stable version and there is no customer issues collected. Ignore this failure now.
CLOUD_INIT_LOG_MSG_IGNORE_LIST=(
  "Command ['hostname', '-f']"
)

err() {
  echo "$1:Error: $2" >>/dev/stderr
}

# assertPackageVersion verifies that the installed deb/rpm package version matches
# either the exact expected version or, when allowed, that upstream version plus
# a distro package revision.
# shellcheck disable=SC2016
assertPackageVersion() {
  local test="$1"
  local packageName="$2"
  local expectedVersion="$3"
  local allowRevision="${4:-false}"

  local installedVersion=""
  if command -v dpkg-query >/dev/null 2>&1 && dpkg-query -W -f='${Status}' "$packageName" 2>/dev/null | grep -q "install ok installed"; then
    # dpkg versions may include an epoch prefix (e.g. "1:..."); strip it for comparison with components.json.
    installedVersion=$(dpkg-query -W -f='${Version}' "$packageName" 2>/dev/null | sed 's/^[0-9]*://')
  elif command -v rpm >/dev/null 2>&1 && rpm -q "$packageName" >/dev/null 2>&1; then
    installedVersion=$(rpm -q --queryformat '%{VERSION}-%{RELEASE}' "$packageName" 2>/dev/null)
  else
    err "$test" "$packageName is not installed"
    return 1
  fi

  echo "$test: checking if installed $packageName version '$installedVersion' matches expected '$expectedVersion'"
  local versionMatches=false
  if [ "$installedVersion" = "$expectedVersion" ]; then
    versionMatches=true
  elif [ "$allowRevision" = "true" ]; then
    case "$installedVersion" in
      "${expectedVersion}-"*|"${expectedVersion}+"*) versionMatches=true ;;
    esac
  fi

  if [ "$versionMatches" != "true" ]; then
    err "$test" "installed $packageName version '$installedVersion' does not match expected '$expectedVersion' from components.json"
    return 1
  fi
  return 0
}

testEmudhraRootRemoval() {
  local bundle subjects checked=0
  for bundle in "$@"; do
    [ -e "$bundle" ] || [ -L "$bundle" ] || continue
    subjects=$(set -o pipefail; openssl crl2pkcs7 -nocrl -certfile "$bundle" | openssl pkcs7 -print_certs -noout) ||
      { err testEmudhraRootRemoval "Cannot read $bundle"; return 1; }
    if ! grep -Eq '^subject=.*CN ?= ?DigiCert Global Root G2(,|$)' <<< "$subjects" ||
      grep -Eq '^subject=.*CN ?= ?(emSign ECC Root CA - G3|AAA Certificate Services)(,|$)' <<< "$subjects"; then
      err testEmudhraRootRemoval "$bundle: control root missing, or emSign/AAA root still trusted"
      return 1
    fi
    checked=1
  done
  [ "$checked" -eq 1 ] || { err testEmudhraRootRemoval "No CA bundle found"; return 1; }
}

# Check the captured image before test setup can upgrade its CA packages.
testEmudhraRootRemoval /etc/ssl/certs/ca-certificates.crt /etc/pki/tls/certs/ca-bundle.crt \
  /etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem || exit 1

SKIP_GIT_CLONE=false
# Git is not present in the base image, so we need to install or bypass it.
if [ "$OS_SKU" = "Ubuntu" ]; then
  if ! sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=300 install -y git; then
    err 'git-install' "Failed to install git"
    exit 1
  fi
elif [ "$OS_SKU" = "Flatcar" ]; then
  : # Flatcar comes with git pre-installed
elif [ "$OS_SKU" = "AzureLinuxOSGuard" ] || [ "$OS_SKU" = "AzureContainerLinux" ]; then
  SKIP_GIT_CLONE=true
else
  sudo tdnf install -y git
fi

if [ "$SKIP_GIT_CLONE" = "true" ]; then
  if [ -z "$GIT_COMMIT_HASH" ]; then
    echo "GIT_COMMIT_HASH is not defined, exiting."
    exit 1
  fi
  echo "Skipping git clone and pulling .tar.gz artifact for commit $GIT_COMMIT_HASH"

  AGENTBAKER_ARCHIVE_URL="${AGENTBAKER_REPOSITORY_URL%.git}/archive/${GIT_COMMIT_HASH}.tar.gz"
  if ! curl -fLsS -o AgentBaker-${GIT_COMMIT_HASH}.tar.gz "$AGENTBAKER_ARCHIVE_URL"; then
    err 'curl' "Failed to download $AGENTBAKER_ARCHIVE_URL"
    exit 1
  fi
  if ! tar -xf AgentBaker-${GIT_COMMIT_HASH}.tar.gz; then
    err 'tar' "Failed to extract AgentBaker-${GIT_COMMIT_HASH}.tar.gz"
    exit 1
  fi
  mv AgentBaker-${GIT_COMMIT_HASH} AgentBaker
else
  echo "Cloning configured AgentBaker repo and checking out commit '${GIT_COMMIT_HASH}' from '${GIT_BRANCH}'"
  if ! git clone --quiet "$AGENTBAKER_REPOSITORY_URL" AgentBaker; then
    err 'git-clone' "Failed to clone AgentBaker repo"
    exit 1
  fi
  if ! pushd ./AgentBaker; then
    err 'git-clone' "Failed to pushd into AgentBaker repo -- this is weird given that clone succeeded"
    err 'git-clone' "Current directory is '$(pwd)'"
    err 'git-clone' "Contents of current directory: $(ls -al)"
    exit 1
  fi
  if ! git fetch --quiet origin "$GIT_COMMIT_HASH"; then
    err 'git-clone' "Failed to fetch AgentBaker commit '${GIT_COMMIT_HASH}'"
    exit 1
  fi
  if ! git checkout --quiet "$GIT_COMMIT_HASH"; then
    err 'git-clone' "Failed to checkout AgentBaker commit '${GIT_COMMIT_HASH}'"
    exit 1
  fi
  if ! popd; then
    err 'git-clone' "Failed to popd out of AgentBaker repo -- this seems impossible"
    err 'git-clone' "Current directory is $(pwd)"
    err 'git-clone' "pushd stack is $(dirs -p)"
    exit 1
  fi
fi

source ./AgentBaker/parts/linux/cloud-init/artifacts/ubuntu/cse_install_ubuntu.sh 2>/dev/null
source ./AgentBaker/parts/linux/cloud-init/artifacts/cse_helpers.sh 2>/dev/null
source ./AgentBaker/vhdbuilder/scripts/linux/tool_installs.sh
source ./AgentBaker/vhdbuilder/packer/packer_source.sh

validateDownloadPackage() {
  local downloadURL=$1
  local downloadedPackage=$2
  fileSizeInRepo=$(curl -sLI $downloadURL | grep -i Content-Length | tail -n1 | awk '{print $2}' | tr -d '\r')
  fileSizeDownloaded=$(wc -c $downloadedPackage | awk '{print $1}' | tr -d '\r')
  if [ "$fileSizeInRepo" != "$fileSizeDownloaded" ]; then
    return 1
  fi
  return 0
}

validateOrasOCIArtifact() {
  local referenceByTag=$1
  local downloadedPackage=$2
  local testDescription=$3
  echo "Validating package $referenceByTag from registry and downloaded package $downloadedPackage"

  # Fetch the manifest and extract the size and digest using jq
  manifest_json=$(oras manifest fetch --registry-config ${ORAS_REGISTRY_CONFIG_FILE} "$referenceByTag")
  fileSizeInRegistry=$(echo "$manifest_json" | jq '.layers[0].size')
  layerDigestInRegistry=$(echo "$manifest_json" | jq -r '.layers[0].digest')

  # Get the size of the downloaded package
  fileSizeDownloaded=$(wc -c "$downloadedPackage" | awk '{print $1}' | tr -d '\r')

  # Compare the sizes
  if [ "$fileSizeInRegistry" != "$fileSizeDownloaded" ]; then
    err $testDescription "File size of ${downloadedPackage} from ${referenceByTag} is invalid. Expected file size: ${fileSizeInRegistry} - downloaded file size: ${fileSizeDownloaded}"
    return 1
  fi
  # Compare the digests
  if [ "${layerDigestInRegistry#sha}" != "$layerDigestInRegistry" ]; then
    # Only check digest if it starts with 'sha', blake3 not supported
    algo_and_digest=${layerDigestInRegistry%%:*}
    digest_value=${layerDigestInRegistry#*:}
    algo=${algo_and_digest#sha}
    digest_tool="sha${algo}sum"
    if command -v "$digest_tool" >/dev/null 2>&1; then
      computedDigest=$($digest_tool "$downloadedPackage" | awk '{print $1}')
      if [ "$computedDigest" != "$digest_value" ]; then
        err $testDescription "Digest of ${downloadedPackage} from ${referenceByTag} is invalid. Expected digest: ${digest_value} - computed digest: ${computedDigest}"
        return 1
      fi
    else
      echo "$digest_tool not available, skipping digest check."
    fi
  fi

  echo "Package validated successfully."
  return 0
}

extractIgUpstreamVersion() {
  local version="${1:-}"
  local upstream_version

  upstream_version=$(printf '%s\n' "$version" | sed -n 's/^\([0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\).*$/\1/p')
  if [ -n "$upstream_version" ]; then
    echo "$upstream_version"
    return 0
  fi

  return 1
}

igPackageVersionsShareUpstreamVersion() {
  local ig_ver="$1"
  local ig_gadgets_ver="$2"
  local ig_upstream ig_gadgets_upstream

  ig_upstream=$(extractIgUpstreamVersion "$ig_ver") || return 1
  ig_gadgets_upstream=$(extractIgUpstreamVersion "$ig_gadgets_ver") || return 1

  [ "$ig_upstream" = "$ig_gadgets_upstream" ]
}

testAcrCredentialProviderInstalled() {
  local test="testAcrCredentialProviderInstalled"
  echo "$test:Start"
  local downloadURL=$1
  local acrCredProviderVersions=("${@:2}")
  for version in "${acrCredProviderVersions[@]}"; do
    echo "checking acrCredProviderVersions: $version ..."
    eval "currentDownloadURL=${downloadURL}"

    # if currentDownloadURL is mcr.microsoft.com/oss/binaries/kubernetes/azure-acr-credential-provider:v1.30.0-linux-amd64,
    # then downloadLocation should be /opt/credentialprovider/downloads/azure-acr-credential-provider-linux-amd64-v1.30.0.tar.gz
    downloadLocation="/opt/credentialprovider/downloads/azure-acr-credential-provider-linux-${CPU_ARCH}-${version}.tar.gz"
    validateOrasOCIArtifact $currentDownloadURL $downloadLocation $test
    if [ "$?" -ne 0 ]; then
      continue
    fi
  done
  echo "$test:Finish"
}

testPackagesInstalled() {
  local test="testPackagesInstalled"
  CPU_ARCH=$(getCPUArch) # "arm64" or "amd64"
  echo "$test:Start"
  packages=$(jq ".Packages" $COMPONENTS_FILEPATH | jq .[] --monochrome-output --compact-output)

  while IFS= read -r p; do
    name=$(echo "${p}" | jq .name -r)
    downloadLocation=$(echo "${p}" | jq .downloadLocation -r)
    if [ "$downloadLocation" = "" ] || [ "$downloadLocation" = "null" ]; then
      continue
    fi
    local resolvedOSAndVariant
    resolvedOSAndVariant=$(getCurrentPackageTestOS)
    OS="${resolvedOSAndVariant%%|*}"
    OS_VARIANT="${resolvedOSAndVariant#*|}"
    updatePackageVersions "${p}" "${OS}" "${OS_VERSION}" "${OS_VARIANT}"
    updatePackageDownloadURL "${p}" "${OS}" "${OS_VERSION}" "${OS_VARIANT}"
    case "${name}" in
      "kubernetes-binaries")
        # kubernetes-binaries, namely, kubelet and kubectl are installed in a different way so we test them separately
        # Intentionally remove leading 'v' from each element in the array.
        testKubeBinariesPresent "${PACKAGE_VERSIONS[@]#v}"
        continue
        ;;
      "azure-acr-credential-provider")
        # azure-acr-credential-provider is installed in a different way so we test it separately
        testAcrCredentialProviderInstalled "$PACKAGE_DOWNLOAD_URL" "${PACKAGE_VERSIONS[@]}"
        continue
        ;;
      "azure-acr-credential-provider-pmc"|\
      "nvidia-device-plugin"|\
      "dra-driver-nvidia-gpu"|\
      "datacenter-gpu-manager-4-core"|\
      "datacenter-gpu-manager-4-proprietary"|\
      "dcgm-exporter")
        testPkgDownloaded "${name%-pmc}" "${downloadLocation}" "${PACKAGE_VERSIONS[@]}"
        continue
        ;;
      "aks-secure-tls-bootstrap-client")
        testSecureTLSBootstrapClientInstalled
        continue
        ;;
      "kubelet"|\
      "kubectl")
        testPkgDownloaded "${name}" "${downloadLocation}" "${PACKAGE_VERSIONS[@]}"
        if [ "$OS" = "$UBUNTU_OS_NAME" ] || [ "$OS" = "$MARINER_OS_NAME" ]; then
          testVersionedKubernetesPackageBinariesPresent "${name}" "${PACKAGE_VERSIONS[@]}"
        else
          echo "Skipping testVersionedKubernetesPackageBinariesPresent for ${OS}${OS_VARIANT:+ ${OS_VARIANT}}"
        fi
        continue
        ;;
      "oras")
        if [ "${#PACKAGE_VERSIONS[@]}" -eq 0 ] || [ "${PACKAGE_VERSIONS[0]}" = "<SKIP>" ]; then
          continue
        fi
        local oras_version_output
        if ! oras_version_output=$(oras version 2>&1); then
          err "$test" "Failed to run oras version: ${oras_version_output}"
          continue
        fi
        if ! grep -Fq "${PACKAGE_VERSIONS[0]}" <<< "$oras_version_output"; then
          err "$test" "Expected oras version ${PACKAGE_VERSIONS[0]}, got: ${oras_version_output}"
        fi
        continue
        ;;
      "cni-plugins")
        testCNIPluginsInstalled "${downloadLocation}" "${PACKAGE_VERSIONS[@]}"
        continue
        ;;
      "containernetworking-plugins")
        # containernetworking-plugins, namely, cni-plugins are installed in a different way so we test them separately
        testContainerNetworkingPluginsInstalled
        continue
        ;;
    esac

    resolve_packages_source_url
    for version in "${PACKAGE_VERSIONS[@]}"; do
      if [ -z "$PACKAGE_DOWNLOAD_URL" ]; then
        # if $PACKAGE_DOWNLOAD_URL is empty, which means downloadURL in the package in components.json is not defined, it's actually using package management tool to download and install that package.
        # For example, in Ubuntu, we use apt-get to install packages.
        # We can simply execute the command to verify the package version.
        case "$name" in
          "kubernetes-cri-tools")
            testCriCtl "$version" "kubernetes-cri-tools"
            ;;
          "runc")
            testRunc "$version"
            ;;
          "containerd")
            # The deb/rpm package name for containerd varies by OS:
            #   Ubuntu / Mariner 2.0: moby-containerd
            #   Azure Linux 3.0+:    containerd2
            local pkgName
            case "$OS" in
              "$AZURELINUX_OS_NAME")
                pkgName="containerd2"
                ;;
              *)
                pkgName="moby-containerd"
                ;;
            esac
            testContainerd "$version" "$pkgName"
            ;;
        esac
        break

      fi
      # A downloadURL from a package in components.json will look like this:
      # "https://acs-mirror.azureedge.net/cni-plugins/v${version}/binaries/cni-plugins-linux-${CPU_ARCH}-v${version}.tgz"
      # After eval(resolved), downloadURL will look like "https://acs-mirror.azureedge.net/cni-plugins/v0.8.7/binaries/cni-plugins-linux-arm64-v0.8.7.tgz"
      eval "downloadURL=${PACKAGE_DOWNLOAD_URL}"
      local fileNameWithExt
      fileNameWithExt=$(basename $downloadURL)
      local fileNameWithoutExt
      fileNameWithoutExt="${fileNameWithExt%.*}"
      local downloadedPackage
      downloadedPackage="$downloadLocation/${fileNameWithExt}"
      local extractedPackageDir
      extractedPackageDir="$downloadLocation/${fileNameWithoutExt}"

      # Validate whether package proxy path exists in Azure China cloud.
      # shellcheck disable=SC3010,SC3014
      if [[ $downloadURL == https://acs-mirror.azureedge.net/* ]]; then
        testPackageInAzureChinaCloud "$downloadURL"
      fi

      # if there is a directory with expected name, we assume it's been downloaded and extracted properly
      # no wc (wordcount) -c on a dir. This is for downloads we've un tar'd and deleted from the vhd
      if [ -d "$extractedPackageDir" ]; then
        echo $test "[INFO] Directory ${extractedPackageDir} exists"
        continue
      fi

      # if the downloadLocation is /opt/bin, verify the package is in the PATH
      if [ "$downloadLocation" = /opt/bin ]; then
        if command -v "$name" >/dev/null 2>&1; then
          echo "$name is installed."
          continue
        else
          err $test "$name is not installed. Expected to be installed in $downloadLocation"
          continue
        fi
      fi

      # if there isn't a directory, we check if the file exists and the size is correct
      # -L since some urls are redirects (i.e github)
      # shellcheck disable=SC2086
      validateDownloadPackage "$downloadURL" $downloadedPackage
      if [ "$?" -ne 0 ]; then
        err $test "File size of ${downloadedPackage} from ${downloadURL} is invalid. Expected file size: ${fileSizeInRepo} - downloaded file size: ${fileSizeDownloaded}"
        continue
      fi
      echo $test "[INFO] File ${downloadedPackage} exists and has the correct size ${fileSizeDownloaded} bytes"

    done

    echo "---"
  done <<<"$packages"
  echo "$test:Finish"
}

# Azure China Cloud uses a different proxy but the same path, and we want to verify the package URL
# if defined in control plane, is accessible and has the same file size as the one in the public cloud.
testPackageInAzureChinaCloud() {
  # In Azure China Cloud, the proxy server proxies download URL to the storage account URL according to the root path, for example,
  # location /kubernetes/ {
  #  proxy_pass https://kubernetesartifacts.blob.core.chinacloudapi.cn/kubernetes/;
  # }

  local downloadURL=$1

  proxyLocation=$(echo "$downloadURL" | awk -F'/' '{print $4}')

  # root paths like cri-tools can be ignored since they are only cached in VHD and won't be referenced in control plane.
  rootPathExceptions=("cri-tools")
  for rootPathException in "${rootPathExceptions[@]}"; do
    if [ "$rootPathException" = "$proxyLocation" ]; then
      return
    fi
  done

  supportedProxyLocations=(
    "aks"
    "kubernetes"
    "cni-plugins"
    "azure-cni"
    "csi-proxy"
    "aks-engine"
    "containerd"
    "calico-node"
    "ccgakvplugin"
    "cloud-provider-azure"
    )

  foundLocation=false
  for supportedProxyLocation in "${supportedProxyLocations[@]}"; do
    if [ "$supportedProxyLocation" = "$proxyLocation" ]; then
      foundLocation=true
      break
    fi
  done

  if [ "$foundLocation" = "false" ]; then
    err "Proxy location $proxyLocation is not defined in mooncake for $downloadURL, please use root path 'aks' , or contact 'andyzhangx' for help"
    return
  fi

  mcURL="${downloadURL/https:\/\/packages.aks.azure.com/https:\/\/kubernetesartifacts.blob.core.chinacloudapi.cn}"
  echo "Validating: $mcURL"
  isExist=$(curl -sLI "$mcURL" | grep -i "404 The specified blob does not exist." | awk '{print $2}')
  if [ "$isExist" = "404" ]; then
    err "$mcURL is invalid"
    return
  fi

  fileSizeInMC=$(curl -sLI $mcURL | grep -i Content-Length | tail -n1 | awk '{print $2}' | tr -d '\r')
  fileSizeInRepo=$(curl -sLI $downloadURL | grep -i Content-Length | tail -n1 | awk '{print $2}' | tr -d '\r')


  if [ "$fileSizeInMC" != "$fileSizeInRepo" ]; then
    err "$mcURL is valid but the file size is different. Expected file size: ${fileSizeDownloaded} - file size in Mooncake: ${fileSizeInMC}"
    return
  fi

}

testImagesPulled() {
  local test="testImagesPulled"
  local componentsJsonContent="$1"
  echo "$test:Start"
  pulledImages=$(ctr -n k8s.io image ls)

  imagesToBePulled=$(echo "${componentsJsonContent}" | jq .ContainerImages[] --monochrome-output --compact-output)

  while IFS= read -r imageToBePulled; do
    echo "checking imageToBePulled: $imageToBePulled ..."
    downloadURL=$(echo "${imageToBePulled}" | jq .downloadURL -r)
    if [ $(echo "${imageToBePulled}" | jq -r '.amd64OnlyVersions // empty') = "null" ]; then
      amd64OnlyVersionsStr=""
    else
      amd64OnlyVersionsStr=$(echo "${imageToBePulled}" | jq -r '.amd64OnlyVersions // empty')
    fi
    updateMultiArchVersions "${imageToBePulled}"

    amd64OnlyVersions=""
    if [ -n "${amd64OnlyVersionsStr}" ] && [ "${amd64OnlyVersionsStr}" != "null" ]; then
      amd64OnlyVersions=$(echo "${amd64OnlyVersionsStr}" | jq -r ".[]")
    fi

    if [ "$(isARM64)" -eq 1 ]; then
      echo "ARM64 detected, using only multiArchVersions"
      if [ ${#MULTI_ARCH_VERSIONS[@]} -eq 0 ]; then
        echo "Warning: No multi-arch versions found for ARM64"
        continue
      else
        echo "Found ${#MULTI_ARCH_VERSIONS[@]} multi-arch versions"
        # Convert array to string with spaces between elements
        versions="${MULTI_ARCH_VERSIONS[*]}"
        echo "Using versions: $versions"
      fi
    else
      echo "AMD64 detected, using amd64OnlyVersions and multiArchVersions"
      if [ "${#MULTI_ARCH_VERSIONS[@]}" -eq 0 ]; then
        versions="${amd64OnlyVersions}"
      else
        versions="${amd64OnlyVersions} ${MULTI_ARCH_VERSIONS[*]}"
      fi
    fi
    for version in ${versions}; do
      download_URL=$(string_replace $downloadURL $version)

      # shellcheck disable=SC3010
      if [[ $pulledImages =~ $downloadURL ]]; then
        echo "Image ${download_URL} pulled"
      else
        err $test "Image ${download_URL} has NOT been pulled"
      fi
    done

    echo "---"
  done <<<"$imagesToBePulled"
  echo "$test:Finish"
}

testImagesCompleted() {
  local test="testImagesCompleted"
  echo "$test:Start"
  incompleteImages=$(ctr -n k8s.io image check | grep "incomplete")

  # Check if there are any incomplete images
  if [ -n "$incompleteImages" ]; then
    err $test "Incomplete images found: $incompleteImages"
    return
  fi

  echo "$test:Finish"
}

testPodSandboxImagePinned() {
  local test="testPodSandboxImagePinned"
  echo "$test:Start"
  pinnedImages=$(ctr -n k8s.io image ls | grep pinned)

  # Check if the pod sandbox image is pinned
  if [ -z "$pinnedImages" ]; then
    pauseImage=$(ctr -n k8s.io images ls | grep pause)
    err $test "Pod sandbox image is not pinned to a specific version: $pauseImage"
    return
  fi

  echo "$test:Finish"
}

# check all the mcr images retagged for mooncake
testImagesRetagged() {
  # shellcheck disable=SC2207
  pulledImages=($(ctr -n k8s.io image ls))
  mcrImagesNumber=0
  mooncakeMcrImagesNumber=0
  mooncakeLegacyMcrImagesNumber=0
  while IFS= read -r pulledImage; do
    # shellcheck disable=SC3010,SC3014
    if [[ $pulledImage == "mcr.microsoft.com"* ]]; then
      mcrImagesNumber=$((${mcrImagesNumber} + 1))
    fi
    # shellcheck disable=SC3010,SC3014
    if [[ $pulledImage == "mcr.azure.cn"* ]]; then
      mooncakeMcrImagesNumber=$((${mooncakeMcrImagesNumber} + 1))
    fi
    # TODO(fseldow): remove azk8s when mcr.azk8s.cn is fully deprecated
    # shellcheck disable=SC3010,SC3014
    if [[ $pulledImage == "mcr.azk8s.cn"* ]]; then
      mooncakeLegacyMcrImagesNumber=$((${mooncakeLegacyMcrImagesNumber} + 1))
    fi
  done <<<"$pulledImages"
  if [ "${mcrImagesNumber}" != "${mooncakeMcrImagesNumber}" ]; then
    echo "the number of the mcr images & mooncake mcr images are not the same."
    echo "all the images are:"
    echo "${pulledImages[@]}"
    exit 1
  fi

  if [ "${mooncakeLegacyMcrImagesNumber}" != "${mooncakeMcrImagesNumber}" ]; then
    echo "the number of the legacy mcr images(mcr.azk8s.cn) & mooncake mcr images(mcr.azure.cn) are not the same."
    echo "all the images are:"
    echo "${pulledImages[@]}"
    exit 1
  fi
}

testAuditDNotPresent() {
  local test="testAuditDNotPresent"
  echo "$test:Start"
  status=$(systemctl show -p SubState --value auditd.service)
  if [ "$status" = 'dead' ]; then
    echo "AuditD is not present, as expected"
  else
    err $test "AuditD is active with status ${status}"
  fi
  echo "$test:Finish"
}

# kubelet starts After=containerd.service and exits if the CRI is not ready yet.
# Only Type=notify makes systemd wait until containerd reports ready. The restart
# at the top of this script blocks until READY=1, so "active" proves that this
# image's containerd sends it.
testContainerdServiceTypeNotify() {
  local test="testContainerdServiceTypeNotify"
  echo "$test:Start"
  # Flatcar and ACL get containerd.service from their sysext, not from AgentBaker.
  if [ "$OS_SKU" = "Flatcar" ] || [ "$OS_SKU" = "AzureContainerLinux" ]; then
    echo "$test: Skipping, containerd.service comes from the sysext"
    return 0
  fi
  local service_type active_state
  service_type=$(systemctl show -p Type --value containerd.service)
  if [ "$service_type" != "notify" ]; then
    err "$test" "containerd.service has Type=${service_type}, expected notify"
    return 1
  fi
  active_state=$(systemctl show -p ActiveState --value containerd.service)
  if [ "$active_state" != "active" ]; then
    err "$test" "containerd.service is ${active_state}, expected active after READY=1"
    return 1
  fi
  echo "$test:Finish"
  return 0
}

testArtifactStreamingPackagesCleanedUp() {
  local test="testArtifactStreamingPackagesCleanedUp"
  echo "$test:Start"
  local overlaybdBinDir="/opt/acr/tools/overlaybd/bin"
  # Skip if artifact streaming (acr-mirror) isn't installed on this VHD.
  if [ ! -d "$overlaybdBinDir" ]; then
    echo "$overlaybdBinDir not present; artifact streaming not installed on this VHD, skipping"
    echo "$test:Finish"
    return
  fi
  # The bundled overlaybd installer packages are unused at runtime and must be removed after install.
  local leftovers
  leftovers=$(find "$overlaybdBinDir" -maxdepth 1 -type f \( -name '*.deb' -o -name '*.rpm' \) 2>/dev/null)
  if [ -n "$leftovers" ]; then
    err $test "Leftover overlaybd install packages found (should be removed after install): ${leftovers}"
  else
    echo "No leftover overlaybd .deb/.rpm packages found, as expected"
  fi
  echo "$test:Finish"
}

testChrony() {
  os_sku=$1
  local test="testChrony"
  echo "$test:Start"

  # ---- Test Setup ----
  # Test ntp is not active
  status=$(systemctl show -p SubState --value ntp)
  if [ "$status" = 'dead' ]; then
    echo $test "ntp is removed, as expected"
  else
    err $test "ntp is active with status ${status}"
  fi
  #test chrony is running
  #if mariner/azurelinux check chronyd, else check chrony
  os_chrony="chrony"
  if [ "$os_sku" = "CBLMariner" ] || [ "$os_sku" = "AzureLinux" ] || [ "$os_sku" = "AzureLinuxOSGuard" ] || [ "$os_sku" = "Flatcar" ] || [ "$os_sku" = "AzureContainerLinux" ]; then
    os_chrony="chronyd"
  fi
  status=$(systemctl show -p SubState --value $os_chrony)
  if [ "$status" = 'running' ]; then
    echo $test "$os_chrony is running, as expected"
  else
    err $test "$os_chrony is not running with status ${status}"
  fi

  #test if chrony corrects time
  if [ "$os_sku" = "CBLMariner" ] || [ "$os_sku" = "AzureLinux" ] || [ "$os_sku" = "AzureLinuxOSGuard" ]; then
    echo $test "exiting without checking chrony time correction"
    echo $test "reenable after Mariner updates the chrony config in base image"
    echo "$test:Finish"
    return
  fi
  initialDate=$(date +%s)
  date --set "27 Feb 2021"
  # Request fresh measurements after the artificial time jump.
  chronyc burst 4/4
  for i in $(seq 1 10); do
    newDate=$(date +%s)
    if (($newDate > $initialDate)); then
      echo "$os_chrony readjusted the system time correctly"
      break
    fi
    sleep 10
    echo "${i}: retrying: check if chrony modified the time"
  done
  if [ "$i" = 10 ]; then
    err $test "$os_chrony failed to readjust the system time"
  fi
  echo "$test:Finish"
}

testChronyNtpFallback() {
  if [ "$OS_SKU" != "Ubuntu" ] || [ "$OS_VERSION" != "26.04" ] || ! grep -qw cvm <<< "$FEATURE_FLAGS"; then
    return 0
  fi

  local test="testChronyNtpFallback"
  local sources_file="$1"
  local sources
  local platform
  echo "$test:Start"

  if ! platform=$(systemd-detect-virt --cvm); then
    err "$test" "Unable to detect confidential VM platform; expected Intel TDX or AMD SEV-SNP"
    return 1
  fi
  case "$platform" in
    tdx) ;;
    sev-snp) ;;
    *)
      err "$test" "Expected Intel TDX or AMD SEV-SNP, detected '${platform}'"
      return 1
      ;;
  esac

  if ! awk -v platform="$platform" '
    $1 == "server" && $2 == "time.windows.com" { server++ }
    $1 == "pool" && $2 == "pool.time.windows.com" { pool++ }
    $1 == "server" || $1 == "pool" || $1 == "peer" { ntp++ }
    $1 == "refclock" && $2 == "PHC" { phc++ }
    END {
      if (platform == "tdx")
        exit !(server == 1 && pool == 1 && ntp == 2 && phc == 0)
      exit !(phc == 1 && ntp == 0)
    }
  ' "$sources_file"; then
    if [ "$platform" = "tdx" ]; then
      err "$test" "Expected only server time.windows.com and pool pool.time.windows.com, without a PHC refclock, on TDX in $sources_file"
    else
      err "$test" "Expected only one PHC refclock and no NTP sources on SEV-SNP, in $sources_file"
    fi
    return 1
  fi

  if ! chronyc waitsync 12 0 0 5; then
    err "$test" "Chrony did not synchronize on the Ubuntu 26.04 ${platform} VM"
    return 1
  fi
  if ! sources=$(chronyc -N sources); then
    err "$test" "Unable to retrieve Chrony sources on the Ubuntu 26.04 ${platform} VM"
    return 1
  fi
  case "$platform" in
    tdx)
      if ! grep -Eq '^\^\*[[:space:]]+(pool\.)?time\.windows\.com[[:space:]]' <<< "$sources"; then
        err "$test" "Expected Chrony to select a Microsoft NTP source on TDX; got: $sources"
        return 1
      fi
      ;;
    sev-snp)
      if ! grep -Eq '^#\*[[:space:]]' <<< "$sources"; then
        err "$test" "Expected Chrony to select the Hyper-V PHC on SEV-SNP; got: $sources"
        return 1
      fi
      ;;
  esac
  echo "$test:Finish"
}

testFips() {
  local test="testFips"
  echo "$test:Start"
  # Sourcing cse_helpers.sh overwrites the global OS_VERSION from /etc/os-release
  # VERSION_ID (e.g. "2.0", "3.0", "3.0.20260506" on ACL, "20.04"), so the value
  # passed in as $1 is the /etc/os-release one, not the pipeline-style OS_VERSION.
  os_version=$1
  enable_fips=$2

  # shellcheck disable=SC3010
  if [[ ${enable_fips,,} != "true" ]]; then
    echo "$test:Finish"
    return
  fi

  # Known FIPS-capable VERSION_ID values. New FIPS-enabled distros MUST be added
  # here; otherwise the test fails loudly instead of silently no-op'ing (ICM
  # 51000001009688). ACL VERSION_ID carries a date suffix (e.g. "3.0.20260506"),
  # hence the "3.0.*" entry. `err` writes to stderr only, so we `return` after.
  case "${os_version}" in
    20.04|22.04|24.04|2.0|2.0.*|3.0|3.0.*) ;;
    *)
      err $test "testFips invoked with enable_fips=true on unrecognized os_version '${os_version}'; add it to the allowlist."
      echo "$test:Finish"
      return
      ;;
  esac

  if [ -f /proc/sys/crypto/fips_enabled ]; then
    fips_enabled=$(cat /proc/sys/crypto/fips_enabled)
    if [ "${fips_enabled}" = "1" ]; then
      echo "FIPS is enabled."
    else
      err $test "content of /proc/sys/crypto/fips_enabled is not 1."
    fi
  else
    err $test "FIPS is not enabled."
  fi

  if [ "${os_version}" = "20.04" ]; then
    kernel=$(uname -r)
    if [ -f /usr/src/linux-headers-${kernel}/Makefile ]; then
      echo "fips header files exist."
    else
      err $test "fips header files don't exist."
    fi
  fi

  if [ "${OS_SKU}" = "AzureContainerLinux" ]; then
    if [ -f /etc/system-fips ]; then
      echo "/etc/system-fips marker file exists."
    else
      err $test "/etc/system-fips marker file does not exist."
    fi
    # ACL images historically named the UKI "acl.efi"; newer (UAPI-compliant)
    # images use "vmlinuz-<version>.efi". systemd-boot loads cmdline addons
    # from "<UKI filename>.extra.d/", so the addon directory tracks the
    # UKI's actual name. Probe for either layout.
    uki_path=$(find /boot/EFI/Linux -maxdepth 1 -type f \
      \( -name 'vmlinuz-*.efi' -o -name 'acl.efi' \) 2>/dev/null | sort | head -n1)
    if [ -z "${uki_path}" ]; then
      err $test "No UKI found under /boot/EFI/Linux (expected acl.efi or vmlinuz-*.efi)."
    else
      uki_name=$(basename "${uki_path}")
      fips_addon_path="/boot/EFI/Linux/${uki_name}.extra.d/fips.addon.efi"
      if [ -f "${fips_addon_path}" ]; then
        echo "ACL FIPS UKI addon file exists at ${fips_addon_path}."
      else
        err $test "ACL FIPS UKI addon file does not exist at ${fips_addon_path}."
      fi
    fi
  fi

  # OpenSSL must have an active FIPS or SymCrypt provider on 3.x (ICM 51000001009688
  # was caused by kernel FIPS on with no provider, causing portmap to panic). Ubuntu
  # 20.04 ships 1.1.x and uses the legacy FIPS module — skip there. Keep in sync with
  # the Go validator in e2e/scenario/validators.go.
  if ! command -v openssl >/dev/null 2>&1; then
    err $test "openssl binary not found on a FIPS-enabled VHD."
    echo "$test:Finish"
    return
  fi
  openssl_version_raw=$(openssl version 2>&1)
  openssl_version=$(echo "${openssl_version_raw}" | awk '{print $2}')
  case "${openssl_version}" in
    "")
      err $test "could not parse openssl version (raw output: '${openssl_version_raw}')."
      ;;
    3.*)
      providers_output=$(openssl list -providers 2>&1)
      echo "openssl list -providers output:"
      echo "${providers_output}"
      # Walk each provider block, scoping `status: active` to its enclosing header.
      # Prefix match so "symcrypt" covers AzureLinux V3 / ACL's "symcryptprovider".
      # Use `[ \t]` (not `[[:space:]]`) so a trailing CR can't break header detection;
      # also strip \r explicitly.
      fips_active=""
      current_provider=""
      header_indent=0
      while IFS= read -r line; do
        line="${line%$'\r'}"
        # shellcheck disable=SC3010
        if [[ "${line}" =~ ^([\ $'\t']+)([^[:space:]:]+)[\ $'\t']*$ ]]; then
          header_indent=${#BASH_REMATCH[1]}
          current_provider="${BASH_REMATCH[2]}"
          continue
        fi
        # shellcheck disable=SC3010,SC3014
        if [[ "${current_provider}" == fips* || "${current_provider}" == symcrypt* ]] \
          && [[ "${line}" =~ ^([\ $'\t']+)status:[\ $'\t']+active ]]; then
          if [ ${#BASH_REMATCH[1]} -gt ${header_indent} ]; then
            fips_active="${current_provider}"
            break
          fi
        fi
      done <<< "${providers_output}"
      if [ -n "${fips_active}" ]; then
        echo "openssl provider '${fips_active}' is registered and active."
      else
        err $test "openssl does not have an active fips or symcrypt provider."
      fi
      ;;
    1.1.*)
      echo "openssl providers check skipped: detected version '${openssl_version_raw}' (legacy FIPS module)."
      ;;
    *)
      err $test "unexpected openssl version '${openssl_version_raw}': FIPS VHDs are expected to ship OpenSSL 3.x or 1.1.x."
      ;;
  esac

  echo "$test:Finish"
}

testLtsKernel() {
  local test="testLtsKernel"
  echo "$test:Start"
  os_version=$1
  os_sku=$2
  enable_fips=$3

  # shellcheck disable=SC3010,SC3014
  if [[ "$os_sku" == "Ubuntu" && ${enable_fips,,} != "true" ]] ; then
    echo "OS is Ubuntu, FIPS is not enabled, check LTS kernel version"
    # Check the Ubuntu version and set the expected kernel version
    if [ "$os_version" = "22.04" ]; then
      expected_kernel="5.15"
    elif [ "$os_version" = "24.04" ]; then
      expected_kernel="6.8"
    else
      # TODO(2604): update once 26.04 LTS kernel metapackage is available
      echo "LTS kernel not installed for: $os_version"
    fi

    kernel=$(uname -r)
    echo "Current kernel version: $kernel"
    # shellcheck disable=SC3010,SC3014
    if [[ "$kernel" == *"$expected_kernel"* ]]; then
      echo "Kernel version is as expected ($expected_kernel)."
    else
      err $test "Kernel version is not as expected. Expected $expected_kernel, found $kernel."
    fi
  else
    echo "OS is not Ubuntu OR OS is Ubuntu and FIPS is true, skip LTS kernel test"
  fi

}

testAzureLinuxArm64DualKernel() {
  local test="testAzureLinuxArm64DualKernel"
  local os_version=$1
  local os_sku=$2
  local enable_fips=$3

  echo "$test:Start"
  if [ "$os_version" != "3.0" ] || [ "${enable_fips,,}" = "true" ] || ! isAzureLinuxArm64BaseImage "${os_sku^^}" "$(getCPUArch)" "$OS_VARIANT"; then
    echo "$test: Skipping for non-FIPS AzureLinux 3 ARM64 image"
    return
  fi

  local package
  for package in kernel kernel-hwe grub2 grub2-efi-binary grub2-efi; do
    if ! rpm -q "$package" >/dev/null 2>&1; then
      err "$test" "$package is not installed"
    fi
  done

  local grub_version
  local grub_efi_binary_version
  local grub_efi_modules_version
  grub_version=$(rpm -q --queryformat '%{VERSION}-%{RELEASE}' grub2 2>/dev/null || true)
  grub_efi_binary_version=$(rpm -q --queryformat '%{VERSION}-%{RELEASE}' grub2-efi-binary 2>/dev/null || true)
  grub_efi_modules_version=$(rpm -q --queryformat '%{VERSION}-%{RELEASE}' grub2-efi 2>/dev/null || true)
  if [ -z "$grub_version" ] || [ "$grub_version" != "$grub_efi_binary_version" ] || [ "$grub_version" != "$grub_efi_modules_version" ]; then
    err "$test" "GRUB package versions do not match: grub2=$grub_version, binary=$grub_efi_binary_version, modules=$grub_efi_modules_version"
  fi

  if [ ! -s /usr/lib/grub/arm64-efi/smbios.mod ]; then
    err "$test" "/usr/lib/grub/arm64-efi/smbios.mod is missing or empty"
  fi

  if [ ! -x /etc/grub.d/10_azure_nvidia ] || [ ! -f /etc/default/grub.d/51-azure-nvidia.cfg ]; then
    err "$test" "NVIDIA GRUB selector files are missing"
  fi
  if ! grub2-script-check /boot/grub2/grub.cfg; then
    err "$test" "generated grub.cfg is invalid"
  fi
  if ! grep -q 'smbios --type 4 --get-string 7 --set cpu_manufacturer' /boot/grub2/grub.cfg; then
    err "$test" "generated grub.cfg does not contain NVIDIA SMBIOS detection"
  fi

  local running_kernel_package
  running_kernel_package=$(rpm -qf --queryformat '%{NAME}' "/boot/vmlinuz-$(uname -r)" 2>/dev/null || true)
  if [ "$running_kernel_package" != "kernel" ]; then
    err "$test" "standard ARM64 test VM booted $running_kernel_package instead of kernel"
  fi
  echo "$test:Finish"
}

testUbuntuArm64DualKernel() {
  local test="testUbuntuArm64DualKernel"
  local os_version=$1
  local os_sku=$2
  local enable_fips=$3

  echo "$test:Start"
  # The general (non-GB) Ubuntu 24.04 ARM64 image is dual-kernel: the LTS -azure kernel (verified by
  # testLtsKernel) plus the 7.0 -azure-64k NVIDIA GPU kernel, GRUB-selected by 10_azure_nvidia. The GB
  # image carries an -azure-nvidia kernel instead and is covered by its own post-install assertion.
  # shellcheck disable=SC3010,SC3014
  if [ "$os_sku" != "Ubuntu" ] || [ "$os_version" != "24.04" ] || [ "$(getCPUArch)" != "arm64" ] || [ "${enable_fips,,}" = "true" ] || grep -q "NVIDIA_GB" <<< "$FEATURE_FLAGS"; then
    echo "$test: Skipping (only general non-FIPS Ubuntu 24.04 ARM64)"
    return
  fi

  # Require an actually-installed (status "ii"), versioned image package -- not a removed-but-config
  # entry and not the unversioned linux-image-azure-64k metapackage, either of which could otherwise
  # pass without a bootable GPU kernel on disk.
  if ! dpkg-query -W -f='${db:Status-Abbrev} ${Package}\n' 2>/dev/null \
      | awk '$1=="ii" && $2 ~ /^linux-image-(unsigned-)?[0-9].*-azure-64k$/ {found=1} END{exit !found}'; then
    err "$test" "no installed, versioned -azure-64k NVIDIA GPU kernel image found"
  fi
  if [ ! -x /etc/grub.d/10_azure_nvidia ]; then
    err "$test" "/etc/grub.d/10_azure_nvidia NVIDIA GRUB selector is missing or not executable"
  elif ! grep -q 'azure-64k' /etc/grub.d/10_azure_nvidia; then
    err "$test" "10_azure_nvidia does not recognize the azure-64k kernel"
  fi
  echo "$test:Finish"
}

# Parse loginctl sessions to find console autologin sessions
# Console autologin sessions have Remote=no and Service=login
# Returns: Space-separated list of autologin session IDs
parseAutologinSessions() {
  loginctl list-sessions --no-legend 2>/dev/null | while read -r session_id rest; do
    if [ -n "$session_id" ]; then
      local session_info
      session_info=$(loginctl show-session "$session_id" 2>/dev/null || true)

      if [ -z "$session_info" ]; then
        echo "ERROR: 'loginctl show-session' Command may have failed or session may not exist" >&2
        echo "PARSE_ERROR:$session_id"
        continue
      fi

      local is_remote=$(echo "$session_info" | sed -n "s/^Remote=//p")
      local service=$(echo "$session_info" | sed -n "s/^Service=//p")

      # Check if we can parse the required fields
      if [ -z "$is_remote" ] && [ -z "$service" ]; then
        echo "ERROR: Cannot parse loginctl output for session $session_id" >&2
        echo "ERROR: loginctl show-session output format may have changed" >&2
        echo "ERROR: Expected 'Remote=' and 'Service=' fields but found neither" >&2
        echo "ERROR: Actual output: $session_info" >&2
        echo "PARSE_ERROR:$session_id"
        continue
      fi

      # Console autologin sessions have Remote=no and Service=login
      if [ "$is_remote" = "no" ] && [ "$service" = "login" ]; then
        echo "$session_id"
      fi
    fi
  done
}

testAutologinDisabled() {
  local test="testAutologinDisabled"
  local os_sku=$1
  echo "$test:Start"

  if [ "$os_sku" = "Flatcar" ] || [ "$os_sku" = "AzureContainerLinux" ]; then
    local failed=0

    # Test 1: Check actual behavior using loginctl
    # With autologin: we should see sessions with Remote=no and Service=login
    # Without autologin: we should see only SSH sessions (Remote=yes) or no sessions
    echo "$test: Checking for console autologin sessions using loginctl"

    local autologin_session_ids=""
    autologin_session_ids=$(parseAutologinSessions)

    # Check for parse errors (indicates loginctl output format changed)
    if echo "$autologin_session_ids" | grep -q "^PARSE_ERROR:"; then
      err $test "Failed to parse loginctl output - format may have changed"
      echo "$test: Parse errors detected in session parsing" >&2
      echo "$test: Sessions with errors: $autologin_session_ids" >&2
      failed=1
    elif [ -n "$autologin_session_ids" ]; then
      err $test "Found console autologin session(s) with Remote=no and Service=login"
      echo "$test: Autologin session IDs: $autologin_session_ids" >&2
      echo "$test: All sessions:" >&2
      loginctl list-sessions 2>/dev/null >&2 || true
      failed=1
    else
      echo "$test: No console autologin sessions found"
    fi

    # Test 2: Check for running agetty processes
    # When autologin is disabled, agetty processes wait for login
    # When autologin is enabled, getty completes immediately and hands off to login
    echo "$test: Checking for agetty processes"
    if pgrep -x agetty >/dev/null 2>&1; then
      echo "$test: Found agetty processes waiting for login (autologin disabled, correct)"
    else
      err $test "No agetty processes found - getty may have completed due to autologin"
      failed=1
    fi

    # Test 3: Check kernel parameter configuration
    echo "$test: Checking kernel command line for flatcar.autologin parameter"
    if grep -q "flatcar.autologin" /proc/cmdline; then
      err $test "flatcar.autologin kernel parameter found in /proc/cmdline but should be absent for AKS security compliance"
      echo "$test: Full kernel command line:" >&2
      cat /proc/cmdline >&2
      failed=1
    else
      echo "$test: flatcar.autologin parameter correctly absent from kernel command line"
    fi

    if [ $failed -eq 1 ]; then
      echo "$test: FAILED - autologin security check failed" >&2
      return 1
    else
      echo "$test: PASSED - autologin is correctly disabled"
    fi

  else
    echo "$test: Skipping for non-Flatcar/ACL OS"
  fi

  echo "$test:Finish"
}

testLSMBPF() {
  local test="testLSMBPF"
  echo "$test:Start"
  os_sku=$1
  os_version=$2

  # Only test on Ubuntu 24.04/26.04 and Azure Linux 3.0 that LSM BPF is configured correctly
  if { [ "$os_sku" != "Ubuntu" ] || { [ "$os_version" != "24.04" ] && [ "$os_version" != "26.04" ]; }; } && { [ "$os_sku" != "AzureLinux" ] || [ "$os_version" != "3.0" ]; }; then
    echo "$test: will not test for BPF to be present within LSM modules for SKU: $os_sku, version: $os_version"
    echo "$test:Finish"
    return 0
  fi

  # Skip testing that LSM BPF is configured correctly on Kata and CVM SKUs for now
  # TODO: fix LSM BPF module configuration Kata and CVM SKUs
  if echo "$FEATURE_FLAGS" | grep -q "kata" || echo "$FEATURE_FLAGS" | grep -q "cvm"; then
    echo "$test: will not test for BPF to be present within LSM modules for CVM or Kata SKUs"
    echo "$test:Finish"
    return 0
  fi

  if [ -f /sys/kernel/security/lsm ]; then
    current_lsm=$(cat /sys/kernel/security/lsm)
    echo "$test: Current LSM modules: $current_lsm"

    if echo "$current_lsm" | grep -q "bpf"; then
      echo "$test: BPF is present in LSM modules"
    else
      err $test "BPF is not present in LSM modules: $current_lsm"
    fi
  else
    err $test "/sys/kernel/security/lsm file does not exist"
  fi

  echo "$test:Finish"
}


testCloudInit() {
  local test="testCloudInit"
  echo "$test:Start"
  os_sku=$1

  # Limit this test only to non-cvm Mariner or Azurelinux
  if ! echo "$FEATURE_FLAGS" | grep -q "cvm" && { [ "$os_sku" = "CBLMariner" ] || [ "$os_sku" = "AzureLinux" ]; }; then
    echo "Checking if cloud-init.log exists..."
    FILE=/var/log/cloud-init.log
    if test -f "$FILE"; then
      echo "Cloud-init log exists. Checking its content..."
      grep 'WARNING\|ERROR' $FILE | while read -r msg; do
        for pattern in "${CLOUD_INIT_LOG_MSG_IGNORE_LIST[@]}"; do
            # shellcheck disable=SC3010,SC3014
            if [[ "$msg" == *"$pattern"* ]]; then
                echo "Ignoring WARNING/ERROR message from ignore list; '${msg}'"
            else
                err $test "Cloud-init log has unexpected WARNING/ERROR: '${msg}'"
            fi
        done
      done
      echo "Cloud-init log is OK."
    else
      err $test "Check cloud-init log does not exist."
    fi

    echo "Checking cloud-init status..."
    cloud_init_output=$(cloud-init status --wait)
    cloud_init_status=$?
    if [ ${cloud_init_status} -eq 0 ]; then
      echo "Cloud-init status is OK."
    else
      err $test "Cloud-init exit status with code ${cloud_init_status}, ${cloud_init_output}."
    fi
  fi

  echo "$test:Finish"
}

testAppArmorInstalled() {
  test="testAppArmorInstalled"
  echo "$test:Start"
  os_sku=$1
  os_version=$2

  # Skip AppArmor tests for CVM builds as they use different kernel configurations
  if echo "$FEATURE_FLAGS" | grep -q "cvm"; then
    echo "$test: Skipping - AppArmor not supported on CVM builds (FEATURE_FLAGS: $FEATURE_FLAGS)"
    return 0
  fi

  # Only test on Azure Linux 3.0 for now
  if [ "$os_sku" = "AzureLinux" ] && [ "$os_version" = "3.0" ]; then
    echo "Checking AppArmor installation on Azure Linux 3.0..."

    # Check if AppArmor packages are installed
    required_packages=("apparmor-parser" "libapparmor")
    for package in "${required_packages[@]}"; do
      if ! rpm -q "$package" &> /dev/null; then
        err "$test" "AppArmor package '$package' is not installed"
        return 1
      fi
      echo "$package is installed"
    done

    # Check if apparmor_parser command exists
    if ! command -v apparmor_parser &> /dev/null; then
      err "$test" "apparmor_parser command not found"
      return 1
    fi
    echo "apparmor_parser command is available"

    # Verify AppArmor kernel module is enabled
    if ! grep -q "Y" /sys/module/apparmor/parameters/enabled 2>/dev/null; then
      err "$test" "AppArmor kernel module is not enabled"
      return 1
    fi
    echo "AppArmor kernel module is enabled"

    # Check if apparmor.service is enabled
    if ! systemctl is-enabled apparmor.service &> /dev/null; then
      err "$test" "apparmor.service is not enabled"
      return 1
    fi
    echo "apparmor.service is enabled"

    # Verify AppArmor is functional by checking the security filesystem
    if ! [ -d /sys/kernel/security/apparmor ]; then
      err "$test" "AppArmor security filesystem is not available"
      return 1
    fi
    echo "AppArmor security filesystem is available"

    echo "$test: AppArmor is properly installed and configured"
  else
    echo "$test: Skipping - Test is currently limited to Azure Linux 3.0 only (Current: $os_sku $os_version)"
  fi

  echo "$test:Finish"
}

testSecureTLSBootstrapClientInstalled() {
  local test="testSecureTLSBootstrapClientInstalled"
  local binary="/opt/bin/aks-secure-tls-bootstrap-client"
  echo "$test:Start"
  if [ ! -x "${binary}" ]; then
    err "$test" "${binary} does not exist or is not executable"
    echo "$test:Finish"
    return
  fi
  if ! "${binary}" -h >/dev/null 2>&1; then
    err "$test" "${binary} -h failed to execute successfully"
  fi
  echo "$test:Finish"
}

testKubeBinariesPresent() {
  local test="testKubeBinaries"
  echo "$test:Start"
  local kubeBinariesVersions=("$@")
  binaryDir=/opt/bin
  for patchedK8sVersion in "${kubeBinariesVersions[@]}"; do
    echo "checking kubeBinariesVersions: $patchedK8sVersion ..."
    # strip the last .1 as that is for base image patch for hyperkube
    if grep -iq hotfix <<<${patchedK8sVersion}; then
      # shellcheck disable=SC2006
      patchedK8sVersion=$(echo ${patchedK8sVersion} | cut -d"." -f1,2,3,4)
    else
      patchedK8sVersion=$(echo ${patchedK8sVersion} | cut -d"." -f1,2,3)
    fi
    k8sVersion=$(echo ${patchedK8sVersion} | cut -d"_" -f1 | cut -d"-" -f1 | cut -d"." -f1,2,3)
    if grep -iq akslts <<<${patchedK8sVersion}; then
      k8sVersion="$k8sVersion-akslts"
    fi
    kubeletDownloadLocation="$binaryDir/kubelet-$k8sVersion"
    kubectlDownloadLocation="$binaryDir/kubectl-$k8sVersion"
    #Test whether the binaries have been extracted
    if [ ! -s $kubeletDownloadLocation ]; then
      err $test "Binary ${kubeletDownloadLocation} does not exist"
    fi
    if [ ! -s $kubectlDownloadLocation ]; then
      err $test "Binary ${kubectlDownloadLocation} does not exist"
    fi
    #Test whether the installed binary version is indeed correct
    chmod a+x $kubeletDownloadLocation $kubectlDownloadLocation
    kubectlLongVersion=$(${kubectlDownloadLocation} version 2>/dev/null)
    # shellcheck disable=SC3010
    if [[ ! $kubectlLongVersion =~ $k8sVersion ]]; then
      err $test "The kubectl version is not correct: expected kubectl version $k8sVersion existing: $kubectlLongVersion"
    fi
    kubeletLongVersion=$(${kubeletDownloadLocation} --version 2>/dev/null)
    # shellcheck disable=SC3010
    if [[ ! $kubeletLongVersion =~ $k8sVersion ]]; then
      err $test "The kubelet version is not correct: expected kubelet version $k8sVersion existing: $kubeletLongVersion"
    fi
  done
  echo "$test:Finish"
}

testVersionedKubernetesPackageBinariesPresent() {
  local packageName=$1
  shift
  local test="testVersioned${packageName}PackageBinaries"
  local packageVersions=("$@")
  local binaryDir=/opt/bin
  local packageVersion k8sVersion binaryPath versionOutput

  echo "$test:Start"
  for packageVersion in "${packageVersions[@]}"; do
    packageVersion="${packageVersion#*:}"
    k8sVersion="${packageVersion%%-*}"
    binaryPath="${binaryDir}/${packageName}-${k8sVersion}"

    if [ ! -s "${binaryPath}" ]; then
      err "$test" "Binary ${binaryPath} does not exist"
      continue
    fi

    chmod a+x "${binaryPath}"
    if [ "${packageName}" = "kubectl" ]; then
      versionOutput=$("${binaryPath}" version 2>/dev/null)
    else
      versionOutput=$("${binaryPath}" --version 2>/dev/null)
    fi

    # shellcheck disable=SC3010
    if [[ ! ${versionOutput} =~ ${k8sVersion} ]]; then
      err "$test" "The ${packageName} version is not correct: expected ${k8sVersion}, existing: ${versionOutput}"
    fi
  done
  echo "$test:Finish"
}

testPkgDownloaded() {
  local test="testPkgDownloaded"
  echo "$test:Start"
  local packageName=$1 downloadLocation=$2; shift 2
  local packageVersions=("$@")
  local seArch seFile versionRegex
  seArch=$(getSystemdArch)
  for packageVersion in "${packageVersions[@]}"; do
    echo "checking package version: $packageVersion ..."
    # Strip epoch (e.g., 1:4.4.1-1 -> 4.4.1-1)
    packageVersion="${packageVersion#*:}"
    versionRegex="${packageVersion//./\\.}"
    if [ $OS = $UBUNTU_OS_NAME ]; then
      debFile=$(find "${downloadLocation}" -maxdepth 1 -name "${packageName}_*" -print 2>/dev/null |
        grep -E "/${packageName}_${versionRegex}([^0-9]|$)" |
        sort -V |
        tail -n 1) || debFile=""
      if [ -z "${debFile}" ]; then
        err $test "Package ${packageName}_${packageVersion} does not exist, content of downloads dir is $(ls -al ${downloadLocation})"
      fi
    elif [ $OS = $AZURELINUX_OS_NAME ] && [ $OS_VERSION = "3.0" ]; then
      rpmFile=$(find "${downloadLocation}" -maxdepth 1 -name "${packageName}-*" -print 2>/dev/null |
        grep -E "/${packageName}-${versionRegex}([^0-9]|$)" |
        sort -V |
        tail -n 1) || rpmFile=""
      if [ -z "${rpmFile}" ]; then
        err $test "Package ${packageName}-${packageVersion} does not exist, content of downloads dir is $(ls -al ${downloadLocation})"
      fi
    elif [ "$OS" = "$FLATCAR_OS_NAME" ] || isACL "$OS" "${OS_VARIANT:-}"; then
      seFile=$(find "${downloadLocation}" -maxdepth 1 -name "${packageName}-${packageVersion}*-${seArch}.raw" -print -quit 2>/dev/null) || seFile=""
      if [ -z "${seFile}" ]; then
        err $test "System extension ${packageName}-${packageVersion} for ${seArch} does not exist, content of downloads dir is $(ls -al "${downloadLocation}")"
      fi
    fi

  done
  echo "$test:Finish"
}

# nslookup is used in CSE to check connectivity
testCriticalTools() {
  local test="testCriticalTools"
  echo "$test:Start"

  if ! curl -h 2>/dev/null; then
    err $test "curl is not installed"
  else
    echo $test "curl is installed"
  fi

  if ! nslookup -version 2>/dev/null; then
    err $test "nslookup is not installed"
  else
    echo $test "nslookup is installed"
  fi

  if [ "$OS_SKU" = "Ubuntu" ] || [ "$OS_SKU" = "AzureLinux" ]; then
    if ! tcpdump --version 2>/dev/null; then
      err "$test" "tcpdump is not installed or failed to run"
    else
      echo "$test" "tcpdump is installed"
    fi
  fi

  echo "$test:Finish"
}

testCustomCAScriptExecutable() {
  local test="testCustomCAScriptExecutable"
  permissions=$(stat -c "%a" /opt/scripts/update_certs.sh)
  if [ "$permissions" != "755" ]; then
    err $test "/opt/scripts/update_certs.sh has incorrect permissions"
  fi

  echo "$test:Finish"
}

testCustomCATimerNotStarted() {
  isUnitThere=$(systemctl list-units --type=timer | grep update_certs.timer)
  if [ -n "$isUnitThere" ]; then
    err $test "Custom CA timer was loaded, but shouldn't be"
  fi

  echo "$test:Finish"
}

testCustomCATrustNodeCAWatcherRetagged() {
  isStaticTagImageThere=$(crictl images list | grep 'aks-node-ca-watcher' | grep 'static')
  if [ -z "$isStaticTagImageThere" ]; then
    err $test "Expected to find Node CA Watcher with static tag on the node"
  fi

  echo "$test:Finish"
}

testVHDBuildLogsExist() {
  local test="testVHDBuildLogsExist"
  if [ -f $VHD_LOGS_FILEPATH ]; then
    echo "detected vhd logs file"
  else
    err $test "File $VHD_LOGS_FILEPATH not found"
    exit 1
  fi
  echo "$test:Finish"
}

testAzureLinuxNvidiaGPUDriverReleaseNotes() {
  local test="testAzureLinuxNvidiaGPUDriverReleaseNotes"
  local enable_fips="${ENABLE_FIPS,,}"

  if [ "$OS_SKU" != "AzureLinux" ] || [ "$OS_VERSION" != "3.0" ] || [ "$enable_fips" = "true" ] || [ "$(isARM64)" -eq 1 ] || echo "$FEATURE_FLAGS" | grep -q "kata"; then
    echo "$test: Skipping check for $OS_SKU $OS_VERSION (fips=$ENABLE_FIPS, feature_flags=$FEATURE_FLAGS)"
    return 0
  fi

  if ! grep -F -q "NVIDIA GPU driver versions available at VHD build time for supported Azure Linux GPU VM sizes" "$VHD_LOGS_FILEPATH"; then
    err "$test" "Azure Linux NVIDIA GPU driver release-note section was not found"
  fi

  if ! grep -E -q '^  - nvidia-cuda-open-driver version [0-9]' "$VHD_LOGS_FILEPATH"; then
    err "$test" "Expected an Azure Linux CUDA open driver release-note line was not found"
  fi

  if ! grep -E -q '^  - nvidia-cuda-driver version [0-9]' "$VHD_LOGS_FILEPATH"; then
    err "$test" "Expected an Azure Linux proprietary CUDA driver release-note line was not found"
  fi

  if ! grep -E -q '^  - nvidia-grid-driver version [0-9]' "$VHD_LOGS_FILEPATH"; then
    err "$test" "Expected Azure Linux GRID driver release-note line was not found"
  fi

  if ! grep -F -q "the installed version is not pinned to this VHD" "$VHD_LOGS_FILEPATH"; then
    err "$test" "Expected Azure Linux GPU driver release-note snapshot disclaimer was not found"
  fi

  echo "$test:Finish"
}

# Ensures that /etc/login.defs is valid. This is a best-effort test, as we aren't going to
# re-implement everything that uses this file.
testLoginDefs() {
  local test="testLoginDefs"
  local settings_file=/etc/login.defs
  echo "$test:Start"

  # Existence and format check. Based on https://man7.org/linux/man-pages/man5/login.defs.5.html,
  # we expect the file to have lines that are either a comment or "NAME VALUE" pairs. Arbitrary whitespace
  # is allowed before NAME and between NAME and VALUE. NAME seems tobe upper-case and '_'.
  # all-caps and include letters and '_'. Values can be anything, so we make sure they're printable.
  testSettingFileFormat $test $settings_file '^[[:space:]]*(#|$)' '^[[:space:]]*[A-Z_]+[[:space:]]+[^[:cntrl:]]+$'

  # Look for the settings we specifically set in <repo-root>/parts/linux/cloud-init/artifacts/cis.sh
  # and ensure they're set to the values we expect.
  echo "$test: Checking specific settings in $settings_file"
  testSetting $test $settings_file PASS_MAX_DAYS '^[[:space:]]*PASS_MAX_DAYS[[:space:]]' ' ' 90
  testSetting $test $settings_file PASS_MIN_DAYS '^[[:space:]]*PASS_MIN_DAYS[[:space:]]+' ' ' 7
  testSetting $test $settings_file UMASK '^[[:space:]]*UMASK[[:space:]]+' ' ' 027

  echo "$test:Finish"
}

# Ensures that /etc/default/useradd is valid. This is a best-effort test, as we aren't going to
# re-implement everything that uses this file.
testUserAdd() {
  local test="testUserAdd"
  local settings_file=/etc/default/useradd
  echo "$test:Start"

  # Existence and format check. The man page https://www.man7.org/linux/man-pages/man8/useradd.8.html
  # doesn't really state the format of the file, but experimentation and examples show that each
  # line must be a comment or 'NAME=VALUE', where values can be empty or strings, and strings
  # is pretty loose (any printable character).
  testSettingFileFormat $test $settings_file '^[[:space:]]*(#|$)' '^[A-Z_]+=[^[:cntrl:]]*$'

  # Look for the settings we specifically set in <repo-root>/parts/linux/cloud-init/artifacts/cis.sh
  # and ensure they're set to the values we expect.
  echo "$test: Checking specific settings in $settings_file"
  testSetting $test $settings_file INACTIVE '^INACTIVE=' '=' 30

  # Double-check that the setting we set is actually used by useradd.
  # Disable shellcheck warning about using '$?' in an if statement because we don't want
  # the return value anyway and the ways it suggests reorganizing the if statement
  # actually confuse it even more.
  echo "$test: Checking that INACTIVE is used by useradd"
  useradd -D | grep -E -v "^INACTIVE=30$" >/dev/null
  # shellcheck disable=SC2181
  if [ "$?" -ne 0 ]; then
    err $test "useradd is not using INACTIVE=30 from $settings_file"
  fi
  echo "$test: useradd is using INACTIVE=30 from $settings_file"

  echo "$test:Finish"
}

testMGLRUDisabled() {
  local test="testMGLRUDisabled"
  local config_file="/etc/tmpfiles.d/aks-mglru.conf"
  local enabled_file="/sys/kernel/mm/lru_gen/enabled"
  local resolvedOSAndVariant
  resolvedOSAndVariant=$(getCurrentPackageTestOS)
  local targetOS="${resolvedOSAndVariant%%|*}"
  local targetOSVariant="${resolvedOSAndVariant#*|}"

  if ! isMGLRUDefaultDisabled "$targetOS" "$targetOSVariant"; then
    if [ -e "$config_file" ]; then
      err "$test" "MGLRU override must not be installed on $targetOS $OS_VERSION ($targetOSVariant)"
      return 1
    fi
    echo "$test: Skipping $targetOS $OS_VERSION ($targetOSVariant)"
    return 0
  fi

  if ! grep -qx 'w! /sys/kernel/mm/lru_gen/enabled - - - - 0' "$config_file"; then
    err "$test" "Missing or incorrect boot-time MGLRU override in $config_file"
    return 1
  fi
  if [ ! -e "$enabled_file" ]; then
    echo "$test: Kernel does not expose MGLRU; boot-time override is installed"
    return 0
  fi
  # Read the state after boot without applying the rule here, to test persistence.
  if ! grep -Eq '^(0x)?0+$' "$enabled_file"; then
    err "$test" "MGLRU is not disabled after boot: $enabled_file"
    return 1
  fi
  echo "$test: MGLRU is disabled after boot"
}

testNetworkSettings() {
  local test="testNetworkSettings"
  local settings_file=/etc/sysctl.d/60-CIS.conf
  echo "$test:Start"

  # Existence and format check. Based on the man page https://www.man7.org/linux/man-pages/man5/sysctl.conf.5.html
  # we expect the file to have lines that are either a comment or "NAME = VALUE" pairs. Arbitrary whitespace
  # is allowed before NAME and between NAME and VALUE. It can also just be "NAME" (no '='). Name seems to be
  # lower-case and include letters and '_' and '.'. Value can be anything, so we make sure they're printable.
  # If a line starts with '-', it has special meaning so we need to allow that too.
  testSettingFileFormat $test $settings_file '^[[:space:]]*(#|;|$)' '^-{0,1}[[:space:]]*[a-z\.0-9_\*]+[[:space:]]*$' '^-{0,1}[[:space:]]*[a-z\.0-9_\*]+[[:space:]]*=[[:space:]]*[^[:cntrl:]]*$'

  echo "$test:End"
}

# Ensures that the content /etc/profile.d/umask.sh is correct, per code in
# <repo-root>/parts/linux/cloud-init/artifacts/cis.sh
testUmaskSettings() {
    local test="testUmaskSettings"
    local settings_file=/etc/profile.d/umask.sh
    local expected_settings_file_content='umask 027'
    echo "$test:Start"

    # If the settings file exists, it must just be a single line that sets umask properly.
    if [ -f "${settings_file}" ]; then
        echo "${test}: Checking that the contents of ${settings_file} is exactly '${expected_settings_file_content}'"

        # Command substitution (like file_contents=$(cat "${settings_file}")) strips trailing newlines, so we use mapfile instead.
        # This creates an array of the lines in the file, and then we join them back together by expanding the array into a single string.
        local file_contents_array=()
        mapfile <"${settings_file}" file_contents_array
        local file_contents="${file_contents_array[*]}"
        if [ "${file_contents}" != "${expected_settings_file_content}" ]; then
            err $test "The content of the file '${settings_file}' is '${file_contents}', which does not exactly match '${expected_settings_file_content}'. "
        else
            echo "${test}: The content of the file '${settings_file}' exactly matches the expected contents '${expected_settings_file_content}'."
        fi
    else
        echo "${test}: Settings file '${settings_file}' does not exist, so not testing contents."
    fi

    echo "$test:End"
}

# Tests that the modes on the cron-related files and directories in /etc are set correctly, per the
# function assignFilePermissions in <repo-root>/parts/linux/cloud-init/artifacts/cis.sh.
testCronPermissions() {
  local test="testCronPermissions"
  echo "$test:Start"

  image_sku="${1}"
  os_sku="${2}"
  declare -A required_paths=(
    ['/etc/cron.allow']=640
    ['/etc/cron.hourly']=600
    ['/etc/cron.daily']=600
    ['/etc/cron.weekly']=600
    ['/etc/cron.monthly']=600
    ['/etc/cron.d']=600
  )

  declare -A optional_paths=(
    ['/etc/crontab']=600
  )

  declare -a disallowed_paths=(
    '/etc/cron.deny'
  )

  # shellcheck disable=SC3010
  if [[ "${image_sku}" != *"minimal"* ]] && [[ "${os_sku}" != "Flatcar" ]] && [[ "${os_sku}" != "AzureContainerLinux" ]]; then
    echo "$test: Checking required paths"
    for path in "${!required_paths[@]}"; do
      checkPathPermissions $test $path ${required_paths[$path]} 1
    done

    echo "$test: Checking optional paths"
    for path in "${!optional_paths[@]}"; do
      checkPathPermissions $test $path ${optional_paths[$path]} 0
    done

    echo "$test: Checking disallowed paths"
    for path in "${disallowed_paths[@]}"; do
      checkPathDoesNotExist $test $path
    done
  else
    echo "$test: Skipping cron file check for Ubuntu Minimal images"
  fi

  echo "$test:Finish"
}

# Tests that /etc/systemd/coredump.conf is set correctly, per the function
# configureCoreDump in <repo-root>/parts/linux/cloud-init/artifacts/cis.sh.
testCoreDumpSettings() {
  local test="testCoreDumpSettings"
  local settings_file=/etc/systemd/coredump.conf
  echo "$test:Start"

  # Existence and format check. The man page https://www.man7.org/linux/man-pages/man5/coredump.conf.5.html
  # doesn't really state the format of the file, but show that each line must be one o:
  #   A comment starting with '#'.
  #   A section heading -- this file is only supposed to have '[Coredump]'
  #   Settings, which take the form 'NAME=VALUE', where values can be empty or strings, and strings
  #   is pretty loose (more or less any printable character).
  testSettingFileFormat $test $settings_file '^(#|$)' '^\[Coredump\]$' '^[A-Za-z_]+=[^[:cntrl:]]*$'

  # Look for the settings we specifically set in <repo-root>/parts/linux/cloud-init/artifacts/cis.sh
  # and ensure they're set to the values we expect.
  echo "$test: Checking specific settings in $settings_file"
  testSetting $test $settings_file 'Storage' '^Storage=' '=' 'none'
  testSetting $test $settings_file 'ProcessSizeMax' '^ProcessSizeMax=' '=' '0'

  echo "$test:Finish"
}

# Tests that the nfs-server systemd service is masked, per the function
# configuremaskNfsServerNfsServer in <repo-root>/parts/linux/cloud-init/artifacts/cis.sh.
testNfsServerService() {
  local test="testNfsServerService"
  local service_name="nfs-server.service"
  echo "$test:Start"

  # is-enabled returns:
  # 'masked' if the service is masked.
  # empty string if the service is not installed.
  # 'not-found' if the unit files are not present. Encountered with Ubuntu 24.04
  echo "$test: Checking that $service_name is masked"
  local is_enabled=
  is_enabled=$(systemctl is-enabled $service_name 2>/dev/null)
  echo "$test: logging ${is_enabled} here"
  if [ "${is_enabled}" = "masked" ]; then
    echo "$test: $service_name is correctly masked"
  elif [ "${is_enabled}" = "" ] || [ "${is_enabled}" = "not-found" ]; then
    echo "$test: $service_name is not installed, which is fine"
  else
    err $test "$service_name is not masked"
  fi

  echo "$test:Finish"
}

# Verify all kernel modules with known LPE vulnerabilities are disabled.
# Covers: CVE-2026-31431 (algif_aead), DirtyFrag (esp4, esp6, rxrpc),
# and Fragnesia (esp4, esp6).
# To add a new CVE mitigation, append the module to BOTH loops below — the
# absence loop AND the default presence + load-refusal loop.
#
# AzureLinux 3.0 is descoped: kernel 6.6.139.1-1.azl3+ fixes the CVEs upstream, so only the
# algif_aead/esp4/esp6/rxrpc lines are stripped from newly-built AzL3 VHDs (customer workloads
# require those modules); the rest of the CIS module denylist (dccp/sctp/rds/tipc/cramfs/etc.)
# is still baked in and asserted below. Ubuntu 22.04 linux-azure 5.15.0-1116-azure and Ubuntu
# 24.04 linux-azure 6.8.0-1058-azure include the fixes, so newly-built Ubuntu
# 22.04/24.04 VHDs with a fixed running kernel also stop baking the vulnerable-module
# blacklist while keeping the baseline CIS module deny list. Ubuntu 20.04 Azure FIPS
# 5.4 kernels at ABI 1164 or newer also assert ABSENCE. Other Ubuntu 20.04 and vulnerable
# 22.04/24.04 kernels assert presence + load-refusal; fixed 22.04/24.04 kernels and
# future Ubuntu releases assert ABSENCE so future releases do not inherit the mitigation.
# Mariner/AzureLinux 2.0 and AzureLinux OSGuard still assert presence + load-refusal.
kernelVersionGe() {
  local version_a="$1"
  local version_b="$2"
  local sorted
  local highest_version

  sorted=$(printf "%s\n%s\n" "$version_a" "$version_b" | sort -V)
  highest_version=$(printf "%s\n" "$sorted" | tail -n 1)
  [ "$version_a" = "$highest_version" ]
}

ubuntuKernelIncludesVulnerableModuleFixes() {
  local os_version="$1"
  local kernel_release
  local fixed_kernel

  kernel_release="$(uname -r 2>/dev/null || true)"
  if [ -z "$os_version" ] || [ -z "$kernel_release" ]; then
    return 1
  fi

  case "$os_version" in
    20.04)
      printf '%s\n' "$kernel_release" | grep -Eq '^5\.4\.0-[0-9]+-azure-fips$' || return 1
      fixed_kernel="5.4.0-1164-azure-fips"
      ;;
    22.04)
      case "$kernel_release" in
        # azure-fde (CVM) and azure-fips share the azure kernel ABI and fix threshold.
        *-azure|*-azure-fde|*-azure-fips) fixed_kernel="5.15.0-1116-azure" ;;
        *-generic) fixed_kernel="5.15.0-181-generic" ;;
        *) return 1 ;;
      esac
      ;;
    24.04)
      case "$kernel_release" in
        # azure-fde (CVM) and azure-fips share the azure kernel ABI and fix threshold.
        *-azure|*-azure-fde|*-azure-fips) fixed_kernel="6.8.0-1058-azure" ;;
        *-generic) fixed_kernel="6.8.0-124-generic" ;;
        *) return 1 ;;
      esac
      ;;
    *) return 0 ;;
  esac

  kernelVersionGe "$kernel_release" "$fixed_kernel"
}

testVulnerableKernelModulesDisabled() {
  local os_sku="${1:-$OS_SKU}"
  local os_version="${2:-$OS_VERSION}"
  local test="testVulnerableKernelModulesDisabled"
  echo "$test:Start"

  local failed=0

  if { [ "$os_sku" = "AzureLinux" ] && [ "$os_version" = "3.0" ]; } || \
     { [ "$os_sku" = "Ubuntu" ] && ubuntuKernelIncludesVulnerableModuleFixes "$os_version"; }; then
    for mod in algif_aead esp4 esp6 rxrpc; do
      if grep -qsE "^(install ${mod} /bin/false|blacklist ${mod})" /etc/modprobe.d/*.conf 2>/dev/null; then
        err "$test" "${mod} blacklist entry unexpectedly present in /etc/modprobe.d/*.conf on ${os_sku} ${os_version} (bake-in removed for fixed/future Ubuntu and AzL3 kernels; no 'install' or 'blacklist' directive should remain)"
        failed=1
      else
        echo "$test: ${mod} blacklist correctly absent on ${os_sku} ${os_version}"
      fi
    done

    # Only the algif_aead/esp4/esp6/rxrpc lines above are stripped for the CVE mitigation;
    # the rest of the CIS 3.5.x / 1.1.1.x module denylist must remain intact on every OS
    # stream (including AzureLinux 3.0, which used to skip the whole modprobe-CIS.conf file).
    for mod in dccp sctp rds tipc; do
      if ! grep -qsE "^install ${mod} /bin/true" /etc/modprobe.d/*.conf 2>/dev/null; then
        err "$test" "${mod} CIS disable rule not found in /etc/modprobe.d/*.conf on ${os_sku} ${os_version}"
        failed=1
      else
        echo "$test: CIS modprobe config correctly blocks ${mod} on ${os_sku} ${os_version}"
      fi
    done

    for mod in cramfs freevxfs jffs2 hfs hfsplus usb-storage; do
      if ! grep -qsE "^install ${mod} /bin/true" /etc/modprobe.d/*.conf 2>/dev/null; then
        err "$test" "${mod} CIS disable rule not found in /etc/modprobe.d/*.conf on ${os_sku} ${os_version}"
        failed=1
      elif ! grep -qsE "^blacklist ${mod}" /etc/modprobe.d/*.conf 2>/dev/null; then
        err "$test" "${mod} CIS blacklist rule not found in /etc/modprobe.d/*.conf on ${os_sku} ${os_version}"
        failed=1
      else
        echo "$test: CIS modprobe config correctly blocks ${mod} on ${os_sku} ${os_version}"
      fi
    done

    if [ "$failed" -ne 0 ]; then
      return 1
    fi

    echo "$test:Finish"
    return 0
  fi

  for mod in algif_aead esp4 esp6 rxrpc; do
    if ! grep -qsE "^install ${mod} /bin/false" /etc/modprobe.d/*.conf 2>/dev/null; then
      err "$test" "${mod} disable rule not found in /etc/modprobe.d/*.conf"
      failed=1
    else
      echo "$test: modprobe config correctly blocks ${mod}"
    fi

    if grep -qE "^${mod} " /proc/modules 2>/dev/null; then
      err "$test" "${mod} kernel module is loaded despite being disabled"
      failed=1
    else
      echo "$test: ${mod} module is not loaded"
    fi

    if modprobe "${mod}" 2>/dev/null; then
      err "$test" "modprobe ${mod} succeeded — module should be blocked"
      modprobe -r "${mod}" 2>/dev/null || true
      failed=1
    else
      echo "$test: modprobe ${mod} correctly refused to load"
    fi
  done

  if [ "$failed" -ne 0 ]; then
    return 1
  fi

  echo "$test:Finish"
}
testPamDSettings() {
  local os_sku="${1}"
  local os_version="${2}"
  local test="testPamDSettings"
  local settings_file=/etc/security/faillock.conf
  echo "$test:Start"

  # We only want to run this test on Mariner/AzureLinux
  # So if it's anything else, report that we're skipping the test and bail.
  if [ "${os_sku}" != "CBLMariner" ] && [ "${os_sku}" != "AzureLinux" ]; then
    echo "$test: Skipping test on ${os_sku} ${os_version}"
  else

    # Existence and format check. The man page https://www.man7.org/linux/man-pages/man5/faillock.conf.5.html
    # describes the following format for each line:
    #   Comments start with '#'.
    #   Blank lines are ignored.
    #   Lines are of in two forms:
    #       'setting = value', where settings are lower-case and include '_'
    #       'setting'
    #   Whitespace at beginning and end of line, along with around the '=' is ignored.
    testSettingFileFormat $test $settings_file '^(#|$)' '^[[:space:]]*$' '^[[:space:]]*[a-z_][[:space:]]*' '^[[:space:]]*[a-z_]+[[:space::]]*=[^[:cntrl:]]*$'

    # Look for the setting we specifically set in <repo-root>/parts/linux/cloud-init/artifacts/cis.sh
    # and ensure it's set to the values we expect.
    echo "$test: Checking specific settings in $settings_file"
    testSetting $test $settings_file 'dir' '^[[:space:]]*dir[[:space:]]*=' '=' '/var/log/faillock'
  fi

  echo "$test:Finish"
}

# Checks a single file or directory's permissions.
# Parameters:
#  test: The name of the test.
#  path: The path to check.
#  expected_perms: The expected permissions.
#  required: If 1, the path must exist. If 0, the path is optional.
function checkPathPermissions() {
  local test="$1"
  local path="$2"
  local expected_perms="$3"
  local required="$4"

  echo "$test: Checking permissions for '$path'"
  if [ ! -e "$path" ]; then
    if [ "$required" -eq 1 ]; then
      err $test "Required path '$path' does not exist"
    else
      echo "$test: Optional path '$path' does not exist"
    fi
  else
    local actual_perms=
    actual_perms=$(stat -c %a $path)
    if [ "$actual_perms" != "$expected_perms" ]; then
      err $test "Path '$path' has permissions $actual_perms; expected $expected_perms"
    else
      echo "$test: $path has correct permissions $actual_perms"
    fi
  fi
}

# Checks that a single file or directory does not exist.
# Parameters:
#  test: The name of the test.
#  path: The path to check.
function checkPathDoesNotExist() {
  local test="$1"
  local path="$2"

  echo "$test: Checking that '$path' does not exist"
  if [ -e "$path" ]; then
    err $test "Path '$path' exists"
  else
    echo "$test: $path correctly does not exist"
  fi
}

# Tests a setting file's format. This is a simple, line-by line check.
# Parameters:
#  test: The name of the test.
#  settings_file: The path to the settings file.
#  Remaining parameters are regexes used for validation.
#
#  The file will be tested for existence, then each line of the file is expected
#  to match at least one of the regexes.
#
#  Any lines that match none of the regexes are printed to stderr.
#  Returns 0 if all lines are valid, 1 otherwise.
testSettingFileFormat() {
  local test="$1"
  local settings_file="$2"
  shift 2

  # If the file doesn't exist, everything is broken.
  echo "$test: Checking existence of $settings_file"
  if [ ! -f "$settings_file" ]; then
    err $test "File $settings_file not found"
    return 1
  fi
  echo "$test: $settings_file exists"

  # Loop through each line in the file.
  # For each line, each regex is checked. If none match, the line is invalid.
  echo "$test: Checking format of $settings_file"
  local line_num=1
  local line
  local regex
  local valid=0
  local any_invalid=0
  while read -r line; do
    line_num=$((line_num + 1))
    for regex in "$@"; do
      # shellcheck disable=SC3010
      if [[ "$line" =~ $regex ]]; then
        valid=1
        break
      fi
    done

    if [ "$valid" -eq 0 ]; then
      any_invalid=1
      err $test "Invalid line $line_num in $settings_file: '$line'"
    fi

    valid=0
  done <$settings_file

  if [ "$any_invalid" -eq 0 ]; then
    echo "$test: $settings_file is valid"
  fi

  return "$any_invalid"
}

# Tests an individual setting in a settings file, ensuring it's set with the correct value.
# Note: This assumes the file format is generally correct (see function testSettingFileFormat).
# Parameters:
#  test: The name of the test.
#  settings_file: The path to the settings file.
#  setting_name: The name of the setting to check.
#  setting_line_regex: A regex that matches the line that contains the setting. This should be
#                      setting-specific -- if you want to check setting 'FOO', this should look
#                      specifically for 'FOO' in the line.
#  setting_value_awk_separator: The separator to use when parsing the setting value from the line.
#                               This is used in an awk command, so it should be a single character.
#  expected_value: The expected value of the setting.
testSetting() {
  local test="$1"
  local settings_file="$2"
  local setting_name="$3"
  local setting_line_regex="$4"
  local setting_value_awk_separator="$5"
  local expected_value="$6"

  echo "$test: Checking setting '$setting_name' has value '$expected_value' in $settings_file"
  # Get the lines that match the setting name. Note that this will come with the line number.
  local value_lines=
  value_lines=$(grep -E -n "${setting_line_regex}" "${settings_file}")

  # If the setting isn't present, that's an error.
  if [ -z "$value_lines" ]; then
    err $test "Setting '$setting_name' not found in $settings_file"
    return 1
  fi

  # If the setting is present more than once, that's an error.
  if [ "$(echo "$value_lines" | wc -l)" -gt 1 ]; then
    err $test "Setting '$setting_name' found more than once in $settings_file. See below for lines."
    echo "$value_lines" >>/dev/stderr
    return 1
  fi

  # Get the value of the setting and test it. To do this we must strip out the line number. We also
  # trim leading and trailing whitespace around the value with xargs.
  local value=
  value=$(echo "$value_lines" | sed -E 's/^([0-9]+:)//' | awk -F "$setting_value_awk_separator" '{print $2}' | xargs)
  if [ "$value" != "$expected_value" ]; then
    err $test "Setting '$setting_name' has value '$value' in $settings_file, expected '$expected_value'"
    return 1
  fi

  echo "$test: Setting '$setting_name' has value correct value '$expected_value' in $settings_file"
  return 0
}

string_replace() {
  echo ${1//\*/$2}
}

# Tests that the PAM configuration is functional and aligns with the expected configuration.
testPam() {
  local os_sku="${1}"
  local os_version="${2}"
  local test="testPam"
  local testdir="./AgentBaker/vhdbuilder/packer/test/pam"
  local retval=0
  echo "${test}:Start"

  # We only want to run this test on Mariner/AzureLinux
  # So if it's anything else, report that we're skipping the test and bail.
  if [ "${os_sku}" != "CBLMariner" ] && [ "${os_sku}" != "AzureLinux" ]; then
    echo "$test: Skipping test on ${os_sku} ${os_version}"
  else
    # cd to the directory of the script
    pushd ${testdir} || (err ${test} "Failed to cd to test directory ${testdir}"; return 1)
    # create the virtual environment
    python3 -m venv . || (err ${test} "Failed to create virtual environment"; return 1)
    # activate the virtual environment
    # shellcheck source=/dev/null
    source ./bin/activate
    # install the dependencies
    pip3 install --disable-pip-version-check -r requirements.txt || \
      (err ${test} "Failed to install dependencies"; return 1)
    # run the script
    # the pam tests are flaky as they require scraping the console
    # if there are test failures, --reruns 5 will rerun the failed tests up to 5 times
    output=$(pytest -v -s --reruns 5 test_pam.py)
    retval=$?
    # deactivate the virtual environment
    deactivate
    popd || (err ${test} "Failed to cd out of test dir"; return 1)

    if [ "$retval" -ne 0 ]; then
      err ${test} "$output"
      err ${test} "PAM configuration is not functional"
      retval=1
    else
      echo "${test}: PAM configuration is functionally correct"
    fi
  fi

  echo "${test}:Finish"
  return $retval
}

testContainerImagePrefetchScript() {
  local test="testContainerImagePrefetchScript"
  local container_image_prefetch_script_path="/opt/azure/containers/prefetch.sh"

  echo "$test: checking existence of container image prefetch script at $container_image_prefetch_script_path"
  if [ ! -f "$container_image_prefetch_script_path" ]; then
    err "$test: container image prefetch script does not exist at $container_image_prefetch_script_path"
    return 1
  fi
  echo "$test: container image prefetch script exists at $container_image_prefetch_script_path"

  echo "$test: running container image prefetch script..."
  chmod +x $container_image_prefetch_script_path
  errs=$(/bin/bash $container_image_prefetch_script_path 2>&1 >/dev/null)
  code=$?
  if [ "$code" -ne 0 ]; then
    err "$test: container image prefetch script exited with code $code, stderr:\n$errs"
    return 1
  fi
  echo "$test: container image prefetch script ran successfully"

  return 0
}

testBccTools () {
  local test="BCCInstallTest"
  os_sku="${1}"
  os_version="${2}"
  echo "$test: checking if BCC tools were successfully installed"
  if [ "$os_sku" = "AzureLinuxOSGuard" ]; then
    echo "$test: Skipping check on AzureLinuxOSGuard - BCC tools are not installed"
    return 0
  fi
  if [ "$os_version" = "26.04" ]; then
    echo "$test: Skipping check on Ubuntu 26.04 - BCC tools are not installed"
    return 0
  fi
  for line in '  - bcc-tools' '  - libbcc-examples'; do
    if ! grep -F -x -e "$line" $VHD_LOGS_FILEPATH; then
      err "BCC tools were not successfully installed"
      return 1
    fi
  done
  echo "$test: BCC tools were successfully installed"
  return 0
}

# testWALinuxAgentInstalled verifies that the WALinuxAgent version from
# components.json was installed after deprovision via the wireserver manifest
# and that waagent.conf is configured to use it.
# The test runs on a VM booted from the captured VHD image, so
# "aks-node-controller generalize" has already run. We verify its *results*:
#   1. WALinuxAgent-<version> directory exists under /var/lib/waagent/ matching components.json
#   2. The directory contains the expected artifacts (bin/, HandlerManifest.json, manifest.xml)
#   3. waagent.conf has AutoUpdate.Enabled=y and AutoUpdate.UpdateToLatestVersion=n
#   4. The expected version is running as ExtHandler
testWALinuxAgentInstalled() {
  local test="testWALinuxAgentInstalled"
  echo "$test:Start"

  # Read the expected version from components.json for the current test OS/variant.
  local expectedVersion
  expectedVersion=$(getPackageExpectedVersion "walinuxagent")
  if [ -z "${expectedVersion}" ] || [ "${expectedVersion}" = "null" ]; then
    err "$test" "Could not read walinuxagent version from ${COMPONENTS_FILEPATH}"
    return 1
  fi
  if [ "${expectedVersion}" = "<SKIP>" ]; then
    err "$test" "Unexpected walinuxagent expected version <SKIP> from ${COMPONENTS_FILEPATH}; this test should already be gated off for OS/variants that do not install WALinuxAgent"
    return 1
  fi
  echo "$test: Expected WALinuxAgent version from components.json: ${expectedVersion}"

  # Check that the exact expected version directory exists
  local expectedDir="/var/lib/waagent/WALinuxAgent-${expectedVersion}"
  if [ ! -d "${expectedDir}" ]; then
    local actual
    actual=$(find /var/lib/waagent -maxdepth 1 -type d -name "WALinuxAgent-*" 2>/dev/null || true)
    err "$test" "Expected directory ${expectedDir} not found. Found: ${actual:-none}"
    return 1
  fi
  echo "$test: Found expected directory ${expectedDir}"

  # Validate the directory has expected artifacts
  local expectedFiles=("HandlerManifest.json" "manifest.xml")
  for f in "${expectedFiles[@]}"; do
    if [ ! -f "${expectedDir}/${f}" ]; then
      err "$test" "Expected file ${f} not found in ${expectedDir}, contents: $(ls -al "${expectedDir}")"
      return 1
    fi
    echo "$test: Found expected file ${expectedDir}/${f}"
  done

  if [ ! -d "${expectedDir}/bin" ]; then
    err "$test" "bin/ directory not found in ${expectedDir}, contents: $(ls -al "${expectedDir}")"
    return 1
  fi
  echo "$test: Found bin/ directory in ${expectedDir}"

  # Verify waagent.conf has the expected AutoUpdate settings
  if grep -q '^AutoUpdate.Enabled=y' /etc/waagent.conf; then
    echo "$test: waagent.conf has AutoUpdate.Enabled=y"
  else
    err "$test" "waagent.conf missing AutoUpdate.Enabled=y"
    return 1
  fi
  if grep -q '^AutoUpdate.UpdateToLatestVersion=n' /etc/waagent.conf; then
    echo "$test: waagent.conf has AutoUpdate.UpdateToLatestVersion=n"
  else
    err "$test" "waagent.conf missing AutoUpdate.UpdateToLatestVersion=n"
    return 1
  fi

  testWALinuxAgentRunningVersion "$expectedVersion" || return 1

  echo "$test:Finish"
}

testWALinuxAgentRunningVersion() {
  local test="testWALinuxAgentRunningVersion"
  local expectedVersion="$1"
  if ! grep -Fq "ExtHandler WALinuxAgent-${expectedVersion} running as process" /var/log/waagent.log; then
    err "$test" "WALinuxAgent-${expectedVersion} is not running as ExtHandler"
    return 1
  fi
}

testNodeExporter () {
  local test="NodeExporterInstallTest"
  local os_sku="${1}"
  local skip_file="/etc/node-exporter.d/skip_vhd_node_exporter"

  echo "$test: checking if node-exporter was successfully installed"

  # Skip check for OS variants that don't have node-exporter, but verify the skip file is NOT present
  # Mariner/CBLMariner is skipped - only AzureLinux 3.0 (including Kata) gets node-exporter
  if [ "$os_sku" = "AzureLinuxOSGuard" ] || [ "$os_sku" = "Flatcar" ] || [ "$os_sku" = "AzureContainerLinux" ] || [ "$os_sku" = "CBLMariner" ]; then
    if [ -f "$skip_file" ]; then
      err "$test" "Skip file $skip_file should NOT exist on $os_sku (FEATURE_FLAGS=$FEATURE_FLAGS)"
      return 1
    fi
    echo "$test: Verified skip file does not exist on $os_sku (FEATURE_FLAGS=$FEATURE_FLAGS) - node-exporter correctly not installed"
    return 0
  fi

  # At this point we're on Ubuntu or AzureLinux 3.0, both of which have node-exporter installed.
  # The skip file better exist at this point or we're sad.
  if [ ! -f "$skip_file" ]; then
    err "$test" "Skip sentinel file $skip_file does not exist on $os_sku — install-node-exporter.sh may have failed"
    return 1
  fi
  echo "$test: skip sentinel file exists at $skip_file"

  local expectedVersion
  expectedVersion=$(getPackageExpectedVersion "node-exporter" "" "" "")
  if [ "$expectedVersion" = "<SKIP>" ]; then
    err "$test" "node-exporter expected version is <SKIP> on supported OS $os_sku"
    return 1
  fi
  assertPackageVersion "$test" "node-exporter-kubernetes" "$expectedVersion" true || return 1

  local expectedBinaryVersion="v${expectedVersion%%-*}"
  local binaryVersion
  binaryVersion=$(/usr/bin/node-exporter --version 2>&1 | awk 'NR == 1 { print $3 }')
  if [ "$binaryVersion" != "$expectedBinaryVersion" ]; then
    err "$test" "node-exporter binary version '$binaryVersion' does not match expected '$expectedBinaryVersion'"
    return 1
  fi

  # The Dalec-built deb/rpm installs the binary to /usr/bin/node-exporter.
  # We then create a symlink at /opt/bin/node-exporter for consistency with
  # other binaries (kubelet, kubectl) that live in /opt/bin.
  # Both paths are verified: the real binary and the symlink.
  if [ ! -f "/usr/bin/node-exporter" ]; then
    err "$test" "node-exporter binary does not exist at /usr/bin/node-exporter (installed by package manager)"
    return 1
  fi
  echo "$test: node-exporter binary exists at /usr/bin/node-exporter"

  if [ ! -L "/opt/bin/node-exporter" ]; then
    err "$test" "node-exporter symlink does not exist at /opt/bin/node-exporter"
    return 1
  fi
  # Verify the symlink actually points back to the package-managed binary
  local symlink_target
  symlink_target=$(readlink -f /opt/bin/node-exporter)
  if [ "$symlink_target" != "/usr/bin/node-exporter" ]; then
    err "$test" "/opt/bin/node-exporter symlink points to $symlink_target, expected /usr/bin/node-exporter"
    return 1
  fi
  echo "$test: node-exporter symlink at /opt/bin/node-exporter -> /usr/bin/node-exporter"

  # Check that the startup script exists
  if [ ! -f "/opt/bin/node-exporter-startup.sh" ]; then
    err "$test" "node-exporter startup script does not exist at /opt/bin/node-exporter-startup.sh"
    return 1
  fi
  echo "$test: node-exporter startup script exists"

  if [ ! -s /etc/udev/rules.d/99-node-exporter-mana.rules ]; then
    err "$test" "node-exporter MANA PCI-add rule is missing"
    return 1
  fi

  # Check that the service file exists
  if [ ! -f "/etc/systemd/system/node-exporter.service" ]; then
    err "$test" "node-exporter service file does not exist at /etc/systemd/system/node-exporter.service"
    return 1
  fi
  echo "$test: node-exporter service file exists"

  # Check that the web config exists
  if [ ! -f "/etc/node-exporter.d/web-config.yml" ]; then
    err "$test" "node-exporter web config does not exist at /etc/node-exporter.d/web-config.yml"
    return 1
  fi
  echo "$test: node-exporter web config exists"

  # Verify node-exporter service is registered with systemd
  if ! systemctl list-unit-files | grep -q "node-exporter.service"; then
    err "$test" "node-exporter.service not found in systemd unit files - service not properly registered"
    return 1
  fi
  echo "$test: node-exporter.service is registered with systemd"

  # Check that the service is DISABLED during VHD build
  # CSE will enable and start node-exporter at provisioning time, not during VHD build
  local node_exporter_enabled_state
  node_exporter_enabled_state=$(systemctl is-enabled node-exporter.service 2>/dev/null)
  if [ "${node_exporter_enabled_state}" != "disabled" ]; then
    err "$test" "node-exporter.service should be disabled during VHD build, state is: $node_exporter_enabled_state"
    return 1
  fi
  echo "$test: node-exporter.service is correctly disabled (will be enabled by CSE at provisioning)"

  echo "$test: node-exporter was successfully installed"
  return 0
}

testAKSNodeControllerBinary () {
  local test="testAKSNodeControllerBinary"
  local go_binary_path="/opt/azure/containers/aks-node-controller"

  echo "$test: checking existence of aks-node-controller go binary at $go_binary_path"
  if [ ! -f "$go_binary_path" ]; then
    err "$test: aks-node-controller go binary does not exist at $go_binary_path"
    return 1
  fi
  echo "$test: aks-node-controller go binary exists at $go_binary_path"
}

testAKSNodeControllerVersion() {
  local test="testAKSNodeControllerVersion"
  local go_binary_path="/opt/azure/containers/aks-node-controller"
  local ancVersionRaw
  local ancVersion

  ancVersionRaw=$("${go_binary_path}" version 2>&1)
  if [ "$?" -ne 0 ]; then
    err "$test" "failed to run '${go_binary_path} version': ${ancVersionRaw}"
    return 1
  fi

  ancVersion=$(printf '%s' "$ancVersionRaw" | tr -d '\r\n')
  if [ -z "$ancVersion" ]; then
    err "$test" "aks-node-controller version is empty"
    return 1
  fi

  # Test builds (PR builds, and any build run off a non-main ref) are not tied to a real VHD release version,
  # so binary stamped with a non-release version (e.g. a locally-generated dev/date-based fallback).
  # Only enforce the strict release format when official build off of 'refs/heads/main'.
  if [ "$GIT_BRANCH" = "refs/heads/main" ]; then
    if ! printf '%s\n' "$ancVersion" | grep -Eq '^[0-9]{6}\.[0-9]{2}\.[0-9]+$'; then
      err "$test" "aks-node-controller version format is invalid: '${ancVersion}'. expected 'YYYYMM.DD.PATCH'"
      return 1
    fi
  else
    if ! printf '%s\n' "$ancVersion" | grep -Eq '^[0-9]+(\.[0-9]+)*$'; then
      err "$test" "aks-node-controller version format is invalid: '${ancVersion}'. expected a dotted numeric version"
      return 1
    fi
  fi

  echo "$test: aks-node-controller version '${ancVersion}' is valid"
}

testAKSNodeControllerService() {
  local test="testNBCParserService"
  local service_name="aks-node-controller.service"
  echo "$test:Start"

  # is-enabled returns:
  # 'disabled' if the service is disabled.
  # empty string if the service is not installed.
  # 'not-found' if the unit files are not present. Encountered with Ubuntu 24.04
  #
  # The unit is kept disabled in the VHD image on purpose: it must only ever be
  # started by the boothook's explicit "systemctl start --no-block" call, issued
  # after the provision config/nbc-cmd files exist. If it were enabled (pulled in
  # via WantedBy=basic.target), systemd could auto-start it before those files
  # exist; the wrapper's graceful no-op exit would then mark this oneshot unit
  # "active (exited)", making the boothook's later start call a no-op and
  # preventing ANC from ever running with the real config.
  echo "$test: Checking that $service_name is disabled"
  is_enabled=$(systemctl is-enabled $service_name 2>/dev/null)
  echo "$test: logging ${is_enabled} here"
  if [ "${is_enabled}" = "disabled" ]; then
    echo "$test: $service_name is correctly disabled"
  else
    err $test "$service_name is not disabled, instead in state $is_enabled"
  fi

  echo "$test:Finish"
}

testCriCtl() {
  local expectedVersion="${1}"
  local installedPackageName="${2}"
  local test="testCriCtl"
  echo "$test: Start"
  # If the version defined in components.json is <SKIP>, that means it will use whatever version is installed on the system.
  # Therefore, we will just skip the test.
  if [ "$expectedVersion" = "<SKIP>" ]; then
    echo "$test: Skipping test for crictl version, as expected version is <SKIP>"
    return 0
  fi

  # components.json stores the upstream cri-tools version; the installed package adds a distro revision.
  if [ -z "$installedPackageName" ]; then
    err "$test" "installed package name was not provided"
    return 1
  fi
  assertPackageVersion "$test" "$installedPackageName" "$expectedVersion" true || return 1

  # Verify the binary reports the expected major.minor.patch version.
  local expectedMajorMinorPatch
  expectedMajorMinorPatch=$(echo "$expectedVersion" | cut -d'-' -f1)
  local crictl_version
  crictl_version=$(crictl --version)
  # the output of crictl_version looks like this "crictl version 1.32.0", need to extract the version number.
  crictl_version=$(echo $crictl_version | cut -d' ' -f3)
  echo "$test: checking if crictl binary version is $expectedMajorMinorPatch"
  if [ "$crictl_version" != "$expectedMajorMinorPatch" ]; then
    err "$test" "crictl binary version is not $expectedMajorMinorPatch, instead it is $crictl_version"
    return 1
  fi
  echo "$test: Test finished successfully."
  return 0
}

testRunc() {
  local expectedVersion="$1"
  local test="testRunc"
  echo "$test:Start"
  if [ "$expectedVersion" = "<SKIP>" ]; then
    echo "$test: Skipping test for runc version, as expected version is <SKIP>"
    return 0
  fi
  if [ "$OS_SKU" != "Ubuntu" ]; then
    err "$test" "runc package validation is not implemented for $OS_SKU"
    return 1
  fi
  assertPackageVersion "$test" "moby-runc" "$expectedVersion" true || return 1
  echo "$test:Finish"
}

testContainerd() {
  local expectedVersion="${1}"
  local installedPackageName="${2}"
  local test="testContainerd"
  echo "$test: Start"
  # If the version defined in components.json is <SKIP>, that means it will use whatever version is installed on the system.
  # Therefore, we will just skip the test.
  if [ "$expectedVersion" = "<SKIP>" ]; then
    echo "$test: Skipping test for containerd version, as expected version is <SKIP>"
    return 0
  fi

  # components.json stores the upstream containerd version; the installed package adds a distro revision.
  if [ -z "$installedPackageName" ]; then
    err "$test" "installed package name was not provided"
    return 1
  fi
  assertPackageVersion "$test" "$installedPackageName" "$expectedVersion" true || return 1

  # Verify the containerd binary reports the expected major.minor.patch version.
  local expectedMajorMinorPatch
  expectedMajorMinorPatch=$(echo "$expectedVersion" | cut -d'-' -f1)
  local containerd_version
  containerd_version=$(containerd --version)
  # For containerd (v1): containerd github.com/containerd/containerd 1.6.26
  # For containerd (v2): containerd github.com/containerd/containerd/v2 2.0.0
  # Extract the semver from anywhere in the output (works for both v1 and v2).
  containerd_version=$(echo "$containerd_version" | grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | head -n1)
  echo "$test: checking if containerd binary version is $expectedMajorMinorPatch"
  if [ "$containerd_version" != "$expectedMajorMinorPatch" ]; then
    err "$test" "containerd binary version is not $expectedMajorMinorPatch, instead it is $containerd_version"
    return 1
  fi
  echo "$test: Test finished successfully."
  return 0
}

getCurrentPackageTestOS() {
  local targetOS
  local targetOSVariant=""

  if [ "$OS_SKU" = "CBLMariner" ] || { [ "$OS_SKU" = "AzureLinux" ] && [ "$OS_VERSION" = "2.0" ]; }; then
    targetOS="$MARINER_OS_NAME"
    if (echo "$FEATURE_FLAGS" | grep -q "kata"); then
      targetOS="$MARINER_KATA_OS_NAME"
    fi
  elif [ "$OS_SKU" = "AzureLinux" ]; then
    targetOS="$AZURELINUX_OS_NAME"
    if (echo "$FEATURE_FLAGS" | grep -q "kata"); then
      targetOS="$AZURELINUX_KATA_OS_NAME"
    fi
  elif [ "$OS_SKU" = "AzureLinuxOSGuard" ]; then
    targetOS="$AZURELINUX_OS_NAME"
    targetOSVariant="OSGUARD"
  elif [ "$OS_SKU" = "AzureContainerLinux" ]; then
    targetOS="$AZURELINUX_OS_NAME"
    targetOSVariant="$ACL_OS_VARIANT"
  else
    targetOS="${OS_SKU^^}"
  fi

  echo "${targetOS}|${targetOSVariant}"
}

getPackageExpectedVersion() {
  local packageName="$1"
  local targetOS="$2"
  local targetOSVersion="$3"
  local targetOSVariant="$4"

  if [ -z "$targetOS" ] || [ -z "$targetOSVersion" ]; then
    local resolvedOSAndVariant
    resolvedOSAndVariant=$(getCurrentPackageTestOS)
    if [ -z "$targetOS" ]; then
      targetOS="${resolvedOSAndVariant%%|*}"
    fi
    if [ -z "$targetOSVariant" ]; then
      targetOSVariant="${resolvedOSAndVariant#*|}"
    fi
    if [ -z "$targetOSVersion" ]; then
      targetOSVersion="$OS_VERSION"
    fi
  fi

  local packageJson
  packageJson=$(jq -c ".Packages[] | select(.name == \"${packageName}\")" "$COMPONENTS_FILEPATH")
  if [ -z "$packageJson" ]; then
    echo "ERROR: package '${packageName}' not found in ${COMPONENTS_FILEPATH} for OS='${targetOS}' version='${targetOSVersion}' variant='${targetOSVariant}'" >&2
    return 1
  fi

  local previousOS="${OS:-}"
  local previousOSVariant="${OS_VARIANT:-}"
  OS="$targetOS"
  OS_VARIANT="$targetOSVariant"
  updatePackageVersions "$packageJson" "$OS" "$targetOSVersion" "$OS_VARIANT"
  OS="$previousOS"
  OS_VARIANT="$previousOSVariant"

  if [ "${#PACKAGE_VERSIONS[@]}" -eq 0 ]; then
    echo "<SKIP>"
  else
    echo "${PACKAGE_VERSIONS[0]}"
  fi
}

testBlobfuse() {
  local expectedVersion="${1}"
  local test="testBlobfuse"
  echo "$test:Start"
  if [ "$OS_SKU" != "Ubuntu" ]; then
    echo "$test: Skipping, only applicable to Ubuntu (dpkg-based)"
    return 0
  fi
  if [ "$expectedVersion" = "<SKIP>" ]; then
    echo "$test: Skipping test for blobfuse version, as expected version is <SKIP>"
    return 0
  fi
  assertPackageVersion "$test" "blobfuse" "$expectedVersion" true || return 1
  echo "$test:Finish"
  return 0
}

testBlobfuse2() {
  local expectedVersion="${1}"
  local test="testBlobfuse2"
  echo "$test:Start"
  if [ "$OS_SKU" != "Ubuntu" ]; then
    echo "$test: Skipping, only applicable to Ubuntu (dpkg-based)"
    return 0
  fi
  if [ "$expectedVersion" = "<SKIP>" ]; then
    echo "$test: Skipping test for blobfuse2 version, as expected version is <SKIP>"
    return 0
  fi
  assertPackageVersion "$test" "blobfuse2" "$expectedVersion" true || return 1
  echo "$test:Finish"
  return 0
}

testLshwInstalled() {
  local test="testLshwInstalled"
  echo "$test:Start"
  case "$OS_SKU/$OS_VERSION/$IMG_SKU" in
    Ubuntu/26.04/*minimal*) ;;
    *)
      echo "$test: Skipping, only applicable to Ubuntu 26.04 minimal"
      return 0
      ;;
  esac
  if ! dpkg-query -W -f='${Status}' lshw 2>/dev/null | grep -q "install ok installed"; then
    err "$test" "lshw is not installed"
    return 1
  fi
  echo "$test:Finish"
  return 0
}

testFuseInstalled() {
  local test="testFuseInstalled"
  echo "$test:Start"
  if [ "$OS_SKU" != "Ubuntu" ]; then
    echo "$test: Skipping, only applicable to Ubuntu"
    return 0
  fi
  # Ubuntu 20.04 may have either fuse or fuse3 depending on blobfuse/blobfuse2 package deps.
  if [ "$OS_VERSION" = "20.04" ]; then
    if dpkg-query -W -f='${Status}' "fuse" 2>/dev/null | grep -q "install ok installed" || \
       dpkg-query -W -f='${Status}' "fuse3" 2>/dev/null | grep -q "install ok installed"; then
      echo "$test: fuse or fuse3 is installed on Ubuntu $OS_VERSION"
    else
      err "$test" "neither fuse nor fuse3 is installed on Ubuntu $OS_VERSION"
      return 1
    fi
  else
    if dpkg-query -W -f='${Status}' "fuse3" 2>/dev/null | grep -q "install ok installed"; then
      echo "$test: fuse3 is installed on Ubuntu $OS_VERSION"
    else
      err "$test" "fuse3 is not installed on Ubuntu $OS_VERSION"
      return 1
    fi
  fi
  echo "$test:Finish"
  return 0
}

checkPerformanceData() {
  local test="checkPerformanceData"
  local performanceDataPath="/opt/azure/vhd-build-performance-data.json"

  echo "$test: Checking for existence of $performanceDataPath"
  if test -f "$performanceDataPath"; then
    err "$test: $performanceDataPath deletion was not successful."
    return 1
  else
    echo "File $performanceDataPath does not exist"
  fi
  echo "$test: Test finished successfully."
  return 0
}

#------------------------ Start of test code related to localdns ------------------------
testCorednsBinaryExtractedAndCached() {
  local test="testCorednsBinaryExtractedAndCached"
  local os_version=$1
  # Ubuntu 20.04 ship with GLIBC 2.27 and 2.31, respectively.
  # coredns binary is built with GLIBC 2.32+, which is not compatible with 20.04 OS versions.
  # Therefore, we skip the test for these OS versions here.
  # Validation in AKS RP will be done to ensure localdns is not enabled for these OS versions.
  if [ "${os_version}" = "20.04" ]; then
    # For 20.04, the coredns binary is located in /opt/azure/containers/localdns/binary/coredns
    echo "$test: Coredns is not supported on OS version: ${os_version}"
    return 0
  fi

  local localdnsBinaryDir="/opt/azure/containers/localdns/binary"
  local binaryPath="$localdnsBinaryDir/coredns"
  local coredns_image_list=($(ctr -n k8s.io images list -q | grep coredns))

  echo "$test: Checking for existence of coredns binary at ${binaryPath}"

  if [ ! -f "${binaryPath}" ]; then
    echo "$test: Coredns binary does not exist at ${binaryPath}"
    return 1
  fi

  # shellcheck disable=SC3010
  if [[ ${#coredns_image_list[@]} -eq 0 ]]; then
    echo "$test: No coredns images found in the local container images"
    return 1
  fi

  # Extract available coredns image tags (v1.12.0-1 format) and sort them in descending order.
  local sorted_coredns_tags=($(for image in "${coredns_image_list[@]}"; do echo "${image##*:}"; done | sort -V -r))

  # Determine latest version (eg. v1.12.0-1).
  local latest_coredns_tag="${sorted_coredns_tags[0]}"

  local expectedVersion="$latest_coredns_tag"
  local expectedVersionWithoutV="${expectedVersion#v}"
  echo "$test: Expected coredns version (latest): ${expectedVersionWithoutV}"

  local builtInPlugins
  builtInPlugins=$("$binaryPath" --plugins)
  if [ "$?" -eq 0 ]; then
    echo "$test: Succeeded to execute coredns --plugins command from $binaryPath"
  else
    echo "$test: Failed to execute coredns --plugins command from $binaryPath"
    return 1
  fi

  # Get the actual version from the extracted CoreDNS binary
  local actualVersion
  actualVersion=$("$binaryPath" --version | awk -F'-' '{print $2}')

  local actualVersionWithoutV="${actualVersion#v}"
  if [ -z "${actualVersionWithoutV}" ]; then
    echo "$test: Failed to retrieve coredns version from $binaryPath"
    return 1
  fi

  echo "$test: Verify extracted coredns version: ${actualVersionWithoutV}"

  if [ "${actualVersion%-*}" != "${expectedVersionWithoutV%-*}" ]; then
    echo "$test: Extracted coredns version: ${actualVersion} does not match expected version: ${expectedVersionWithoutV}"
    return 1
  fi

  echo "$test: Expected version: ${expectedVersionWithoutV} of coredns binary is extracted and cached at ${binaryPath}"
  return 0
}

testPackageDownloadURLFallbackLogic() {
  local test="testPackageDownloadURLFallbackLogic"

  echo "$test: Start"

  resolve_packages_source_url
  if [ "$PACKAGE_DOWNLOAD_BASE_URL" != "packages.aks.azure.com" ]; then
    echo "PACKAGE_DOWNLOAD_BASE_URL was not set to packages.aks.azure.com"
    err "$test: failed to set PACKAGE_DOWNLOAD_BASE_URL to packages.aks.azure.com"
  fi

  # Block the IP on local vm to simulate cluster firewall blocking packages.aks.azure.com and retry test to see output
  echo "127.0.0.1     packages.aks.azure.com" | sudo tee /etc/hosts > /dev/null

  resolve_packages_source_url
    if [ "$PACKAGE_DOWNLOAD_BASE_URL" != "acs-mirror.azureedge.net" ]; then
    echo "PACKAGE_DOWNLOAD_BASE_URL was not set to acs-mirror.azureedge.net after failure to connect to packages.aks.azure.com"
    err "$test: failed to set PACKAGE_DOWNLOAD_BASE_URL to acs-mirror.azureedge.net"
  fi

  echo "$test: Finish"
}

checkLocaldnsScriptsAndConfigs() {
  local test="checkLocaldnsScriptsAndConfigs"
  local os_sku="${1}"

  declare -A localdnsfiles=(
    ["/opt/azure/containers/localdns/localdns.sh"]=755
    ["/opt/azure/containers/localdns/localdns-limits.sh"]=644
    ["/etc/systemd/system/localdns.service"]=644
    ["/etc/systemd/system/localdns.service.d/delegate.conf"]=644
    ["/opt/azure/containers/localdns/localdns-fallback.sh"]=755
    ["/etc/systemd/system/localdns-fallback.service"]=644
  )

  # OSGuard images are built by imagecustomizer from azlosguard.yml, which installs
  # units 0600 where packer_source.sh uses 0644. That has been azlosguard's
  # convention since the file was authored (#6784) and covers 26 of its 36 unit
  # entries, so it is recorded here rather than reconciled: systemd reads unit files
  # as root either way, which makes this a read-access difference only, and the
  # convention belongs to the OSGuard image owners, not to this test.
  #
  # Without this branch the assertion is wrong for every OSGuard build -- as it has
  # been for localdns.service since that entry was added.
  if [ "$os_sku" = "AzureLinuxOSGuard" ]; then
    localdnsfiles["/etc/systemd/system/localdns.service"]=600
    localdnsfiles["/etc/systemd/system/localdns-fallback.service"]=600
  fi

  # Flatcar is EOL (June 2026) — exporter files are not installed on Flatcar VHDs
  if [ "$os_sku" != "Flatcar" ]; then
    localdnsfiles["/opt/azure/containers/localdns/localdns_exporter.sh"]=755
    localdnsfiles["/etc/systemd/system/localdns-exporter.socket"]=644
    localdnsfiles["/etc/systemd/system/localdns-exporter@.service"]=644
  fi

  for file in "${!localdnsfiles[@]}"; do
    echo "$test: Checking existence of ${file}"
    if [ ! -f "${file}" ]; then
      echo "$test: Localdnsfile - ${file} not found"
      return 1
    fi

    echo "$test: Checking permissions of ${file}"
    permissions=$(stat -c "%a" "$file")
    if [ "$permissions" != "${localdnsfiles[$file]}" ]; then
      echo "$test: Localdnsfile $file has incorrect permission. Expected ${localdnsfiles[$file]}, got $permissions"
      return 1
    fi
  done

  echo "$test: All localdnsfiles exist with correct permissions"
  return 0
}

#------------------------ End of test code related to localdns ------------------------

testNodeProblemDetector() {
  local test="testNodeProblemDetector" os_sku="$1" os_version="$2" version package executable
  case "${os_sku}" in
    Ubuntu) ;;
    AzureLinux) [ "${os_version}" = 3.0 ] || return 0 ;;
    *) return 0 ;;
  esac
  for executable in /usr/bin/node-problem-detector /usr/bin/npd-log-counter /usr/bin/npd-health-checker /opt/bin/node-problem-detector-startup.sh; do
    [ -x "${executable}" ] || err "$test" "Missing executable ${executable}"
  done
  [ -f /etc/node-problem-detector.d/skip_vhd_npd ] || err "$test" "Missing NPD skip marker"
  [ -s /etc/node-problem-detector.d/custom-plugin-monitor/custom-kubelet-monitor.json ] || err "$test" "Missing NPD monitors"
  local npd_package
  for npd_package in node-problem-detector-kubernetes node-problem-detector-aks-config; do
    # Both packages are cached so npdBinary and npdConfig can roll back offline.
    if [ "${os_sku}" = Ubuntu ]; then
      version="$(dpkg-query -W -f='${Version}' "${npd_package}")" || err "$test" "Missing ${npd_package} package"
      package="/opt/node-problem-detector/downloads/${npd_package}_${version}_$(dpkg --print-architecture).deb"
    else
      version="$(rpm -q --qf '%{VERSION}-%{RELEASE}' "${npd_package}")" || err "$test" "Missing ${npd_package} package"
      package="/opt/node-problem-detector/downloads/${npd_package}-${version}.$(uname -m).rpm"
      grep -qsx "${npd_package}" /etc/tdnf/locks.d/node-problem-detector.conf || err "$test" "Missing tdnf lock for ${npd_package}"
    fi
    [ -f "${package}" ] || err "$test" "Missing NPD recovery package ${package}"
  done
  [ "$(systemctl is-enabled node-problem-detector.service)" = disabled ] || err "$test" "NPD must be disabled for capture"
}

testKMPP() {
  local test="testKMPP"
  local kmppVersion unit state
  echo "$test:Start"

  kmppVersion=$(getPackageExpectedVersion "kmpp-containers" "" "" "")
  # CVM resolves the Azure Linux 3.0 entries but install-dependencies.sh skips it.
  if [ "$kmppVersion" = "<SKIP>" ] || echo "$FEATURE_FLAGS" | grep -q "cvm"; then
    if command -v rpm >/dev/null 2>&1 && rpm -q kmpp-containers >/dev/null 2>&1; then
      err "$test" "kmpp-containers is installed but KMPP is not baked for this image (OS_SKU=$OS_SKU FEATURE_FLAGS=$FEATURE_FLAGS)"
    fi
    echo "$test: Skipping, KMPP is not baked for this image"
    return 0
  fi

  assertPackageVersion "$test" "kmpp-containers" "$kmppVersion" true
  [ -f /etc/kmpp/disableDefaultProvider ] || err "$test" "Missing /etc/kmpp/disableDefaultProvider"
  if grep -qi kmpp /etc/pki/tls/openssl.cnf; then
    err "$test" "/etc/pki/tls/openssl.cnf must not load the KMPP provider"
  fi
  for unit in dbus-com.microsoft.kmpp.service dbus-com.microsoft.kmppctrl.service; do
    state=$(systemctl is-enabled "$unit" 2>/dev/null)
    [ "$state" = "masked" ] || err "$test" "$unit must be masked on the VHD, got '$state'"
    if systemctl is-active --quiet "$unit"; then
      err "$test" "$unit must not be running on the VHD"
    fi
  done
  if grep -q DeviceAllow /usr/lib/systemd/system/dbus-com.microsoft.kmpp.service; then
    err "$test" "dbus-com.microsoft.kmpp.service is the TPM variant, expected the package default"
  fi
  if id -nG kmpp 2>/dev/null | tr ' ' '\n' | grep -qx tss; then
    err "$test" "kmpp user must not be in the tss group"
  fi
  if [ -e /var/opt/msft/ap/data/kmpp-private ]; then
    err "$test" "/var/opt/msft/ap/data/kmpp-private must not be baked into the VHD"
  fi
  grep -qsx kmpp-containers /etc/tdnf/locks.d/kmpp.conf || err "$test" "Missing tdnf lock for kmpp-containers"

  echo "$test:Finish"
}

testKneadSecurityPatchingAssets() {
  local test="testKneadSecurityPatchingAssets"
  local os_sku="$1"
  local file
  local permissions
  local -A expected_files=(
    ["/etc/systemd/system/snapshot-update.service"]=644
    ["/etc/systemd/system/snapshot-update.timer"]=644
    ["/opt/azure/containers/security-update.sh"]=544
    ["/opt/azure/containers/npd-update.sh"]=544
    ["/opt/azure/containers/localdns-livepatch-handler.sh"]=544
    ["/opt/azure/containers/ubuntu-snapshot-update.sh"]=544
  )

  if [ "$os_sku" != "Ubuntu" ]; then
    return 0
  fi

  for file in "${!expected_files[@]}"; do
    if [ ! -f "$file" ]; then
      err "$test" "Expected file not found: $file"
    fi
    permissions=$(stat -c "%a" "$file")
    if [ "$permissions" != "${expected_files[$file]}" ]; then
      err "$test" "Incorrect permissions for $file. Expected ${expected_files[$file]}, got $permissions"
    fi
  done

  if ! grep -Fxq 'ExecStart=/opt/azure/containers/ubuntu-snapshot-update.sh' /etc/systemd/system/snapshot-update.service; then
    err "$test" "snapshot-update.service does not execute the generic reconciler"
  fi
}

# Basic sanity check for Inspektor Gadget artifacts baked into the image.
testInspektorGadgetAssets() {
  local test="testInspektorGadgetAssets"
  echo "$test:Start"

  local skip_file="/etc/ig.d/skip_vhd_ig"
  local import_script="/usr/share/inspektor-gadget/import_gadgets.sh"
  local remove_script="/usr/share/inspektor-gadget/remove_gadgets.sh"
  local service_name="ig-import-gadgets.service"
  local unit_file="/usr/lib/systemd/system/${service_name}"
  local tracking_file="/var/lib/ig/imported-gadgets.txt"

  # Flatcar, OSGuard, and CBLMariner (Mariner 2.0) do not include IG files in VHD.
  # Azure Linux 3 Kata does.
  if [ "$OS_SKU" = "Flatcar" ] || [ "$OS_SKU" = "AzureContainerLinux" ] || [ "$OS_SKU" = "AzureLinuxOSGuard" ] || [ "$OS_SKU" = "CBLMariner" ]; then
    echo "$test: Verifying $OS_SKU has no IG files in VHD"

    # Verify that IG files do NOT exist for Flatcar/OSGuard/CBLMariner
    if [ -f "$skip_file" ]; then
      err $test "Skip file should not exist for $OS_SKU but found at $skip_file"
    fi

    if [ -f "$import_script" ]; then
      err $test "Import script should not exist for $OS_SKU but found at $import_script"
    fi

    if [ -f "$remove_script" ]; then
      err $test "Remove script should not exist for $OS_SKU but found at $remove_script"
    fi

    if [ -f "$unit_file" ]; then
      err $test "Unit file should not exist for $OS_SKU but found at $unit_file"
    fi

    echo "$test:Finish"
    return 0
  fi

  if [ ! -f "$skip_file" ]; then
    err $test "Skip sentinel missing at $skip_file"
  fi

  if [ ! -x "$import_script" ]; then
    err $test "Import script missing or not executable at $import_script"
  fi

  if [ ! -x "$remove_script" ]; then
    err $test "Remove script missing or not executable at $remove_script"
  fi

  if [ ! -f "$unit_file" ]; then
    err $test "Unit file missing at $unit_file"
  fi

  # Verify gadgets were imported during VHD build (tracking file should exist and have content)
  if [ ! -f "$tracking_file" ]; then
    err $test "Tracking file missing at $tracking_file - gadget import may have failed"
  elif [ ! -s "$tracking_file" ]; then
    err $test "Tracking file is empty at $tracking_file - no gadgets were imported"
  fi

  local image_list
  if ! image_list=$(ig image list 2>&1); then
    err $test "ig image list failed: $image_list"
  else
    echo "$test: ig image list"
    printf '%s\n' "$image_list"
  fi

  # Verify ig / ig-gadgets compatibility by upstream IG version.
  # Distro/package revisions can differ as long as both packages share the same
  # X.Y.Z release (for example, ig 0.51.0-4.azl3 with ig-gadgets 0.51.0-1.azl3).
  # Query the full package version and normalize it here so the test covers the
  # supported revision skew explicitly instead of relying on package-manager
  # formatting details.
  local ig_ver ig_gadgets_ver
  if [ "$OS_SKU" = "AzureLinux" ]; then
    ig_ver=$(rpm -q --queryformat '%{VERSION}-%{RELEASE}' ig 2>/dev/null || echo "")
    ig_gadgets_ver=$(rpm -q --queryformat '%{VERSION}-%{RELEASE}' ig-gadgets 2>/dev/null || echo "")
  else
    ig_ver=$(dpkg-query -W -f '${Version}' ig 2>/dev/null || echo "")
    ig_gadgets_ver=$(dpkg-query -W -f '${Version}' ig-gadgets 2>/dev/null || echo "")
  fi

  if [ -z "$ig_ver" ] || [ -z "$ig_gadgets_ver" ]; then
    err $test "Could not query package versions: ig='${ig_ver}' ig-gadgets='${ig_gadgets_ver}'"
  elif ! igPackageVersionsShareUpstreamVersion "$ig_ver" "$ig_gadgets_ver"; then
    err $test "ig and ig-gadgets must share upstream version but found ig=${ig_ver} ig-gadgets=${ig_gadgets_ver}"
  else
    echo "$test: ig/ig-gadgets upstream version compatibility satisfied (ig=${ig_ver} ig-gadgets=${ig_gadgets_ver})"
  fi

  echo "$test:Finish"
}

# Check that no files have a numeric UID or GID, which would indicate a file ownership issue.
testFileOwnership() {
  local test="testFileOwnership"
  echo "$test: Start"

  # Find files with numeric UIDs or GIDs.
  local files_with_numeric_ownership=$(find /usr -xdev \( -nouser -o -nogroup \) -exec stat --format '%u %g %n' {} \;)

  if [ -n "$files_with_numeric_ownership" ]; then
    err "$test: File ownership test failed. Files with numeric ownership found:"
    err "$files_with_numeric_ownership"
    return 1
  fi

  echo "$test: No files with numeric ownership found."
  echo "$test: Finish"
  return 0
}

testDiskQueueServiceIsActive() {
  local test="testDiskQueueServiceIsActive"
  echo "$test: Start"

  if systemctl is-active --quiet disk_queue.service; then
    echo $test "disk_queue.service is active, as expected"
  else
    err $test "disk_queue.service is not active, status: $(systemctl show -p SubState --value disk_queue.service)"
  fi

  echo "$test:Finish"
}

testCNIPluginsInstalled() {
  local test="testCNIPluginsInstalled"
  echo "$test: Start"

  local downloadLocation=$1
  local packageVersion=$2
  local cni_extracted_dir="${downloadLocation}/cni-plugins-linux-${CPU_ARCH}-v${packageVersion}"

  # Check that the extracted directory exists
  echo "$test: Checking for existence of extracted CNI plugins directory: $cni_extracted_dir"
  if [ ! -d "$cni_extracted_dir" ]; then
    err "$test: CNI plugins directory $cni_extracted_dir not found"
    return 1
  fi
  echo "$test: CNI plugins directory $cni_extracted_dir found"

  # Verify that the directory contains the expected CNI plugin binaries
  local required_plugins=("bridge" "host-local" "loopback")
  for plugin in "${required_plugins[@]}"; do
    local plugin_path="$cni_extracted_dir/$plugin"
    echo "$test: Checking for CNI plugin binary $plugin at $plugin_path"
    if [ ! -f "$plugin_path" ]; then
      err "$test: CNI plugin binary $plugin not found at $plugin_path"
      return 1
    fi
    echo "$test: CNI plugin binary $plugin found"
  done

  echo "$test: All required CNI plugin binaries are present in cached directory."
  echo "$test: Finish"
  return 0
}


testContainerNetworkingPluginsInstalled() {
  local test="testContainerNetworkingPluginsInstalled"
  echo "$test: Start"

  local cni_bin_dir="/opt/cni/bin"
  #there are several other plugins but these are used by kubenet and containerd so focus on them.
  local required_plugins=("bridge" "host-local" "loopback")

  for plugin in "${required_plugins[@]}"; do
    local plugin_path="$cni_bin_dir/$plugin"
    echo "$test: Checking for existence of CNI plugin $plugin at $plugin_path"
    if [ ! -f "$plugin_path" ]; then
      err "$test: CNI plugin $plugin not found at $plugin_path"
      return 1
    fi
    echo "$test: CNI plugin $plugin found at $plugin_path"
  done

  echo "$test: All required CNI plugins are installed."
  echo "$test: Finish"
  return 0
}

testNetworkdRecoveryArtifacts() {
  local test="testNetworkdRecoveryArtifacts"
  if [ "$OS_SKU" != "AzureLinux" ] || [ "$OS_VERSION" != "3.0" ]; then
    return 0
  fi

  local path
  for path in /etc/systemd/system/aks-networkd-recovery.service /etc/systemd/system/aks-networkd-recovery.timer; do
    if [ "$(stat -c '%a' "$path" 2>/dev/null)" != "644" ]; then
      err "$test" "$path must exist with mode 0644"
    fi
  done
  if [ "$(stat -c '%a' /opt/azure/containers/aks-networkd-recovery.sh 2>/dev/null)" != "755" ]; then
    err "$test" "networkd recovery script must exist with mode 0755"
  fi
  if ! systemctl is-enabled --quiet aks-networkd-recovery.timer; then
    err "$test" "networkd recovery timer must be enabled"
  fi
  if ! grep -Fxq 'OnCalendar=*:0/5' /etc/systemd/system/aks-networkd-recovery.timer; then
    err "$test" "networkd recovery timer must check every five minutes"
  fi
  if ! grep -Fxq 'ConditionPathExists=/opt/azure/containers/provision.complete' /etc/systemd/system/aks-networkd-recovery.service; then
    err "$test" "networkd recovery must wait for node provisioning to finish"
  fi
}

# ACL Kata nodes get the Kata binaries from the base image and the guest image through the aks-sysext.
testACLKataPayload() {
  local test="testACLKataPayload" config key file
  if [ "$OS_SKU" != "AzureContainerLinux" ]; then
    return 0
  fi
  case "${FEATURE_FLAGS}" in *kata*) ;; *) return 0 ;; esac
  echo "$test: Start"
  # The hypervisor, kernel, guest image and virtiofs daemon named by the Kata configs of the containerd runtime handlers must exist.
  for config in /usr/share/defaults/kata-containers/configuration.toml /usr/share/defaults/kata-containers/configuration-clh-azure-runtime-rs-v2.toml; do
    if [ ! -f "$config" ]; then
      err "$test" "Missing Kata config $config"
      continue
    fi
    for key in path kernel image virtio_fs_daemon; do
      file=$(sed -n "s/^${key} = \"\(.*\)\"$/\1/p" "$config")
      if [ -z "$file" ] || [ ! -s "$file" ]; then
        err "$test" "$config: $key '$file' does not exist"
      fi
    done
  done
  # The kata handler finds its shim through PATH, the kata-v2 handler through an explicit runtime_path.
  if ! command -v containerd-shim-kata-v2 >/dev/null; then
    err "$test" "containerd-shim-kata-v2 is not in PATH"
  fi
  if [ ! -x /usr/local/bin/containerd-shim-kata-v2-rs ]; then
    err "$test" "/usr/local/bin/containerd-shim-kata-v2-rs is not executable"
  fi
  echo "$test: Finish"
}

testMarinerLivePatchingArtifacts() {
  local test="testMarinerLivePatchingArtifacts"
  local update_script="/opt/azure/containers/mariner-package-update.sh"
  local security_script="/opt/azure/containers/security-update.sh"
  local npd_script="/opt/azure/containers/npd-update.sh"
  local localdns_handler="/opt/azure/containers/localdns-livepatch-handler.sh"
  local service="/etc/systemd/system/snapshot-update.service"
  local timer="/etc/systemd/system/snapshot-update.timer"

  echo "$test: Start"
  if [ "$OS_SKU" != "CBLMariner" ] && [ "$OS_SKU" != "AzureLinux" ]; then
    echo "$test: Skipping for non-Mariner/AzureLinux image"
    return 0
  fi

  if [ "$(stat -c '%a' "$update_script" 2>/dev/null)" != "544" ]; then
    err $test "$update_script must exist with mode 0544"
  fi
  if [ "$(stat -c '%a' "$security_script" 2>/dev/null)" != "544" ]; then
    err $test "$security_script must exist with mode 0544"
  fi
  if [ "$(stat -c '%a' "$npd_script" 2>/dev/null)" != "544" ]; then
    err $test "$npd_script must exist with mode 0544"
  fi
  # Both reconcilers source the localDNS handler unconditionally, so a missing file breaks every component.
  if [ "$(stat -c '%a' "$localdns_handler" 2>/dev/null)" != "544" ]; then
    err $test "$localdns_handler must exist with mode 0544"
  fi
  if [ "$(stat -c '%a' "$service" 2>/dev/null)" != "644" ]; then
    err $test "$service must exist with mode 0644"
  fi
  if [ "$(stat -c '%a' "$timer" 2>/dev/null)" != "644" ]; then
    err $test "$timer must exist with mode 0644"
  fi
  if [ "$(grep -E '^ExecStart=' "$service" 2>/dev/null)" != "ExecStart=/opt/azure/containers/mariner-package-update.sh" ]; then
    err $test "$service must execute the Mariner package update script"
  fi
  echo "$test: Finish"
}

# As we call these tests, we need to bear in mind how the test results are processed by the
# the caller in run-tests.sh. That code uses az vm run-command invoke to run this script
# on a VM. It then looks at stderr to see if any errors were reported. Notably it doesn't
# look the exit code of this script -- in fact, it can't due to a limitation in the
# run-command invoke command. So we need to be careful to report errors to stderr
#
# We should also avoid early exit from the test run -- like if a command fails with
# an exit rather than a return -- because that prevents other tests from running.
# To repro the test results on the exact VM, we can set VHD_DEBUG="True" in the azure pipeline env variables.
# This will keep the VM alive after the tests are run and we can SSH/Bastion into the VM to run the test manually.
# Therefore, for example, you can run "sudo bash /var/lib/waagent/run-command/download/0/script.sh" to run the tests manually.
checkPerformanceData
testBccTools $OS_SKU $OS_VERSION
testVHDBuildLogsExist
testAzureLinuxNvidiaGPUDriverReleaseNotes
testCriticalTools
testPackagesInstalled
testLshwInstalled
testFuseInstalled
if [ "$OS_SKU" = "Ubuntu" ]; then
  testBlobfuse2 "$(getPackageExpectedVersion "blobfuse2")"
  if [ "$OS_VERSION" = "20.04" ]; then
    testBlobfuse "$(getPackageExpectedVersion "blobfuse")"
  fi
fi
# WALinuxAgent is installed by "aks-node-controller generalize" (not via components.json),
# so test it separately. Skip on Flatcar, ACL, and AzureLinuxOSGuard which use OS-packaged version.
if [ "$OS_SKU" != "Flatcar" ] && [ "$OS_SKU" != "AzureContainerLinux" ] && [ "$OS_SKU" != "AzureLinuxOSGuard" ]; then
  testWALinuxAgentInstalled
fi
testImagesPulled "$(cat $COMPONENTS_FILEPATH)"
testImagesCompleted
testPodSandboxImagePinned
testChrony $OS_SKU
testChronyNtpFallback /run/aks-time-sync/sources.conf
testAuditDNotPresent
testContainerdServiceTypeNotify
testFips $OS_VERSION $ENABLE_FIPS
testLSMBPF $OS_SKU $OS_VERSION
testCloudInit $OS_SKU
testAppArmorInstalled $OS_SKU $OS_VERSION
# Commenting out testImagesRetagged because at present it fails, but writes errors to stdout
# which means the test failures haven't been caught. It also calles exit 1 on a failure,
# which means the rest of the tests aren't being run.
# Tracked internally (Node Lifecycle backlog item #24246232)
# testImagesRetagged $CONTAINER_RUNTIME
testCustomCAScriptExecutable
testCustomCATimerNotStarted
testCustomCATrustNodeCAWatcherRetagged
testLoginDefs
testUserAdd
testNetworkSettings
testMGLRUDisabled
testCronPermissions "$IMG_SKU" "$OS_SKU"
testCoreDumpSettings
testNfsServerService
testPamDSettings $OS_SKU $OS_VERSION
testPam $OS_SKU $OS_VERSION
testUmaskSettings
testContainerImagePrefetchScript
testMarinerLivePatchingArtifacts
testNetworkdRecoveryArtifacts
testACLKataPayload
testNodeExporter $OS_SKU
testNodeProblemDetector $OS_SKU $OS_VERSION
testKMPP
testAKSNodeControllerBinary
testAKSNodeControllerVersion
testAKSNodeControllerService
testLtsKernel $OS_VERSION $OS_SKU $ENABLE_FIPS
testAzureLinuxArm64DualKernel "$OS_VERSION" "$OS_SKU" "$ENABLE_FIPS"
testUbuntuArm64DualKernel "$OS_VERSION" "$OS_SKU" "$ENABLE_FIPS"
testAutologinDisabled $OS_SKU
testCorednsBinaryExtractedAndCached $OS_VERSION
checkLocaldnsScriptsAndConfigs $OS_SKU
testKneadSecurityPatchingAssets $OS_SKU
testInspektorGadgetAssets
testPackageDownloadURLFallbackLogic
testFileOwnership $OS_SKU
testDiskQueueServiceIsActive
testVulnerableKernelModulesDisabled $OS_SKU $OS_VERSION
testArtifactStreamingPackagesCleanedUp
