#!/bin/bash

ensureMigPartition(){
    mkdir -p /etc/systemd/system/mig-partition.service.d/
    touch /etc/systemd/system/mig-partition.service.d/10-mig-profile.conf
    tee /etc/systemd/system/mig-partition.service.d/10-mig-profile.conf > /dev/null <<EOF
[Service]
Environment="GPU_INSTANCE_PROFILE=${GPU_INSTANCE_PROFILE}"
Environment="NVIDIA_MIG_PROFILE_LAYOUT=${NVIDIA_MIG_PROFILE_LAYOUT}"
EOF
    # this is expected to fail and work only on next reboot
    # it MAY succeed, only due to unreliability of systemd
    # service type=Simple, which does not exit non-zero
    # on failure if ExecStart failed to invoke.
    systemctlEnableAndStart mig-partition 300
}

loginGPUDriverRegistry() {
    if [ -n "${CSE_STARTTIME_SECONDS:-}" ]; then
        # Keep the shell body behind a function: logs_to_events splits its command arguments.
        # Bound all nested login retries by the same CSE-aware guard used for the copy.
        # shellcheck disable=SC2016
        retrycmd_if_failure 1 0 120 bash -c '
            source "$1" || exit $?
            ORAS_REGISTRY_CONFIG_FILE="$2"
            ARM_RESOURCE_ENDPOINT="$3"
            oras_login_with_kubelet_identity "$4" "$5" "$6"
        ' gpu-driver-login "$CSE_HELPERS_FILEPATH" "$ORAS_REGISTRY_CONFIG_FILE" \
            "${ARM_RESOURCE_ENDPOINT:-https://management.azure.com/}" \
            "${BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER%%/*}" \
            "${USER_ASSIGNED_IDENTITY_ID:-}" "${TENANT_ID:-}"
    else
        oras_login_with_kubelet_identity "${BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER%%/*}" \
            "${USER_ASSIGNED_IDENTITY_ID:-}" "${TENANT_ID:-}"
    fi
}

pullGPUDriverImage() {
    if [ -n "${BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER:-}" ]; then
        # PIS nodes skip basePrep. The shared helper returns early for incomplete identity,
        # so clear baked credentials before that anonymous path instead of reusing them.
        if [ -z "${USER_ASSIGNED_IDENTITY_ID:-}" ] || [ -z "${TENANT_ID:-}" ]; then
            oras logout "${BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER%%/*}" \
                --registry-config "$ORAS_REGISTRY_CONFIG_FILE" || return $?
        fi
        logs_to_events "AKS.CSE.configGPUDrivers.orasLogin" loginGPUDriverRegistry || return $?

        local download_dir
        download_dir=$(mktemp -d /opt/gpu/driver-image.XXXXXX) || return 1
        local pull_result=0
        local image="${BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER%/}/${NVIDIA_DRIVER_IMAGE#*/}:${NVIDIA_DRIVER_IMAGE_TAG}"
        echo "Pulling GPU driver image with authentication for $image"

        # ctr does not use the CRI mirror or kubelet credentials. Use the refreshed ORAS login
        # and bound the copy, archive and import together by the existing CSE retry budget.
        # shellcheck disable=SC2016
        retrycmd_if_failure 3 5 120 bash -c '
            mkdir -p "$2/layout" &&
            oras cp "$1" "$2/layout:$3" --to-oci-layout --platform "$4" --from-registry-config "$5" &&
            tar -cf "$2/driver-image.tar" -C "$2/layout" . &&
            ctr -n k8s.io image import --base-name "$6" "$2/driver-image.tar"
        ' gpu-driver-cache \
            "$image" \
            "$download_dir" "$NVIDIA_DRIVER_IMAGE_TAG" "linux/$(getCPUArch)" \
            "$ORAS_REGISTRY_CONFIG_FILE" "$NVIDIA_DRIVER_IMAGE" || pull_result=$?

        rm -rf -- "$download_dir" || return 1
        return "$pull_result"
    fi

    # Cache-miss path only. Retry to ride out a transient blip, but stay tight: a truly missing image
    # should fail fast rather than eat the shared CSE window the driver install needs next. retrycmd
    # also self-caps to the CSE budget, so this can't overrun provisioning.
    retrycmd_if_failure 3 5 120 ctr -n k8s.io image pull $NVIDIA_DRIVER_IMAGE_PULL_REF:$NVIDIA_DRIVER_IMAGE_TAG || return 1
    if [ "$NVIDIA_DRIVER_IMAGE_PULL_REF" != "$NVIDIA_DRIVER_IMAGE" ]; then
        # Converge onto the canonical ref that install and cleanup use. Removing the pull ref drops
        # only the name; the canonical tag still holds the manifest, so no blobs are collected.
        ctr -n k8s.io image tag $NVIDIA_DRIVER_IMAGE_PULL_REF:$NVIDIA_DRIVER_IMAGE_TAG $NVIDIA_DRIVER_IMAGE:$NVIDIA_DRIVER_IMAGE_TAG || return 1
        ctr -n k8s.io image rm $NVIDIA_DRIVER_IMAGE_PULL_REF:$NVIDIA_DRIVER_IMAGE_TAG
    fi
    return 0 # the rm above is best effort; don't let it set the caller's exit code
}

installGPUDriverImage() {
    retrycmd_if_failure 5 10 600 bash -c "$CTR_GPU_INSTALL_CMD $NVIDIA_DRIVER_IMAGE:$NVIDIA_DRIVER_IMAGE_TAG gpuinstall /entrypoint.sh install"
}

# nvidia-cdi-refresh.service (nvidia-container-toolkit-base) is Type=oneshot with Restart=on-failure
# and StartLimitBurst=5/10s, so one nvidia-ctk failure burns the start limit in ~5s and leaves it and
# its .path unit permanently failed and unstartable -- which fails install.sh's `systemctl restart`
# (CSE 84) and kills the .path trigger that would otherwise regenerate the spec later. Tolerate the
# three known codes: 1 (MIG mode on with no MIG instances, which never succeeds), 2 (panic before the
# driver userspace is ready), 127 (nvidia-smi missing on pre-reorder aks-gpu images). Anything else
# still fails the unit. GPU pods reach the device via containerd's nvidia-container-runtime, not CDI.
#
# Multi-GPU nodes on both architectures need a wider start timeout. Toolkit 1.20.1 sets
# TimeoutStartSec=90s in 10-container-engines.conf. CDI discovery can exceed that limit on
# x86 A100 (Standard_NC96ads_A100_v4) as well as ARM64 Grace-Blackwell nodes while NVML checks
# GPU peer connectivity. A timeout is result=timeout (SIGTERM), not a tolerated exit code,
# so install.sh's blocking service restart fails and CSE exits 84. Use the same bounded
# timeout for every GPU SKU; architecture alone does not predict discovery time.
#
# The timeout override lives in a SEPARATE, higher-sorted drop-in. systemd merges drop-ins in lexical
# filename order (last wins) across all dirs, so to beat the toolkit's 10-container-engines.conf our
# file must sort AFTER it -- hence the 90- prefix. (A 10-aks-* name sorts before 10-container-engines
# and loses -- verified: it leaves TimeoutStartUSec at 90s.) Verified live on GB300 that the 90- file
# raises TimeoutStartUSec 90s -> 5min.
NVIDIA_CDI_REFRESH_DROP_IN="/etc/systemd/system/nvidia-cdi-refresh.service.d/10-aks-tolerate-generate-failure.conf"
NVIDIA_CDI_REFRESH_TIMEOUT_DROP_IN="/etc/systemd/system/nvidia-cdi-refresh.service.d/90-aks-cdi-refresh-timeout.conf"
NVIDIA_CDI_REFRESH_TIMEOUT_START_SEC="${NVIDIA_CDI_REFRESH_TIMEOUT_START_SEC:-300}"

configureNvidiaCDIRefresh() {
    mkdir -p "$(dirname "$NVIDIA_CDI_REFRESH_DROP_IN")" || return 1
    printf '[Service]\nSuccessExitStatus=1 2 127\n' > "$NVIDIA_CDI_REFRESH_DROP_IN" || return 1
    printf '[Service]\nTimeoutStartSec=%s\n' "$NVIDIA_CDI_REFRESH_TIMEOUT_START_SEC" > "$NVIDIA_CDI_REFRESH_TIMEOUT_DROP_IN" || return 1
    # Drop-ins are read when systemd loads a unit, so writing these before the toolkit is installed
    # means the unit picks them up on its very first start.
    systemctl daemon-reload || true
}

configGPUDrivers() {
    if [ "$OS" = "$UBUNTU_OS_NAME" ]; then
        waitForContainerdReady || exit $ERR_GPU_DRIVERS_START_FAIL
        mkdir -p /opt/{actions,gpu}
        # Must precede the install: the toolkit's post-install starts nvidia-cdi-refresh from
        # inside the install container, and on newer aks-gpu images its failure aborts the install.
        logs_to_events "AKS.CSE.configGPUDrivers.configureNvidiaCDIRefresh" configureNvidiaCDIRefresh || exit $ERR_GPU_DRIVERS_START_FAIL
        # Normally the image is baked into the VHD; only pull on a cache miss (expected under VHD/CSE
        # version skew). ctr run does not auto-pull, so a failed pull must exit here rather than
        # resurface as an opaque install error. name== is an exact match, not an `images ls` substring.
        if [ -z "$(ctr -n k8s.io images ls -q "name==${NVIDIA_DRIVER_IMAGE}:${NVIDIA_DRIVER_IMAGE_TAG}")" ]; then
            logs_to_events "AKS.CSE.configGPUDrivers.pullGPUDriverImage" pullGPUDriverImage || exit $ERR_GPU_DRIVERS_START_FAIL
        fi
        logs_to_events "AKS.CSE.configGPUDrivers.installGPUDriverImage" installGPUDriverImage
        ret=$?
        if [ "$ret" -ne 0 ]; then
            echo "Failed to install GPU driver, exiting..."
            exit $ERR_GPU_DRIVERS_START_FAIL
        fi
        # Drop the driver image reference so containerd can reclaim its space, but skip --sync so
        # garbage collection runs asynchronously instead of blocking node provisioning.
        ctr -n k8s.io images rm $NVIDIA_DRIVER_IMAGE:$NVIDIA_DRIVER_IMAGE_TAG
    elif isMarinerOrAzureLinux "$OS" && ! isAzureLinuxOSGuard "$OS" "$OS_VARIANT"; then
        logs_to_events "AKS.CSE.configGPUDrivers.downloadGPUDrivers" downloadGPUDrivers
        logs_to_events "AKS.CSE.configGPUDrivers.installNvidiaContainerToolkit" installNvidiaContainerToolkit
        enableNvidiaPersistenceMode
    elif isACL "$OS" "$OS_VARIANT"; then
        logs_to_events "AKS.CSE.configGPUDrivers.installNvidiaContainerToolkitSysext" installNvidiaContainerToolkitSysext
        logs_to_events "AKS.CSE.configGPUDrivers.installGPUDriverSysext" installGPUDriverSysext
        enableNvidiaPersistenceMode
    else
        echo "os $OS $OS_VARIANT not supported at this time. skipping configGPUDrivers"
        exit 1
    fi

    logs_to_events "AKS.CSE.configGPUDrivers.waitForNvidiaModprobe" "retrycmd_if_failure 120 5 25 nvidia-modprobe -u -c0" || exit $ERR_GPU_DRIVERS_START_FAIL
    logs_to_events "AKS.CSE.configGPUDrivers.waitForNvidiaSmi" "retrycmd_if_failure 120 5 30 nvidia-smi" || exit $ERR_GPU_DRIVERS_START_FAIL
    retrycmd_if_failure 120 5 25 ldconfig || exit $ERR_GPU_DRIVERS_START_FAIL

    # Fix the NVIDIA /dev/char link issue (Mariner/AzureLinux only)
    if isMarinerOrAzureLinux "$OS"; then
        createNvidiaSymlinkToAllDeviceNodes
    fi

    # GRID vGPU licensing: start nvidia-gridd service to ensure license configuration
    if (isMarinerOrAzureLinux "$OS" || isACL "$OS" "$OS_VARIANT") && [ "$NVIDIA_GPU_DRIVER_TYPE" = "grid" ]; then
        systemctlEnableAndStart nvidia-gridd 300 || exit $ERR_SYSTEMCTL_START_FAIL
    fi

    systemctlEnableAndStart containerd 30 || exit $ERR_GPU_DRIVERS_INSTALL_TIMEOUT

    restartExtensionManagedNPD
}

# Extension-managed NPD may be installed before/after/during CSE, so this restart
# may fail. VHD-baked NPD (skip_vhd_npd) is started later by
# configureNodeProblemDetector, after kubelet and GPU setup; starting it here
# would also pull in kubelet (Wants=kubelet.service) before it is configured.
restartExtensionManagedNPD() {
    if [ -f "${NPD_SKIP_FILE:-/etc/node-problem-detector.d/skip_vhd_npd}" ]; then
        return 0
    fi
    systemctl restart node-problem-detector || true
}

validateGPUDrivers() {
    retrycmd_if_failure 24 5 25 nvidia-modprobe -u -c0 && echo "gpu driver loaded" || configGPUDrivers || exit $ERR_GPU_DRIVERS_START_FAIL

    if which nvidia-smi; then
        SMI_RESULT=$(retrycmd_if_failure 24 5 30 nvidia-smi)
    else
        SMI_RESULT=$(retrycmd_if_failure 24 5 30 $GPU_DEST/bin/nvidia-smi)
    fi
    SMI_STATUS=$?
    if [ "$SMI_STATUS" -ne 0 ]; then
        # shellcheck disable=SC3010,SC3014
        if [[ $SMI_RESULT == *"infoROM is corrupted"* ]]; then
            exit $ERR_GPU_INFO_ROM_CORRUPTED
        else
            exit $ERR_GPU_DRIVERS_START_FAIL
        fi
    else
        echo "gpu driver working fine"
    fi
}

# logGPUDriverPrebakeReadiness emits a stage-1 observability signal on a managed GPU node: whether
# the aks-gpu prebake marker is present and matches this node's driver kind -- i.e. whether stage-2
# (skip-build) would take the fast path. Lets the rollout confirm managed CUDA GPU nodes are ready
# before enabling consume. Observability only; no behavior change.
logGPUDriverPrebakeReadiness() {
    local marker="${GPU_DKMS_MARKER_FILE:-/opt/azure/aks-gpu/dkms-marker}"
    local marker_present=false driver_kind_match=false m_kind node_kind
    # Map the AgentBaker driver-type to the aks-gpu marker's driver_kind (the container's DRIVER_KIND
    # build arg): image variants "cuda-lts" and "grid-v20" bake markers as "cuda"/"grid" respectively.
    case "${NVIDIA_GPU_DRIVER_TYPE}" in
        cuda*) node_kind=cuda ;;
        grid*) node_kind=grid ;;
        *) node_kind="${NVIDIA_GPU_DRIVER_TYPE}" ;;
    esac
    if [ -f "${marker}" ]; then
        marker_present=true
        m_kind="$(sed -n 's/^driver_kind=//p' "${marker}" | head -n1)"
        # require both sides non-empty so a marker missing driver_kind= (or an unset
        # NVIDIA_GPU_DRIVER_TYPE) does not falsely report a match (empty = empty).
        if [ -n "${m_kind}" ] && [ -n "${node_kind}" ] && [ "${m_kind}" = "${node_kind}" ]; then
            driver_kind_match=true
        fi
    fi
    echo "AKS_GPU_PREBAKE event=managed_gpu driver_type=${NVIDIA_GPU_DRIVER_TYPE:-} marker_present=${marker_present} driver_kind_match=${driver_kind_match}"
}

# cleanUpGridNodeCudaPrebake tears down a cuda-lts driver pre-baked into the shared Ubuntu VHD when
# THIS node installs a GRID driver. The shared VHD bakes only the cuda(-lts) driver + a DKMS marker;
# a GRID/converged (A10, NVv5) node then installs the grid driver on top, and the stale prebaked
# cuda module + its /usr/bin/lib64 userspace libs collide with the grid driver -> nvidia-smi fails
# with "Failed to initialize NVML: Driver/library version mismatch". This is a pure driver-KIND
# mismatch (grid vs cuda), so no version comparison is needed. A legacy marker with no driver_kind=
# line is treated as a cuda prebake (the only kind the VHD bakes today). No-op unless the node is
# GRID and a prebake marker exists. Reuses cleanUpPrebakedGPUDriver (from cse_install_ubuntu.sh) for
# the actual removal. NAP/agentpool cuda nodes are intentionally untouched here.
cleanUpGridNodeCudaPrebake() {
    [ "$OS" = "$UBUNTU_OS_NAME" ] || return 0
    local marker="${GPU_DKMS_MARKER_FILE:-/opt/azure/aks-gpu/dkms-marker}"
    [ -f "${marker}" ] || return 0

    local node_kind m_kind
    case "${NVIDIA_GPU_DRIVER_TYPE:-}" in
        grid*) node_kind=grid ;;
        *) return 0 ;;
    esac
    m_kind="$(sed -n 's/^driver_kind=//p' "${marker}" | head -n1)"

    # Keep only when the prebake is explicitly grid (matches this grid node). An empty marker kind is
    # a legacy cuda prebake; a "cuda" marker is a cuda prebake -- both mismatch a grid node, tear down.
    if [ "${m_kind}" = "grid" ]; then
        return 0
    fi
    echo "AKS_GPU_PREBAKE event=grid_cuda_prebake_teardown driver_type=${NVIDIA_GPU_DRIVER_TYPE:-} marker_kind=${m_kind:-none} node_kind=${node_kind} action=teardown"
    cleanUpPrebakedGPUDriver
}

ensureGPUDrivers() {
    # arm64 GPU is supported in two cases; skip otherwise:
    #  - AzureLinux 3.0 arm64 base image (non-FIPS) -- the existing arm64 GPU path.
    #  - Grace-Blackwell (GB200/GB300): managed install on an AKS-managed Ubuntu VHD when the driver
    #    was requested (CONFIG_GPU_DRIVER_IF_NEEDED = --gpu-driver Install / managed experience).
    #    BYOI/custom images are IS_VHD=false (e.g. MAI's driver-baked GB image) -- skip so we never
    #    run the aks-gpu install over a customer-baked driver.
    local cpu_arch
    cpu_arch=$(getCPUArch)
    # arm64 Ubuntu (GB) is handled first so it isn't caught by the AzureLinux arm64 gate below.
    if [ "$cpu_arch" = "arm64" ] && [ "$OS" = "$UBUNTU_OS_NAME" ]; then
        if [ "${CONFIG_GPU_DRIVER_IF_NEEDED}" != true ] || [ "${IS_VHD,,}" != "true" ]; then
            return
        fi
    elif [ "$cpu_arch" = "arm64" ]; then
        if [ "$OS_VERSION" != "3.0" ] || [ "${ENABLE_FIPS,,}" = "true" ] || ! isAzureLinuxArm64BaseImage "$OS" "$cpu_arch" "$OS_VARIANT"; then
            return
        fi
    fi

    # Tear down a mismatched cuda-lts VHD prebake before a GRID node installs its own driver, or the
    # stale module/libs collide with the grid driver (NVML version mismatch). Runs before the dispatch
    # below so it covers both the configGPUDrivers and validateGPUDrivers paths.
    if [ "$OS" = "$UBUNTU_OS_NAME" ]; then
        logs_to_events "AKS.CSE.ensureGPUDrivers.cleanUpGridNodeCudaPrebake" cleanUpGridNodeCudaPrebake || exit $ERR_GPU_DRIVERS_START_FAIL
    fi

    if [ "${CONFIG_GPU_DRIVER_IF_NEEDED}" = true ]; then
        logs_to_events "AKS.CSE.ensureGPUDrivers.configGPUDrivers" configGPUDrivers
    else
        logs_to_events "AKS.CSE.ensureGPUDrivers.validateGPUDrivers" validateGPUDrivers
    fi
    if [ "$OS" = "$UBUNTU_OS_NAME" ]; then
        logs_to_events "AKS.CSE.ensureGPUDrivers.nvidia-modprobe" "systemctlEnableAndStart nvidia-modprobe 30" || exit $ERR_GPU_DRIVERS_START_FAIL
        logGPUDriverPrebakeReadiness
    fi
}

# Install AMD AMA core SW package for MA35D (Supernova GPU SKU)
dnf_install_amd_ama_core_package() {
    ver=$1; retries=$2; wait_sleep=$3; timeout=$4; shift && shift && shift && shift
    # Currently version 1.5.0 is supported.  Add more versions as they become available.
    if [ "$ver" = "1.5.0" ]; then
        AMD_AMA_CORE_PACKAGE="https://download.microsoft.com/download/f030c57a-a582-4bcc-9c7c-593c9a486814/amd-ama-core_1.5.0-20260424092403.x86_64.rpm"
    else
        return 1
    fi
    for i in $(seq 1 $retries); do
        # RPM_FRONTEND env variable needed to disable license agreement prompt
        RPM_FRONTEND=noninteractive dnf install -y $AMD_AMA_CORE_PACKAGE && break || \
        if [ $i -eq $retries ]; then
            return 1
        else
            sleep $wait_sleep
            dnf_makecache
        fi
    done
    echo Executed dnf install AMD AMA core package $i times;
}

# Install AMD AMA drivers/SW for MA35D (Supernova GPU SKU)
# Note that this depends on access to download.microsoft.com, so network-isolated clusters are not supported
setupAmdAma() {
    if [ "$(isARM64)" -eq 1 ]; then
        return
    fi

    if isAzureLinux "$OS"; then
        # Install MA35D packages - currently version 1.5 and above are supported
        # This install script will extract the driver version/build number to find
        # the corresponding core/FW packages

        # Get driver package name from internal AMD repo
        if ! dnf_install 30 1 600 azurelinux-repos-amd; then
          echo "Unable to install Azure Linux AMD package repo, exiting..."
          exit $ERR_AMDAMA_INSTALL_FAIL
        fi
        KERNEL_VERSION=$(uname -r | sed 's/-/./g')
        AMD_AMA_DRIVER_PACKAGE=$(dnf repoquery -y --available "amd-ama-driver-*" | grep -E "amd-ama-driver-[0-9]+.*_$KERNEL_VERSION" | sort -V | tail -n 1)
        if [ -z "$AMD_AMA_DRIVER_PACKAGE" ]; then
            echo "Unable to find AMD AMA driver package for current kernel version, exiting..."
            exit $ERR_AMDAMA_DRIVER_NOT_FOUND
        fi

        # Install FW package
        AMD_AMA_FIRMWARE_PACKAGE="${AMD_AMA_DRIVER_PACKAGE/driver/firmware}"
        if [ -z "$AMD_AMA_FIRMWARE_PACKAGE" ] || [ "$AMD_AMA_FIRMWARE_PACKAGE" = "$AMD_AMA_DRIVER_PACKAGE" ]; then
            echo "Unable to find AMD AMA firmware package for current kernel version, exiting..."
            exit $ERR_AMDAMA_DRIVER_NOT_FOUND
        fi
        if ! dnf_install 30 1 600 $AMD_AMA_FIRMWARE_PACKAGE; then
          echo "Unable to install AMD AMA FW package, exiting..."
          exit $ERR_AMDAMA_INSTALL_FAIL
        fi

        # Install driver package
        if ! dnf_install 30 1 600 $AMD_AMA_DRIVER_PACKAGE; then
          echo "Unable to install AMD AMA driver package, exiting..."
          exit $ERR_AMDAMA_INSTALL_FAIL
        fi

        # Install core package
        if ! dnf_install 30 1 600 azurelinux-repos-extended libzip; then
          echo "Unable to install Azure Linux packages required for AMD AMA core package, exiting..."
          exit $ERR_AMDAMA_INSTALL_FAIL
        fi
        TMP="${AMD_AMA_DRIVER_PACKAGE#amd-ama-driver-*:}"; AMD_AMA_DRIVER_VERSION="${TMP%%_*}"
        if ! dnf_install_amd_ama_core_package $AMD_AMA_DRIVER_VERSION 30 1 600; then
          echo "Unable to install AMD AMA core package, exiting..."
          exit $ERR_AMDAMA_INSTALL_FAIL
        fi

        # Install AKS device plugin
        if ! dnf_install 30 1 600 amdama-device-plugin.x86_64; then
          echo "Unable to install AMD AMA AKS device plugin package, exiting..."
          exit $ERR_AMDAMA_INSTALL_FAIL
        fi
        # Configure huge pages
        local num_devs
        num_devs=$(find /dev -maxdepth 1 -name 'ama_transcoder[0-9]*' -printf 1 | wc -c)
        if [ "$num_devs" -eq 1 ]; then
            sh -c "echo 'vm.nr_hugepages=2144' > /etc/sysctl.d/99-ama_transcoder.conf"
            sh -c "echo 2144 > /proc/sys/vm/nr_hugepages"
        elif [ "$num_devs" -eq 20 ]; then
            sh -c "echo 'vm.nr_hugepages=41056' > /etc/sysctl.d/99-ama_transcoder.conf"
            sh -c "echo 41056 > /proc/sys/vm/nr_hugepages"
        else
          echo "Incorrect number of ama_transcoder devices found, exiting..."
          exit $ERR_AMDAMA_INSTALL_FAIL
        fi
        if [ "$(systemctl is-active kubelet)" = "active" ]; then
            systemctl restart kubelet
        fi
    fi
}

# A100 retains MIG mode across VM assignments, but not its instances. A successful
# nvidia-smi (or even -mig 0) does not mean CUDA can use the whole card yet.
wholeGPUStates() {
    local states attempt
    # This also runs outside CSE from kubelet's pre-start check. Never mix
    # partial output from a timed-out query into a subsequent successful read.
    for attempt in 1 2 3; do
        if states=$(timeout -k 5 15 nvidia-smi --query-gpu=index,mig.mode.current,mig.mode.pending --format=csv,noheader); then
            printf '%s\n' "$states"
            return 0
        fi
        if [ "$attempt" -lt 3 ]; then sleep 1; fi
    done
    echo "Failed to query A100 MIG modes" >&2
    return 1
}

verifyWholeGPUs() {
    local count=$1 plugin=$2 root="${MIG_SYSTEMD_DIR:-/etc/systemd/system}" states
    local gate="$root/kubelet.service.d/10-aks-mig-recovery.conf"
    # systemd can retain the pre-start command until its next daemon-reload.
    [ -f "$gate" ] || return 0
    states=$(wholeGPUStates) || return 1
    printf '%s\n' "$states" | awk -F', *' -v expected="$count" '
        NF != 3 || $1 != NR-1 || $2 != "Disabled" || $3 != "Disabled" { bad=1 }
        END { exit (bad || NR != expected) }' || {
        echo "Expected MIG disabled on $count GPUs after reboot, got: $states" >&2
        return 1
    }
    rm -f "$root/$plugin.service.d/10-aks-mig-recovery.conf" "$gate"
}

gateWholeGPUReboot() {
    local count=$1 unit dir root="${MIG_SYSTEMD_DIR:-/etc/systemd/system}"
    local marker="${MIG_RUN_DIR:-/run}/aks-mig-reboot-required"
    local plugin=nvidia-device-plugin
    if [ "${ENABLE_MANAGED_GPU_EXPERIENCE_DRA}" = true ]; then
        plugin=dra-driver-nvidia-gpu
    fi
    # Other services can pull in kubelet. Skip both units for this boot even
    # when started indirectly, then verify all cards before first registration.
    mkdir -p "$(dirname "$marker")" || return 1
    touch "$marker" || return 1
    for unit in kubelet "$plugin"; do
        dir="$root/$unit.service.d"
        mkdir -p "$dir" || return 1
        printf '[Unit]\nConditionPathExists=!%s\n' "$marker" > "$dir/10-aks-mig-recovery.conf" || return 1
    done
    # Remove the bootstrap check after recovery; future kubelet restarts must
    # not depend on GPU availability or the provisioning script.
    cat >> "$root/kubelet.service.d/10-aks-mig-recovery.conf" <<EOF || return 1
[Service]
ExecStartPre=/bin/bash -c 'source /opt/azure/containers/provision_configs_gpu.sh && verifyWholeGPUs $count $plugin'
EOF
    systemctl daemon-reload || return 1
    REBOOTREQUIRED=true
}

reconcileWholeGPUs() {
    local sku states index current pending count=0 change=false
    sku=$(get_compute_sku) || return 1
    case "${sku,,}" in
        standard_nc*ads_a100_v4|standard_nd*_a100_v4|standard_nd96asr_v4|standard_nd96ams_v4) ;;
        *) return 0 ;;
    esac

    states=$(wholeGPUStates) || return 1
    while IFS=', ' read -r index current pending; do
        [ "$index" = "$count" ] || return 1
        count=$((count + 1))
        case "$current:$pending" in
            Disabled:Disabled) continue ;;
            Enabled:Disabled) ;;
            Enabled:Enabled|Disabled:Enabled)
                timeout -k 5 30 nvidia-smi -i "$index" -mig 0 || return 1
                ;;
            *) echo "Unexpected A100 MIG state: $current/$pending"; return 1 ;;
        esac
        change=true
    done <<< "$states"
    if [ "$change" = true ]; then
        states=$(wholeGPUStates) || return 1
        printf '%s\n' "$states" | awk -F', *' -v expected="$count" '
            NF != 3 || $1 != NR-1 || $2 !~ /^(Disabled|Enabled)$/ || $3 != "Disabled" { bad=1 }
            END { exit (bad || NR != expected) }' || {
            echo "Failed to disable MIG on $count A100 GPUs, got: $states" >&2
            return 1
        }
        if grep -q Enabled <<< "$states"; then
            logs_to_events "AKS.CSE.gateWholeGPUReboot" gateWholeGPUReboot "$count" || return 1
        fi
    fi
}

# Records the caller-selected gpuProfile.nvidia.driverMode as "DRA" or
# "DevicePlugin" in a root-owned, readable file. Missing or unrecognized modes
# succeed without changing the file. This is configuration, not evidence of service
# enablement or health. The destination is replaced on success, never removed on failure.
# The optional second argument overrides the destination for another filesystem root.
configureNvidiaGPUDriverMode() {
    local driver_mode="${1:-}"
    local driver_mode_file="${2:-/opt/azure/containers/nvidia-gpu-driver-mode}"
    local temp_file

    case "${driver_mode}" in
        DRA|DevicePlugin) ;;
        *) return 0 ;;
    esac

    [ ! -d "${driver_mode_file}" ] || return 1
    mkdir -p "$(dirname "${driver_mode_file}")" || return 1
    temp_file=$(mktemp "${driver_mode_file}.XXXXXX") || return 1
    # Publish only the complete value, with its final ownership and permissions.
    if ! { printf '%s\n' "${driver_mode}" > "${temp_file}" &&
        chown root:root "${temp_file}" &&
        chmod 0644 "${temp_file}" &&
        mv -f "${temp_file}" "${driver_mode_file}"; }; then
        rm -f "${temp_file}"
        return 1
    fi
}

configureManagedGPUExperience() {
    if [ "${GPU_NODE}" != "true" ] || [ "${skip_nvidia_driver_install}" = "true" ]; then
        return
    fi
    if [ "${ENABLE_MANAGED_GPU_EXPERIENCE}" = "true" ] && [ "${ENABLE_MANAGED_GPU_EXPERIENCE_DRA}" = "true" ]; then
        echo "Error: ENABLE_MANAGED_GPU_EXPERIENCE and ENABLE_MANAGED_GPU_EXPERIENCE_DRA cannot both be true"
        exit $ERR_ENABLE_MANAGED_GPU_EXPERIENCE
    fi

    if { [ "${ENABLE_MANAGED_GPU_EXPERIENCE}" = true ] || [ "${ENABLE_MANAGED_GPU_EXPERIENCE_DRA}" = true ]; } &&
        [ "${IS_VHD,,}" = true ] && [ "${CONFIG_GPU_DRIVER_IF_NEEDED}" = true ] &&
        [ "${MIG_NODE}" = false ] && [ -z "${GPU_INSTANCE_PROFILE}" ] && [ -z "${NVIDIA_MIG_PROFILE_LAYOUT}" ]; then
        logs_to_events "AKS.CSE.reconcileWholeGPUs" reconcileWholeGPUs || exit "$ERR_ENABLE_MANAGED_GPU_EXPERIENCE"
    fi

    local managed_gpu_marker="/opt/azure/containers/managed-gpu-experience.enabled"
    if [ "${ENABLE_MANAGED_GPU_EXPERIENCE}" = "true" ]; then
        logs_to_events "AKS.CSE.configureNvidiaGPUDriverMode" configureNvidiaGPUDriverMode "DevicePlugin" || exit "${ERR_ENABLE_MANAGED_GPU_EXPERIENCE}"
        logs_to_events "AKS.CSE.installNvidiaManagedExpPkgFromCache" "installNvidiaManagedExpPkgFromCache" || exit $ERR_NVIDIA_DCGM_INSTALL
        logs_to_events "AKS.CSE.startNvidiaManagedExpServices" "startNvidiaManagedExpServices" || exit $ERR_NVIDIA_DCGM_EXPORTER_FAIL
        addKubeletNodeLabel "kubernetes.azure.com/dcgm-exporter=enabled"
        mkdir -p "$(dirname "${managed_gpu_marker}")"
        touch "${managed_gpu_marker}"
    elif [ "${ENABLE_MANAGED_GPU_EXPERIENCE_DRA}" = "true" ]; then
        logs_to_events "AKS.CSE.configureNvidiaGPUDriverMode" configureNvidiaGPUDriverMode "DRA" || exit "${ERR_ENABLE_MANAGED_GPU_EXPERIENCE}"
        logs_to_events "AKS.CSE.installNvidiaManagedExpPkgFromCache" "installNvidiaManagedExpPkgFromCache" || exit $ERR_NVIDIA_DCGM_INSTALL
        # defer startNvidiaManagedExpServices() after kubelet starts
        addKubeletNodeLabel "kubernetes.azure.com/dcgm-exporter=enabled"
        mkdir -p "$(dirname "${managed_gpu_marker}")"
        touch "${managed_gpu_marker}"
    else
        # EnableManagedGPUExperience is mutable, so services may have been
        # installed on a previous CSE run. Stop them if they exist.
        # systemctlDisableAndStop check if the service exists before attempting to stop it,
        # so this is safe to call even if the services were never installed.
        logs_to_events "AKS.CSE.stop.nvidia-device-plugin" "systemctlDisableAndStop nvidia-device-plugin"
        logs_to_events "AKS.CSE.stop.dra-driver-nvidia-gpu" "systemctlDisableAndStop dra-driver-nvidia-gpu"
        logs_to_events "AKS.CSE.stop.nvidia-dcgm" "systemctlDisableAndStop nvidia-dcgm"
        logs_to_events "AKS.CSE.stop.nvidia-dcgm-exporter" "systemctlDisableAndStop nvidia-dcgm-exporter"
        logs_to_events "AKS.CSE.stop.compute-domain-kubelet-plugin" "systemctlDisableStopAndResetFailed compute-domain-kubelet-plugin"
        rm -f "${managed_gpu_marker}"
    fi
}

startNvidiaManagedExpServices() {
    # 1. Start the nvidia-device-plugin service or dra-driver-nvidia-gpu service.
    if [ "${ENABLE_MANAGED_GPU_EXPERIENCE}" = "true" ]; then
        # Create systemd override directory to configure device plugin
        NVIDIA_DEVICE_PLUGIN_OVERRIDE_DIR="/etc/systemd/system/nvidia-device-plugin.service.d"
        mkdir -p "${NVIDIA_DEVICE_PLUGIN_OVERRIDE_DIR}"

        if [ "${MIG_NODE}" = "true" ]; then
            # Configure with MIG strategy for MIG nodes.
            # MIG strategy controls how nvidia-device-plugin exposes MIG instances to Kubernetes:
            #   - "single": All MIG devices exposed as generic nvidia.com/gpu resources
            #   - "mixed": MIG devices exposed with specific types like nvidia.com/mig-1g.5gb
            # We only use "mixed" when explicitly specified via NVIDIA_MIG_STRATEGY.
            # Otherwise, we default to "single" which is the safer/simpler option.
            # Note: NVIDIA_MIG_STRATEGY values from RP are "None", "Single", "Mixed".
            # "None" and "Single" both result in using the "single" strategy.
            if [ "${NVIDIA_MIG_STRATEGY}" = "Mixed" ]; then
                MIG_STRATEGY_FLAG="--mig-strategy mixed"
            else
                # Default to "single" for "Single", "None", empty, or any other value
                MIG_STRATEGY_FLAG="--mig-strategy single"
            fi

            tee "${NVIDIA_DEVICE_PLUGIN_OVERRIDE_DIR}/10-device-plugin-config.conf" > /dev/null <<EOF
[Service]
ExecStart=
ExecStart=/usr/bin/nvidia-device-plugin ${MIG_STRATEGY_FLAG} --pass-device-specs
EOF
        else
            # Configure with pass-device-specs for non-MIG nodes
            tee "${NVIDIA_DEVICE_PLUGIN_OVERRIDE_DIR}/10-device-plugin-config.conf" > /dev/null <<'EOF'
[Service]
ExecStart=
ExecStart=/usr/bin/nvidia-device-plugin --pass-device-specs
EOF
        fi

        # Reload systemd to pick up the override
        systemctl daemon-reload

        logs_to_events "AKS.CSE.start.nvidia-device-plugin" "systemctlEnableAndStart nvidia-device-plugin 30" || exit $ERR_GPU_DEVICE_PLUGIN_START_FAIL
    elif [ "${ENABLE_MANAGED_GPU_EXPERIENCE_DRA}" = "true" ]; then
        DRA_DRIVER_NVIDIA_GPU_OVERRIDE_DIR="/etc/systemd/system/dra-driver-nvidia-gpu.service.d"
        mkdir -p "${DRA_DRIVER_NVIDIA_GPU_OVERRIDE_DIR}"

        # Match kubelet's RFC-1123 (lowercased) Node name: the DRA plugins run as
        # system:node:<name> and the ResourceSlice NodeRestriction only permits publishing
        # slices whose spec.nodeName matches. Azure uppercases VMSS hostnames for base-36
        # instance suffixes >= 10 (e.g. ...vmss00000J), which would otherwise mismatch.
        local NODE_NAME_DRA
        NODE_NAME_DRA=$(echo "${NODE_NAME}" | tr '[:upper:]' '[:lower:]')

        # If either GPU_INSTANCE_PROFILE or NVIDIA_MIG_PROFILE_LAYOUT is set, start the DRA driver after MIG is ready.
        if [ -n "${GPU_INSTANCE_PROFILE}" ] || [ -n "${NVIDIA_MIG_PROFILE_LAYOUT}" ]; then
            tee "${DRA_DRIVER_NVIDIA_GPU_OVERRIDE_DIR}/10-dra-driver-nvidia-gpu.conf" > /dev/null <<EOF
[Unit]
Requires=kubelet.service
After=mig-partition.service kubelet.service
[Service]
ExecStart=
ExecStart=/usr/bin/gpu-kubelet-plugin --kubeconfig /var/lib/kubelet/kubeconfig --container-driver-root / --image-name "" --node-name=${NODE_NAME_DRA}
EOF
        else
            tee "${DRA_DRIVER_NVIDIA_GPU_OVERRIDE_DIR}/10-dra-driver-nvidia-gpu.conf" > /dev/null <<EOF
[Unit]
Requires=kubelet.service
After=kubelet.service
[Service]
ExecStart=
ExecStart=/usr/bin/gpu-kubelet-plugin --kubeconfig /var/lib/kubelet/kubeconfig --container-driver-root / --image-name "" --node-name=${NODE_NAME_DRA}
EOF
        fi
        # Reload systemd to pick up the override
        systemctl daemon-reload

        logs_to_events "AKS.CSE.start.dra-driver-nvidia-gpu" "systemctlEnableAndStart dra-driver-nvidia-gpu 30" || exit $ERR_DRA_DRIVER_START_FAIL

        # Grace-Blackwell (arm64 MNNVL) nodes also run the compute-domain kubelet plugin
        # (device class compute-domain.nvidia.com) for cross-node IMEX. The dra-driver-nvidia-gpu deb
        # (>= 0.5.0) ships the compute-domain-kubelet-plugin binary + the /templates it reads, plus an
        # args-less compute-domain-kubelet-plugin.service; override it in place with our node args
        # (same pattern as dra-driver-nvidia-gpu above). --namespace must match where the
        # microsoft.managedcomputedomain controller extension installs; that chart hard-pins kube-system.
        if [ "$(isARM64)" -eq 1 ]; then
            local COMPUTE_DOMAIN_OVERRIDE_DIR="/etc/systemd/system/compute-domain-kubelet-plugin.service.d"
            mkdir -p "${COMPUTE_DOMAIN_OVERRIDE_DIR}"

            # NVIDIA_VISIBLE_DEVICES=void: this plugin orchestrates IMEX/ComputeDomain and is not a GPU
            # consumer (the per-domain daemon is), so it claims no GPUs. Overrides the deb unit's
            # NVIDIA_VISIBLE_DEVICES=all; matches the controller in the microsoft.managedcomputedomain chart.
            tee "${COMPUTE_DOMAIN_OVERRIDE_DIR}/10-compute-domain-kubelet-plugin.conf" > /dev/null <<EOF
[Unit]
Requires=kubelet.service
After=kubelet.service dra-driver-nvidia-gpu.service
[Service]
Environment="NVIDIA_VISIBLE_DEVICES=void"
ExecStart=
ExecStart=/usr/bin/compute-domain-kubelet-plugin --kubeconfig /var/lib/kubelet/kubeconfig --node-name=${NODE_NAME_DRA} --namespace kube-system --nvidia-driver-root / --container-driver-root /
EOF

            # Reload systemd to pick up the override
            systemctl daemon-reload

            # Clear any start-limit/failed state left by the deb's args-less vendor unit auto-starting
            # and crash-looping at install: the non-blocking enqueue below returns once the job is
            # queued and can't observe or retry an async start-limit failure, and daemon-reload does
            # not reset it -- without this the unit could stay failed and ComputeDomains unavailable.
            systemctl reset-failed compute-domain-kubelet-plugin 2>/dev/null || true

            # Off the critical path and non-fatal (same treatment as nvidia-dcgm below): a successful
            # start only means the process spawned, not that the ComputeDomain reached Ready (that needs
            # the control-plane controller + node RBAC), so a failure must not block node provisioning.
            # Use the non-blocking enqueue -- the blocking systemctlEnableAndStart retries restart 100x
            # with 5s backoff and no CSE-budget check, so a unit that keeps failing to start could burn
            # the provisioning window; --no-block returns once the job is queued and surfaces a warning.
            logs_to_events "AKS.CSE.start.compute-domain-kubelet-plugin" "systemctlEnableAndStartNoBlock compute-domain-kubelet-plugin 30" || echo "warning: compute-domain-kubelet-plugin could not be enqueued; cross-node IMEX (ComputeDomain) will be unavailable on this node"
        else
            # Non-GB (x86) managed-DRA nodes don't run compute-domain, but the same dra-driver-nvidia-gpu
            # deb still enables+starts the args-less compute-domain-kubelet-plugin.service at install;
            # stop+disable it so it isn't left running/failing on nodes that never use it.
            logs_to_events "AKS.CSE.stop.compute-domain-kubelet-plugin" "systemctlDisableStopAndResetFailed compute-domain-kubelet-plugin"
        fi
    fi

    # 2. Start the nvidia-dcgm service.
    # DCGM is monitoring/telemetry and does not gate GPU workload scheduling, so start it without
    # blocking node provisioning and treat a slow/failed start as non-fatal.
    logs_to_events "AKS.CSE.start.nvidia-dcgm" "systemctlEnableAndStartNoBlock nvidia-dcgm 30" || echo "warning: nvidia-dcgm could not be enqueued; GPU monitoring will start asynchronously"

    # 3. Start the nvidia-dcgm-exporter service.
    # Create systemd drop-in directory for nvidia-dcgm-exporter service
    DCGM_EXPORTER_OVERRIDE_DIR="/etc/systemd/system/nvidia-dcgm-exporter.service.d"
    mkdir -p "${DCGM_EXPORTER_OVERRIDE_DIR}"

    # Create drop-in file to override service configuration
    tee "${DCGM_EXPORTER_OVERRIDE_DIR}/10-aks-override.conf" > /dev/null <<EOF
[Service]
# Remove file-based logging - let systemd handle logs
StandardOutput=journal
StandardError=journal
# Change default port from 9400 to 19400 so that it does not conflict with user installed dcgm-exporter
ExecStart=
ExecStart=/usr/bin/dcgm-exporter -f /etc/dcgm-exporter/default-counters.csv --address ":19400"
EOF

    # Reload systemd to apply the override configuration
    systemctl daemon-reload

    # Start the nvidia-dcgm-exporter service.
    # The exporter is telemetry only and does not gate scheduling, so start it off the critical
    # path and treat a slow/failed start as non-fatal.
    logs_to_events "AKS.CSE.start.nvidia-dcgm-exporter" "systemctlEnableAndStartNoBlock nvidia-dcgm-exporter 30" || echo "warning: nvidia-dcgm-exporter could not be enqueued; GPU metrics will start asynchronously"
}
