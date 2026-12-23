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
    local phc=""
    local phc_source=""
    local ntp_sources=""
    local temporary_file

    if ! phc="$(find_hyperv_phc /sys/class/ptp /dev)"; then
        # Settle pending device events, rather than delaying every PHC-less boot.
        if ! udevadm settle --timeout=30; then
            echo "WARNING: timed out waiting for Hyper-V PHC device initialization" >&2
        fi
        phc="$(find_hyperv_phc /sys/class/ptp /dev)" || phc=""
    fi
    if [ -n "$phc" ]; then
        phc_source="refclock PHC ${phc} poll 3 dpoll -2 stratum 2"
        echo "Configuring Chrony with Hyper-V PHC ${phc}"
    else
        echo "Hyper-V PHC is unavailable"
    fi

    if [ -z "$phc" ]; then
        ntp_sources="$(microsoft_ntp_sources)" || return 1
        echo "Configuring Chrony with Microsoft NTP sources as the PHC fallback"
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
}

uses_aks_time_sync_service() {
    case "$OS" in
        UBUNTU|MARINER|MARINERKATA|AZURELINUX|AZURELINUXKATA) ;;
        *) return 1 ;;
    esac
    # ACL bakes its PTP clock into chronyd; OSGuard cannot install the unit or
    # verify a live Chrony service during its offline image build.
    ! isACL "$OS" "$OS_VARIANT" && ! isAzureLinuxOSGuard "$OS" "$OS_VARIANT"
}

chrony_service_name() {
    if [ "$OS" = "$UBUNTU_OS_NAME" ]; then
        echo "chrony"
    else
        echo "chronyd"
    fi
}

allow_chrony_apparmor_time_sources() {
    local root="${1:-}"
    local profile="${root}/etc/apparmor.d/usr.sbin.chronyd"
    local local_profile="${root}/etc/apparmor.d/local/usr.sbin.chronyd"
    # Ubuntu 20.04's Chrony profile does not define @{run}.
    local rule='/run/aks-time-sync/{,*} r,'

    [ -f "$profile" ] || return 0

    if ! mkdir -p "$(dirname "$local_profile")"; then
        echo "ERROR: failed to create Chrony AppArmor local profile directory" >&2
        return 1
    fi
    if ! grep -qxF "$rule" "$local_profile" 2>/dev/null &&
        ! printf '%s\n' "$rule" >> "$local_profile"; then
        echo "ERROR: failed to allow Chrony to read generated time sources" >&2
        return 1
    fi
    if [ -z "$root" ] && [ -d /sys/kernel/security/apparmor ] && command -v apparmor_parser >/dev/null 2>&1; then
        if ! apparmor_parser -r "$profile"; then
            echo "ERROR: failed to reload Chrony AppArmor profile" >&2
            return 1
        fi
    fi
}

install_chrony_time_sync_service() {
    local root="${1:-}"
    local chrony_service="chronyd"
    local chrony_conf="${root}/etc/chrony.conf"
    local keyfile="/etc/chrony.keys"
    local driftfile="/var/lib/chrony/drift"

    if ! uses_aks_time_sync_service; then
        echo "Keeping the existing time synchronization setup for ${OS}"
        return 0
    fi

    if [ "$OS" = "UBUNTU" ]; then
        chrony_service="chrony"
        chrony_conf="${root}/etc/chrony/chrony.conf"
        keyfile="/etc/chrony/chrony.keys"
        driftfile="/var/lib/chrony/chrony.drift"
    fi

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

    # Chrony's AppArmor profile does not otherwise allow reading /run/aks-time-sync.
    if [ "$OS" = "UBUNTU" ]; then
        allow_chrony_apparmor_time_sources "$root" || return 1
    fi
}

aks_time_sync_succeeded() {
    # RemainAfterExit keeps a successful run active; a unit that never ran is inactive.
    [ "$(systemctl show -p ActiveState --value aks-time-sync.service)" = "active" ] &&
        [ "$(systemctl show -p Result --value aks-time-sync.service)" = "success" ]
}

chrony_time_sync_running() {
    local chrony_service="$1"

    aks_time_sync_succeeded && systemctl is-active --quiet "$chrony_service"
}

report_chrony_time_sync_failure() {
    local chrony_service="$1"

    echo "ERROR: failed to configure and start ${chrony_service}" >&2
    systemctl status aks-time-sync.service "$chrony_service" --no-pager >&2 || true
    journalctl -u aks-time-sync.service -u "$chrony_service" -b --no-pager 2>/dev/null | tail -n 50 >&2 || true
}

restart_chrony_time_sync_service() {
    local chrony_service="$1"

    # Requires= starts a generator that never ran, and PartOf= reruns one that did.
    if ! systemctl restart "$chrony_service" || ! chrony_time_sync_running "$chrony_service"; then
        report_chrony_time_sync_failure "$chrony_service"
        return 1
    fi
}

chrony_time_source() {
    local sources_file="${1:-/run/aks-time-sync/sources.conf}"

    if grep -q '^refclock PHC ' "$sources_file" 2>/dev/null; then
        echo "PHC"
    elif grep -q '^server time.windows.com ' "$sources_file" 2>/dev/null; then
        echo "MicrosoftNTP"
    else
        echo "Unknown"
    fi
}

log_chrony_time_source() {
    local chrony_service="$1"
    local sources_file="${2:-/run/aks-time-sync/sources.conf}"
    local time_source
    local phc_device

    time_source="$(chrony_time_source "$sources_file")"
    if [ "$time_source" = "PHC" ]; then
        phc_device="$(awk '$1 == "refclock" && $2 == "PHC" { print $3; exit }' "$sources_file")"
        echo "Chrony time source: ${time_source} ${phc_device}"
    else
        echo "Chrony time source: ${time_source}"
    fi
    # Guest Agent events only record the task name and command, so the task name carries the source.
    logs_to_events "AKS.CSE.chronyTimeSource.${time_source}" echo "${chrony_service} selected ${time_source} ${phc_device:-}" || true
    timeout 5 chronyc -n sources 2>&1 || echo "WARNING: unable to retrieve Chrony sources"
}

# NTP reachability is reported, not enforced: networks that block UDP/123 still provision.
# Chrony keeps retrying after CSE, so the result reflects only the state at the end of CSE.
start_chrony_ntp_sync_check() {
    local status_file="$1"
    local sync_source="${2:-MicrosoftNTP}"

    if ! printf 'pending 0 %s\n' "$sync_source" > "$status_file"; then
        echo "WARNING: unable to start the Chrony NTP synchronization check"
        return 0
    fi
    if [ "$sync_source" = "ACL" ]; then
        echo "Checking Chrony synchronization with configured NTP sources in the background"
    else
        echo "Checking Chrony synchronization with Microsoft NTP in the background"
    fi
    (
        started_at=$SECONDS
        sync_status=0
        chronyc waitsync 12 0 0 5 || sync_status=$?
        printf '%s %s %s\n' "$sync_status" "$((SECONDS - started_at))" "$sync_source" > "${status_file}.tmp" &&
            mv -f "${status_file}.tmp" "$status_file"
    ) >/dev/null 2>&1 &
}

chrony_selected_peer() {
    local sources

    if ! sources="$(timeout 5 chronyc -N sources 2>&1)"; then
        echo "WARNING: unable to retrieve Chrony sources to identify the selected peer" >&2
        return 1
    fi
    awk '$1 == "^*" { print $2; found = 1; exit } END { if (!found) exit 1 }' <<< "$sources"
}

start_chrony_ntp_sync_check_for_microsoft_ntp() {
    local status_file="$1"
    local sources_file="$2"

    [ "$(chrony_time_source "$sources_file")" = "MicrosoftNTP" ] || return 0
    start_chrony_ntp_sync_check "$status_file"
}

# Returns 0 when Chrony has a PHC refclock, 1 when it has none, and 2 when sources are unavailable.
chrony_has_phc_refclock() {
    local sources

    sources="$(timeout 5 chronyc -n sources 2>/dev/null)" || return 2
    awk '$1 ~ /^#/ && $2 ~ /^PHC/ { found = 1 } END { exit !found }' <<< "$sources"
}

# ACL bakes its own Chrony configuration and adds the Hyper-V PHC only when chronyd starts.
check_acl_chrony_time_sync() {
    local status_file="$1"
    local device_dir="$2"
    local phc_status=0

    echo "Keeping the Chrony configuration built into ACL"
    chrony_has_phc_refclock || phc_status=$?
    if [ "$phc_status" -eq 1 ] && [ -e "${device_dir}/ptp_hyperv" ]; then
        echo "Hyper-V PHC appeared after chronyd started; restarting chronyd to use it"
        if ! systemctl restart chronyd || ! systemctl is-active --quiet chronyd; then
            echo "ERROR: failed to restart chronyd with the Hyper-V PHC" >&2
            systemctl status chronyd --no-pager >&2 || true
            journalctl -u chronyd -b --no-pager 2>/dev/null | tail -n 50 >&2 || true
            return "$ERR_CHRONY_CONFIG_FAIL"
        fi
        phc_status=0
        chrony_has_phc_refclock || phc_status=$?
    fi

    case "$phc_status" in
        0)
            logs_to_events "AKS.CSE.chronyTimeSource.PHC" echo "chronyd configured the Hyper-V PHC" || true
            return 0
            ;;
        1)
            logs_to_events "AKS.CSE.chronyTimeSource.NTP" echo "chronyd has no Hyper-V PHC; checking its configured NTP sources" || true
            ;;
        *)
            logs_to_events "AKS.CSE.chronyTimeSource.Unknown" echo "unable to read chronyd sources; checking NTP synchronization" || true
            ;;
    esac
    start_chrony_ntp_sync_check "$status_file" ACL
}

report_chrony_ntp_sync_check() {
    local status_file="${1:-/run/aks-chrony-ntp-sync.status}"
    local sync_status=""
    local elapsed=""
    local sync_source="MicrosoftNTP"
    local selected_peer=""
    local sync_message

    [ -f "$status_file" ] || return 0
    read -r sync_status elapsed sync_source < "$status_file" || true
    sync_source="${sync_source:-MicrosoftNTP}"

    case "$sync_status" in
        0)
            if [ "$sync_source" = "ACL" ]; then
                if selected_peer="$(chrony_selected_peer)"; then
                    sync_message="Chrony synchronized with NTP peer ${selected_peer} after ${elapsed}s"
                else
                    sync_message="Chrony synchronized with NTP; unable to identify the selected peer after ${elapsed}s"
                fi
            else
                sync_message="Chrony synchronized with Microsoft NTP after ${elapsed}s"
            fi
            logs_to_events "AKS.CSE.chronyNtpSync.Synchronized" echo "$sync_message" || true
            return 0
            ;;
        pending)
            if [ "$sync_source" = "ACL" ]; then
                sync_message="WARNING: Chrony has not synchronized with NTP by the end of CSE; Chrony continues retrying"
            else
                sync_message="WARNING: Chrony has not synchronized with Microsoft NTP by the end of CSE; Chrony continues retrying"
            fi
            logs_to_events "AKS.CSE.chronyNtpSync.Pending" echo "$sync_message" || true
            ;;
        *)
            if [ "$sync_source" = "ACL" ]; then
                sync_message="WARNING: Chrony did not synchronize with NTP within ${elapsed}s; waitsync exit code ${sync_status}"
            else
                sync_message="WARNING: Chrony did not synchronize with Microsoft NTP within ${elapsed}s; waitsync exit code ${sync_status}"
            fi
            logs_to_events "AKS.CSE.chronyNtpSync.NotSynchronized" echo "$sync_message" || true
            ;;
    esac
    timeout 5 chronyc -n sources -v 2>&1 || echo "WARNING: unable to retrieve Chrony sources"
    timeout 5 chronyc -n tracking 2>&1 || echo "WARNING: unable to retrieve Chrony tracking"
}

# Run during the VHD build so a Chrony configuration that cannot start fails the build.
verify_chrony_time_sync_service() {
    local chrony_service

    uses_aks_time_sync_service || return 0
    chrony_service="$(chrony_service_name)"
    echo "Verifying ${chrony_service} starts with aks-time-sync sources"
    restart_chrony_time_sync_service "$chrony_service"
}

configure_chrony_time_sync_service() {
    local sources_file="${1:-/run/aks-time-sync/sources.conf}"
    local chrony_service

    chrony_service="$(chrony_service_name)"
    if ! chrony_time_sync_running "$chrony_service"; then
        echo "Chrony time synchronization is not running after boot; restarting ${chrony_service}"
        restart_chrony_time_sync_service "$chrony_service" || return "$ERR_CHRONY_CONFIG_FAIL"
    elif [ "$(chrony_time_source "$sources_file")" != "PHC" ] && find_hyperv_phc /sys/class/ptp /dev >/dev/null; then
        echo "Hyper-V PHC appeared after Chrony started; restarting ${chrony_service} to use it"
        restart_chrony_time_sync_service "$chrony_service" || return "$ERR_CHRONY_CONFIG_FAIL"
    else
        echo "aks-time-sync.service configured Chrony during boot"
    fi
    log_chrony_time_source "$chrony_service" "$sources_file"
    start_chrony_ntp_sync_check_for_microsoft_ntp /run/aks-chrony-ntp-sync.status "$sources_file"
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
        echo "NTP synchronization confirmed through the Ubuntu NTP pools"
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
        check_acl_chrony_time_sync /run/aks-chrony-ntp-sync.status /dev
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
        --generate-sources) generate_chrony_time_sources /run/aks-time-sync ;;
        *) echo "ERROR: expected --generate-sources" >&2; exit 1 ;;
    esac
fi
