#!/bin/bash

microsoft_ntp_sources() {
    cat <<'EOF'
server time.windows.com iburst burst minpoll 4 maxpoll 8
pool pool.time.windows.com iburst burst minpoll 4 maxpoll 8 maxsources 3 maxdelay 0.1
EOF
}

find_hyperv_phc() {
    local sysfs_dir="${1:-/sys/class/ptp}"
    local device_dir="${2:-/dev}"
    local clock_file
    local clock_name
    local device

    for clock_file in "$sysfs_dir"/ptp*/clock_name; do
        [ -r "$clock_file" ] || continue
        IFS= read -r clock_name < "$clock_file" || continue
        [ "$clock_name" = "hyperv" ] || continue
        device="${clock_file%/clock_name}"
        device="$device_dir/${device##*/}"
        [ -c "$device" ] || continue

        if [ -c "$device_dir/ptp_hyperv" ] &&
            [ "$(readlink -f "$device_dir/ptp_hyperv")" = "$(readlink -f "$device")" ]; then
            device="$device_dir/ptp_hyperv"
        fi
        printf '%s\n' "$device"
        return 0
    done
    return 1
}

generate_chrony_time_sources() {
    local source_dir="${1:-/run/aks-time-sync}"
    local policy_file="${2:-/etc/default/aks-time-sync}"
    local ALLOW_PUBLIC_NTP=false
    local phc=""
    local phc_source=""
    local ntp_sources=""
    local temporary_file

    if [ -f "$policy_file" ]; then
        # The root-owned policy is supplied by CustomData, before Chrony starts.
        if ! . "$policy_file"; then
            echo "ERROR: failed to load Chrony source policy from ${policy_file}" >&2
            return 1
        fi
    else
        echo "Chrony source policy is unavailable; public NTP sources are disabled"
    fi
    case "$ALLOW_PUBLIC_NTP" in
        true|false) ;;
        *)
            echo "ERROR: invalid ALLOW_PUBLIC_NTP value in ${policy_file}" >&2
            return 1
            ;;
    esac

    if ! phc="$(find_hyperv_phc /sys/class/ptp /dev)"; then
        # Settle pending device events, rather than delaying every PHC-less boot.
        if ! udevadm settle --timeout=30; then
            echo "WARNING: timed out waiting for Hyper-V PHC device initialization" >&2
        fi
        phc="$(find_hyperv_phc /sys/class/ptp /dev)" || phc=""
    fi
    if [ -n "$phc" ]; then
        phc_source="refclock PHC ${phc} poll 3 dpoll -2 offset 0 stratum 3 delay 0.1"
        echo "Configuring Chrony with Hyper-V PHC ${phc}"
    else
        echo "Hyper-V PHC is unavailable"
    fi
    if [ "$ALLOW_PUBLIC_NTP" = "true" ]; then
        ntp_sources="$(microsoft_ntp_sources)" || return 1
        echo "Configuring Chrony with Microsoft NTP sources"
    else
        echo "Public NTP sources are disabled by node policy"
    fi

    if ! mkdir -p "$source_dir"; then
        echo "ERROR: failed to create Chrony source directory ${source_dir}" >&2
        return 1
    fi
    if ! temporary_file="$(mktemp "${source_dir}/.sources.XXXXXX")"; then
        echo "ERROR: failed to create temporary Chrony source configuration" >&2
        return 1
    fi
    if ! printf '%s\n' "$phc_source" "$ntp_sources" > "$temporary_file" ||
        ! chmod 0644 "$temporary_file" ||
        ! mv -f "$temporary_file" "${source_dir}/sources.conf"; then
        echo "ERROR: failed to write Chrony source configuration" >&2
        rm -f "$temporary_file"
        return 1
    fi

    if [ -z "$phc" ] && [ "$ALLOW_PUBLIC_NTP" = "false" ]; then
        echo "ERROR: no Hyper-V PHC is available and public NTP is disabled" >&2
        return 1
    fi
}

install_chrony_time_sync_service() {
    local root="${1:-}"
    local chrony_service="chronyd"
    local chrony_conf="${root}/etc/chrony.conf"
    local keyfile="/etc/chrony.keys"
    local driftfile="/var/lib/chrony/drift"

    case "$OS" in
        UBUNTU)
            chrony_service="chrony"
            chrony_conf="${root}/etc/chrony/chrony.conf"
            keyfile="/etc/chrony/chrony.keys"
            driftfile="/var/lib/chrony/chrony.drift"
            ;;
        MARINER|MARINERKATA|AZURELINUX|AZURELINUXKATA) ;;
        *)
            echo "Keeping the existing time synchronization setup for ${OS}"
            return 0
            ;;
    esac

    if ! mkdir -p "$(dirname "$chrony_conf")" "${root}/etc/systemd/system/${chrony_service}.service.d"; then
        echo "ERROR: failed to create Chrony configuration directories" >&2
        return 1
    fi
    if ! cat > "$chrony_conf" <<EOF
keyfile ${keyfile}
driftfile ${driftfile}
logdir /var/log/chrony
maxupdateskew 100.0
maxclockerror 10.0
combinelimit 50
rtcsync
makestep 1.0 -1
leapsectz right/UTC
hwtimestamp * minpoll -1 rxfilter all

# refclock is not permitted in sourcedir .sources files.
include /run/aks-time-sync/sources.conf
EOF
    then
        echo "ERROR: failed to write Chrony configuration to ${chrony_conf}" >&2
        return 1
    fi
    if ! cat > "${root}/etc/systemd/system/${chrony_service}.service.d/10-aks-time-sync.conf" <<'EOF'
[Unit]
Requires=aks-time-sync.service
After=aks-time-sync.service
EOF
    then
        echo "ERROR: failed to install Chrony time synchronization dependency" >&2
        return 1
    fi

    # Replace the image's unbounded device wait with the bounded source detector.
    rm -f "${root}/etc/systemd/system/chrony.service.d/wait-for-ptp-hyperv.conf" \
        "${root}/etc/systemd/system/chronyd.service.d/wait-for-ptp-hyperv.conf"
}

configure_chrony_time_sync_service() {
    local policy_file="${1:-/etc/default/aks-time-sync}"
    local allow_public_ntp=false
    local chrony_service="chronyd"

    if [ "${PRE_PROVISION_ONLY:-false}" = "true" ]; then
        echo "Deferring node time synchronization policy until real-node provisioning"
        rm -f "$policy_file" || return "$ERR_CHRONY_CONFIG_FAIL"
        return 0
    fi
    if ! mkdir -p "$(dirname "$policy_file")"; then
        echo "ERROR: failed to create Chrony source policy directory" >&2
        return "$ERR_CHRONY_CONFIG_FAIL"
    fi
    if [ "${IS_CUSTOM_CLOUD:-false}" = "true" ] || [ "${BLOCK_OUTBOUND_NETWORK:-false}" = "true" ]; then
        printf 'ALLOW_PUBLIC_NTP=false\n' > "$policy_file" || {
            echo "ERROR: failed to restrict Chrony source policy in ${policy_file}" >&2
            return "$ERR_CHRONY_CONFIG_FAIL"
        }
    fi
    # Older RP versions do not deliver this file. ANC can omit the legacy
    # environment flags, so preserve an existing policy and fail closed otherwise.
    if [ ! -f "$policy_file" ]; then
        if [ "${IS_CUSTOM_CLOUD:-}" = "false" ] && [ "${BLOCK_OUTBOUND_NETWORK:-}" = "false" ]; then
            allow_public_ntp=true
        fi
        if ! printf 'ALLOW_PUBLIC_NTP=%s\n' "$allow_public_ntp" > "$policy_file"; then
            echo "ERROR: failed to write Chrony source policy to ${policy_file}" >&2
            return "$ERR_CHRONY_CONFIG_FAIL"
        fi
    fi

    if [ "$OS" = "$UBUNTU_OS_NAME" ]; then
        chrony_service="chrony"
    fi
    if ! systemctl restart aks-time-sync.service || ! systemctl restart "$chrony_service"; then
        echo "ERROR: failed to configure Chrony time synchronization service" >&2
        return "$ERR_CHRONY_CONFIG_FAIL"
    fi
    if ! find_hyperv_phc /sys/class/ptp /dev >/dev/null; then
        logs_to_events "AKS.CSE.verifyChronyServiceSync" verify_chrony_ntp_sync
    fi
}

is_ubuntu_2604_or_later() {
    local version_major
    local version_minor

    [ "$OS" = "$UBUNTU_OS_NAME" ] || return 1

    IFS='.' read -r version_major version_minor _ <<< "${OS_VERSION:-}"
    case "$version_major" in
        ''|*[!0-9]*) return 1 ;;
    esac
    case "$version_minor" in
        ''|*[!0-9]*) return 1 ;;
    esac

    [ "$version_major" -gt 26 ] ||
        { [ "$version_major" -eq 26 ] && [ "$version_minor" -ge 4 ]; }
}

should_configure_ubuntu_cvm_time_sync() {
    [ "${PRE_PROVISION_ONLY:-false}" != "true" ] || return 1
    is_ubuntu_2604_or_later || return 1

    case "$(uname -r)" in
        *-azure-fde*) return 0 ;;
        *) return 1 ;;
    esac
}

detect_confidential_vm_platform() {
    local platform

    if ! platform="$(systemd-detect-virt --cvm 2>/dev/null)"; then
        return 1
    fi

    case "$platform" in
        sev-snp|tdx)
            echo "$platform"
            ;;
        *)
            return 1
            ;;
    esac
}

ubuntu_ntp_pools() {
    cat <<'EOF'
pool ntp.ubuntu.com        iburst maxsources 4
pool 0.ubuntu.pool.ntp.org iburst maxsources 1
pool 1.ubuntu.pool.ntp.org iburst maxsources 1
pool 2.ubuntu.pool.ntp.org iburst maxsources 2
EOF
}

apply_ubuntu_ntp_chrony_configuration() {
    apply_chrony_configuration "$(ubuntu_ntp_pools)"
}

apply_chrony_configuration() {
    local time_sources="${1:-refclock PHC /dev/ptp0 poll 3 dpoll -2 offset 0}"
    local chrony_conf="${CHRONY_CONF:-/etc/chrony/chrony.conf}"
    local timesyncd_load_state
    local chrony_failed=0

    if [ "$OS" = "$UBUNTU_OS_NAME" ]; then
        timesyncd_load_state="$(systemctl show -p LoadState --value systemd-timesyncd 2>/dev/null || true)"
        if [ "$timesyncd_load_state" = "not-found" ]; then
            echo "systemd-timesyncd is removed, no need to disable"
        else
            if ! systemctl stop systemd-timesyncd; then
                echo "ERROR: failed to stop systemd-timesyncd" >&2
                chrony_failed=1
            fi
            if ! systemctl disable systemd-timesyncd; then
                echo "ERROR: failed to disable systemd-timesyncd" >&2
                chrony_failed=1
            fi
        fi

        if [ ! -e "$chrony_conf" ]; then
            if ! apt_get_update; then
                echo "ERROR: failed to update package metadata before installing Chrony" >&2
                chrony_failed=1
            fi
            if ! apt_get_install 30 1 600 chrony; then
                echo "ERROR: failed to install Chrony" >&2
                chrony_failed=1
            fi
        fi
    elif [ "$OS" = "$FLATCAR_OS_NAME" ]; then
        if ! rm -f "$chrony_conf"; then
            echo "ERROR: failed to remove the existing Flatcar Chrony configuration" >&2
            chrony_failed=1
        fi
    fi

    if ! cat > "$chrony_conf" <<EOF
# Welcome to the chrony configuration file. See chrony.conf(5) for more
# information about usable directives.

# This will use (up to):
# - 4 sources from ntp.ubuntu.com which some are ipv6 enabled
# - 2 sources from 2.ubuntu.pool.ntp.org which is ipv6 enabled as well
# - 1 source from [01].ubuntu.pool.ntp.org each (ipv4 only atm)
# This means by default, up to 6 dual-stack and up to 2 additional IPv4-only
# sources will be used.
# At the same time it retains some protection against one of the entries being
# down (compare to just using one of the lines). See (LP: #1754358) for the
# discussion.
# About using servers from the NTP Pool Project in general see (LP: #104525).
# Approved by Ubuntu Technical Board on 2011-02-08.
# See https://www.pool.ntp.org/join.html for more information.
# pool ntp.ubuntu.com        iburst maxsources 4
# pool 0.ubuntu.pool.ntp.org iburst maxsources 1
# pool 1.ubuntu.pool.ntp.org iburst maxsources 1
# pool 2.ubuntu.pool.ntp.org iburst maxsources 2

# This directive specifies the location of the file containing ID/key pairs for
# NTP authentication.
keyfile /etc/chrony/chrony.keys

# This directive specifies the file into which chronyd will store the rate
# information.
driftfile /var/lib/chrony/chrony.drift

# Uncomment the following line to turn logging on.
# log tracking measurements statistics

# Log files location.
logdir /var/log/chrony

# Stop bad estimates upsetting machine clock.
maxupdateskew 100.0

# This directive enables kernel synchronisation (every 11 minutes) of the
# real-time clock. Note that it can’t be used along with the 'rtcfile' directive.
rtcsync

# Settings come from: https://docs.microsoft.com/en-us/azure/virtual-machines/linux/time-sync
${time_sources}
makestep 1.0 -1
EOF
    then
        echo "ERROR: failed to write Chrony configuration to ${chrony_conf}" >&2
        chrony_failed=1
    fi

    if [ "$OS" = "$UBUNTU_OS_NAME" ]; then
        if ! systemctl restart chrony; then
            echo "ERROR: failed to restart Chrony" >&2
            chrony_failed=1
        fi
    elif [ "$OS" = "$FLATCAR_OS_NAME" ]; then
        if ! systemctl restart chronyd; then
            echo "ERROR: failed to restart chronyd" >&2
            chrony_failed=1
        fi
    fi

    return "$chrony_failed"
}

configure_mariner_azurelinux_chrony() {
    local chrony_conf="${CHRONY_CONF:-/etc/chrony.conf}"
    local chrony_failed=0

    if ! cat > "$chrony_conf" <<'EOF'
# This directive specifies the location of the file containing ID/key pairs for
# NTP authentication.
keyfile /etc/chrony.keys

# This directive specifies the file into which chronyd will store the rate
# information.
driftfile /var/lib/chrony/drift

# Uncomment the following line to turn logging on.
# log tracking measurements statistics

# Log files location.
logdir /var/log/chrony

# Stop bad estimates upsetting machine clock.
maxupdateskew 100.0

# This directive enables kernel synchronisation (every 11 minutes) of the
# real-time clock. Note that it can’t be used along with the 'rtcfile' directive.
rtcsync

# Settings come from: https://docs.microsoft.com/en-us/azure/virtual-machines/linux/time-sync
refclock PHC /dev/ptp0 poll 3 dpoll -2 offset 0
makestep 1.0 -1
EOF
    then
        echo "ERROR: failed to write Chrony configuration to ${chrony_conf}" >&2
        chrony_failed=1
    fi

    if ! systemctl restart chronyd; then
        echo "ERROR: failed to restart chronyd" >&2
        chrony_failed=1
    fi

    return "$chrony_failed"
}

verify_chrony_ntp_sync() {
    local max_attempts=12
    local retry_interval_seconds=5

    if chronyc waitsync "$max_attempts" 0 0 "$retry_interval_seconds"; then
        echo "Synchronization confirmed through the configured Chrony sources"
        return 0
    fi

    echo "ERROR: Chrony failed to synchronize with the configured NTP pools" >&2
    echo "Chrony source diagnostics:" >&2
    chronyc sources -v >&2 || echo "ERROR: unable to retrieve Chrony source diagnostics" >&2
    echo "Chrony tracking diagnostics:" >&2
    chronyc tracking >&2 || echo "ERROR: unable to retrieve Chrony tracking diagnostics" >&2
    return "$ERR_CHRONY_NTP_SYNC_FAIL"
}

configure_ubuntu_cvm_time_sync() {
    local platform

    if ! platform="$(detect_confidential_vm_platform)"; then
        echo "ERROR: unable to determine Ubuntu 26.04 or later CVM platform with systemd-detect-virt --cvm" >&2
        return "$ERR_CVM_PLATFORM_DETECTION_FAIL"
    fi

    case "$platform" in
        sev-snp)
            echo "AMD SEV-SNP detected; preserving the existing Hyper-V PHC Chrony configuration"
            if ! logs_to_events "AKS.CSE.configureChronySEVSNP" apply_chrony_configuration; then
                echo "WARNING: failed to reapply the Hyper-V PHC Chrony configuration for AMD SEV-SNP; continuing provisioning" >&2
            fi
            ;;
        tdx)
            echo "Intel TDX detected; configuring Chrony to use the Ubuntu NTP pools"
            if ! logs_to_events "AKS.CSE.configureChronyTDX" apply_ubuntu_ntp_chrony_configuration; then
                echo "ERROR: failed to configure Chrony with the Ubuntu NTP pools for Intel TDX" >&2
                return "$ERR_CHRONY_CONFIG_FAIL"
            fi
            logs_to_events "AKS.CSE.verifyChronyNTPSync" verify_chrony_ntp_sync
            ;;
    esac
}

configure_node_time_sync() {
    if isACL "$OS" "$OS_VARIANT"; then
        echo "Skipping chrony configuration for ACL (PTP clock baked into chronyd, no external NTP sources)"
    elif [ -f /etc/systemd/system/aks-time-sync.service ]; then
        logs_to_events "AKS.CSE.configureChronyService" configure_chrony_time_sync_service
    elif isMarinerOrAzureLinux "$OS"; then
        logs_to_events "AKS.CSE.configureChronyMarinerAzureLinux" configure_mariner_azurelinux_chrony || true
    elif should_configure_ubuntu_cvm_time_sync; then
        configure_ubuntu_cvm_time_sync
    else
        logs_to_events "AKS.CSE.configureChronyDefaultPHC" apply_chrony_configuration || true
    fi
}

configure_node_time_sync_or_report_error() {
    local exit_code=0
    local error_message

    configure_node_time_sync || exit_code=$?
    [ "$exit_code" -ne 0 ] || return 0

    case "$exit_code" in
        "$ERR_CVM_PLATFORM_DETECTION_FAIL")
            error_message="Unable to determine confidential VM platform; Chrony configuration failed with exit code ${exit_code}"
            ;;
        "$ERR_CHRONY_NTP_SYNC_FAIL")
            error_message="Chrony failed to synchronize with the configured NTP pools; exit code ${exit_code}"
            ;;
        "$ERR_CHRONY_CONFIG_FAIL")
            error_message="Chrony configuration failed with exit code ${exit_code}"
            ;;
        *)
            error_message="Unexpected Chrony configuration failure with exit code ${exit_code}"
            ;;
    esac

    echo "$error_message" | tee -a /var/log/azure/cluster-provision-cse-output.log >&2
    return "$exit_code"
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
    case "${1:-}" in
        --generate-sources) generate_chrony_time_sources /run/aks-time-sync /etc/default/aks-time-sync ;;
        *) echo "ERROR: expected --generate-sources" >&2; exit 1 ;;
    esac
fi
