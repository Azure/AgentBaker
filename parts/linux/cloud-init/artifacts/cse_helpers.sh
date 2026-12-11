#!/bin/bash
# ERR_SYSTEMCTL_ENABLE_FAIL=3 Service could not be enabled by systemctl -- DEPRECATED
ERR_SYSTEMCTL_START_FAIL=4 # Service could not be started or enabled by systemctl
ERR_CLOUD_INIT_TIMEOUT=5 # Timeout waiting for cloud-init runcmd to complete
ERR_FILE_WATCH_TIMEOUT=6 # Timeout waiting for a file
ERR_HOLD_WALINUXAGENT=7 # Unable to place walinuxagent apt package on hold during install
ERR_RELEASE_HOLD_WALINUXAGENT=8 # Unable to release hold on walinuxagent apt package after install
ERR_APT_INSTALL_TIMEOUT=9 # Timeout installing required apt packages
ERR_MISSING_CUDA_PACKAGE=10 # Unable to query required cuda packages
ERR_DOCKER_INSTALL_TIMEOUT=20 # Timeout waiting for docker install
ERR_DOCKER_DOWNLOAD_TIMEOUT=21 # Timout waiting for docker downloads
ERR_DOCKER_KEY_DOWNLOAD_TIMEOUT=22 # Timeout waiting to download docker repo key
ERR_DOCKER_APT_KEY_TIMEOUT=23 # Timeout waiting for docker apt-key
ERR_DOCKER_START_FAIL=24 # Docker could not be started by systemctl
ERR_MOBY_APT_LIST_TIMEOUT=25 # Timeout waiting for moby apt sources
ERR_MS_GPG_KEY_DOWNLOAD_TIMEOUT=26 # Timeout waiting for MS GPG key download
ERR_MOBY_INSTALL_TIMEOUT=27 # Timeout waiting for moby-docker install
ERR_CONTAINERD_INSTALL_TIMEOUT=28 # Timeout waiting for moby-containerd install
ERR_RUNC_INSTALL_TIMEOUT=29 # Timeout waiting for moby-runc install
ERR_K8S_RUNNING_TIMEOUT=30 # Timeout waiting for k8s cluster to be healthy
ERR_K8S_DOWNLOAD_TIMEOUT=31 # Timeout waiting for Kubernetes downloads
ERR_KUBECTL_NOT_FOUND=32 # kubectl client binary not found on local disk
ERR_IMG_DOWNLOAD_TIMEOUT=33 # Timeout waiting for img download
ERR_KUBELET_START_FAIL=34 # kubelet could not be started by systemctl
ERR_DOCKER_IMG_PULL_TIMEOUT=35 # Timeout trying to pull a Docker image
ERR_CONTAINERD_CTR_IMG_PULL_TIMEOUT=36 # Timeout trying to pull a containerd image via cli tool ctr
ERR_CONTAINERD_CRICTL_IMG_PULL_TIMEOUT=37 # Timeout trying to pull a containerd image via cli tool crictl
ERR_CONTAINERD_INSTALL_FILE_NOT_FOUND=38 # Unable to locate containerd debian pkg file
ERR_CONTAINERD_VERSION_INVALID=39 # Containerd version is invalid
ERR_CNI_DOWNLOAD_TIMEOUT=41 # Timeout waiting for CNI downloads
ERR_MS_PROD_DEB_DOWNLOAD_TIMEOUT=42 # Timeout waiting for https://packages.microsoft.com/config/ubuntu/${UBUNTU_RELEASE}/packages-microsoft-prod.deb
ERR_MS_PROD_DEB_PKG_ADD_FAIL=43 # Failed to add repo pkg file
# ERR_FLEXVOLUME_DOWNLOAD_TIMEOUT=44 Failed to add repo pkg file -- DEPRECATED
ERR_SYSTEMD_INSTALL_FAIL=48 # Unable to install required systemd version
ERR_MODPROBE_FAIL=49 # Unable to load a kernel module using modprobe
ERR_OUTBOUND_CONN_FAIL=50 # Unable to establish outbound connection
ERR_K8S_API_SERVER_CONN_FAIL=51 # Unable to establish connection to k8s api serve
ERR_K8S_API_SERVER_DNS_LOOKUP_FAIL=52 # Unable to resolve k8s api server name
ERR_K8S_API_SERVER_AZURE_DNS_LOOKUP_FAIL=53 # Unable to resolve k8s api server name due to Azure DNS issue
ERR_KATA_KEY_DOWNLOAD_TIMEOUT=60 # Timeout waiting to download kata repo key
ERR_KATA_APT_KEY_TIMEOUT=61 # Timeout waiting for kata apt-key
ERR_KATA_INSTALL_TIMEOUT=62 # Timeout waiting for kata install
ERR_VHD_FILE_NOT_FOUND=65 # VHD log file not found on VM built from VHD distro (previously classified as exit code 124)
ERR_CONTAINERD_DOWNLOAD_TIMEOUT=70 # Timeout waiting for containerd downloads
ERR_RUNC_DOWNLOAD_TIMEOUT=71 # Timeout waiting for runc downloads
ERR_CUSTOM_SEARCH_DOMAINS_FAIL=80 # Unable to configure custom search domains
ERR_GPU_DOWNLOAD_TIMEOUT=83 # Timeout waiting for GPU driver download
ERR_GPU_DRIVERS_START_FAIL=84 # nvidia-modprobe could not be started by systemctl
ERR_GPU_DRIVERS_INSTALL_TIMEOUT=85 # Timeout waiting for GPU drivers install
ERR_GPU_DEVICE_PLUGIN_START_FAIL=86 # nvidia device plugin could not be started by systemctl
ERR_GPU_INFO_ROM_CORRUPTED=87 # info ROM corrupted error when executing nvidia-smi
ERR_SGX_DRIVERS_INSTALL_TIMEOUT=90 # Timeout waiting for SGX prereqs to download
ERR_SGX_DRIVERS_START_FAIL=91 # Failed to execute SGX driver binary
ERR_AMDAMA_DRIVER_NOT_FOUND=95 # AMD AMA driver package not found for current kernel version
ERR_AMDAMA_INSTALL_FAIL=96 # Unable to install AMD AMA package
ERR_APT_DAILY_TIMEOUT=98 # Timeout waiting for apt daily updates
ERR_APT_UPDATE_TIMEOUT=99 # Timeout waiting for apt-get update to complete
ERR_CSE_PROVISION_SCRIPT_NOT_READY_TIMEOUT=100 # Timeout waiting for cloud-init to place this script on the vm
ERR_APT_DIST_UPGRADE_TIMEOUT=101 # Timeout waiting for apt-get dist-upgrade to complete
ERR_APT_PURGE_FAIL=102 # Error purging distro packages
ERR_SYSCTL_RELOAD=103 # Error reloading sysctl config
ERR_CIS_ASSIGN_ROOT_PW=111 # Error assigning root password in CIS enforcement
ERR_CIS_ASSIGN_FILE_PERMISSION=112 # Error assigning permission to a file in CIS enforcement
ERR_CIS_APPLY_PASSWORD_CONFIG=115 # Error applying CIS-recommended passwd configuration
ERR_SYSTEMD_DOCKER_STOP_FAIL=116 # Error stopping dockerd
ERR_CRICTL_OPERATION_ERROR=118 # Error executing a crictl operation
ERR_CTR_OPERATION_ERROR=119 # Error executing a ctr containerd cli operation
ERR_INVALID_CLI_TOOL=120 # Invalid CLI tool specified, should be one of ctr, crictl, docker
ERR_KUBELET_INSTALL_FAIL=121 # Error installing kubelet
ERR_KUBECTL_INSTALL_FAIL=122 # Error installing kubectl
ERR_ENABLE_MANAGED_GPU_EXPERIENCE=123 # Error confguring managed GPU experience

# 123 is free for use

# Error code 124 is returned when a `timeout` command times out, and --preserve-status is not specified: https://man7.org/linux/man-pages/man1/timeout.1.html
ERR_VHD_BUILD_ERROR=125 # Reserved for VHD CI exit conditions

ERR_NODE_EXPORTER_START_FAIL=128 # Error starting or enabling node-exporter service
ERR_DRA_DRIVER_START_FAIL=129 # dra-driver-nvidia-gpu could not be started by systemctl

ERR_SWAP_CREATE_FAIL=130 # Error allocating swap file
ERR_SWAP_CREATE_INSUFFICIENT_DISK_SPACE=131 # Error insufficient disk space for swap file creation

ERR_ARTIFACT_STREAMING_INSTALL=153 # Error installing mirror proxy and overlaybd components
ERR_ARTIFACT_STREAMING_ACR_NODEMON_START_FAIL=154 # Error starting acr-nodemon service -- this will not be used going forward. Keeping for older nodes.

ERR_HTTP_PROXY_CA_CONVERT=160 # Error converting http proxy ca cert from pem to crt format
ERR_UPDATE_CA_CERTS=161 # Error updating ca certs to include user-provided certificates
ERR_SECURE_TLS_BOOTSTRAP_CLIENT_DOWNLOAD_ERROR=169 # Error downloading the secure TLS bootstrap client binary

ERR_DISABLE_SSH=172 # Error disabling ssh service
ERR_PRIMARY_NIC_IP_NOT_FOUND=173 # Error fetching primary NIC IP address
ERR_INSERT_IMDS_RESTRICTION_RULE_INTO_MANGLE_TABLE=174 # Error insert imds restriction rule into mangle table
ERR_INSERT_IMDS_RESTRICTION_RULE_INTO_FILTER_TABLE=175 # Error insert imds restriction rule into filter table
ERR_DELETE_IMDS_RESTRICTION_RULE_FROM_MANGLE_TABLE=176 # Error delete imds restriction rule from mangle table
ERR_DELETE_IMDS_RESTRICTION_RULE_FROM_FILTER_TABLE=177 # Error delete imds restriction rule from filter table
ERR_CONFIG_PUBKEY_AUTH_SSH=178 # Error configuring PubkeyAuthentication in sshd_config

ERR_VHD_REBOOT_REQUIRED=200 # Reserved for VHD reboot required exit condition
ERR_NO_PACKAGES_FOUND=201 # Reserved for no security packages found exit condition
ERR_SNAPSHOT_UPDATE_START_FAIL=202 # snapshot-update could not be started by systemctl

ERR_K8S_INSTALL_ERR=204 # Error installing or setting up kubernetes binaries on disk

ERR_SYSTEMCTL_MASK_FAIL=2 # Service could not be masked by systemctl

ERR_CREDENTIAL_PROVIDER_DOWNLOAD_TIMEOUT=205 # Timeout waiting for credential provider downloads

ERR_CNI_VERSION_INVALID=206 # reference CNI (not azure cni) needs a valid version in components.json

# For both Ubuntu and Mariner/AzureLinux, /etc/*-release should exist.
# In AzureLinux 3.0, /etc/*-release are symlinks to /usr/lib/*-release, so the find command includes -type f,l.

ERR_ORAS_PULL_K8S_FAIL=207 # Error pulling kube-node artifact via oras from registry
ERR_ORAS_PULL_CREDENTIAL_PROVIDER=208 # Error pulling credential provider artifact with oras from registry
ERR_ORAS_IMDS_TIMEOUT=210 # Error timeout waiting for IMDS response
ERR_ORAS_PULL_NETWORK_TIMEOUT=211 # Error pulling oras tokens for login
ERR_ORAS_PULL_UNAUTHORIZED=212 # Error pulling artifact with oras from registry with authorization issue

ERR_IMDS_FETCH_FAILED=234 # Error fetching or caching IMDS instance metadata

# Error checking nodepools tags for whether we need to disable kubelet serving certificate rotation
ERR_LOOKUP_DISABLE_KUBELET_SERVING_CERTIFICATE_ROTATION_TAG=213

# Error either getting the install mode or cleaning up container images
ERR_CLEANUP_CONTAINER_IMAGES=214

ERR_DNS_HEALTH_FAIL=215 # Error checking DNS health

# ------------------------------ Used by localdns -----------------------------------
ERR_LOCALDNS_FAIL=216 # Unable to start localdns systemd unit.
ERR_LOCALDNS_COREFILE_NOTFOUND=217 # Localdns corefile not found.
ERR_LOCALDNS_SLICEFILE_NOTFOUND=218 # Localdns slicefile not found.
ERR_LOCALDNS_BINARY_ERR=219 # Localdns binary not found or not executable.
# ----------------------------------------------------------------------------------

ERR_SECURE_TLS_BOOTSTRAP_ENABLE_FAILURE=220 # Error enabling the secure TLS bootstrap systemd service

ERR_CLOUD_INIT_FAILED=223 # Error indicating that cloud-init returned exit code 1 in cse_cmd.sh
ERR_NVIDIA_DRIVER_INSTALL=224 # Error determining if nvidia driver install should be skipped
ERR_NVIDIA_AZURELINUX_REPO_FILE_DOWNLOAD_TIMEOUT=226 # Timeout waiting for NVIDIA AzureLinux repo file download
ERR_MANAGED_NVIDIA_EXP_INSTALL_FAIL=227 # Error installing Managed NVIDIA GPU experience packages
ERR_NVIDIA_DCGM_INSTALL=235 # Error installing Managed NVIDIA GPU experience packages from cache
ERR_NVIDIA_DCGM_FAIL=228 # Error starting or enabling NVIDIA DCGM service
ERR_NVIDIA_DCGM_EXPORTER_FAIL=229 # Error starting or enabling NVIDIA DCGM Exporter service
ERR_LOOKUP_ENABLE_MANAGED_GPU_EXPERIENCE_TAG=230 # Error checking nodepool tags for whether we need to enable managed GPU experience

ERR_PULL_POD_INFRA_CONTAINER_IMAGE=233 # Error pulling pause image
ERR_ORAS_PULL_SYSEXT_FAIL=231 # Error pulling systemd system extension artifact via oras from registry
ERR_SYSEXT_VERSION_ID_NOT_FOUND=232 # VERSION_ID not found in /etc/os-release, required for sysext tag resolution

# ----------------------- AKS Node Controller----------------------------------
ERR_AKS_NODE_CONTROLLER_ERROR=240 # Generic error in AKS Node Controller
ERR_AZNFS_INSTALL_FAIL=242 # Failed to install aznfs RPM package
ERR_SECONDARY_NIC_CONFIG_FAIL=243 # Error configuring secondary NIC network interface
# -----------------------------------------------------------------------------

# ----------------------- Chrony ----------------------------------------------
ERR_CVM_PLATFORM_DETECTION_FAIL=244 # Unable to distinguish SEV-SNP from TDX
ERR_CHRONY_NTP_SYNC_FAIL=245 # Chrony could not synchronize with the configured NTP pools
ERR_CHRONY_CONFIG_FAIL=246 # Chrony could not be configured for Intel TDX
# -----------------------------------------------------------------------------

# ----------------------- Kubernetes client credentials ------------------------
ERR_KUBELET_CLIENT_KEY_PERM_FAIL=247 # Could not create/chmod the kubelet client private key under a safe umask
# -----------------------------------------------------------------------------

ERR_START_CGROUP_TELEMETRY=248 # Error enabling and starting cgroup telemetry services

# ----------------------- KMPP ------------------------------------------------
ERR_KMPP_START_FAIL=249 # Could not start KMPP, expose its D-Bus socket, or reach it over that socket
# -----------------------------------------------------------------------------

# This probably wasn't launched via a login shell, so ensure the PATH is correct.
[ -f /etc/profile.d/path.sh ] && . /etc/profile.d/path.sh

# For both Ubuntu and Mariner, /etc/*-release should exist.
# For unit tests, the OS and OS_VERSION will be set in the unit test script.
# So whether it's if or else actually doesn't matter to our unit test.
if find /etc -type f,l -name "*-release" -print -quit 2>/dev/null | grep -q '.'; then
    OS=$(sort -r /etc/*-release | sed -n 's/^ID=//p' | head -n1 | tr -d '"' | tr '[:lower:]' '[:upper:]')
    OS_VERSION=$(sort -r /etc/*-release | sed -n 's/^VERSION_ID=//p' | head -n1 | tr -d '"' | tr '[:lower:]' '[:upper:]')
    OS_VARIANT=$(sort -r /etc/*-release | sed -n 's/^VARIANT_ID=//p' | head -n1 | tr -d '"' | tr '[:lower:]' '[:upper:]')
else
    # This is only for unit test purpose. For example, a Mac OS dev box doesn't have /etc/*-release, then the unit test will continue.
    echo "/etc/*-release not found"
fi

UBUNTU_OS_NAME="UBUNTU"
MARINER_OS_NAME="MARINER"
MARINER_KATA_OS_NAME="MARINERKATA"
AZURELINUX_KATA_OS_NAME="AZURELINUXKATA"
AZURELINUX_OS_NAME="AZURELINUX"
FLATCAR_OS_NAME="FLATCAR"
ACL_OS_NAME="AZURECONTAINERLINUX"
ACL_OS_VARIANT="AZURECONTAINERLINUX"
AZURELINUX_OSGUARD_OS_VARIANT="OSGUARD"
KUBECTL=/opt/bin/kubectl
DOCKER=/usr/bin/docker
# this will be empty during VHD build
# but vhd build runs with `set -o nounset`
# so needs a default value
# prefer empty string to avoid potential "it works but did something weird" scenarios
export GPU_DV="${GPU_DRIVER_VERSION:=}"
export GPU_DEST=/usr/local/nvidia
export NVIDIA_DRIVER_IMAGE_SHA="${GPU_IMAGE_SHA:=}"
export NVIDIA_DRIVER_IMAGE_TAG="${GPU_DV}-${NVIDIA_DRIVER_IMAGE_SHA}"
export NVIDIA_GPU_DRIVER_TYPE="${GPU_DRIVER_TYPE:=}"
# Canonical ref: the VHD bakes CUDA LTS under this exact name and configGPUDrivers matches it
# exactly, so it must stay mcr.microsoft.com in every cloud.
export NVIDIA_DRIVER_IMAGE="mcr.microsoft.com/aks/aks-gpu-${NVIDIA_GPU_DRIVER_TYPE}"
# GRID is never baked, so it is pulled at provision time from this cloud's own MCR (sovereign clouds
# cannot reach mcr.microsoft.com). The base may carry a trailing slash and is unset during VHD build,
# where this file is sourced under `set -o nounset`, hence the default.
NVIDIA_DRIVER_IMAGE_MCR_BASE="${MCR_REPOSITORY_BASE:-mcr.microsoft.com}"
export NVIDIA_DRIVER_IMAGE_PULL_REF="${NVIDIA_DRIVER_IMAGE_MCR_BASE%/}/aks/aks-gpu-${NVIDIA_GPU_DRIVER_TYPE}"
export CTR_GPU_INSTALL_CMD="ctr -n k8s.io run --privileged --rm --net-host --with-ns pid:/proc/1/ns/pid --mount type=bind,src=/opt/gpu,dst=/mnt/gpu,options=rbind --mount type=bind,src=/opt/actions,dst=/mnt/actions,options=rbind"
export DOCKER_GPU_INSTALL_CMD="docker run --privileged --net=host --pid=host -v /opt/gpu:/mnt/gpu -v /opt/actions:/mnt/actions --rm"
APT_CACHE_DIR=/var/cache/apt/archives/
PERMANENT_CACHE_DIR=/root/aptcache/
EVENTS_LOGGING_DIR=/var/log/azure/Microsoft.Azure.Extensions.CustomScript/events/
CURL_OUTPUT=/tmp/curl_verbose.out
ORAS_OUTPUT=/tmp/oras_verbose.out
ORAS_REGISTRY_CONFIG_FILE=/etc/oras/config.yaml # oras registry auth config file, not used, but have to define to avoid error "Error: failed to get user home directory: $HOME is not defined"

# used by secure TLS bootstrapping to request AAD tokens - uniquely identifies AKS's Entra ID application.
# more details: https://learn.microsoft.com/en-us/azure/aks/kubelogin-authentication#how-to-use-kubelogin-with-aks
AKS_AAD_SERVER_APP_ID="6dae42f8-4368-4678-94ff-3960e28e3630"

# Checks if the elapsed time since CSEStartTime exceeds 13 minutes.
# That value is based on the global CSE timeout which is set to 15 minutes - majority of CSE executions succeed or fail very fast, meaning we can exit slightly before the global timeout without affecting the overall CSE execution.
# Global cse timeout is set in cse_start.sh: `timeout -k5s 15m /bin/bash /opt/azure/containers/provision.sh`
# Long running functions can use this helper to gracefully handle global CSE timeout, avoiding exiting with 124 error code without extra context.
check_cse_timeout() {
    shouldLog="${1:-true}"
    maxDurationSeconds=${CSE_MAX_DURATION_SECONDS:-780}
    if [ -z "${CSE_STARTTIME_SECONDS:-}" ]; then
        if [ "$shouldLog" = "true" ]; then
            echo "Warning: CSE_STARTTIME_SECONDS environment variable is not set." >&2
        fi
        # Return 0 to avoid in case CSE_STARTTIME_SECONDS is not set - for example during image build or if something went wrong in cse_start.sh
        return 0
    fi
    # Calculate elapsed time based on seconds since epoch
    elapsedSeconds=$(($(date +%s) - "$CSE_STARTTIME_SECONDS"))
    if [ "$elapsedSeconds" -gt "$maxDurationSeconds" ]; then
        if [ "$shouldLog" = "true" ]; then
            echo "Error: CSE has been running for $elapsedSeconds seconds, exceeding the limit of $maxDurationSeconds seconds." >&2
        fi
        return 1
    fi

    return 0
}

# Internal helper function for retry logic
# Not intended for direct use. Use retrycmd or retrycmd_silent based on your needs
# returns 0 if successful, 1 if failed, 2 if CSE timeout is approaching and global timeout needs to be handled
_retrycmd_internal() {
    local retries=$1; shift
    local waitSleep=$1; shift
    local timeoutVal=$1; shift
    local shouldLog=$1; shift
    local cmdToRun=("$@")
    local exitStatus=0

    for i in $(seq 1 "$retries"); do
        # Only apply CSE timeout guards when CSE_STARTTIME_SECONDS is set (i.e. in a real CSE run).
        # Skipping the guard during VHD build or other non-CSE callers avoids noisy
        # "CSE_STARTTIME_SECONDS is not set" warnings in those contexts.
        if [ -n "${CSE_STARTTIME_SECONDS:-}" ]; then
            # Check CSE timeout BEFORE starting each attempt. This prevents launching a new long-running
            # operation (e.g. a 300-600s GPU install) when we are already near the global provisioning
            # timeout, which would push total CSE execution past the 16-minute client window.
            if ! check_cse_timeout "$shouldLog"; then
                echo "CSE timeout approaching, exiting early." >&2
                return 2
            fi
        fi

        # Cap per-attempt timeout to remaining CSE budget so a single attempt cannot overrun
        # the global provisioning window even when per-attempt timeouts are large.
        local effectiveTimeout="$timeoutVal"
        if [ -n "${CSE_STARTTIME_SECONDS:-}" ]; then
            local remainingCseTime=$(( ${CSE_MAX_DURATION_SECONDS:-780} - ( $(date +%s) - CSE_STARTTIME_SECONDS ) ))
            if [ "$remainingCseTime" -lt 1 ]; then
                echo "No CSE time remaining, exiting early." >&2
                return 2
            fi
            if [ "$effectiveTimeout" -gt "$remainingCseTime" ]; then
                effectiveTimeout="$remainingCseTime"
            fi
        fi

        # Capture via `||` so callers running under `set -e` don't abort before the loop can retry.
        exitStatus=0
        timeout "$effectiveTimeout" "${@}" || exitStatus=$?

        if [ "$exitStatus" -eq 0 ]; then
            break
        fi

        # Check again after failure, before sleeping, to exit as early as possible.
        if [ -n "${CSE_STARTTIME_SECONDS:-}" ] && ! check_cse_timeout "$shouldLog"; then
            echo "CSE timeout approaching, exiting early." >&2
            return 2
        fi

        if [ "$i" -eq "$retries" ]; then
            if [ "$shouldLog" = "true" ]; then
                echo "Executed \"${cmdToRun[*]}\" $i times; giving up (last exit status: "$exitStatus")." >&2
            fi
            return 1
        fi

        sleep "$waitSleep"
    done

    if [ "$shouldLog" = "true" ] && [ "$exitStatus" -eq 0 ]; then
        echo "Executed \"${cmdToRun[*]}\" $i times."
    fi

    return "$exitStatus"
}

# Retry a command with logging.
# Usage: retrycmd_if_failure <retries> <wait_sleep> <timeout> <command...>
retrycmd_if_failure() {
    _retrycmd_internal "$1" "$2" "$3" "true" "${@:4}"
}

# Retry a command without logging information during retrying.
# Usage: retrycmd_silent <retries> <wait_sleep> <timeout> <command...>
retrycmd_silent() {
    _retrycmd_internal "$1" "$2" "$3" "false" "${@:4}"
}

retrycmd_nslookup() {
    wait_sleep=$1; timeout=$2; total_timeout=$3; record=$4
    start_time=$(date +%s)
    while true; do
        nslookup -timeout=$timeout -retry=0 $record && break || \
        current_time=$(date +%s)
        # Check if the total_timeout has been reached
        if [ "$((current_time - start_time))" -ge "$total_timeout" ]; then
            echo "Total timeout $total_timeout reached, nslookup -timeout=$timeout -retry=0 $record failed"
            return 1
        fi
        sleep $wait_sleep
    done
    current_time=$(date +%s)
    echo "Executed nslookup -timeout=$timeout -retry=0 $record for $((current_time - start_time)) seconds";
}

_retry_file_curl_internal() {
    # checksToRun are conditions that need to pass to stop the retry loop. If not passed, eval command will return 0, because checksToRun will be interpreted as an empty string.
    # maxBudget (4th arg): if > 0, the total wall-clock seconds this operation is allowed to spend across all retries.
    # A value of 0 disables the per-operation budget (falls back to the global CSE timeout guard only).
    local retries=$1 waitSleep=$2 timeout=$3 maxBudget=${4:-0} filePath=$5 url=$6
    local checksToRun=( "${@:7}" )
    local opStartTime i
    opStartTime=$(date +%s)
    echo "${retries} file curl retries"
    for i in $(seq 1 $retries); do
        # Check if the result is already valid (from a previous attempt or pre-existing file)
        ( eval "$checksToRun" ) && break
        # Check per-operation budget if set -- prevents a single download from consuming the entire CSE window.
        # Also cap the per-attempt timeout to the remaining budget so a single curl can't overrun it.
        local effectiveTimeout=$timeout
        if [ "${maxBudget}" -gt 0 ]; then
            local opElapsed
            opElapsed=$(( $(date +%s) - opStartTime ))
            if [ "$opElapsed" -ge "$maxBudget" ]; then
                echo "Operation budget of ${maxBudget}s exceeded after ${opElapsed}s, exiting early." >&2
                return 2
            fi
            local remainingBudget=$(( maxBudget - opElapsed ))
            if [ "$effectiveTimeout" -gt "$remainingBudget" ]; then
                effectiveTimeout=$remainingBudget
            fi
        fi
        # check if global cse timeout is approaching (only in real CSE runs)
        if [ -n "${CSE_STARTTIME_SECONDS:-}" ] && ! check_cse_timeout; then
            echo "CSE timeout approaching, exiting early." >&2
            return 2
        fi

        if [ "$i" -gt 1 ]; then
            local sleepDuration=$waitSleep
            if [ "${maxBudget}" -gt 0 ]; then
                local preSleepElapsed
                preSleepElapsed=$(( $(date +%s) - opStartTime ))
                local preSleepRemaining=$(( maxBudget - preSleepElapsed ))
                if [ "$preSleepRemaining" -le 0 ]; then
                    echo "Operation budget of ${maxBudget}s exceeded after ${preSleepElapsed}s, exiting early." >&2
                    return 2
                fi
                if [ "$sleepDuration" -gt "$preSleepRemaining" ]; then
                    sleepDuration=$preSleepRemaining
                fi
            fi
            sleep $sleepDuration
        fi

        # Re-check budget after sleep and cap timeout accordingly
        if [ "${maxBudget}" -gt 0 ]; then
            local postSleepElapsed
            postSleepElapsed=$(( $(date +%s) - opStartTime ))
            if [ "$postSleepElapsed" -ge "$maxBudget" ]; then
                echo "Operation budget of ${maxBudget}s exceeded after ${postSleepElapsed}s, exiting early." >&2
                return 2
            fi
            local postSleepRemaining=$(( maxBudget - postSleepElapsed ))
            if [ "$effectiveTimeout" -gt "$postSleepRemaining" ]; then
                effectiveTimeout=$postSleepRemaining
            fi
        fi

        timeout $effectiveTimeout curl -fsSLv $url -o $filePath > $CURL_OUTPUT 2>&1
        if [ "$?" -ne 0 ]; then
            cat $CURL_OUTPUT
            # A timed-out curl leaves a partial file that would pass a file-exists check.
            rm -f "$filePath"
        fi

        # On the last attempt, do a final check so every retry gets a curl attempt
        if [ "$i" -eq "$retries" ]; then
            if ! ( eval "$checksToRun" ); then
                return 1
            fi
        fi
    done
}

# Usage: retrycmd_get_tarball <retries> <wait_sleep> <timeout_seconds> <tarball> <url> [max_budget_s=0]
# Backward-compatible with old 4-arg callers: <retries> <wait_sleep> <tarball> <url>
# When the 3rd arg is non-numeric (i.e. a file path), the old signature is assumed and timeout defaults to 60s.
# timeout_seconds: integer seconds only (do not use duration suffixes like 60s or 5m)
# max_budget_s: optional per-operation budget in seconds (0 = no cap). Ignored when CSE_STARTTIME_SECONDS is unset.
retrycmd_get_tarball() {
    local tar_retries=$1; local wait_sleep=$2
    case "$3" in
        ''|*[!0-9]*)
            # Non-numeric 3rd arg: old 4-arg signature <retries> <wait_sleep> <tarball> <url>
            local timeout=60; local tarball=$3; local url=$4; local max_budget=0
            ;;
        *)
            # Numeric 3rd arg: new 5-arg signature <retries> <wait_sleep> <timeout> <tarball> <url> [max_budget]
            local timeout=$3; local tarball=$4; local url=$5; local max_budget=${6:-0}
            ;;
    esac
    # Only apply a per-operation budget during real CSE runs; during VHD build (CSE_STARTTIME_SECONDS unset) use no cap.
    if [ -z "${CSE_STARTTIME_SECONDS:-}" ]; then
        max_budget=0
    fi
    local check_tarball_valid="[ -f \"$tarball\" ] && tar -tzf \"$tarball\""
    _retry_file_curl_internal "$tar_retries" "$wait_sleep" "$timeout" "$max_budget" "$tarball" "$url" "$check_tarball_valid"
}

# Usage: retrycmd_curl_file <retries> <wait_sleep> <timeout> <filepath> <url> [max_budget_s=0]
# max_budget_s: optional per-operation budget in seconds (0 = no cap). Ignored when CSE_STARTTIME_SECONDS is unset.
retrycmd_curl_file() {
    local curl_retries=$1 wait_sleep=$2 timeout=$3 filepath=$4 url=$5 max_budget=${6:-0}
    # Only apply a per-operation budget during real CSE runs; during VHD build (CSE_STARTTIME_SECONDS unset) use no cap.
    if [ -z "${CSE_STARTTIME_SECONDS:-}" ]; then
        max_budget=0
    fi
    local check_file_exists="[ -f \"$filepath\" ]"
    _retry_file_curl_internal "$curl_retries" "$wait_sleep" "$timeout" "$max_budget" "$filepath" "$url" "$check_file_exists"
}

retrycmd_pull_from_registry_with_oras() {
    pull_retries=$1; wait_sleep=$2; target_folder=$3; url=$4
    shift 4  # Remove first 4 parameters, remaining parameters are extra oras flags
    echo "${pull_retries} retries"
    for i in $(seq 1 $pull_retries); do
        if [ "$i" -eq "$pull_retries" ]; then
            return 1
        fi
        if [ "$i" -gt 1 ]; then
            sleep $wait_sleep
        fi
        timeout 60 oras pull "$url" -o "$target_folder" --registry-config "${ORAS_REGISTRY_CONFIG_FILE}" "$@" > $ORAS_OUTPUT 2>&1
        if [ "$?" -eq 0 ]; then
            return 0
        else
            cat $ORAS_OUTPUT
        fi
    done
}

retrycmd_get_tarball_from_registry_with_oras() {
    tar_retries=$1; wait_sleep=$2; tarball=$3; url=$4
    if [ -f "$tarball" ] && tar -tzf "$tarball" > /dev/null 2>&1; then
        # skip if tarball exists and is valid
        return 0
    fi

    tar_folder=$(dirname "$tarball")
    retrycmd_pull_from_registry_with_oras "$tar_retries" "$wait_sleep" "$tar_folder" "$url"
}

retrycmd_cp_oci_layout_with_oras() {
    retries=$1; wait_sleep=$2; path=$3; tag=$4; url=$5
    mkdir -p "$path"
    echo "${retries} retries"
    for i in $(seq 1 $retries); do
        if [ "$i" -eq "$retries" ]; then
            echo "Failed to oras cp $url to $path:$tag after $retries attempts"
            return $ERR_PULL_POD_INFRA_CONTAINER_IMAGE
        else
            if [ "$i" -gt 1 ]; then
                sleep $wait_sleep
            fi
            timeout 120 oras cp "$url" "$path:$tag" --to-oci-layout --from-registry-config ${ORAS_REGISTRY_CONFIG_FILE} > $ORAS_OUTPUT 2>&1
            if [ "$?" -ne 0 ]; then
                cat $ORAS_OUTPUT
            else
                return 0
            fi
        fi
    done
}

retrycmd_get_aad_access_token() {
    retries=$1; wait_sleep=$2; url=$3
    for i in $(seq 1 $retries); do
        response=$(timeout 60 curl -v -s -H "Metadata:true" --noproxy "*" "$url" -w "\n%{http_code}")
        ACCESS_TOKEN_OUTPUT=$(echo "$response" | sed '$d')
        http_code=$(echo "$response" | tail -n1)
        if [ -n "$ACCESS_TOKEN_OUTPUT" ] && [ "$http_code" -eq 200 ]; then
            echo "$ACCESS_TOKEN_OUTPUT"
            return 0
        fi
        sleep $wait_sleep
    done
    if [ -n "$http_code" ]; then
        echo "failed to retrieve kubelet identity token from IMDS, http code: $http_code, msg: $ACCESS_TOKEN_OUTPUT"
        return $ERR_ORAS_PULL_UNAUTHORIZED
    fi
    echo "timeout waiting for IMDS response to retrieve kubelet identity token"
    return $ERR_ORAS_IMDS_TIMEOUT
}

retrycmd_get_refresh_token_for_oras() {
    retries=$1; wait_sleep=$2; acr_url=$3; tenant_id=$4; ACCESS_TOKEN=$5
    for i in $(seq 1 $retries); do
        REFRESH_TOKEN_OUTPUT=$(timeout 60 curl -v -s -X POST -H "Content-Type: application/x-www-form-urlencoded" \
            -d "grant_type=access_token&service=$acr_url&tenant=$tenant_id&access_token=$ACCESS_TOKEN" \
            https://$acr_url/oauth2/exchange)
        if [ -n "$REFRESH_TOKEN_OUTPUT" ]; then
            echo "$REFRESH_TOKEN_OUTPUT"
            return 0
        fi
        sleep $wait_sleep
    done
    return $ERR_ORAS_PULL_NETWORK_TIMEOUT
}

retrycmd_oras_login() {
    retries=$1; wait_sleep=$2; acr_url=$3; REFRESH_TOKEN=$4
    for i in $(seq 1 $retries); do
        ORAS_LOGIN_OUTPUT=$(oras login "$acr_url" --identity-token-stdin --registry-config "${ORAS_REGISTRY_CONFIG_FILE}" <<< "$REFRESH_TOKEN" 2>&1)
        exit_code=$?
        if [ "$exit_code" -eq 0 ]; then
            echo "$ORAS_LOGIN_OUTPUT"
            return 0
        fi
        sleep "$wait_sleep"
    done
    return $exit_code
}

retrycmd_can_oras_ls_acr_anonymously() {
    retries=$1; wait_sleep=$2; acr_url=$3

    for i in $(seq 1 $retries); do
        # Logout first to ensure insufficient ABAC token won't affect anonymous judging
        oras logout "$acr_url" --registry-config "${ORAS_REGISTRY_CONFIG_FILE}" 2>/dev/null || true
        output=$(timeout 60 oras repo ls "$acr_url" --registry-config "$ORAS_REGISTRY_CONFIG_FILE" 2>&1)
        if [ "$?" -eq 0 ]; then
            echo "acr is anonymously reachable"
            return 0
        fi
        # shellcheck disable=SC3010,SC3014
        if [[ "$output" == *"unauthorized: authentication required"* ]]; then
            echo "ACR is not anonymously reachable: $output"
            return 1
        fi
    done
    echo "unexpected response from acr: $output"
    return $ERR_ORAS_PULL_NETWORK_TIMEOUT
}

# base systemctl retry command, should not be called directly - use systemctl_restart, systemctl_stop, systemctl_disable, systemctl_enable
_systemctl_retry_svc_operation() {
    retries=$1; wait_sleep=$2; timeout=$3 operation=$4 svcname=$5 shouldLogRetryInfo=${6:-false}
    for i in $(seq 1 $retries); do
        timeout $timeout systemctl daemon-reload
        timeout $timeout systemctl $operation $svcname && break || \
        if [ $i -eq $retries ]; then
            return 1
        else
          if [ "$shouldLogRetryInfo" = "true" ]; then
              systemctl status $svcname --no-pager -l
              journalctl -u $svcname
          fi
            sleep $wait_sleep
        fi
    done
}

systemctl_restart() {
    _systemctl_retry_svc_operation "$1" "$2" "$3" "restart" "$4" true
}

systemctl_restart_no_block() {
    _systemctl_retry_svc_operation "$1" "$2" "$3" "restart --no-block" "$4" true
}

systemctl_stop() {
    _systemctl_retry_svc_operation "$1" "$2" "$3" "stop" "$4"
}

systemctl_disable() {
    _systemctl_retry_svc_operation "$1" "$2" "$3" "disable" "$4"
}

systemctl_enable() {
    _systemctl_retry_svc_operation "$1" "$2" "$3" "enable" "$4"
}

systemctlEnableAndStart() {
    service=$1; timeout=$2
    systemctl_restart 100 5 $timeout $service
    RESTART_STATUS=$?
    if [ $RESTART_STATUS -ne 0 ]; then
        echo "$service could not be started"
        systemctl status $service --no-pager -l > /var/log/azure/$service-status.log || true
        return 1
    fi
    if ! retrycmd_if_failure 120 5 25 systemctl enable $service; then
        echo "$service could not be enabled by systemctl"
        systemctl status $service --no-pager -l > /var/log/azure/$service-status.log || true
        return 1
    fi
}

systemctlEnableAndStartNoBlock() {
    local service=$1 timeout=$2

    if ! retrycmd_if_failure 120 5 25 systemctl enable --no-reload "$service"; then
        echo "$service could not be enabled by systemctl"
        systemctl status "$service" --no-pager -l > "/var/log/azure/$service-status.log" || true
        return 1
    fi

    if ! systemctl_restart_no_block 100 5 "$timeout" "$service"; then
        echo "$service could not be enqueued for startup"
        systemctl status "$service" --no-pager -l > "/var/log/azure/$service-status.log" || true
        return 1
    fi
}

checkServiceHealth() {
    local service=$1
    local state=$(systemctl show -p ActiveState --value "$service")

    if [ "$state" = "active" ]; then
       return 0
    fi

    systemctl status "$service" --no-pager -l > "/var/log/azure/$service-status.log" || true

    if [ "$state" = "failed" ]; then
        echo "$service is in a failed state"
        return 1
    elif [ "$state" = "activating" ]; then
        echo "$service is still activating, continuing anyway..."
    fi
}

waitForContainerdReady() {
    local ret=0

    echo "Waiting for containerd to become ready..."
    retrycmd_if_failure 240 0.1 1 bash -c 'ctr version >/dev/null 2>&1'
    ret=$?
    if [ "$ret" -ne 0 ]; then
        echo "containerd did not become ready"
        systemctl status containerd --no-pager -l > /var/log/azure/containerd-status.log || true
        return 1
    fi
}

# A unit that isn't installed is not an error, a unit that resists stop/disable is.
# The optional second argument enables SSH telemetry without changing other callers.
systemctlDisableAndStop() {
    systemctlStop "$1" "${2:-}" true
}

# SSH uses a persistent condition instead of changing the distribution's boot activation.
systemctlStop() {
    local unit=$1 attempt_id=${2:-} result=0
    local disable=${3:-false}
    local cat_result=0 stop_result=null disable_result=null
    local start_time
    if [ -n "$attempt_id" ]; then
        start_time=$(date -u +"%F %T.%3N")
        emitSSHDisableEvent "$attempt_id" Started "$unit" "$start_time" null '{}' ||
            echo "WARNING: could not emit SSH disable start event for $unit" >&2
    fi
    if systemctl cat "$unit" &>/dev/null; then
        stop_result=0
        systemctl_stop 20 5 25 "$unit" || { stop_result=$?; echo "$unit could not be stopped"; result=1; }
        if [ "$disable" = true ]; then
            disable_result=0
            systemctl_disable 20 5 25 "$unit" || { disable_result=$?; echo "$unit could not be disabled"; result=1; }
        fi
    else
        cat_result=$?
    fi
    if [ -n "$attempt_id" ]; then
        local details
        if details=$(jq -cn \
                        --argjson results "[$cat_result,$stop_result,$disable_result]" \
                        '$results | {CatExitCode: .[0], StopExitCode: .[1], DisableExitCode: .[2], Skipped: (.[0] != 0)}'); then
            emitSSHDisableEvent "$attempt_id" Completed "$unit" "$start_time" "$result" "$details" ||
                echo "WARNING: could not emit SSH disable result event for $unit" >&2
        else
            echo "WARNING: could not serialize SSH disable result for $unit" >&2
        fi
    fi
    return "$result"
}

emitSSHDisableEvent() {
        local task="AKS.CSE.disableSSH" event_file
        [ -z "$3" ] || task="${task}.unit"
    mkdir -p "$EVENTS_LOGGING_DIR" || return 1
    event_file=$(mktemp "${EVENTS_LOGGING_DIR%/}/../.ssh-disable.XXXXXX") || return 1
    if ! jq -cn \
                --arg Timestamp "$4" --arg OperationId "$(date -u +"%F %T.%3N")" --arg TaskName "$task" \
                --arg AttemptId "$1" --arg Phase "$2" --arg Unit "$3" \
                --argjson ExitCode "$5" --argjson Details "$6" \
                '{Timestamp: $Timestamp, OperationId: $OperationId, TaskName: $TaskName, Version: "1.23", EventPid: 0, EventTid: 0,
          EventLevel: (if ($ExitCode // 0) != 0 then "Error" else "Informational" end),
                    Message: ({AttemptId: $AttemptId, Phase: $Phase, Unit: $Unit,
                        ExitCode: $ExitCode, SchemaVersion: 1} + $Details | tojson)}' > "$event_file" ||
        ! mv "$event_file" "${EVENTS_LOGGING_DIR%/}/$(date +%s%N)${BASHPID:-$$}${RANDOM}.json"; then
        rm -f "$event_file"
        return 1
    fi
}

# Like systemctlDisableAndStop, but also reset-failed so a unit we tear down and never start
# isn't left in systemd "failed" state for node-health checks -- e.g. the vendor
# compute-domain-kubelet-plugin.service the dra-driver deb auto-starts (and fails) on x86 managed-DRA.
systemctlDisableStopAndResetFailed() {
    systemctlDisableAndStop "$1"
    if systemctl cat "$1" &>/dev/null; then
        systemctl reset-failed "$1" 2>/dev/null || true
    fi
}

# return true if a >= b
semverCompare() {
    local VERSION_A
    local VERSION_B
    local sorted
    local highestVersion

    VERSION_A=$(printf "%s" "$1" | cut -d "+" -f 1 | cut -d "~" -f 1)
    VERSION_B=$(printf "%s" "$2" | cut -d "+" -f 1 | cut -d "~" -f 1)

    [ "${VERSION_A}" = "${VERSION_B}" ] && return 0
    sorted=$(printf "%s\n%s\n" "${VERSION_A}" "${VERSION_B}" | sort -V)
    highestVersion=$(printf "%s\n" "${sorted}" | tail -n 1)
    [ "${VERSION_A}" = "${highestVersion}" ] && return 0
    return 1
}

get_ubuntu_release() {
    local ubuntu_release

    if [ -r /etc/os-release ]; then
        ubuntu_release="$(awk -F= '$1 == "VERSION_ID" { gsub(/"/, "", $2); print $2; exit }' /etc/os-release)"
        if [ -n "$ubuntu_release" ]; then
            echo "$ubuntu_release"
            return 0
        fi
    fi

    if command -v lsb_release >/dev/null 2>&1; then
        lsb_release -r -s 2>/dev/null || true
        return 0
    fi

    echo ""
}

# Return 0 when the running Ubuntu kernel still needs the Copy Fail / DirtyFrag /
# Fragnesia module deny mitigation. Future Ubuntu releases are not in scope by
# default; add them explicitly only if they ship a vulnerable kernel. If release
# detection fails, keep the mitigation enabled.
ubuntuKernelNeedsVulnerableModuleMitigation() {
    local ubuntu_release
    local kernel_release
    local fixed_kernel

    ubuntu_release="$(get_ubuntu_release)"
    kernel_release="$(uname -r 2>/dev/null || echo "")"

    if [ -z "$ubuntu_release" ]; then
        echo "Unable to detect Ubuntu release; keeping vulnerable kernel module mitigation enabled"
        return 0
    fi

    if [ -z "$kernel_release" ]; then
        echo "Unable to detect Ubuntu kernel version; keeping vulnerable kernel module mitigation enabled"
        return 0
    fi

    case "$ubuntu_release" in
        20.04)
            # Only linux-azure-fips 5.4 has a verified Focal fix for all applicable CVEs.
            if printf '%s\n' "$kernel_release" | grep -Eq '^5\.4\.0-[0-9]+-azure-fips$'; then
                fixed_kernel="5.4.0-1164-azure-fips"
            else
                echo "Ubuntu 20.04 remains in scope for Copy Fail / DirtyFrag / Fragnesia vulnerable kernel module mitigation on ${kernel_release}"
                return 0
            fi
            ;;
        22.04)
            case "$kernel_release" in
                # azure-fde (CVM) and azure-fips share the azure kernel ABI and fix threshold.
                *-azure|*-azure-fde|*-azure-fips) fixed_kernel="5.15.0-1116-azure" ;;
                *-generic) fixed_kernel="5.15.0-181-generic" ;;
                *)
                    echo "Unknown Ubuntu 22.04 kernel flavor '${kernel_release}'; keeping vulnerable kernel module mitigation enabled"
                    return 0
                    ;;
            esac
            ;;
        24.04)
            case "$kernel_release" in
                # azure-fde (CVM) and azure-fips share the azure kernel ABI and fix threshold.
                *-azure|*-azure-fde|*-azure-fips) fixed_kernel="6.8.0-1058-azure" ;;
                *-generic) fixed_kernel="6.8.0-124-generic" ;;
                *)
                    echo "Unknown Ubuntu 24.04 kernel flavor '${kernel_release}'; keeping vulnerable kernel module mitigation enabled"
                    return 0
                    ;;
            esac
            ;;
        *)
            echo "Ubuntu release '${ubuntu_release}' is not in the Copy Fail / DirtyFrag / Fragnesia mitigation scope; skipping vulnerable kernel module mitigation"
            return 1
            ;;
    esac

    if semverCompare "$kernel_release" "$fixed_kernel"; then
        echo "Ubuntu ${ubuntu_release} kernel ${kernel_release} includes Copy Fail / DirtyFrag / Fragnesia fixes; skipping vulnerable kernel module mitigation"
        return 1
    fi

    echo "Ubuntu ${ubuntu_release} kernel ${kernel_release} is older than fixed kernel ${fixed_kernel}; keeping vulnerable kernel module mitigation enabled"
    return 0
}

getCPUArch() {
    arch=$(uname -m)
    # shellcheck disable=SC3010,SC3014
    if [[ ${arch,,} == "aarch64" || ${arch,,} == "arm64"  ]]; then
        echo "arm64"
    else
        echo "amd64"
    fi
}

getSystemdArch() {
    local seArch=$(getCPUArch)
    case ${seArch} in
        amd64) echo x86-64 ;;
        *) echo "${seArch}" ;;
    esac
}

maskKubeletSysextUpholds() {
    local dropinDir="/etc/systemd/system/multi-user.target.d"
    local dropinPath="${dropinDir}/10-kubelet-kubelet.conf"

    # AgentBaker owns kubelet activation, so suppress the sysext policy that starts it before CSE writes its configuration.
    if ! mkdir -p "${dropinDir}"; then
        echo "Failed to create kubelet sysext systemd drop-in directory ${dropinDir}" >&2
        return 1
    fi
    if ! ln -sfn /dev/null "${dropinPath}"; then
        echo "Failed to mask kubelet sysext systemd drop-in ${dropinPath}" >&2
        return 1
    fi
}

isARM64() {
    if [ "$(getCPUArch)" = "arm64" ]; then
        echo 1
    else
        echo 0
    fi
}

isRegistryUrl() {
    local binary_url=$1
    # regex copied from https://github.com/opencontainers/distribution-spec/blob/main/spec.md#pull
    registry_regex='^[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*(\/[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*)*:[a-zA-Z0-9_][a-zA-Z0-9._-]{0,127}$'
    # shellcheck disable=SC3010
    if [[ ${binary_url} =~ $registry_regex ]]; then # check if the binary_url is in the format of mcr.microsoft.com/componant/binary:1.0"
        return 0 # true
    fi
    return 1 # false
}

logs_to_events() {
    # local vars here allow for nested function tracking
    # installContainerRuntime for example
    local task=$1; shift
    # The name must stay digits-only for WALinuxAgent to collect it. A nanosecond
    # timestamp plus the emitting process's PID is unique by construction: two live
    # processes cannot share a PID, and two forks of date cannot share a nanosecond.
    local eventsFileName="$(date +%s%N)${BASHPID}"

    local startTime=$(date +"%F %T.%3N")
    ${@}
    ret=$?
    local endTime=$(date +"%F %T.%3N")

    # arg names are defined by GA and all these are required to be correctly read by GA
    # EventPid, EventTid are required to be int. No use case for them at this point.
    json_string=$( jq -n \
        --arg Timestamp   "${startTime}" \
        --arg OperationId "${endTime}" \
        --arg Version     "1.23" \
        --arg TaskName    "${task}" \
        --arg EventLevel  "Informational" \
        --arg Message     "Completed: $*" \
        --arg EventPid    "0" \
        --arg EventTid    "0" \
        '{Timestamp: $Timestamp, OperationId: $OperationId, Version: $Version, TaskName: $TaskName, EventLevel: $EventLevel, Message: $Message, EventPid: $EventPid, EventTid: $EventTid}'
    )

    mkdir -p ${EVENTS_LOGGING_DIR}
    echo ${json_string} > ${EVENTS_LOGGING_DIR}${eventsFileName}.json

    # this allows an error from the command at ${@} to be returned and correct code assigned in cse_main
    if [ "$ret" -ne 0 ]; then
      return $ret
    fi
}

# Immutable linux/amd64 config blob path of oss/kubernetes/pause:3.6 on MCR. MCR answers a
# blob GET with a redirect to the regional data endpoint that serves image layers to this node.
MCR_DATA_DISCOVERY_PATH="/v2/oss/kubernetes/pause/blobs/sha256:7b178dc69474dd40a6471673c620079746e086c341b373fa723c09e043a5b911"

# Requests $2 and prints nothing when it is reachable, or "$1: curl exit <rc>" when it is not.
# Further arguments go to curl. Any HTTP response counts as reachable: this detects network
# blocking, not service health. Raw curl stderr is discarded so malformed proxy URLs cannot leak
# credentials and multi-KB TLS errors cannot truncate WALinuxAgent's event message JSON.
probeEgressEndpoint() {
    local label=$1 url=$2 rc=0
    shift 2
    curl -sS -I -m 5 "$@" "$url" >/dev/null 2>&1 || rc=$?
    if [ "$rc" -ne 0 ]; then
        printf '%s: curl exit %d\n' "$label" "$rc"
    fi
}

# Probes the regional *.data.<mcr_base> endpoint this node is redirected to. Only the host is kept,
# because the redirect carries a signed URL that must not reach telemetry. $1 is the MCR host;
# writes the discovered URL to $2 when probed, or a discovery-incomplete reason to $3 when no valid
# regional redirect is returned. Provisioning scripts that source these helpers can run under set -x
# (cse_main.sh does), and traced assignments would write the signed redirect to stderr. The capture
# runs in a subshell with xtrace off and returns only the sanitized host or status.
probeMcrDataEndpoint() {
    local mcr_base=$1 checked_file=$2 incomplete_file=$3 result status detail
    result=$(
        set +x
        local meta="" rc=0 http_code="" redirect_url="" host="" label=""
        meta=$(curl -sS -m 5 -o /dev/null -w '%{http_code}|%{redirect_url}' "https://${mcr_base}${MCR_DATA_DISCOVERY_PATH}" 2>/dev/null) || rc=$?
        if [ "$rc" -ne 0 ]; then
            printf 'incomplete|curl exit %d\n' "$rc"
            exit 0
        fi
        http_code=${meta%%|*}
        redirect_url=${meta#*|}
        if [ "$redirect_url" = "$meta" ]; then
            redirect_url=""
        fi
        host=${redirect_url#https://}
        if [ "$host" = "$redirect_url" ]; then
            case "$http_code" in
                [0-9][0-9][0-9]) printf 'incomplete|HTTP %s without https redirect\n' "$http_code" ;;
                *) printf 'incomplete|no https redirect\n' ;;
            esac
            exit 0
        fi
        host=${host%%[/?#]*}
        host=${host,,}
        label=${host%".data.${mcr_base}"}
        if [ "$label" = "$host" ]; then
            printf 'incomplete|unexpected redirect host\n'
            exit 0
        fi
        LC_ALL=C # keeps [a-z] byte-ranged so only ASCII labels match, as the old anchored regex did
        case $label in
            (''|*[!a-z0-9-]*) printf 'incomplete|invalid redirect host\n'; exit 0 ;;
        esac
        printf 'host|%s\n' "$host"
    )
    status=${result%%|*}
    detail=${result#*|}
    if [ "$status" = "host" ] && [ -n "$detail" ]; then
        printf 'https://%s\n' "$detail" > "$checked_file"
        probeEgressEndpoint "https://${detail}" "https://${detail}"
    else
        printf 'https://*.data.%s: %s\n' "$mcr_base" "${detail:-discovery failed}" > "$incomplete_file"
    fi
}

# Returns 0 when $1 (a DNS hostname) matches an entry in $no_proxy or $NO_PROXY using libcurl's
# hostname-bypass semantics (non-empty lowercase no_proxy takes precedence over NO_PROXY, literal
# "*" matches all hosts, comma delimiters with surrounding horizontal whitespace trimmed, exact host
# or leading-dot/domain suffix; curl does not parse :port suffixes in NO_PROXY).
hostMatchesNoProxy() {
    local host=${1,,} no_proxy_list="${no_proxy:-${NO_PROXY:-}}" entry
    local -a entries
    host=${host%.}
    [ -n "$no_proxy_list" ] || return 1
    [ "$no_proxy_list" != "*" ] || return 0
    IFS=',' read -r -a entries <<< "$no_proxy_list"
    for entry in "${entries[@]}"; do
        entry=${entry#"${entry%%[![:blank:]]*}"}
        entry=${entry%"${entry##*[![:blank:]]}"}
        [ -n "$entry" ] || continue
        entry=${entry,,}
        entry=${entry#.}
        entry=${entry%.}
        [ -n "$entry" ] || continue
        case "$host" in
            "$entry"|*."$entry") return 0 ;;
        esac
    done
    return 1
}

# Probes the MCR CDN alias while keeping mcr.microsoft.com for SNI and TLS certificate validation.
# Curl evaluates NO_PROXY against the request URL hostname (mcr.microsoft.com), not the --connect-to
# target, so evaluate NO_PROXY against the alias itself and override curl's proxy decision to match.
probeMcrCdnAlias() {
    local label=$1 alias_host="mcr-0001.mcr-msedge.net"
    local -a curl_args=(--connect-to "mcr.microsoft.com:443:${alias_host}:443")
    if hostMatchesNoProxy "$alias_host"; then
        curl_args+=(--noproxy "mcr.microsoft.com")
    elif hostMatchesNoProxy "mcr.microsoft.com"; then
        # mcr.microsoft.com is bypassed but the alias is not, so clear NO_PROXY/no_proxy for this probe
        # (safer than --noproxy "" across older libcurl builds).
        (
            unset NO_PROXY no_proxy
            probeEgressEndpoint "$label" https://mcr.microsoft.com "${curl_args[@]}"
        )
        return
    fi
    probeEgressEndpoint "$label" https://mcr.microsoft.com "${curl_args[@]}"
}

# Mirrors the endpoints that node-problem-detector's EgressBlocked check probes, so a node that
# boots behind a firewall leaves a record in its provisioning telemetry. It records the result as
# an event and always succeeds: the outbound check remains the only egress gate on provisioning.
# Probes run in parallel with a single attempt each to keep provisioning time flat.
# $1 is the Azure cloud environment name resolved by cse_start.sh from IMDS compute.azEnvironment
# or the configured fallback (TARGET_ENVIRONMENT / sovereign LOCATION). An unknown or empty cloud
# records a skipped check.
checkEgressEndpoints() {
    local az_environment start_time results_dir i blocked checked incomplete level event_file eventsFileName mcr_base probe_mcr_data=false
    local -a urls pids=()
    start_time=$(date +"%F %T.%3N")
    az_environment=${1:-}
    az_environment=${az_environment^^}
    mcr_base="${MCR_REPOSITORY_BASE:-}"
    mcr_base="${mcr_base%/}"
    mcr_base="${mcr_base,,}"
    case "$az_environment" in
        AZURECLOUD | AZUREPUBLICCLOUD)
            mcr_base="${mcr_base:-mcr.microsoft.com}"
            [ "$mcr_base" != "mcr.microsoft.com" ] || urls=(https://mcr-0001.mcr-msedge.net)
            urls+=("https://${mcr_base}" https://login.microsoftonline.com https://management.azure.com https://packages.microsoft.com https://acs-mirror.azureedge.net/acs-mirror/healthz https://packages.aks.azure.com/acs-mirror/healthz)
            probe_mcr_data=true ;;
        AZUREUSGOVERNMENT | AZUREUSGOVERNMENTCLOUD)
            mcr_base="${mcr_base:-mcr.microsoft.com}"
            urls=("https://${mcr_base}" https://login.microsoftonline.us https://management.usgovcloudapi.net https://packages.microsoft.com https://acs-mirror.azureedge.net/acs-mirror/healthz https://packages.aks.azure.com/acs-mirror/healthz)
            probe_mcr_data=true ;;
        AZURECHINACLOUD)
            mcr_base="${mcr_base:-mcr.azure.cn}"
            urls=("https://${mcr_base}" https://mcr.azk8s.cn https://login.chinacloudapi.cn https://management.chinacloudapi.cn https://packages.microsoft.com https://mirror.azk8s.cn) ;;
        AZUREGERMANCLOUD)
            mcr_base="${mcr_base:-mcr.microsoft.com}"
            urls=("https://${mcr_base}" https://login.microsoftonline.de https://management.microsoftazure.de https://packages.microsoft.com https://acs-mirror.azureedge.net/acs-mirror/healthz https://packages.aks.azure.com/acs-mirror/healthz)
            probe_mcr_data=true ;;
        *)
            urls=() ;;
    esac

    results_dir=$(mktemp -d) || return 0
    for i in "${!urls[@]}"; do
        case "${urls[$i]}" in
            # The CDN alias serves the registry certificate, so connect through it as mcr.microsoft.com.
            https://mcr-0001.mcr-msedge.net)
                probeMcrCdnAlias "${urls[$i]}" ;;
            *)
                probeEgressEndpoint "${urls[$i]}" "${urls[$i]}" ;;
        esac > "${results_dir}/blocked.${i}" &
        pids+=($!)
    done
    if [ "$probe_mcr_data" = "true" ]; then
        probeMcrDataEndpoint "$mcr_base" "${results_dir}/checked.data" "${results_dir}/incomplete.data" > "${results_dir}/blocked.data" &
        pids+=($!)
    fi
    # Wait only for these probes. A bare wait would also block on unrelated background jobs.
    [ "${#pids[@]}" -eq 0 ] || wait "${pids[@]}"

    blocked=$({ cat /dev/null "${results_dir}"/blocked.* 2>/dev/null || true; } | jq -R -s -c 'split("\n") | map(select(length > 0))')
    checked=$(
        {
            [ "${#urls[@]}" -eq 0 ] || printf '%s\n' "${urls[@]}"
            [ ! -f "${results_dir}/checked.data" ] || cat "${results_dir}/checked.data"
        } | jq -R -s -c 'split("\n") | map(select(length > 0))'
    )
    incomplete=$({ [ ! -f "${results_dir}/incomplete.data" ] || cat "${results_dir}/incomplete.data"; } | jq -R -s -c 'split("\n") | map(select(length > 0))')
    rm -rf "$results_dir"
    level=Informational
    [ "${blocked:-[]}" = "[]" ] || level=Error

    # The name must stay digits-only for WALinuxAgent to collect it.
    eventsFileName="$(date +%s%N)${BASHPID}"
    mkdir -p "$EVENTS_LOGGING_DIR" || return 0
    event_file=$(mktemp "${EVENTS_LOGGING_DIR%/}/../.egress-check.XXXXXX") || return 0
    if ! jq -cn \
            --arg Timestamp "$start_time" --arg OperationId "$(date +"%F %T.%3N")" --arg EventLevel "$level" \
            --arg AzEnvironment "$az_environment" --argjson Checked "${checked:-[]}" \
            --argjson Blocked "${blocked:-[]}" --argjson Incomplete "${incomplete:-[]}" \
            '{Timestamp: $Timestamp, OperationId: $OperationId, TaskName: "AKS.CSE.egressCheck", Version: "1.23", EventPid: 0, EventTid: 0,
              EventLevel: $EventLevel,
              Message: ({AzEnvironment: $AzEnvironment, Checked: $Checked, Blocked: $Blocked, Skipped: ($Checked | length == 0), Incomplete: $Incomplete, SchemaVersion: 1} | tojson)}' > "$event_file" ||
        ! mv "$event_file" "${EVENTS_LOGGING_DIR%/}/${eventsFileName}.json"; then
        rm -f "$event_file"
        echo "WARNING: could not record the egress endpoint check result" >&2
    fi
    return 0
}

# Cache file for IMDS instance metadata to avoid redundant network calls.
# The IMDS endpoint provides VM metadata that doesn't change during provisioning,
# so we can safely cache it for the duration of CSE execution.
IMDS_INSTANCE_METADATA_CACHE_FILE="/opt/azure/containers/imds_instance_metadata_cache.json"

# Fetches IMDS instance metadata and caches it to a file.
# Exits with ERR_IMDS_FETCH_FAILED on failure.
# The cache is stored in IMDS_INSTANCE_METADATA_CACHE_FILE.
fetch_and_cache_imds_instance_metadata() {
    set -x
    # If cache file already exists and is valid, skip fetching
    if [ -f "$IMDS_INSTANCE_METADATA_CACHE_FILE" ]; then
        # Validate the cache file contains valid JSON
        if jq -e . "$IMDS_INSTANCE_METADATA_CACHE_FILE" > /dev/null 2>&1; then
            echo "IMDS instance metadata cache already exists and is valid"
            return 0
        else
            echo "IMDS instance metadata cache exists but is invalid, refetching"
            rm -f "$IMDS_INSTANCE_METADATA_CACHE_FILE"
        fi
    fi

    local body
    body=$(curl -fsSL -H "Metadata: true" --noproxy "*" --retry 20 --retry-delay 2 --retry-connrefused --connect-timeout 5 --max-time 60 "http://169.254.169.254/metadata/instance?api-version=2021-02-01")
    if [ "$?" -ne 0 ]; then
        echo "Failed to fetch IMDS instance metadata"
        exit $ERR_IMDS_FETCH_FAILED
    fi

    # Validate response is valid JSON before caching
    if ! echo "$body" | jq -e . > /dev/null 2>&1; then
        echo "IMDS response is not valid JSON"
        exit $ERR_IMDS_FETCH_FAILED
    fi

    echo "$body" > "$IMDS_INSTANCE_METADATA_CACHE_FILE"
    echo "IMDS instance metadata cached successfully"
}

# Retrieves IMDS network interface metadata from the cached instance metadata.
# The /metadata/instance endpoint contains both compute and network data,
# so we extract .network.interface from the instance metadata cache.
# Outputs:
#   The JSON network interface array
# Returns:
#   0 on success, non-zero on failure
get_imds_network_metadata() {
    local network_metadata=""
    network_metadata=$(jq -r '.network.interface' "$IMDS_INSTANCE_METADATA_CACHE_FILE")
    echo "$network_metadata"
}

# Retrieves the primary NIC's private IPv4 address from IMDS instance metadata.
# Outputs:
#   The private IPv4 address or empty string if not found.
# Returns:
#   0 on success, non-zero on failure
get_primary_nic_ip() {
    local primary_ip=""
    primary_ip=$(jq -r '.network.interface[0].ipv4.ipAddress[0].privateIpAddress // ""' "$IMDS_INSTANCE_METADATA_CACHE_FILE")
    echo "$primary_ip"
}

# Retrieves a VM tag value from the cached IMDS instance metadata.
# Arguments:
#   $1 - tag_name: The name of the tag to look up (case-sensitive match)
#   $2 - case_insensitive_name: Optional. If "true", performs case-insensitive name matching
#   $3 - case_insensitive_value: Optional. If "true", performs case-insensitive value matching for "true"
# Outputs:
#   The tag value (lowercased) or empty string if not found.
#   For case_insensitive_value="true", outputs "true" or "false" based on whether value matches "true" case-insensitively.
# Returns:
#   0 on success, 1 if cache file doesn't exist or tag not found
get_imds_vm_tag_value() {
    local tag_name="$1"
    local tag_value
    tag_value=$(jq -r --arg name "$tag_name" '.compute.tagsList | map(select(.name | test($name; "i")))[0].value // "false" | test("true"; "i")' "$IMDS_INSTANCE_METADATA_CACHE_FILE")
    # Output lowercase value for consistency
    echo "${tag_value,,}"
}

isAmdAmaEnabledNode() {
    local sku_name
    sku_name=$(get_compute_sku)
    if [ "$sku_name" = "Standard_NM16ads_MA35D" ] || [ "$sku_name" = "Standard_NM320ads_MA35D" ]; then
        return 0
    fi
    return 1
}

should_skip_nvidia_drivers() {
    set -x
    # Case-insensitive match for both tag name and value
    local should_skip
    should_skip=$(get_imds_vm_tag_value "SkipGpuDriverInstall")
    echo "$should_skip"
}

should_disable_kubelet_serving_certificate_rotation() {
    set -x
    local should_disable
    should_disable=$(get_imds_vm_tag_value "aks-disable-kubelet-serving-certificate-rotation")
    echo "$should_disable"
}

should_skip_binary_cleanup() {
    set -x
    local should_skip
    should_skip=$(get_imds_vm_tag_value "SkipBinaryCleanup")
    echo "$should_skip"
}

should_enforce_kube_pmc_install() {
    set -x
    local should_enforce
    should_enforce=$(get_imds_vm_tag_value "ShouldEnforceKubePMCInstall")
    echo "$should_enforce"
}

should_e2e_mock_azure_china_cloud() {
    set -x
    local should_enforce
    should_enforce=$(get_imds_vm_tag_value "E2EMockAzureChinaCloud")
    echo "$should_enforce"
}

should_enable_managed_gpu_experience() {
    set -x
    local should_enforce
    should_enforce=$(get_imds_vm_tag_value "EnableManagedGPUExperience")
    echo "$should_enforce"
}

isMarinerOrAzureLinux() {
    local os=${1-$OS}
    local os_variant=${2-$OS_VARIANT}
    # ACL has ID=azurelinux but is Flatcar-based and does not necessarily match AzureLinux code paths
    if isACL "$os" "$os_variant"; then
        return 1
    fi
    if [ "$os" = "$MARINER_OS_NAME" ] || [ "$os" = "$MARINER_KATA_OS_NAME" ] || [ "$os" = "$AZURELINUX_OS_NAME" ] || [ "$os" = "$AZURELINUX_KATA_OS_NAME" ]; then
        return 0
    fi
    return 1
}

isAzureLinuxOSGuard() {
    local os=${1-$OS}
    local os_variant=${2-$OS_VARIANT}
    if [ "$os" = "$AZURELINUX_OS_NAME" ] && [ "$os_variant" = "$AZURELINUX_OSGUARD_OS_VARIANT" ]; then
        return 0
    fi
    return 1
}

isMariner() {
    local os=${1-$OS}
    if [ "$os" = "$MARINER_OS_NAME" ] || [ "$os" = "$MARINER_KATA_OS_NAME" ]; then
        return 0
    fi
    return 1
}

isAzureLinux() {
    local os=${1-$OS}
    local os_variant=${2-$OS_VARIANT}
    # ACL has ID=azurelinux but is Flatcar-based and does not necessarily match AzureLinux code paths
    if isACL "$os" "$os_variant"; then
        return 1
    fi
    if [ "$os" = "$AZURELINUX_OS_NAME" ] || [ "$os" = "$AZURELINUX_KATA_OS_NAME" ]; then
        return 0
    fi
    return 1
}

isAzureLinuxArm64BaseImage() {
    local os="$1"
    local cpu_arch="$2"
    local os_variant="$3"

    [ "$os" = "$AZURELINUX_OS_NAME" ] &&
        [ "$cpu_arch" = "arm64" ] &&
        [ -z "$os_variant" ]
}

isFlatcar() {
    local os=${1-$OS}
    if [ "$os" = "$FLATCAR_OS_NAME" ]; then
        return 0
    fi
    return 1
}

isACL() {
    local os=${1-$OS}
    local os_variant=${2-$OS_VARIANT}
    if [ "$os" = "$ACL_OS_NAME" ]; then
        return 0
    fi
    # Also match when OS is AZURELINUX with VARIANT_ID=AZURECONTAINERLINUX (new os-release format)
    if [ "$os" = "$AZURELINUX_OS_NAME" ] && [ "$os_variant" = "$ACL_OS_VARIANT" ]; then
        return 0
    fi
    return 1
}

isUbuntu() {
    local os=${1-$OS}
    if [ "$os" = "$UBUNTU_OS_NAME" ]; then
        return 0
    fi
    return 1
}

isMinimalImage() {
    if grep -q "minimal" <<< "$FEATURE_FLAGS"; then
        return 0
    fi
    return 1
}

evalPackageDownloadURL() {
    local url=${1:-}
    if [ -n "$url" ]; then
         eval "result=${url}"
         echo $result
         return
    fi
    echo ""
}

# Returns the JSON for the given package on the given OS and OS version.
getPackageJSON() {
    local package=$1
    local os=$2
    local osVersion=$3
    local osVariant=${4:-DEFAULT}
    local osLowerCase=${os,,}

    # By default, use the first match from these:
    # .downloadURIs.${osLowerCase}.${osVariant}/current
    # .downloadURIs.${osLowerCase}.current
    # .downloadURIs.default.current
    local search=".downloadURIs.${osLowerCase}.\"${osVariant}/current\" // .downloadURIs.${osLowerCase}.current // .downloadURIs.default.current"

    # For AZURELINUX, check the OS version (e.g. 3.0) prefixed with "v" before "current" (e.g. v3.0).
    if isMarinerOrAzureLinux "${os}"; then
        search=".downloadURIs.${osLowerCase}.\"${osVariant}/v${osVersion}\" // .downloadURIs.${osLowerCase}.\"v${osVersion}\" // ${search}"
    # For UBUNTU, check the OS version (e.g. 20.04) with no dots and prefixed with "r" before "current" (e.g. r2004).
    elif isUbuntu "${os}"; then
        search=".downloadURIs.${osLowerCase}.\"${osVariant}/r${osVersion//.}\" // .downloadURIs.${osLowerCase}.\"r${osVersion//.}\" // ${search}"
    fi

    # ACL is Flatcar-based; prefer ACL-specific entries, then fall back to Flatcar.
    if isACL "${os}" "${osVariant}"; then
        search=".downloadURIs.azurecontainerlinux.current // .downloadURIs.flatcar.current // .downloadURIs.default.current"
    fi

    jq -r -c "${search}" <<< "${package}"
}

# sets PACKAGE_VERSIONS to the versions of the package based on the os and osVersion
updatePackageVersions() {
    PACKAGE_VERSIONS=()
    readarray -t PACKAGE_VERSIONS < <(jq -r "if .versionsV2 == null then .versions // [] else .versionsV2 // [] | map(.latestVersion, .previousLatestVersion) end | .[] | values" <<< "$(getPackageJSON "$@")")
    return
}

# Get latestVersion for a given k8sVersion from components.json based on the os and osVersion
getLatestPkgVersionFromK8sVersion() {
    local k8sVersion="$1"
    local componentName="$2"

    k8sMajorMinorVersion="$(echo "$k8sVersion" | cut -d- -f1 | cut -d. -f1,2)"

    package=$(jq ".Packages" "$COMPONENTS_FILEPATH" | jq ".[] | select(.name == \"${componentName}\")")
    updatePackageVersions "${package}" "${@:3}"

    # shellcheck disable=SC3010,SC3014
    if [[ ${#PACKAGE_VERSIONS[@]} -eq 0 || ${PACKAGE_VERSIONS[0]} == "<SKIP>" ]]; then
        echo "INFO: ${componentName} package versions array is either empty or the first element is <SKIP>. Skipping ${componentName} installation."
        return 0
    fi

    # sort the array from highest to lowest version
    IFS=$'\n' sortedPackageVersions=($(sort -rV <<<"${PACKAGE_VERSIONS[*]}"))
    unset IFS

    PACKAGE_VERSION=${sortedPackageVersions[0]}
    for version in "${sortedPackageVersions[@]}"; do
        majorMinorVersion="$(echo "$version" | cut -d- -f1 | cut -d. -f1,2)"
        if [ $majorMinorVersion = $k8sMajorMinorVersion ]; then
            PACKAGE_VERSION=$version
            break
        fi
    done
    echo $PACKAGE_VERSION
}

getCredentialProviderVersion() {
    local k8sVersion="$1"
    local componentName
    # Older VHDs used the canonical name for legacy OCI binaries with a default
    # distro entry. Native packages/sysexts have only explicit distro entries.
    componentName=$(jq -r --arg name "azure-acr-credential-provider" '
        if any(.Packages[]; .name == $name and .downloadURIs.default == null) then
            $name
        else
            "\($name)-pmc"
        end
    ' "$COMPONENTS_FILEPATH") || return $?
    getLatestPkgVersionFromK8sVersion "$k8sVersion" "$componentName" "${@:2}"
}

# installs kube binary if cached
fallbackToKubeBinaryInstall() {
    packageName="${1:-}"
    packageVersion="${2:-}"
    local targetPath="${3:-/opt/bin/${packageName}}"
    if [ "${packageName}" = "kubelet" ] || [ "${packageName}" = "kubectl" ]; then
        if [ "${SHOULD_ENFORCE_KUBE_PMC_INSTALL}" = "true" ]; then
            echo "Kube PMC install is enforced, skipping fallback to kube binary install for ${packageName}"
            return 1
        elif [ -f "/opt/bin/${packageName}-${packageVersion}" ]; then
            mv "/opt/bin/${packageName}-${packageVersion}" "${targetPath}"
            chown root:root "${targetPath}"
            chmod 0755 "${targetPath}"
            rm -rf /opt/bin/"${packageName}"-* &
            return 0
        else
            echo "No binary fallback found for ${packageName} version ${packageVersion}"
            return 1
        fi
    fi
    return 1
}

# adds the specified LABEL_STRING (which should be in the form of 'label=value') to KUBELET_NODE_LABELS
addKubeletNodeLabel() {
    local LABEL_STRING=$1
    if grep -i "$LABEL_STRING" <<< "$KUBELET_NODE_LABELS" > /dev/null 2>&1; then
        echo "kubelet node label $LABEL_STRING is already present, nothing to add"
        return 0
    fi

    echo "adding label $LABEL_STRING to kubelet node labels..."
    if [ -n "$KUBELET_NODE_LABELS" ]; then
        KUBELET_NODE_LABELS="${KUBELET_NODE_LABELS},${LABEL_STRING}"
    else
        # node labels shouldn't ever be empty, but we guard against it to be safe
        KUBELET_NODE_LABELS=$LABEL_STRING
    fi
}

# removes the specified LABEL_STRING (which should be in the form of 'label=value') from KUBELET_NODE_LABELS
removeKubeletNodeLabel() {
    local LABEL_STRING=$1
    if grep -e ",${LABEL_STRING}" <<< "$KUBELET_NODE_LABELS" > /dev/null 2>&1; then
        KUBELET_NODE_LABELS="${KUBELET_NODE_LABELS/,${LABEL_STRING}/}"
    elif grep -e "${LABEL_STRING}," <<< "$KUBELET_NODE_LABELS" > /dev/null 2>&1; then
        KUBELET_NODE_LABELS="${KUBELET_NODE_LABELS/${LABEL_STRING},/}"
    elif grep -e "${LABEL_STRING}" <<< "$KUBELET_NODE_LABELS" > /dev/null 2>&1; then
        KUBELET_NODE_LABELS="${KUBELET_NODE_LABELS/${LABEL_STRING}/}"
    fi
}

# generate kubenode binary registry url from acs-mirror url
updateKubeBinaryRegistryURL() {
    # if rp already passes registry url, then directly use the registry url that rp passes
    # this path should have not catch for now, but keep it for future
    if [ -n "${KUBE_BINARY_URL}" ] && isRegistryUrl "${KUBE_BINARY_URL}"; then
        echo "KUBE_BINARY_URL is a registry url, will use it to pull the kube binary"
        KUBE_BINARY_REGISTRY_URL="${KUBE_BINARY_URL}"
    else
        # however, the kubelet and kubectl binary version may different with kubernetes version due to hotfix or beta
        # so that we still need to extract the binary version from kube_binary_url
        url_regex='https://[^/]+/kubernetes/v[0-9]+\.[0-9]+\..+/binaries/.+'

        if [ -n "${KUBE_BINARY_URL}" ]; then
            binary_version="v${KUBERNETES_VERSION}" # by default use Kubernetes versions
            # shellcheck disable=SC3010
            if [[ ${KUBE_BINARY_URL} =~ $url_regex ]]; then
                version_with_prefix="${KUBE_BINARY_URL#*kubernetes/}"
                # Extract the version part
                binary_version="${version_with_prefix%%/*}"
                echo "Extracted version: $binary_version from KUBE_BINARY_URL: ${KUBE_BINARY_URL}"
            else
                echo "KUBE_BINARY_URL is formatted unexpectedly, will use the kubernetes version as binary version: $binary_version"
            fi
        fi
        KUBE_BINARY_REGISTRY_URL="${BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER}/${K8S_REGISTRY_REPO}/kubernetes-node:${binary_version}-linux-${CPU_ARCH}"
    fi
}

# removes the specified FLAG_STRING (which should be in the form of 'key=value') from KUBELET_FLAGS
removeKubeletFlag() {
    local FLAG_STRING=$1
    if grep -e ",${FLAG_STRING}" <<< "$KUBELET_FLAGS" > /dev/null 2>&1; then
        KUBELET_FLAGS="${KUBELET_FLAGS/,${FLAG_STRING}/}"
    elif grep -e "${FLAG_STRING}," <<< "$KUBELET_FLAGS" > /dev/null 2>&1; then
        KUBELET_FLAGS="${KUBELET_FLAGS/${FLAG_STRING},/}"
    elif grep -e "${FLAG_STRING}" <<< "$KUBELET_FLAGS" > /dev/null 2>&1; then
        KUBELET_FLAGS="${KUBELET_FLAGS/${FLAG_STRING}/}"
    fi
}

resolve_packages_source_url() {
    local retries=5
    local wait_sleep=1

    PACKAGE_DOWNLOAD_BASE_URL="packages.aks.azure.com"
    for i in $(seq 1 $retries); do
      # Confirm that we can establish connectivity to packages.aks.azure.com before node provisioning starts
      response_code=$(curl -s -o /dev/null -w "%{http_code}" --max-time 5 https://packages.aks.azure.com/acs-mirror/healthz)
      if [ "${response_code}" -eq 200 ]; then
        echo "Established connectivity to $PACKAGE_DOWNLOAD_BASE_URL."
        break
      else
        if [ $i -eq $retries ]; then
          # If we can not establish connectivity to packages.aks.azure.com, fallback to old CDN URL
          PACKAGE_DOWNLOAD_BASE_URL="acs-mirror.azureedge.net"
          echo "Setting PACKAGE_DOWNLOAD_BASE_URL to $PACKAGE_DOWNLOAD_BASE_URL. Please check to ensure cluster firewall has packages.aks.azure.com on its allowlist"
          break
        else
          sleep $wait_sleep
        fi
      fi
    done
}

update_base_url() {
  initial_url=$1

  # shellcheck disable=SC3010,SC3014
  if [ "$PACKAGE_DOWNLOAD_BASE_URL" = "packages.aks.azure.com" ] && [[ "$initial_url" == *"acs-mirror.azureedge.net"* ]]; then
    initial_url="${initial_url//"acs-mirror.azureedge.net"/$PACKAGE_DOWNLOAD_BASE_URL}"
  elif [ "$PACKAGE_DOWNLOAD_BASE_URL" = "acs-mirror.azureedge.net" ] && [[ "$initial_url" == *"packages.aks.azure.com"* ]]; then
    initial_url="${initial_url//"packages.aks.azure.com"/$PACKAGE_DOWNLOAD_BASE_URL}"
  fi

  echo "$initial_url"
}

assert_refresh_token() {
    local refresh_token=$1
    shift
    local required_actions=("$@")

    # Decode the refresh token (JWT format: header.payload.signature)
    # Extract the payload (second part) and decode from base64
    token_payload=$(echo "$refresh_token" | cut -d'.' -f2)
    # Add padding if needed for base64 decoding
    case $((${#token_payload} % 4)) in
        2) token_payload="${token_payload}==" ;;
        3) token_payload="${token_payload}=" ;;
    esac
    decoded_token=$(echo "$token_payload" | base64 -d 2>/dev/null)

    # Check if permissions.actions exists and contains all required actions
    if [ -n "$decoded_token" ]; then
        # Check if permissions field exists (RBAC token vs ABAC token)
        local has_permissions=$(echo "$decoded_token" | jq -r 'has("permissions")' 2>/dev/null)
        if [ "$has_permissions" = "true" ]; then
            echo "RBAC token detected, validating permissions"

            for action in "${required_actions[@]}"; do
                local action_exists=$(echo "$decoded_token" | jq -r --arg action "$action" \
                    '(.permissions.actions // []) | contains([$action])' 2>/dev/null)
                if [ "$action_exists" != "true" ]; then
                    echo "Required action '$action' not found in token permissions"
                    return $ERR_ORAS_PULL_UNAUTHORIZED
                fi
            done
            echo "Token validation passed: all required actions present"
        else
            echo "No permissions field found in token. Assuming ABAC token, skipping permission validation"
        fi
    fi
    return 0
}

oras_login_with_kubelet_identity() {
    local acr_url=$1
    local client_id=$2
    local tenant_id=$3

    if [ -z "$client_id" ] || [ -z "$tenant_id" ]; then
        echo "client_id or tenant_id are not set. Oras login is not possible, proceeding with anonymous pull"
        return
    fi

    retrycmd_can_oras_ls_acr_anonymously 10 5 $acr_url
    ret_code=$?
    if [ "$ret_code" -eq 0 ]; then
        echo "anonymous pull is allowed for acr '$acr_url', proceeding with anonymous pull"
        return
    elif [ "$ret_code" -ne 1 ]; then
        echo "failed with an error other than unauthorized, exiting.."
        return $ret_code
    fi

    set +x
    # Try ACR endpoint (containerregistry.azure.net) first, fall back to ARM endpoint (management.azure.com)
    local acr_endpoint="https://containerregistry.azure.net"
    local arm_endpoint="${ARM_RESOURCE_ENDPOINT:-https://management.azure.com/}"
    local endpoints=("$acr_endpoint" "$arm_endpoint")
    local ACCESS_TOKEN=""
    local REFRESH_TOKEN=""
    local last_ret_code=0

    for endpoint in "${endpoints[@]}"; do
        last_ret_code=0
        echo "attempting to get access token with endpoint: $endpoint"
        access_url="http://169.254.169.254/metadata/identity/oauth2/token?api-version=2018-02-01&resource=${endpoint}&client_id=$client_id"
        raw_access_token=$(retrycmd_get_aad_access_token 5 15 $access_url)
        ret_code=$?
        if [ "$ret_code" -ne 0 ]; then
            echo "failed to get access token with endpoint $endpoint, ret_code: $ret_code"
            last_ret_code=$ret_code
            continue
        fi
        ACCESS_TOKEN=$(echo "$raw_access_token" | jq -r .access_token)
        if [ -z "$ACCESS_TOKEN" ] || [ "$ACCESS_TOKEN" = "null" ]; then
            echo "failed to parse access token with endpoint $endpoint"
            continue
        fi

        raw_refresh_token=$(retrycmd_get_refresh_token_for_oras 10 5 $acr_url $tenant_id $ACCESS_TOKEN)
        ret_code=$?
        if [ "$ret_code" -ne 0 ]; then
            echo "failed to retrieve refresh token with endpoint $endpoint, ret_code: $ret_code"
            last_ret_code=$ret_code
            ACCESS_TOKEN=""
            continue
        fi
        # shellcheck disable=SC3010,SC3014
        if [[ "$raw_refresh_token" == *"error"* ]]; then
            echo "failed to retrieve refresh token with endpoint $endpoint: $(echo "$raw_refresh_token" | jq -r '.error // empty'): $(echo "$raw_refresh_token" | jq -r '.error_description // empty')"
            ACCESS_TOKEN=""
            continue
        fi
        REFRESH_TOKEN=$(echo "$raw_refresh_token" | jq -r .refresh_token)
        if [ -z "$REFRESH_TOKEN" ] || [ "$REFRESH_TOKEN" = "null" ]; then
            echo "failed to parse refresh token with endpoint $endpoint"
            ACCESS_TOKEN=""
            continue
        fi

        echo "successfully obtained acr refresh tokens with endpoint: $endpoint"
        break
    done

    if [ -z "$ACCESS_TOKEN" ] || [ -z "$REFRESH_TOKEN" ]; then
        echo "failed to obtain tokens with all endpoints"
        if [ "$last_ret_code" -ne 0 ]; then
            return $last_ret_code
        fi
        return $ERR_ORAS_PULL_UNAUTHORIZED
    fi

    # Pre-validate refresh token has required RBAC access to pull.
    # If ABAC token issued, no way to pre-validate access
    assert_refresh_token "$REFRESH_TOKEN" "read"
    if [ "$?" -ne 0 ]; then
        return $ERR_ORAS_PULL_UNAUTHORIZED
    fi

    retrycmd_oras_login 3 5 $acr_url "$REFRESH_TOKEN"
    if [ "$?" -ne 0 ]; then
        echo "failed to login to acr '$acr_url' with identity token"
        return $ERR_ORAS_PULL_UNAUTHORIZED
    fi
    unset ACCESS_TOKEN REFRESH_TOKEN  # Clears sensitive data from memory
    set -x

    echo "successfully logged in to acr '$acr_url' with identity token"
}

# Helper to extract tarballs with --no-same-owner for portability and security
# Usage: extract_tarball <tarball> <destination> [tar options]
# Always uses --no-same-owner
extract_tarball() {
    local tarball="$1"
    local dest="$2"
    shift 2
    mkdir -p "$dest"
    # Use tar options if provided, otherwise default to -xzf
    case "$tarball" in
        *.tar.gz|*.tgz)
            tar -xvzf "$tarball" -C "$dest" --no-same-owner "$@"
            ;;
        *)
            tar -xvf "$tarball" -C "$dest" --no-same-owner "$@"
            ;;
    esac
}

# Returns a list of Kubernetes tool names that need to be installed
# Usage: for tool in $(get_kubernetes_tools); do ... done
get_kubernetes_tools() {
    echo "kubelet kubectl"
}

function get_sandbox_image(){
    sandbox_image=$(get_sandbox_image_from_containerd_config "/etc/containerd/config.toml")
    if [ -z "$sandbox_image" ] && ! semverCompare ${KUBERNETES_VERSION:-"0.0.0"} "1.35.0"; then
        sandbox_image=$(extract_value_from_kubelet_flags "$KUBELET_FLAGS" "pod-infra-container-image")
    fi

    echo $sandbox_image
}

function extract_value_from_kubelet_flags(){
    local kubelet_flags=$1
    local key=$2

    key="${key#--}"
    value=$(echo "$kubelet_flags" | sed -n "s/.*--${key}=\([^ ]*\).*/\1/p")
    echo "$value"
}

function get_sandbox_image_from_containerd_config() {
    local config_file=$1
    local sandbox_image=""

    if [ ! -f "$config_file" ]; then
        echo ""
        return
    fi

    # Extract sandbox_image value from the CRI plugin section
    # The sandbox_image is typically under [plugins."io.containerd.grpc.v1.cri"]
    sandbox_image=$(
    awk -F '=' '
    /^[[:space:]]*(sandbox_image|sandbox)[[:space:]]*=/ {
        val=$2
        sub(/#.*/, "", val)
        gsub(/^[[:space:]]*"/, "", val)
        gsub(/"[[:space:]]*$/, "", val)
        gsub(/^[[:space:]]+|[[:space:]]+$/, "", val)
        print val
    }
    ' "$config_file"
    )

    # Alternative method if the above doesn't work
    if [ -z "$sandbox_image" ]; then
        sandbox_image=$(grep -E '^[[:space:]]*(sandbox_image|sandbox)[[:space:]]*=' "$config_file" | \
            head -n1 | \
            sed -e 's/^[^=]*=[[:space:]]*//' -e 's/[[:space:]]*#.*//' -e 's/^"//' -e 's/"$//' -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//')
    fi

    echo "$sandbox_image"
}

# ensureKubeletCgroupHierarchy creates the systemd slices used by kubelet for the
# kube-reserved and system-reserved enforcement tiers (Node Memory Hardening F2/F5).
# It MUST be called before kubelet starts so that /kubereserved.slice and /system.slice
# exist and are managed by systemd before the first kubelet enforcement pass.
# The function:
#   - Asserts cgroupv2 unified hierarchy (cgroupv1 is not supported by this feature
#     because mixed/legacy hierarchies cannot reliably enforce per-slice MemoryMax).
#   - Drops a /etc/systemd/system/kubereserved.slice unit (system.slice ships with systemd).
#   - Triggers `systemctl daemon-reload` and `systemctl start kubereserved.slice` so the
#     cgroup is materialised at /sys/fs/cgroup/kubereserved.slice prior to kubelet boot.
# Inputs (env, all optional — the function is a no-op if the RP did not opt in):
#   KUBE_RESERVED_CGROUP    — absolute cgroup name, e.g. "/kubereserved.slice"
#   SYSTEM_RESERVED_CGROUP  — absolute cgroup name, e.g. "/system.slice"

# resolveKubeletReservedCgroups exports KUBE_RESERVED_CGROUP and SYSTEM_RESERVED_CGROUP
# from either the kubelet config-file JSON (when KUBELET_CONFIG_FILE_ENABLED=true) or
# from KUBELET_FLAGS as a fallback. Both vars are unset (empty string) when the RP did
# not opt the pool into Node Memory Hardening, which keeps ensureKubeletCgroupHierarchy
# a no-op for non-hardened pools.
# When kubelet config-file mode is enabled, --kube-reserved-cgroup /
# --system-reserved-cgroup are filtered out of KUBELET_FLAGS by the RP
# (TranslatedKubeletConfigFlags) and rendered into kubeletconfig.json instead, so
# we must source the cgroup names from the JSON in that mode.
resolveKubeletReservedCgroups() {
    KUBE_RESERVED_CGROUP=""
    SYSTEM_RESERVED_CGROUP=""
    if [ "${KUBELET_CONFIG_FILE_ENABLED:-}" = "true" ] && [ -n "${KUBELET_CONFIG_FILE_CONTENT:-}" ]; then
        KUBE_RESERVED_CGROUP=$(echo "${KUBELET_CONFIG_FILE_CONTENT}" | base64 -d | jq -r '.kubeReservedCgroup // ""')
        SYSTEM_RESERVED_CGROUP=$(echo "${KUBELET_CONFIG_FILE_CONTENT}" | base64 -d | jq -r '.systemReservedCgroup // ""')
    else
        KUBE_RESERVED_CGROUP=$(extract_value_from_kubelet_flags "${KUBELET_FLAGS:-}" "kube-reserved-cgroup")
        SYSTEM_RESERVED_CGROUP=$(extract_value_from_kubelet_flags "${KUBELET_FLAGS:-}" "system-reserved-cgroup")
    fi
    export KUBE_RESERVED_CGROUP SYSTEM_RESERVED_CGROUP
}

ensureKubeletCgroupHierarchy() {
    if [ -z "${KUBE_RESERVED_CGROUP:-}" ] && [ -z "${SYSTEM_RESERVED_CGROUP:-}" ]; then
        return 0
    fi

    # Path overrides exist for ShellSpec coverage; production callers leave them at
    # their defaults.
    local cgroupv2_marker="${CGROUPV2_MARKER_PATH:-/sys/fs/cgroup/cgroup.controllers}"
    local kube_reserved_slice_unit="${KUBE_RESERVED_SLICE_UNIT_PATH:-/etc/systemd/system/kubereserved.slice}"
    local kubelet_dropin_dir="${KUBELET_SERVICE_DROPIN_DIR:-/etc/systemd/system/kubelet.service.d}"
    local containerd_dropin_dir="${CONTAINERD_SERVICE_DROPIN_DIR:-/etc/systemd/system/containerd.service.d}"

    # Assert cgroupv2 unified hierarchy. The canonical marker is the presence of
    # /sys/fs/cgroup/cgroup.controllers, which only exists under cgroupv2.
    if [ ! -f "${cgroupv2_marker}" ]; then
        echo "ensureKubeletCgroupHierarchy: cgroupv2 unified hierarchy not detected; node memory hardening cgroup enforcement requires cgroupv2"
        return 1
    fi

    # Validate supported values: /kubereserved.slice (or bare kubereserved.slice) is
    # the only value accepted for KUBE_RESERVED_CGROUP. Only /system.slice (or bare system.slice)
    # is supported for SYSTEM_RESERVED_CGROUP (a built-in systemd slice). Reject any other value
    # explicitly so kubelet doesn't fail later with an opaque enforcement error.
    case "${KUBE_RESERVED_CGROUP:-}" in
        ""|"/kubereserved.slice"|"kubereserved.slice") ;;
        *)
            echo "ensureKubeletCgroupHierarchy: unsupported KUBE_RESERVED_CGROUP=${KUBE_RESERVED_CGROUP}; only /kubereserved.slice is supported"
            return 1
            ;;
    esac
    case "${SYSTEM_RESERVED_CGROUP:-}" in
        ""|"/system.slice"|"system.slice") ;;
        *)
            echo "ensureKubeletCgroupHierarchy: unsupported SYSTEM_RESERVED_CGROUP=${SYSTEM_RESERVED_CGROUP}; only /system.slice is supported"
            return 1
            ;;
    esac

    # /system.slice is a built-in systemd slice; we only need to create kubereserved.slice.
    if [ "${KUBE_RESERVED_CGROUP:-}" = "/kubereserved.slice" ] || [ "${KUBE_RESERVED_CGROUP:-}" = "kubereserved.slice" ]; then
        # Write all unit/drop-in files unconditionally (idempotent). This ensures
        # upgraded nodes that already have an older version of these files get the
        # latest content (e.g. the Slice= directive added for kubelet/containerd).
        mkdir -p "$(dirname "${kube_reserved_slice_unit}")"
        tee "${kube_reserved_slice_unit}" > /dev/null <<'EOF'
[Unit]
Description=Slice for kube-reserved enforcement (AKS Node Memory Hardening)
Before=slices.target
DefaultDependencies=no

[Slice]

[Install]
WantedBy=slices.target
EOF
        chmod 0644 "${kube_reserved_slice_unit}"

        # Drop-in on kubelet.service so systemd starts kubereserved.slice first
        # on every boot and places kubelet inside the slice.
        mkdir -p "${kubelet_dropin_dir}"
        tee "${kubelet_dropin_dir}/10-kubereserved-slice.conf" > /dev/null <<'EOF'
[Unit]
Wants=kubereserved.slice
After=kubereserved.slice

[Service]
Slice=kubereserved.slice
EOF
        chmod 0644 "${kubelet_dropin_dir}/10-kubereserved-slice.conf"

        # Drop-in on containerd.service to place it in kubereserved.slice.
        mkdir -p "${containerd_dropin_dir}"
        tee "${containerd_dropin_dir}/10-kubereserved-slice.conf" > /dev/null <<'EOF'
[Unit]
Wants=kubereserved.slice
After=kubereserved.slice

[Service]
Slice=kubereserved.slice
EOF
        chmod 0644 "${containerd_dropin_dir}/10-kubereserved-slice.conf"

        if ! systemctl daemon-reload; then
            echo "ensureKubeletCgroupHierarchy: failed to daemon-reload systemd"
            return 1
        fi

        # Enable the slice for subsequent boots AND materialise the cgroup tree
        # at /sys/fs/cgroup/kubereserved.slice on this boot before kubelet starts.
        # systemctlEnableAndStart wraps both operations with retry logic to
        # survive transient systemd failures during CSE.
        if ! systemctlEnableAndStart kubereserved.slice 30; then
            echo "ensureKubeletCgroupHierarchy: failed to enable and start kubereserved.slice"
            return 1
        fi
    fi

    return 0
}
#HELPERSEOF
