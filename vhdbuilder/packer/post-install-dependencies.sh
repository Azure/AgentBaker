#!/bin/bash
OS=$(sort -r /etc/*-release | sed -n 's/^ID=//p' | head -n1 | tr -d '"' | tr '[:lower:]' '[:upper:]')
OS_VARIANT=$(sort -r /etc/*-release | sed -n 's/^VARIANT_ID=//p' | head -n1 | tr -d '"' | tr '[:lower:]' '[:upper:]')
UBUNTU_OS_NAME="UBUNTU"
FLATCAR_OS_NAME="FLATCAR"
ACL_OS_NAME="AZURECONTAINERLINUX"

source /home/packer/packer_source.sh
source /home/packer/provision_installs.sh
source /home/packer/provision_installs_distro.sh
source /home/packer/provision_source.sh
source /home/packer/provision_source_benchmarks.sh
source /home/packer/provision_source_distro.sh
source /home/packer/tool_installs.sh
source /home/packer/tool_installs_distro.sh

CPU_ARCH=$(getCPUArch)  #amd64 or arm64
VHD_LOGS_FILEPATH=/opt/azure/vhd-install.complete
PERFORMANCE_DATA_FILE=/opt/azure/vhd-build-performance-data.json

# Hardcode the desired size of the OS disk so we don't accidently rely on extra disk space
if [ "$OS" = "$FLATCAR_OS_NAME" ] || isACL "$OS" "$OS_VARIANT" || grep -q "NVIDIA_GB" <<< "$FEATURE_FLAGS"; then
  MAX_BLOCK_COUNT=60397977 # 60 GB
  DISK_SIZE_GB=60
else
  MAX_BLOCK_COUNT=30298176 # 30 GB
  DISK_SIZE_GB=30
fi
capture_benchmark "${SCRIPT_NAME}_source_packer_files_and_declare_variables"

if [ $OS = $UBUNTU_OS_NAME ]; then
  # We do not purge extra kernels from the Ubuntu 24.04 ARM images, since those images must dual-boot for NVIDIA GB.
  if [ $CPU_ARCH != "arm64" ] || [ $UBUNTU_RELEASE != "24.04" ]; then
    # shellcheck disable=SC2021
    current_kernel="$(uname -r | cut -d- -f-2)"
    # shellcheck disable=SC3010,SC3014
    if [[ "${ENABLE_FIPS,,}" == "true" ]]; then
      dpkg --get-selections | grep -e "linux-\(headers\|modules\|image\)" | grep -v "$current_kernel" | grep -v "fips" | tr -s '[[:space:]]' | tr '\t' ' ' | cut -d' ' -f1 | xargs -I{} apt-get --purge remove -yq {}
    else
      dpkg --get-selections | grep -e "linux-\(headers\|modules\|image\)" | grep -v "linux-\(headers\|modules\|image\)-azure" | grep -v "$current_kernel" | tr -s '[[:space:]]' | tr '\t' ' ' | cut -d' ' -f1 | xargs -I{} apt-get --purge remove -yq {}
    fi
  elif grep -q "NVIDIA_GB" <<< "$FEATURE_FLAGS"; then
    # However, for the 24.04 ARM images, we MUST have both -azure and -azure-nvidia kernels, so that we can run on either vanilla ARM64 hardware or NVIDIA GB.
    if [ $(dpkg --get-selections | grep -c "linux-image") -lt 2 ]; then
      echo "ERROR: Ubuntu 24.04 ARM image is missing either the -azure or -azure-nvidia kernel, cannot continue!" && exit 1
    fi
  fi

  # remove apport
  retrycmd_if_failure 10 2 60 apt-get purge --auto-remove apport open-vm-tools -y || exit 1

  if ! isMinimalImage; then
    # Remove PackageKit: an unused desktop D-Bus package manager whose apt hook (/etc/apt/apt.conf.d/20packagekit)
    # runs `gdbus call --system` after every apt update. During early-boot CSE the system bus isn't ready yet, so
    # that benign `Error connecting: ... Broken pipe` stderr trips the node-bootstrap apt error-check -> CSE exit 99
    # -> node never joins. Purging it also drops packagekit-tools + software-properties-common (add-apt-repository,
    # unused at node runtime; the build's only add-apt-repository usage is earlier in pre-install-dependencies.sh).
    # No-op on the minimal image, which does not ship these.
    retrycmd_if_failure 10 2 60 apt-get purge --auto-remove packagekit packagekit-tools software-properties-common -y || exit 1
  fi

  # strip old kernels/packages
  retrycmd_if_failure 10 2 60 apt-get -y autoclean || exit 1
  retrycmd_if_failure 10 2 60 apt-get -y autoremove --purge || exit 1
  retrycmd_if_failure 10 2 60 apt-get -y clean || exit 1

  # Re-apply custom login banners after all apt operations.
  # apt_get_dist_upgrade uses --force-confnew which overwrites /etc/issue and /etc/issue.net
  # with the default content from the base-files package whenever it is upgraded.
  reapplyBanners
  capture_benchmark "${SCRIPT_NAME}_purge_ubuntu_kernels_and_packages"

  # Final step, FIPS, log ua status, detach UA and clean up
  if [ "${UBUNTU_RELEASE}" = "20.04" ] || [ "${ENABLE_FIPS,,}" = "true" ]; then
    # 'ua status' for logging
    ua status
    detachAndCleanUpUA
  fi

  if [ "${UBUNTU_RELEASE}" = "26.04" ] && isMinimalImage && grep -q "cvm" <<< "$FEATURE_FLAGS"; then
    /bin/bash /home/packer/trim-2604-cvm-packages.sh --verify-only || exit 1
  fi
  capture_benchmark "${SCRIPT_NAME}_log_and_detach_ua"
fi

# shellcheck disable=SC2129
echo "kubelet/kubectl downloaded:" >> ${VHD_LOGS_FILEPATH}
ls -ltr /opt/bin/kube* >> ${VHD_LOGS_FILEPATH}

# shellcheck disable=SC2010
ls -ltr /dev/* | grep sgx >>  ${VHD_LOGS_FILEPATH} || true

echo -e "=== Installed Packages Begin\n$(listInstalledPackages)\n=== Installed Packages End" >> ${VHD_LOGS_FILEPATH}

echo "Disk usage:" >> ${VHD_LOGS_FILEPATH}
df -h >> ${VHD_LOGS_FILEPATH}

# check the size of the OS disk after installing all dependencies: warn at 75% space taken, error at 99% space taken
os_device=$(readlink -f /dev/disk/azure/root)
used_blocks=$(df -P / | sed 1d | awk '{print $3}')
usage=$(awk -v used=${used_blocks} -v capacity=${MAX_BLOCK_COUNT} 'BEGIN{print (used/capacity) * 100}')
usage=${usage%.*}
[ ${usage} -ge 99 ] && echo "ERROR: root partition on OS device (${os_device}) already passed 99% of the ${DISK_SIZE_GB}GB cap!" && exit 1
[ ${usage} -ge 75 ] && echo "WARNING: root partition on OS device (${os_device}) already passed 75% of the ${DISK_SIZE_GB}GB cap!"

echo -e "=== os-release Begin" >> ${VHD_LOGS_FILEPATH}
cat /etc/os-release >> ${VHD_LOGS_FILEPATH}
echo -e "=== os-release End" >> ${VHD_LOGS_FILEPATH}

# Record the original node image version for diagnostics.
# This root-partition stamp is not replaced by an A/B update of /usr.
# The ACL agent uses a sentinel current version until it has an updatable source.
if isACL "$OS" "$OS_VARIANT"; then
  if [ -z "${IMAGE_VERSION:-}" ]; then
    echo "ERROR: IMAGE_VERSION must be set for ACL image builds" >&2
    exit 1
  fi
  IMAGE_VERSION_FILEPATH=/opt/azure/containers/image-version
  mkdir -p "$(dirname ${IMAGE_VERSION_FILEPATH})"
  echo "IMAGE_VERSION=${IMAGE_VERSION}" > ${IMAGE_VERSION_FILEPATH}
  chmod 0644 ${IMAGE_VERSION_FILEPATH}
  echo -e "=== image-version Begin" >> ${VHD_LOGS_FILEPATH}
  cat ${IMAGE_VERSION_FILEPATH} >> ${VHD_LOGS_FILEPATH}
  echo -e "=== image-version End" >> ${VHD_LOGS_FILEPATH}
fi

if [ "$OS" = "$UBUNTU_OS_NAME" ]; then
  echo -e "PUUID: $(efibootmgr -v)" >> ${VHD_LOGS_FILEPATH}
fi

if isAzureLinux "$OS" && [ "$OS_VERSION" = "4.0" ]; then
  if grep -q "selinux-enforcing" <<< "$FEATURE_FLAGS"; then
    # Files the build created got default labels, which don't always match the
    # policy's file contexts, so relabel everything before nodes boot enforcing.
    # Relabeling /opt/certs would start update_certs.service through update_certs.path,
    # and its update-ca-trust rewrites the hash links in /etc/pki/tls/certs while
    # restorecon walks them, failing the relabel. So pause the path unit meanwhile.
    # (restorecon -i only skips files removed mid-walk from libselinux 3.10 on.)
    certs_path_active=false
    if systemctl is-active --quiet update_certs.path; then
      certs_path_active=true
      systemctl stop update_certs.path || exit 1
    fi
    restorecon -i -R -F -e /dev -e /proc -e /run -e /sys / || exit 1
    if [ "$certs_path_active" = "true" ]; then
      systemctl start update_certs.path || exit 1
    fi
    sed -i 's/^SELINUX=.*/SELINUX=enforcing/' /etc/selinux/config || exit 1
  fi
  echo "SELinux mode at boot: $(sed -n 's/^SELINUX=//p' /etc/selinux/config)" >> ${VHD_LOGS_FILEPATH}
fi

echo "Using kernel:" >> ${VHD_LOGS_FILEPATH}
tee -a ${VHD_LOGS_FILEPATH} < /proc/version
if [ "$OS" = "AZURELINUX" ]; then
  case "$FEATURE_FLAGS" in
    *kata*) OS="$OS" FEATURE_FLAGS="$FEATURE_FLAGS" /bin/bash /home/packer/write-kata-release-notes.sh ;;
  esac
fi
{
  echo "Install completed successfully on " $(date)
  echo "VSTS Build NUMBER: ${BUILD_NUMBER}"
  echo "VSTS Build ID: ${BUILD_ID}"
  echo "Commit: ${COMMIT}"
  echo "Ubuntu version: ${UBUNTU_RELEASE}"
  echo "Hyperv generation: ${HYPERV_GENERATION}"
  echo "Feature flags: ${FEATURE_FLAGS}"
  echo "FIPS enabled: ${ENABLE_FIPS}"
} >> ${VHD_LOGS_FILEPATH}
capture_benchmark "${SCRIPT_NAME}_finish_vhd_build_logs"

if [ $OS = $UBUNTU_OS_NAME ]; then
  # shellcheck disable=SC3010,SC3014
  if [[ ${ENABLE_FIPS,,} == "true" || ${CPU_ARCH} == "arm64" ]]; then
    relinkResolvConf
  fi
fi
capture_benchmark "${SCRIPT_NAME}_resolve_conf"
echo "post-install-dependencies step completed successfully"
capture_benchmark "${SCRIPT_NAME}_overall" true
process_benchmarks
