#!/bin/bash

removeContainerd() {
    local packageName="${1:-containerd}"
    retrycmd_if_failure 10 5 60 dnf remove -y "$packageName"
}

installDeps() {
    # The nftables package turns on a service by default that tries to load config files,
    # but the stock config files in the package have no uncommented lines and make the service
    # fail to start. Masking it as it's not used, and the stop action of "flush tables" can
    # result in rules getting cleared unexpectedly. Azure Linux 3 fixes this, so we only need
    # this in 2.0.
    if [ "$OS_VERSION" = "2.0" ]; then
      systemctl --now mask nftables.service || exit $ERR_SYSTEMCTL_MASK_FAIL
    fi

    # Install the package repo for the specific OS version.
    # AzureLinux 3.0 uses the azurelinux-repos-cloud-native repo
    # Other OS, e.g., Mariner 2.0 uses the mariner-repos-cloud-native repo
    if [ "$OS_VERSION" = "3.0" ]; then
      echo "Installing azurelinux-repos-cloud-native"
      dnf_install 30 1 600 azurelinux-repos-cloud-native
      dnf_install 30 1 600 azurelinux-repos-cloud-native-preview
    elif [ "$OS_VERSION" = "4.0" ]; then
      echo "Using Azure Linux 4 production repositories with scoped AKS package exceptions"
      dnf_install 30 1 600 azurelinux-repos azurelinux-release-identity-cloud || exit "$ERR_APT_INSTALL_TIMEOUT"
      # The import fails at once if another process holds the rpm database lock, which can happen right after boot.
      retrycmd_if_failure 60 2 60 rpm --import https://packages.microsoft.com/keys/microsoft.asc \
        https://packages.microsoft.com/keys/microsoft-2025.asc || exit "$ERR_APT_INSTALL_TIMEOUT"
      cat > /etc/yum.repos.d/aks-azl4-compat.repo <<'EOF'
[aks-azl3-compat]
name=AKS package exceptions from Azure Linux 3
baseurl=https://packages.microsoft.com/azurelinux/3.0/prod/cloud-native/$basearch
enabled=1
gpgcheck=1
gpgkey=https://packages.microsoft.com/keys/microsoft.asc https://packages.microsoft.com/keys/microsoft-2025.asc
includepkgs=azure-acr-credential-provider,ig,ig-gadgets,node-exporter-kubernetes,containerd-overlaybd,containerd-accelerated-container-image
skip_if_unavailable=False

[aks-blobfuse2-preview]
name=AKS BlobFuse2 validation exception
baseurl=https://packages.microsoft.com/azurelinux/4.0/beta/microsoft/$basearch
enabled=1
gpgcheck=1
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-azurelinux-4.0-$basearch
includepkgs=blobfuse2-preview
skip_if_unavailable=False
EOF
    else
      echo "Installing mariner-repos-cloud-native"
      dnf_install 30 1 600 mariner-repos-cloud-native
    fi

    dnf_makecache || exit $ERR_APT_UPDATE_TIMEOUT
    dnf_update || exit $ERR_APT_DIST_UPGRADE_TIMEOUT
    local packages="ca-certificates cifs-utils conntrack-tools cracklib ethtool fuse inotify-tools iproute ipset jq logrotate lsof nmap-ncat nfs-utils pam pigz psmisc rsyslog socat sysstat tcpdump traceroute util-linux xz zip nftables iscsi-initiator-utils device-mapper-multipath"
    if [ "$OS_VERSION" = "4.0" ]; then
      packages+=" iptables-nft iotop-c dnf5-plugins dnf5-plugin-automatic blobfuse2-preview-2.5.5~preview.1-1"
    else
      packages+=" check-restart cloud-init-azure-kvp dnf-automatic ebtables iotop iptables blobfuse2"
    fi
    for dnf_package in $packages; do
      if ! dnf_install 30 1 600 $dnf_package; then
        exit $ERR_APT_INSTALL_TIMEOUT
      fi
    done

    # install 2.0 specific packages
    # the blobfuse package is not available in AzureLinux 3.0
    if [ "$OS_VERSION" = "2.0" ]; then
      for dnf_package in apparmor-parser libapparmor blobfuse; do
        if ! dnf_install 30 1 600 $dnf_package; then
          exit $ERR_APT_INSTALL_TIMEOUT
        fi
      done
    fi

    # install apparmor related packages in AzureLinux 3.0
    # apparmor-utils is not installed in VHD as it brings auditd dependency
    # Only core AppArmor functionality (apparmor-parser, libapparmor) is included
    # Skip installation on CVM builds as they use different kernel configurations
    if [ "$OS_VERSION" = "3.0" ]; then
      # Check if this is a CVM build by inspecting FEATURE_FLAGS
      if echo "$FEATURE_FLAGS" | grep -q "cvm"; then
        echo "Skipping AppArmor installation on CVM build (FEATURE_FLAGS: $FEATURE_FLAGS)"
      else
        echo "Installing AppArmor packages for Azure Linux 3.0"
        for dnf_package in apparmor-parser libapparmor; do
          if ! dnf_install 30 1 600 $dnf_package; then
            exit $ERR_APT_INSTALL_TIMEOUT
          fi
        done
        systemctl enable apparmor.service
      fi
    fi
}

installKataDeps() {
    if [ "$OS_VERSION" != "1.0" ]; then
      if ! dnf_install 30 1 600 kata-packages-host; then
        exit $ERR_APT_INSTALL_TIMEOUT
      fi
    fi
}

installCriCtlPackage() {
  local version="${1:-}"
  local fullPackageVersion
  local packageName
  if [ -z "$version" ]; then
    echo "Error: No version specified for kubernetes-cri-tools package but it is required. Exiting with error."
    exit 1
  fi
  fullPackageVersion=$(getLatestRPMPackageVersion "kubernetes-cri-tools" "${version}") || fullPackageVersion=""
  if [ -z "${fullPackageVersion}" ]; then
    echo "Failed to find valid kubernetes-cri-tools version for ${version}"
    exit 1
  fi
  logResolvedPackageVersion "kubernetes-cri-tools" "${version}" "${fullPackageVersion}"
  packageName="kubernetes-cri-tools-${fullPackageVersion}"
  echo "Installing ${packageName} with dnf"
  dnf_install 30 1 600 "${packageName}" || exit 1
}

downloadGridDrivers() {
    # Converged GPU sizes (NVads_A10_v5, NCads_A10_v4) require NVIDIA GRID (vGPU guest)
    # drivers instead of CUDA drivers.
    GRID_PACKAGE=$(dnf repoquery -y --available "nvidia-vgpu-guest-driver*" | \
        grep -E "nvidia-vgpu-guest-driver-[0-9]+.*_${KERNEL_VERSION}" | sort -V | tail -n 1)

    if [ -z "$GRID_PACKAGE" ]; then
        echo "No nvidia-vgpu-guest-driver package found for kernel ${KERNEL_VERSION} (vm_sku=${VM_SKU})"
        exit $ERR_MISSING_CUDA_PACKAGE
    fi

    echo "Installing: ${GRID_PACKAGE}"
    dnf_install 30 1 600 ${GRID_PACKAGE} || exit $ERR_APT_INSTALL_TIMEOUT
}

getLatestAzureLinuxNvidiaDriverPackageForKernel() {
    local package_query=$1
    local package_regex=$2
    local kernel_version=$3

    dnf repoquery -y --available "${package_query}" 2>/dev/null | \
        grep -E "${package_regex}" | grep -F "_${kernel_version}." | sort -V | tail -n 1 || true
}

getAzureLinuxNvidiaDriverVersionFromPackage() {
    local package=$1
    local package_prefix=$2
    local version_with_epoch

    version_with_epoch=${package#"${package_prefix}"}
    version_with_epoch=${version_with_epoch#hwe-}
    version_with_epoch=${version_with_epoch%%-*}
    echo "${version_with_epoch#*:}"
}

getAzureLinuxNvidiaDriverReleaseNotes() {
    local kernel_version
    kernel_version=$(uname -r | sed 's/-/./g')

    local cuda_open_package
    local cuda_package
    local grid_package
    cuda_open_package=$(getLatestAzureLinuxNvidiaDriverPackageForKernel "cuda-open*" "^cuda-open(-hwe)?-[0-9]" "${kernel_version}")
    cuda_package=$(getLatestAzureLinuxNvidiaDriverPackageForKernel "cuda" "^cuda-[0-9]" "${kernel_version}")
    grid_package=$(getLatestAzureLinuxNvidiaDriverPackageForKernel "nvidia-vgpu-guest-driver*" "^nvidia-vgpu-guest-driver-[0-9]" "${kernel_version}")

    if [ -z "${cuda_open_package}" ] && [ -z "${cuda_package}" ] && [ -z "${grid_package}" ]; then
        return 0
    fi

    echo "NVIDIA GPU driver versions available at VHD build time for supported Azure Linux GPU VM sizes:"
    if [ -n "${cuda_open_package}" ]; then
        echo "  - nvidia-cuda-open-driver version $(getAzureLinuxNvidiaDriverVersionFromPackage "${cuda_open_package}" "cuda-open-")"
    fi
    if [ -n "${cuda_package}" ]; then
        echo "  - nvidia-cuda-driver version $(getAzureLinuxNvidiaDriverVersionFromPackage "${cuda_package}" "cuda-")"
    fi
    if [ -n "${grid_package}" ]; then
        echo "  - nvidia-grid-driver version $(getAzureLinuxNvidiaDriverVersionFromPackage "${grid_package}" "nvidia-vgpu-guest-driver-")"
    fi
    echo "  Note: build-time snapshot only; Azure Linux GPU nodes install the latest kernel-compatible RPM available at node provisioning time, so the installed version is not pinned to this VHD."
}

downloadGPUDrivers() {
  local nvidia_repo="${AZURELINUX_NVIDIA_REPO_FILEPATH:-/etc/yum.repos.d/azurelinux-nvidia.repo}"
  if [ "$OS_VERSION" = "3.0" ] && [ "$(getCPUArch)" = "arm64" ] && [ -f "$nvidia_repo" ] &&
    grep -Eq '^baseurl=https://packages[.]microsoft[.]com/azurelinux/3[.]0/prod/nvidia/x86_64/?$' "$nvidia_repo"; then
    sed -i -E "s|^(baseurl=https://packages[.]microsoft[.]com/azurelinux/3[.]0/prod/nvidia/)x86_64/?$|\1\$basearch/|" "$nvidia_repo" || exit $ERR_NVIDIA_DRIVER_INSTALL
    dnf_makecache || exit $ERR_APT_UPDATE_TIMEOUT
  fi

    # Mariner CUDA rpm name comes in the following format:
    # 1. NVIDIA proprietary driver:
    # cuda-%{nvidia gpu driver version}_%{kernel source version}.%{kernel release version}.{mariner rpm postfix}
    # 2. NVIDIA OpenRM driver:
    # cuda-open[-hwe]-%{nvidia gpu driver version}_%{kernel source version}.%{kernel release version}.{mariner rpm postfix}
    # 3. NVIDIA GRID (vGPU guest) driver for converged GPU sizes:
    # nvidia-vgpu-guest-driver-%{version}_%{kernel version}.{mariner rpm postfix}
    # NVIDIA_GPU_DRIVER_TYPE is set by AgentBaker based on the GPU SKU maps in
    # gpu_components.go. Converged sizes get "grid"; RTX PRO 6000 BSE v6 gets
    # "grid-v20" (Ubuntu-only, rejected below); modern CUDA SKUs get "cuda-lts" and legacy
    # NCv1 gets "cuda". Only grid vs non-grid matters here, so both take the CUDA path below.
    # Legacy GPUs (T4, V100) require proprietary CUDA drivers; A100+ use NVIDIA open drivers.
    local running_kernel
    running_kernel=$(uname -r)
    KERNEL_VERSION=$(echo "$running_kernel" | sed 's/-/./g')
    VM_SKU=$(get_compute_sku)

    # Converged GPU sizes use GRID drivers instead of CUDA drivers
    if [ "$NVIDIA_GPU_DRIVER_TYPE" = "grid" ]; then
        echo "VM SKU ${VM_SKU} uses NVIDIA GRID driver (converged)"
        downloadGridDrivers
        return
    fi

    # GRID v20 (595.x) ships only as the aks-gpu-grid-v20 container image, which is
    # consumed on the Ubuntu provisioning path. There is no nvidia-vgpu-guest-driver
    # v20 RPM for Mariner/AzureLinux, so fail fast with a clear error rather than
    # silently falling through and installing a CUDA driver on an RTX PRO 6000 BSE v6
    # (vGPU) node.
    if [ "$NVIDIA_GPU_DRIVER_TYPE" = "grid-v20" ]; then
        echo "NVIDIA GRID v20 driver (NVIDIA_GPU_DRIVER_TYPE=grid-v20) is only supported on Ubuntu, not Mariner/AzureLinux (vm_sku=${VM_SKU})"
        exit $ERR_NVIDIA_DRIVER_INSTALL
    fi

    local driver_ret
    should_use_nvidia_open_drivers
    driver_ret=$?
    if [ "$driver_ret" -eq 2 ]; then
        echo "Failed to determine GPU driver type"
        exit $ERR_MISSING_CUDA_PACKAGE
    elif [ "$driver_ret" -eq 0 ]; then
        echo "VM SKU ${VM_SKU} uses NVIDIA OpenRM driver (cuda-open)"
        local kernel_package cuda_open_package
        kernel_package=$(rpm -qf --queryformat '%{NAME}' "/boot/vmlinuz-${running_kernel}" 2>/dev/null || true)
        case "$kernel_package" in
            kernel) cuda_open_package="cuda-open" ;;
            kernel-hwe) cuda_open_package="cuda-open-hwe" ;;
            *) echo "Unsupported running kernel package: ${kernel_package:-unknown}"; exit $ERR_MISSING_CUDA_PACKAGE ;;
        esac
        CUDA_PACKAGE=$(getLatestAzureLinuxNvidiaDriverPackageForKernel "$cuda_open_package" "^${cuda_open_package}-[0-9]" "$KERNEL_VERSION")
    else
        echo "VM SKU ${VM_SKU} uses NVIDIA proprietary driver (cuda)"
      CUDA_PACKAGE=$(getLatestAzureLinuxNvidiaDriverPackageForKernel "cuda" "^cuda-[0-9]" "$KERNEL_VERSION")
    fi

    if [ -z "$CUDA_PACKAGE" ]; then
        echo "No CUDA package found for kernel ${KERNEL_VERSION} (vm_sku=${VM_SKU})"
        exit $ERR_MISSING_CUDA_PACKAGE
    fi

    local nvidia_packages=("${CUDA_PACKAGE}")
    local imex_package=""
    if [ "$OS_VERSION" = "3.0" ] && [ "$(getCPUArch)" = "arm64" ]; then
        case "${VM_SKU,,}" in
            *gb200*|*gb300*)
                local driver_version
                driver_version=$(getAzureLinuxNvidiaDriverVersionFromPackage "$CUDA_PACKAGE" "cuda-open-")
                if [ -z "$driver_version" ]; then
                    echo "Failed to determine NVIDIA driver version for IMEX"
                    exit $ERR_NVIDIA_DRIVER_INSTALL
                fi

                imex_package="nvidia-imex-${driver_version}"
                local config_path="${NVIDIA_IMEX_MODPROBE_CONFIG_PATH:-/etc/modprobe.d/nvidia-imex.conf}"
                mkdir -p "$(dirname "$config_path")" || exit $ERR_NVIDIA_DRIVER_INSTALL
                printf '%s\n' 'options nvidia NVreg_CreateImexChannel0=1' > "$config_path" || exit $ERR_NVIDIA_DRIVER_INSTALL
                updateDnfWithNvidiaPkg
                nvidia_packages+=("$imex_package")
                ;;
        esac
    fi

    echo "Installing: ${nvidia_packages[*]}"
    if ! dnf_install 30 1 600 "${nvidia_packages[@]}"; then
        [ -z "$imex_package" ] || removeNvidiaRepos
        exit $ERR_APT_INSTALL_TIMEOUT
    fi

    if [ -n "$imex_package" ]; then
        removeNvidiaRepos
        systemctl_disable 20 5 25 nvidia-imex || exit $ERR_GPU_DRIVERS_START_FAIL
    fi
}

createNvidiaSymlinkToAllDeviceNodes() {
    NVIDIA_DEV_CHAR="/lib/udev/rules.d/71-nvidia-dev-char.rules"
    touch "${NVIDIA_DEV_CHAR}"
    cat << EOF > "${NVIDIA_DEV_CHAR}"
# This will create /dev/char symlinks to all device nodes
ACTION=="add", DEVPATH=="/bus/pci/drivers/nvidia", RUN+="/usr/bin/nvidia-ctk system create-dev-char-symlinks --create-all"
EOF

    /usr/bin/nvidia-ctk system create-dev-char-symlinks --create-all
}

installNvidiaFabricManager() {
    # Check the NVIDIA driver version installed and install nvidia-fabric-manager
    # cuda-open is used for A100+, H100, H200, GB200, etc; cuda is used for T4, V100
    if rpm -qa cuda-open | grep -q .; then
        # cuda-open package format: cuda-open-{version}-{release}_{kernel}
        NVIDIA_DRIVER_VERSION=$(rpm -qa cuda-open | head -1 | cut -d - -f 3)
    else
        # cuda package format: cuda-{version}-{release}_{kernel}
        NVIDIA_DRIVER_VERSION=$(rpm -qa cuda | head -1 | cut -d - -f 2)
    fi
    for nvidia_package in nvidia-fabric-manager-${NVIDIA_DRIVER_VERSION} nvidia-fabric-manager-devel-${NVIDIA_DRIVER_VERSION}; do
      if ! dnf_install 30 1 600 $nvidia_package; then
        exit $ERR_APT_INSTALL_TIMEOUT
      fi
    done
}

installNvidiaContainerToolkit() {
    MARINER_NVIDIA_CONTAINER_TOOLKIT_VERSION=$(jq -r '.Packages[] | select(.name == "nvidia-container-toolkit") | .downloadURIs.azurelinux.current.versionsV2[0].latestVersion' $COMPONENTS_FILEPATH)

    # Check if the version is empty and set the default if needed
    if [ -z "$MARINER_NVIDIA_CONTAINER_TOOLKIT_VERSION" ]; then
      # Expected for older VHD with new CSE
      echo "nvidia-container-toolkit not found in components.json"
      MARINER_NVIDIA_CONTAINER_TOOLKIT_VERSION="1.16.2"
    fi

    # The following packages need to be installed in this sequence because:
    # - libnvidia-container packages are required by nvidia-container-toolkit
    # - nvidia-container-toolkit-base provides nvidia-ctk that is used to generate the nvidia container runtime config
    #   during the posttrans phase of nvidia-container-toolkit package installation
    for nvidia_package in libnvidia-container1-${MARINER_NVIDIA_CONTAINER_TOOLKIT_VERSION} libnvidia-container-tools-${MARINER_NVIDIA_CONTAINER_TOOLKIT_VERSION} nvidia-container-toolkit-base-${MARINER_NVIDIA_CONTAINER_TOOLKIT_VERSION} nvidia-container-toolkit-${MARINER_NVIDIA_CONTAINER_TOOLKIT_VERSION}; do
      if ! dnf_install 30 1 600 $nvidia_package; then
        exit $ERR_APT_INSTALL_TIMEOUT
      fi
    done

}

installCredentialProviderFromPkg() {
    k8sVersion="${1:-}"
    os=${AZURELINUX_OS_NAME}
    if [ -z "$OS_VERSION" ]; then
        os=${OS}
        os_version="current"
    else
        os_version="${OS_VERSION}"
    fi
   	PACKAGE_VERSION=""
    getLatestPkgVersionFromK8sVersion "$k8sVersion" "azure-acr-credential-provider-pmc" "$os" "$os_version" "${OS_VARIANT}"
    packageVersion=$(echo $PACKAGE_VERSION | cut -d "-" -f 1)
	echo "installing azure-acr-credential-provider package version: $packageVersion"
    mkdir -p "${CREDENTIAL_PROVIDER_BIN_DIR}"
    chown -R root:root "${CREDENTIAL_PROVIDER_BIN_DIR}"
    installRPMPackageFromFile "azure-acr-credential-provider" "${packageVersion}" "${CREDENTIAL_PROVIDER_BIN_DIR}/acr-credential-provider" || exit "$ERR_CREDENTIAL_PROVIDER_DOWNLOAD_TIMEOUT"
}

  getPackageCacheRoot() {
    echo "${RPM_PACKAGE_CACHE_BASE_DIR:-/opt}"
  }

  getPackageCacheDir() {
    local packageName="${1}"
    echo "$(getPackageCacheRoot)/${packageName}"
  }

  getPackageDownloadDir() {
    local packageName="${1}"
    echo "$(getPackageCacheDir "${packageName}")/downloads"
  }

installKubeletKubectlFromPkg() {
    local desiredVersion="${1}"

	  installRPMPackageFromFile "kubelet" "${desiredVersion}" "/opt/bin/kubelet" || exit "$ERR_KUBELET_INSTALL_FAIL"
    installRPMPackageFromFile "kubectl" "${desiredVersion}" "/opt/bin/kubectl" || exit "$ERR_KUBECTL_INSTALL_FAIL"
}

findAznfsRpm() {
  local dir="$1"
  find "${dir}" -name "aznfs-*.rpm" -type f 2>/dev/null | sort -V | tail -1
}

installAznfsPackage() {
  if [ "$OS_VERSION" != "3.0" ]; then
    echo "aznfs package install is only supported on Azure Linux 3.0"
    return
  fi

  # The aznfs RPM is pre-downloaded to /opt/aznfs/downloads during VHD build
  # (via components.json). It must be present; fail immediately if not found.
  local aznfs_download_dir="/opt/aznfs/downloads"
  local aznfs_rpm_file
  aznfs_rpm_file=$(findAznfsRpm "${aznfs_download_dir}")
  if [ -z "${aznfs_rpm_file}" ]; then
    echo "Error: aznfs RPM not found in ${aznfs_download_dir}. It should have been pre-downloaded during VHD build."
    return $ERR_AZNFS_INSTALL_FAIL
  fi

  echo "Installing aznfs from pre-downloaded RPM: ${aznfs_rpm_file}"
  if ! AZNFS_NONINTERACTIVE_INSTALL=1 dnf_install 30 1 600 "${aznfs_rpm_file}"; then
    return $ERR_AZNFS_INSTALL_FAIL
  fi

  # Disable aznfs auto-upgrade to respect operator OS update settings and AKS SDP
  local aznfs_config="/opt/microsoft/aznfs/data/config"
  if [ -f "${aznfs_config}" ]; then
    sed -i 's/AUTOUPDATE=.*/AUTOUPDATE=false/' "${aznfs_config}"
    echo "Disabled aznfs auto-upgrade in ${aznfs_config}"
  fi

  # Restart aznfswatchdogv4 to pick up the updated config
  systemctl restart aznfswatchdogv4

  # Disable aznfswatchdog since aznfs install enables both aznfswatchdog and aznfswatchdogv4
  # services at the same time while we only need aznfswatchdogv4
  systemctl disable aznfswatchdog
  systemctl stop aznfswatchdog
}

installToolFromLocalRepo() {
    local tool_name=$1
    local tool_download_dir=$2

    # Verify the download directory exists and contains repository metadata
    if [ ! -d "${tool_download_dir}" ]; then
        echo "Download directory ${tool_download_dir} does not exist"
        return 1
    fi

    # Check if this is a self-contained local repository (has Packages.gz or repodata)
    if [ ! -d "${tool_download_dir}/repodata" ]; then
        echo "No valid repository metadata found in ${tool_download_dir}"
        return 1
    fi

    # Create a temporary repo configuration for the local directory
    local repo_name="local-${tool_name}-repo"
    local repo_file="/etc/yum.repos.d/${repo_name}.repo"

    echo "Setting up local repository from ${tool_download_dir}"

    # Create the repo file
    cat > "${repo_file}" <<EOF
[${repo_name}]
name=Local ${tool_name} Repository
baseurl=file://${tool_download_dir}
enabled=1
gpgcheck=0
skip_if_unavailable=1
EOF

    # Update DNF cache for the new repository
    echo "Updating DNF cache for local repository"
    dnf makecache --disablerepo='*' --enablerepo="${repo_name}" || {
        echo "Failed to update DNF cache for local repository"
        rm -f "${repo_file}"
        return 1
    }

    # Install the package from the local repository
    echo "Installing ${tool_name} from local repository"
    if ! dnf_install 30 1 600 ${tool_name} --disablerepo='*' --enablerepo="${repo_name}"; then
        echo "Failed to install ${tool_name} from local repository"
        rm -f "${repo_file}"
        return 1
    fi

    # Clean up the temporary repo file
    rm -f "${repo_file}"

    # Clean up the download directory
    rm -rf "${tool_download_dir}"

    echo "Successfully installed ${tool_name} from local repository"
    return 0
}

installCredentialProviderPackageFromBootstrapProfileRegistry() {
    bootstrapProfileRegistry="$1"
    k8sVersion="${2:-}"

    os=${AZURELINUX_OS_NAME}
    if [ -z "$OS_VERSION" ]; then
        os=${OS}
        os_version="current"
    else
        os_version="${OS_VERSION}"
    fi
    PACKAGE_VERSION=""
    getLatestPkgVersionFromK8sVersion "$k8sVersion" "azure-acr-credential-provider-pmc" "$os" "$os_version" "${OS_VARIANT}"
    packageVersion=$(echo $PACKAGE_VERSION | cut -d "-" -f 1)
    if [ -z "$packageVersion" ]; then
        packageVersion=$(echo "$CREDENTIAL_PROVIDER_DOWNLOAD_URL" | grep -oP 'v\d+(\.\d+)*' | sed 's/^v//' | head -n 1)
        if [ -z "$packageVersion" ]; then
            echo "Failed to determine package version for azure-acr-credential-provider"
            return $ERR_ORAS_PULL_CREDENTIAL_PROVIDER
        fi
    fi
    echo "installing azure-acr-credential-provider package version: $packageVersion"
    mkdir -p "${CREDENTIAL_PROVIDER_BIN_DIR}"
    chown -R root:root "${CREDENTIAL_PROVIDER_BIN_DIR}"
    if ! installToolFromBootstrapProfileRegistry "azure-acr-credential-provider" $bootstrapProfileRegistry "${packageVersion}" "${CREDENTIAL_PROVIDER_BIN_DIR}/acr-credential-provider"; then
        # credential provider binaries are deprecated for 1.35+, skip the URL fallback.
        if semverCompare "${k8sVersion:-0.0.0}" 1.35.0; then
            echo "Failed to install azure-acr-credential-provider ${packageVersion} from bootstrap profile registry"
            exit $ERR_ORAS_PULL_CREDENTIAL_PROVIDER
        else
            echo "Fall back to install credential provider from url installation"
            installCredentialProviderFromUrl
        fi
    fi
}

updateDnfWithNvidiaPkg() {
  if [ "$OS_VERSION" != "3.0" ]; then
    echo "NVIDIA repo setup is only supported on Azure Linux 3.0"
    return
  fi

  local cpu_arch=$(getCPUArch) # Returns amd64 or arm64
  local repo_arch=""

  if [ "$cpu_arch" = "amd64" ]; then
    repo_arch="x86_64"
  elif [ "$cpu_arch" = "arm64" ]; then
    repo_arch="sbsa"
  else
    echo "Unsupported CPU architecture: $cpu_arch"
    return
  fi

  readonly nvidia_repo_path="/etc/yum.repos.d/nvidia-built-azurelinux.repo"
  local nvidia_repo_url="https://developer.download.nvidia.com/compute/cuda/repos/azl3/${repo_arch}/cuda-azl3.repo"
  retrycmd_curl_file 120 5 25 ${nvidia_repo_path} ${nvidia_repo_url} 300 || exit $ERR_NVIDIA_AZURELINUX_REPO_FILE_DOWNLOAD_TIMEOUT
  dnf_makecache || exit $ERR_APT_UPDATE_TIMEOUT
}

isPackageInstalled() {
    local packageName="${1}"
    if rpm -q "${packageName}" &>/dev/null; then
        return 0  # Package is installed
    else
        return 1  # Package is not installed
    fi
}

managedGPUPackageList() {
    local packages=(
        datacenter-gpu-manager-4-core
        datacenter-gpu-manager-4-proprietary
        dcgm-exporter
    )

    if [ "${ENABLE_MANAGED_GPU_EXPERIENCE:-false}" = "true" ]; then
        packages+=(nvidia-device-plugin)
    elif [ "${ENABLE_MANAGED_GPU_EXPERIENCE_DRA:-false}" = "true" ]; then
        packages+=(dra-driver-nvidia-gpu)
    fi

    echo "${packages[@]}"
}

installNvidiaManagedExpPkgFromCache() {
  if [ "$OS_VERSION" != "3.0" ]; then
    echo "Managed NVIDIA GPU experience is only supported on Azure Linux 3.0"
    return
  fi

  # Ensure kubelet device-plugins directory exists BEFORE package installation
  mkdir -p /var/lib/kubelet/device-plugins
  mkdir -p /var/lib/kubelet/plugins_registry
  mkdir -p /var/lib/kubelet/plugins

  for packageName in $(managedGPUPackageList); do
    downloadDir="$(getPackageDownloadDir "${packageName}")"
    packageCacheDir="$(getPackageCacheDir "${packageName}")"
    if isPackageInstalled "${packageName}"; then
      echo "${packageName} is already installed, skipping."
      rm -rf "${packageCacheDir}"
      continue
    fi

    rpmFile=$(find "${downloadDir}" -maxdepth 1 -name "${packageName}*" -print 2>/dev/null | sort -V | tail -n 1) || rpmFile=""
    if [ -z "${rpmFile}" ]; then
      echo "Failed to locate ${packageName} rpm"
      exit $ERR_MANAGED_NVIDIA_EXP_INSTALL_FAIL
    fi

    logs_to_events "AKS.CSE.install${packageName}.dnf_install" "dnf_install 30 1 600 ${rpmFile}" || exit $ERR_APT_INSTALL_TIMEOUT
    rm -rf "${packageCacheDir}"
  done
}

extractBinaryFromRPM() {
    local rpmFile="${1}"
    local packageName="${2}"
    local targetPath="${3:-/opt/bin/${packageName}}"
    local extractDir
    local binaryPath=""

    extractDir=$(mktemp -d) || return 1
    if ! (cd "${extractDir}" && rpm2cpio "${rpmFile}" | cpio -idm >/dev/null 2>&1); then
        rm -rf "${extractDir}"
        return 1
    fi

    for candidate in "${extractDir}/usr/bin/${packageName}" "${extractDir}/usr/local/bin/${packageName}"; do
        if [ -f "${candidate}" ]; then
            binaryPath="${candidate}"
            break
        fi
    done

    if [ -z "${binaryPath}" ]; then
        echo "Failed to locate ${packageName} binary in ${rpmFile}"
        rm -rf "${extractDir}"
        return 1
    fi

    mkdir -p "$(dirname "${targetPath}")"

    mv "${binaryPath}" "${targetPath}"
    chown root:root "${targetPath}"
    chmod 0755 "${targetPath}"

    rm -rf "${extractDir}"
}

installRPMPackageFromFile() {
    local packageName="${1}"
    local desiredVersion="${2}"
    local targetPath="${3:-/opt/bin/${packageName}}"
    echo "installing ${packageName} version ${desiredVersion}"
    local downloadDir
    local rpmFile=""
    local fullPackageVersion=""
    downloadDir="$(getPackageDownloadDir "${packageName}")"

    if fallbackToKubeBinaryInstall "${packageName}" "${desiredVersion}" "${targetPath}"; then
        echo "Successfully installed ${packageName} version ${desiredVersion} from binary fallback"
        rm -rf "${downloadDir}"
        return 0
    fi

    # check cached rpms for matching filename
    rpmFile=$(ls "${downloadDir}" | grep "${packageName}" | grep -E "${desiredVersion}([^0-9]|$)" | sort -V | tail -n 1) || rpmFile=""
    if [ -z "${rpmFile}" ]; then
        # query all package versions and get the latest version for matching k8s version
        # e.g. 1.34.0-5.azl3
        fullPackageVersion=$(getLatestRPMPackageVersion "${packageName}" "${desiredVersion}")
        if [ -z "${fullPackageVersion}" ]; then
            echo "Failed to find valid ${packageName} version for ${desiredVersion}"
            return 1
        fi
        echo "Did not find cached rpm file, downloading ${packageName} version ${fullPackageVersion}"
        downloadPkgFromVersion "${packageName}" "${fullPackageVersion}" "${downloadDir}"
        rpmFile=$(ls "${downloadDir}" | grep "${packageName}" | grep -E "${desiredVersion}([^0-9]|$)" | sort -V | tail -n 1) || rpmFile=""
    fi
    if [ -z "${rpmFile}" ]; then
        echo "Failed to locate ${packageName} rpm"
        return 1
    fi

    rpmFile="${downloadDir}/${rpmFile}"
    logs_to_events "AKS.CSE.install${packageName}.extractBinaryFromRPM" "extractBinaryFromRPM ${rpmFile} ${packageName} ${targetPath}" || exit "$ERR_APT_INSTALL_TIMEOUT"
    rm -rf "${downloadDir}"
    # Clean up stale cached binaries that were not used
    rm -f /opt/bin/"${packageName}"-* &
}

installPackageFromCache() {
    local packageName="${1}"
    local desiredVersion="${2}"
    local targetPath="${3:-/opt/bin/${packageName}}"
    echo "installing ${packageName} version ${desiredVersion}"
    local downloadDir
    local rpmFile=""
    local fullPackageVersion=""
    downloadDir="$(getPackageDownloadDir "${packageName}")"

    if fallbackToKubeBinaryInstall "${packageName}" "${desiredVersion}" "${targetPath}"; then
        echo "Successfully installed ${packageName} version ${desiredVersion} from binary fallback"
        rm -rf "${downloadDir}"
        return 0
    fi

    # check cached rpms for matching filename
    rpmFile=$(ls "${downloadDir}" | grep "${packageName}" | grep -E "${desiredVersion}([^0-9]|$)" | sort -V | tail -n 1) || rpmFile=""
    if [ -z "${rpmFile}" ]; then
        echo "Failed to find cached rpm file for ${packageName} version ${desiredVersion}"
        return 1
    fi

    rpmFile="${downloadDir}/${rpmFile}"
    logs_to_events "AKS.CSE.install${packageName}.extractBinaryFromRPM" "extractBinaryFromRPM ${rpmFile} ${packageName} ${targetPath}" || exit "$ERR_APT_INSTALL_TIMEOUT"
    rm -rf "${downloadDir}"
    rm -f /opt/bin/"${packageName}"-* &
}

getLatestRPMPackageVersion() {
    local packageName="${1}"
    local desiredVersion="${2}"
    local retries="${3:-5}"
    local waitSleep="${4:-10}"
    local dnfListOutput=""
    local fullPackageVersion=""

    local i
    for i in $(seq 1 "${retries}"); do
        dnfListOutput=$(dnf list "${packageName}" --showduplicates 2>&1)
        fullPackageVersion=$(printf '%s\n' "${dnfListOutput}" | awk -v dv="${desiredVersion}" '{ver=$2; sub(/^[0-9]+:/,"",ver); if (ver == dv || index(ver, dv "-")==1 || index(ver, dv "+")==1) print ver}' | sort -V | tail -n 1)
        if [ -n "${fullPackageVersion}" ]; then
            echo "${fullPackageVersion}"
            return 0
        fi

        if ! printf '%s\n' "${dnfListOutput}" | grep -qiE "Failed to download metadata|repomd\\.xml.*GPG signature|Bad GPG signature|GPG signature verification error|Cannot download repomd\\.xml"; then
            echo "Failed to query ${packageName} versions (non-retryable error):" >&2
            echo "${dnfListOutput}" >&2
            return 1
        fi

        echo "Attempt ${i}/${retries}: failed to query ${packageName} versions due to repo metadata error" >&2
        echo "${dnfListOutput}" >&2
        if [ "${i}" -eq "${retries}" ]; then
            return 1
        fi

        dnf clean metadata >&2 || echo "Warning: dnf clean metadata failed" >&2
        dnf_makecache >&2 || echo "Warning: dnf_makecache failed" >&2
        sleep "${waitSleep}"
    done

    return 1
}

logResolvedPackageVersion() {
    local packageName="${1}"
    local requestedVersion="${2}"
    local fullPackageVersion="${3}"
    local message="Resolved ${packageName} package version ${requestedVersion} -> ${fullPackageVersion}"

    echo "${message}"
    if [ -f "${VHD_LOGS_FILEPATH:-}" ]; then
        echo "  - ${packageName} package version ${fullPackageVersion} (requested ${requestedVersion})" >> "${VHD_LOGS_FILEPATH}"
    fi
}

downloadPkgFromVersion() {
    local packageName="${1:-}"
    local packageVersion="${2:-}"
    local downloadDir="${3:-$(getPackageDownloadDir "${packageName}")}"
    local fullPackageVersion

    fullPackageVersion="${packageVersion}"
    # shellcheck disable=SC3010
    if [[ "${packageVersion}" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
        fullPackageVersion=$(getLatestRPMPackageVersion "${packageName}" "${packageVersion}")
        if [ -z "${fullPackageVersion}" ]; then
            echo "Failed to find valid ${packageName} version for ${packageVersion}"
            return 1
        fi
    fi

    logResolvedPackageVersion "${packageName}" "${packageVersion}" "${fullPackageVersion}"
    mkdir -p "${downloadDir}"
    dnf_download 30 1 600 "${downloadDir}" "${packageName}-${fullPackageVersion}" || exit "$ERR_APT_INSTALL_TIMEOUT"
    echo "Succeeded to download ${packageName} version ${fullPackageVersion} for requested version ${packageVersion}"
}

# CSE+VHD can dictate the containerd version, users don't care as long as it works
installStandaloneContainerd() {
    local desiredVersion="${1:-}"
    local containerdPackageName="containerd"
    local fullPackageVersion="${desiredVersion}"
    local currentVersion=""
    local installedPackageVersion=""
    local installRequired=true
    local revisionlessVersion=false

    if [ "$OS_VERSION" = "2.0" ]; then
        containerdPackageName="moby-containerd"
    fi
    if [ "$OS_VERSION" = "3.0" ]; then
        containerdPackageName="containerd2"
    fi

    # shellcheck disable=SC3010
    if [[ "${desiredVersion}" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
        revisionlessVersion=true
    fi

    # azure-built runtimes have a "+azure" suffix in their version strings (i.e 1.4.1+azure). remove that here.
    if command -v containerd &> /dev/null; then
        currentVersion=$(containerd -version | cut -d " " -f 3 | sed 's|v||' | cut -d "+" -f 1)
    fi

    # v1.4.1 is our lowest supported version of containerd
    if semverCompare "${currentVersion:-"0.0.0"}" "${desiredVersion}"; then
        installRequired=false
        if [ "${revisionlessVersion}" = "true" ] && [ "${currentVersion}" = "${desiredVersion}" ]; then
            fullPackageVersion=$(getLatestRPMPackageVersion "${containerdPackageName}" "${desiredVersion}")
            if [ -z "${fullPackageVersion}" ]; then
                echo "Failed to find valid ${containerdPackageName} version for ${desiredVersion}"
                exit "$ERR_CONTAINERD_INSTALL_TIMEOUT"
            fi
            installedPackageVersion=$(rpm -q --queryformat '%{VERSION}-%{RELEASE}\n' "${containerdPackageName}" 2>/dev/null || true)
            if [ -n "${installedPackageVersion}" ] && [ "${installedPackageVersion}" != "${fullPackageVersion}" ]; then
                echo "installed ${containerdPackageName} package version ${installedPackageVersion} does not match latest revision ${fullPackageVersion}"
                installRequired=true
            fi
        fi
    fi

    if [ "${installRequired}" = "true" ]; then
        if [ "${revisionlessVersion}" = "true" ] && [ "${fullPackageVersion}" = "${desiredVersion}" ]; then
            fullPackageVersion=$(getLatestRPMPackageVersion "${containerdPackageName}" "${desiredVersion}")
            if [ -z "${fullPackageVersion}" ]; then
                echo "Failed to find valid ${containerdPackageName} version for ${desiredVersion}"
                exit "$ERR_CONTAINERD_INSTALL_TIMEOUT"
            fi
        fi
        echo "installing containerd version ${fullPackageVersion}"
        removeContainerd "${containerdPackageName}"
        logResolvedPackageVersion "${containerdPackageName}" "${desiredVersion}" "${fullPackageVersion}"
        # TODO: tie runc to r92 once that's possible on Mariner's pkg repo and if we're still using v1.linux shim
        if ! dnf_install 30 1 600 "${containerdPackageName}-${fullPackageVersion}"; then
            exit $ERR_CONTAINERD_INSTALL_TIMEOUT
        fi
    else
        echo "currently installed containerd version ${currentVersion} satisfies target package version ${fullPackageVersion}. skipping installStandaloneContainerd."
    fi

    # Workaround to restore the CSE configuration after containerd has been installed from the package server.
    if [ -f /etc/containerd/config.toml.rpmsave ]; then
        mv /etc/containerd/config.toml.rpmsave /etc/containerd/config.toml
    fi

    if [ "$OS_VERSION" = "4.0" ]; then
        systemctlEnableAndStart containerd 30 || exit "$ERR_SYSTEMCTL_START_FAIL"
    fi
}

ensureRunc() {
  echo "Mariner Runc is included in the Mariner base image or containerd installation. Skipping downloading and installing Runc"
}

removeNvidiaRepos() {
  # Remove NVIDIA dnf repository configuration
  # to prevent unnecessary network calls during dnf makecache/update
  if [ -f /etc/yum.repos.d/nvidia-built-azurelinux.repo ]; then
    rm -f /etc/yum.repos.d/nvidia-built-azurelinux.repo
    echo "Removed NVIDIA dnf repository"
  fi
}

cleanUpGPUDrivers() {
  rm -Rf $GPU_DEST /opt/gpu

  for packageName in $(managedGPUPackageList); do
    rm -rf "$(getPackageCacheDir "${packageName}")"
  done
}

installMinimalBuildDeps() {
    echo "installMinimalBuildDeps not implemented for mariner"
}

downloadContainerdFromVersion() {
    echo "downloadContainerdFromVersion not implemented for mariner"
}

downloadContainerdFromURL() {
    echo "downloadContainerdFromURL not implemented for mariner"
}
