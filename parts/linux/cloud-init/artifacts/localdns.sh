#! /bin/bash
set -euo pipefail

# localdns systemd unit.
# This systemd unit runs coredns as a caching with serve-stale functionality for both pod DNS and node DNS queries.
# It also upgrades to TCP for better reliability of upstream connections.

# Also defined in cse_helper file. Not sourcing the entire cse_helper file here.
# These exit codes will be handled in cse_config file.
ERR_LOCALDNS_FAIL=216 # Unable to start localdns systemd unit.
ERR_LOCALDNS_COREFILE_NOTFOUND=217 # Localdns corefile not found.
ERR_LOCALDNS_SLICEFILE_NOTFOUND=218 # Localdns slicefile not found.
ERR_LOCALDNS_BINARY_ERR=219 # Localdns binary not found or not executable.

# Global constants used in this file.
# -------------------------------------------------------------------------------------------------
# Localdns script path.
LOCALDNS_SCRIPT_PATH="/opt/azure/containers/localdns"
# Cgroup v2 directory for the localdns service (matches Slice=localdns.slice in localdns.service).
LOCALDNS_CGROUP_DIR="/sys/fs/cgroup/localdns.slice/localdns.service"

# Localdns corefile is created only when localdns profile has state enabled.
# This should match with 'path' defined in parts/linux/cloud-init/nodecustomdata.yml.
LOCALDNS_CORE_FILE="${LOCALDNS_SCRIPT_PATH}/localdns.corefile"

# This is the localdns corefile that has updated UpstreamDNSServerIPs and will be used by the localdns systemd unit.
LIVEPATCHED_LOCALDNS_CORE_FILE="${LOCALDNS_SCRIPT_PATH}/livepatched.localdns.corefile"

UPDATED_LOCALDNS_CORE_FILE="${LOCALDNS_SCRIPT_PATH}/updated.localdns.corefile"

# What the Azure DNS placeholder resolved to in UPDATED_LOCALDNS_CORE_FILE on this start: the VNet DNS
# servers when they were substituted, or 168.63.129.16 itself when no substitution applied. The runtime
# live-patching handler (localdns-livepatch-handler.sh) rebuilds the served corefile with exactly these
# servers instead of re-reading resolv.conf, which lists the localdns listener while localdns runs.
# Under /run so a value from an earlier boot can never outlive the start that wrote it.
LOCALDNS_VNET_DNS_FORWARD_SERVERS_FILE="/run/localdns/vnet-dns-forward-servers"

# This is slice file used by localdns systemd unit.
# This should match with 'path' defined in parts/linux/cloud-init/nodecustomdata.yml.
LOCALDNS_SLICE_PATH="/etc/systemd/system"
LOCALDNS_SLICE_FILE="${LOCALDNS_SLICE_PATH}/localdns.slice"

# Azure DNS IP.
AZURE_DNS_IP="168.63.129.16"

# Localdns node listener IP.
LOCALDNS_NODE_LISTENER_IP="169.254.10.10"

# Localdns cluster listener IP.
LOCALDNS_CLUSTER_LISTENER_IP="169.254.10.11"

# Localdns shutdown delay.
# Paid on every exit that finds CoreDNS still running, which since the SIGTERM trap
# (see the trap block near the end of this file) includes every systemd stop, not just
# the script's own error exits. Measured contribution to a stop: 5-6s of a 6-8s restart.
LOCALDNS_SHUTDOWN_DELAY=5

# Localdns pid file.
LOCALDNS_PID_FILE="/run/localdns.pid"

# Path of coredns binary used by localdns.
COREDNS_BINARY_PATH="${LOCALDNS_SCRIPT_PATH}/binary/coredns"

# Path to systemd resolv.
RESOLV_CONF="/run/systemd/resolve/resolv.conf"

# Constant for networkctl reload command.
# This is used by disable_dhcp_use_clusterlistener and cleanup_localdns_configs functions.
NETWORKCTL_RELOAD_CMD="networkctl reload"

# Maximum time in seconds to wait for a networkctl reload to converge before giving up.
# Matches the budget wait_for_localdns_removed_from_resolv_conf gets for the mirror-image
# reload on the cleanup path.
NETWORK_RELOAD_SETTLE_TIMEOUT=5

# Name and root directory of the network drop-in that keeps the default route interface's DHCPv4
# lease across the networkd reconfigures localdns causes. See write_keep_dhcp_dropin.
LOCALDNS_KEEP_DHCP_DROPIN_NAME="60-localdns-keep-dhcp.conf"
LOCALDNS_KEEP_DHCP_DROPIN_ROOT="${LOCALDNS_KEEP_DHCP_DROPIN_ROOT:-/etc/systemd/network}"

START_LOCALDNS_TIMEOUT=10

# DNS health check timeout.
DNS_HEALTH_CHECK_TIMEOUT=2
DNS_HEALTH_CHECK_TRIES=2

# Overridable so the LPS e2e scenarios can point the bootstrap fetch at a fake LPS through a unit drop-in.
AKS_NODE_CONTROLLER_BINARY="${AKS_NODE_CONTROLLER_BINARY:-/opt/azure/containers/aks-node-controller}"

# The corefileVersion this start fetched from LPS and applied the limits of. Written to the .version
# file only once CoreDNS is ready on it (commit_localdns_corefile_version); a start that fetched
# nothing leaves it empty, so a plain restart never writes the .version file.
LOCALDNS_PENDING_COREFILE_VERSION=""

# Written when CoreDNS did not come up on an LPS patch earlier in this boot. While it exists, starts
# skip the LPS fetch and serve the baked corefile; the runtime live-patching handler retries the
# version once the node has joined. Under /run so a reboot gives LPS another try.
LOCALDNS_LPS_REJECTED_MARKER="${LOCALDNS_LPS_REJECTED_MARKER:-/run/localdns/lps-corefile-rejected}"

# Guest agent events, the directory the CSE and the live-patching reconciler write theirs to.
LOCALDNS_EVENTS_DIR="${LOCALDNS_EVENTS_DIR:-/var/log/azure/Microsoft.Azure.Extensions.CustomScript/events}"

# Shared with the runtime live-patching handler and installed next to this script: CPU and memory
# limit live patching, rendering the served Corefile and exporting its forward IPs, and the CoreDNS
# readiness check. Without it a start cannot render the served Corefile and fails; cleanup still works.
# Its functions log what they do on stderr, which the calls below fold into this script's output.
LOCALDNS_LIMITS_SCRIPT="${LOCALDNS_LIMITS_SCRIPT:-${LOCALDNS_SCRIPT_PATH}/localdns-limits.sh}"
if [ -f "${LOCALDNS_LIMITS_SCRIPT}" ]; then
    # shellcheck source=parts/linux/cloud-init/artifacts/localdns-limits.sh
    source "${LOCALDNS_LIMITS_SCRIPT}"
else
    echo "WARNING: ${LOCALDNS_LIMITS_SCRIPT} not found; localdns cannot start or be live patched."
fi

# Function definitions used in this file.
# functions defined until "${__SOURCED__:+return}" are sourced and tested in -
# spec/parts/linux/cloud-init/artifacts/localdns_spec.sh.
# -------------------------------------------------------------------------------------------------
# Verify that the localdns corefile exists and is not empty.
verify_localdns_corefile() {
    if [ -z "${LOCALDNS_CORE_FILE:-}" ]; then
        echo "LOCALDNS_CORE_FILE is not set or is empty."
        return 1
    fi

    # Check if corefile exists, is not empty, else attempt to regenerate it.
    if [ ! -f "${LOCALDNS_CORE_FILE}" ] || [ ! -s "${LOCALDNS_CORE_FILE}" ]; then
        echo "Localdns corefile either does not exist or is empty at ${LOCALDNS_CORE_FILE}."

        echo "Attempting to regenerate localdns corefile..."
        if regenerate_localdns_corefile; then
            echo "Localdns corefile regenerated successfully."
            return 0
        else
            echo "Failed to regenerate localdns corefile."
            return 1
        fi
    fi
    return 0
}

# Verify that the localdns slice file exists and is not empty.
verify_localdns_slicefile() {
    if [ -z "${LOCALDNS_SLICE_FILE:-}" ]; then
        echo "LOCALDNS_SLICE_FILE is not set or is empty."
        return 1
    fi

    if [ ! -f "${LOCALDNS_SLICE_FILE}" ] || [ ! -s "${LOCALDNS_SLICE_FILE}" ]; then
        echo "Localdns slice file does not exist at ${LOCALDNS_SLICE_FILE}."
        return 1
    fi
    return 0
}

# Verify that the localdns binary exists and is executable.
verify_localdns_binary() {
    if [ -z "${COREDNS_BINARY_PATH:-}" ]; then
        echo "COREDNS_BINARY_PATH is not set or is empty."
        return 1
    fi

    if [ ! -f "${COREDNS_BINARY_PATH}" ] || [ ! -x "${COREDNS_BINARY_PATH}" ]; then
        echo "Coredns binary either doesn't exist or isn't executable at ${COREDNS_BINARY_PATH}."
        return 1
    fi

    if ! "${COREDNS_BINARY_PATH}" --version >/dev/null 2>&1; then
        echo "Failed to execute '--version'."
        return 1
    fi
    return 0
}

# Regenerate the localdns corefile from base64 encoded content.
# This is used when the corefile goes missing.
regenerate_localdns_corefile() {
    local corefile_to_use
    corefile_to_use=$(select_localdns_corefile) || true
    if [ -z "${corefile_to_use}" ]; then
        echo "No corefile selected. Cannot regenerate corefile."
        return 1
    fi

    echo "Regenerating localdns corefile at ${LOCALDNS_CORE_FILE}"

    mkdir -p "$(dirname "${LOCALDNS_CORE_FILE}")"
    # Decode base64 corefile content and write to corefile.
    if ! echo "${corefile_to_use}" | base64 -d > "${LOCALDNS_CORE_FILE}"; then
        echo "Failed to decode and write corefile."
        return 1
    fi

    chmod 0644 "${LOCALDNS_CORE_FILE}" || {
        echo "Failed to set permissions on ${LOCALDNS_CORE_FILE}"
        return 1
    }

    echo "Successfully regenerated localdns corefile."
    return 0
}

localdns_source_corefile() {
    if [ -s "${LIVEPATCHED_LOCALDNS_CORE_FILE:-}" ]; then
        echo "${LIVEPATCHED_LOCALDNS_CORE_FILE}"
        return 0
    fi
    echo "${LOCALDNS_CORE_FILE}"
}

# Record which servers the Azure DNS placeholder now resolves to in the served corefile (see
# LOCALDNS_VNET_DNS_FORWARD_SERVERS_FILE). Best effort: without the record the runtime handler falls
# back to restarting localdns.service, which redoes the substitution here, so a failed write must not
# fail startup.
record_vnet_dns_forward_servers() {
    local forward_servers="$1"
    local record_file="${LOCALDNS_VNET_DNS_FORWARD_SERVERS_FILE:-}"
    local tmp

    if [ -z "${record_file}" ]; then
        return 0
    fi
    if ! mkdir -p "$(dirname "${record_file}")" || ! tmp="$(mktemp "${record_file}.XXXXXX")"; then
        echo "WARNING: Failed to record VNet DNS forward servers at ${record_file}."
        return 0
    fi
    if ! printf '%s\n' "${forward_servers}" > "${tmp}" || ! chmod 0644 "${tmp}" || ! mv -f "${tmp}" "${record_file}"; then
        rm -f "${tmp}"
        echo "WARNING: Failed to record VNet DNS forward servers at ${record_file}."
        return 0
    fi
    echo "Recorded VNet DNS forward servers at ${record_file}: ${forward_servers}"
    return 0
}

# Replace AzureDNSIP in corefile with VNET DNS ServerIPs if necessary.
replace_azurednsip_in_corefile() {
    # Drop the previous record first: the served corefile is being rebuilt, so a record that outlived
    # a failed substitution would describe a corefile that no longer exists.
    rm -f "${LOCALDNS_VNET_DNS_FORWARD_SERVERS_FILE:-}" 2>/dev/null || true

    if [ -z "${RESOLV_CONF:-}" ]; then
        echo "RESOLV_CONF is not set or is empty."
        return 1
    fi

    if [ -z "${AZURE_DNS_IP:-}" ]; then
        echo "AZURE_DNS_IP is not set or is empty."
        return 1
    fi

    if [ ! -f "$RESOLV_CONF" ]; then
        echo "$RESOLV_CONF not found."
        return 1
    fi

    # Get the upstream VNET DNS servers from /run/systemd/resolve/resolv.conf.
    UPSTREAM_VNET_DNS_SERVERS=$(awk '/^nameserver/ {print $2}' "$RESOLV_CONF" | paste -sd' ')
    if [ -z "${UPSTREAM_VNET_DNS_SERVERS}" ] || [ "$UPSTREAM_VNET_DNS_SERVERS" = '""' ]; then
        echo "No Upstream VNET DNS servers found in $RESOLV_CONF."
        localdns_emit_runtime_failure startup "No upstream DNS servers found in ${RESOLV_CONF}."
        return 1
    fi
    echo "Found upstream VNET DNS servers: ${UPSTREAM_VNET_DNS_SERVERS}"

    # Based on customer input, corefile was generated in pkg/agent/baker.go.
    # Replace 168.63.129.16 with VNET DNS ServerIPs only if VNET DNS ServerIPs is not equal to 168.63.129.16
    # and also not equal to the localdns node listener IP to avoid creating a circular dependency.
    # Corefile will have 168.63.129.16 when user input has VnetDNS value for forwarddestination.
    # Note - For root domain under VnetDNSOverrides, all DNS traffic should be forwarded to VnetDNS.
    local source_corefile
    source_corefile="$(localdns_source_corefile)"

    local forward_servers="${AZURE_DNS_IP}"
    if [ "${UPSTREAM_VNET_DNS_SERVERS}" != "${AZURE_DNS_IP}" ] && [ "${UPSTREAM_VNET_DNS_SERVERS}" != "${LOCALDNS_NODE_LISTENER_IP}" ]; then
        echo "Replacing Azure DNS IP ${AZURE_DNS_IP} with upstream VNET DNS servers ${UPSTREAM_VNET_DNS_SERVERS} in corefile ${UPDATED_LOCALDNS_CORE_FILE}"
        forward_servers="${UPSTREAM_VNET_DNS_SERVERS}"
    else
        echo "Skipping DNS IP replacement. Upstream VNET DNS servers (${UPSTREAM_VNET_DNS_SERVERS}) match either Azure DNS IP (${AZURE_DNS_IP}) or localdns node listener IP (${LOCALDNS_NODE_LISTENER_IP})"
    fi
    # The same render the live-patch handler uses (localdns-limits.sh). With no replacement,
    # forward_servers is the Azure DNS IP itself and the source is served as is.
    localdns_render_served_corefile "${source_corefile}" "${UPDATED_LOCALDNS_CORE_FILE}" "${forward_servers}" "${AZURE_DNS_IP}" || {
        echo "Failed to render ${UPDATED_LOCALDNS_CORE_FILE} from ${source_corefile}"
        return 1
    }
    if [ "${forward_servers}" != "${AZURE_DNS_IP}" ]; then
        echo "Successfully updated ${UPDATED_LOCALDNS_CORE_FILE}"
    fi

    if [ ! -f "${UPDATED_LOCALDNS_CORE_FILE}" ] || [ ! -s "${UPDATED_LOCALDNS_CORE_FILE}" ]; then
        echo "Updated Localdns corefile either does not exist or is empty at ${UPDATED_LOCALDNS_CORE_FILE}."
        return 1
    fi

    chmod 0644 "${UPDATED_LOCALDNS_CORE_FILE}" || {
        echo "Failed to set permissions on ${UPDATED_LOCALDNS_CORE_FILE}"
        return 1
    }

    record_vnet_dns_forward_servers "${forward_servers}"

    # Export the forward IPs for the metrics exporter (best-effort; localdns-limits.sh), the same export
    # the live-patch handler runs after an in-place reload.
    localdns_export_forward_ips "${UPDATED_LOCALDNS_CORE_FILE}" "${LOCALDNS_SCRIPT_PATH}/forward_ips.prom" \
        "${LOCALDNS_NODE_LISTENER_IP}" "${LOCALDNS_CLUSTER_LISTENER_IP}" ||
        echo "WARNING: Failed to export forward IPs. Metrics export skipped."

    # Persist the upstream DNS server(s) so aks-localdns-hosts-setup.sh can resolve against them
    # directly, bypassing localdns. Without this, the timer's dig queries would go through
    # localdns (169.254.10.10) → hosts plugin → stale answers from /etc/localdns/hosts,
    # creating a self-referential loop where IPs can never refresh.
    local upstream_dns_file="/etc/localdns/upstream-dns"
    mkdir -p "$(dirname "${upstream_dns_file}")" 2>/dev/null || true
    echo "${UPSTREAM_VNET_DNS_SERVERS}" > "${upstream_dns_file}" || {
        echo "WARNING: Failed to write upstream DNS to ${upstream_dns_file}"
        # Non-fatal: if this file is missing or empty, aks-localdns-hosts-setup.sh falls back to the system resolver.
    }
    chmod 0644 "${upstream_dns_file}" 2>/dev/null || true
    echo "Persisted upstream DNS servers to ${upstream_dns_file}: ${UPSTREAM_VNET_DNS_SERVERS}"

    return 0
}

# Discard the live-patched corefile (and its version sidecar) so localdns_source_corefile falls
# back to the baked corefile that regenerate_localdns_corefile just rebuilt from live CustomData.
#
# This is what keeps a live patch from outliving the config that justified it. The live-patched
# corefile is written once and never expires on its own, while the baked corefile is regenerated on
# every startup, so without this a node that was live-patched once would keep serving that frozen
# corefile forever -- including after the agent pool's DNS config legitimately changed.
discard_livepatched_localdns_corefile() {
    local reason="${1:-}"
    if [ -z "${LIVEPATCHED_LOCALDNS_CORE_FILE:-}" ]; then
        return 0
    fi
    if [ ! -e "${LIVEPATCHED_LOCALDNS_CORE_FILE}" ] && [ ! -e "$(localdns_corefile_version_file)" ]; then
        return 0
    fi
    rm -f "${LIVEPATCHED_LOCALDNS_CORE_FILE}" "$(localdns_corefile_version_file)" || {
        echo "WARNING: Failed to discard live-patched localdns corefile ${LIVEPATCHED_LOCALDNS_CORE_FILE}."
        return 1
    }
    echo "Discarded live-patched localdns corefile (${reason}); falling back to ${LOCALDNS_CORE_FILE}."
    return 0
}

refresh_localdns_corefile_from_lps() {
    if [ -z "${LIVEPATCHED_LOCALDNS_CORE_FILE:-}" ]; then
        # Fail open, like every other path in this function. localdns.sh runs under `set -e`
        # and this is called unguarded, so returning non-zero here aborts startup and costs the
        # node localdns entirely -- over a variable that is assigned unconditionally at the top
        # of this file. With no path to write, there is simply no live patch to apply, and
        # replace_azurednsip_in_corefile falls through to the baked corefile on its own.
        echo "LIVEPATCHED_LOCALDNS_CORE_FILE is not set or is empty; skipping LocalDNS LPS config fetch."
        return 0
    fi

    # The RP opts an agent pool into live patching through provisioning. A node it did not opt in runs
    # the Corefile and limits provisioning wrote, whatever LPS publishes, so a pool the RP reimages
    # instead of live patching gets the config it was reimaged with rather than one from LPS.
    if ! command -v localdns_live_patching_enabled >/dev/null 2>&1 || ! localdns_live_patching_enabled; then
        echo "LocalDNS live patching is not enabled for this node's agent pool; skipping LocalDNS LPS config fetch and serving the baked corefile."
        if ! discard_livepatched_localdns_corefile "LocalDNS live patching not enabled"; then
            echo "WARNING: this start serves the live-patched corefile because it could not be removed."
        fi
        return 0
    fi

    # LPS is only for bootstrap: the node has no usable kubeconfig yet, so it cannot read the
    # live-patching ConfigMap and asks LPS instead. Once the kubelet kubeconfig exists this is a
    # restart or a reboot, and the runtime live-patching loop owns the live-patched corefile. Fetching
    # here as well would let a stale or empty LPS answer overwrite or revoke what that loop applied --
    # the handler's fallback restart of localdns.service lands right here -- and would block every
    # restart on IMDS and LPS while node DNS is torn down. CSE starts localdns before kubelet, so the
    # first start on a node always takes the fetch.
    local kubeconfig="${KUBECONFIG:-/var/lib/kubelet/kubeconfig}"
    if [ -e "${kubeconfig}" ]; then
        echo "Kubelet kubeconfig ${kubeconfig} exists, so this is not a bootstrap start; skipping LocalDNS LPS config fetch."
        return 0
    fi

    # An earlier start in this boot could not bring CoreDNS up on the LPS patch. Fetching again would
    # get the same patch and fail the same way until CSE gives up and provisioning fails.
    if [ -e "${LOCALDNS_LPS_REJECTED_MARKER}" ]; then
        echo "CoreDNS did not come up on LPS corefileVersion $(cat "${LOCALDNS_LPS_REJECTED_MARKER}") earlier in this boot; skipping LocalDNS LPS config fetch."
        return 0
    fi

    if [ ! -x "${AKS_NODE_CONTROLLER_BINARY}" ]; then
        echo "AKS node controller binary not found at ${AKS_NODE_CONTROLLER_BINARY}; skipping LocalDNS LPS config fetch."
        # No binary means live patching cannot be reasserted on this node, so any corefile left
        # behind by an earlier boot is unverifiable. Drop it rather than serve it indefinitely.
        discard_livepatched_localdns_corefile "aks-node-controller binary unavailable" || true
        return 0
    fi
    if ! command -v localdns_limits_preflight >/dev/null 2>&1; then
        echo "LocalDNS limit functions are unavailable; skipping LocalDNS LPS config fetch."
        return 0
    fi

    # Same order as the runtime handler (localdns-livepatch-handler.sh): preflight, render, limits,
    # then CoreDNS starts on the result and the version is committed once it is ready. The preflight
    # comes first so that a node whose limits cannot be managed fetches and writes nothing.
    local preflight
    local baked_cpu
    local baked_memory
    local previous_cpu
    local previous_memory
    local revoked_version
    local had_patch=false
    if ! preflight="$(localdns_limits_preflight)"; then
        echo "LocalDNS limits preflight failed: ${preflight}; skipping LocalDNS LPS config fetch."
        return 0
    fi
    read -r baked_cpu baked_memory previous_cpu previous_memory <<< "${preflight}"

    # The fetch command is fail-open and always exits successfully. Its final stdout line is the
    # machine-readable outcome.
    #
    # Outcomes split by whether LPS is authoritative about this node:
    #   rendered/alreadyCurrent - LPS published a corefile; keep the live-patched source and apply
    #     its limits (apply_lps_localdns_limits).
    #   notFound/noCorefileData - LPS is reachable and has nothing (or nothing usable) for this
    #     node. That is authoritative, so any previously live-patched corefile is revoked and the
    #     baked corefile and limits take over again.
    #   failed/unexpected - the fetch itself broke, so LPS said nothing either way. Keep the last
    #     known-good live-patched corefile; discarding on a transient error would flap this node's
    #     DNS config on every network hiccup.
    local outcome
    # `outcome=$(...)` on its own line propagates the command's status, so under `set -e` a
    # non-zero exit aborts startup -- which the comment above assumes cannot happen. It can:
    # aks-node-controller is replaceable independently of this script via the hotfix path, so
    # a binary without this subcommand exits non-zero even though the -x check passed.
    if ! outcome="$("${AKS_NODE_CONTROLLER_BINARY}" localdns fetch-config --output "${LIVEPATCHED_LOCALDNS_CORE_FILE}")"; then
        # A non-zero exit is not one of the documented outcomes -- the binary never got far
        # enough to report one. Behave like `failed` (keep whatever corefile we have), but log
        # it distinctly so a broken or version-mismatched binary is not read as LPS trouble.
        echo "LocalDNS LPS config fetch command exited non-zero; continuing with existing corefile."
        return 0
    fi
    case "$(printf '%s\n' "${outcome}" | tail -n 1)" in
        rendered|alreadyCurrent)
            echo "LocalDNS LPS config fetch outcome: ${outcome}"
            apply_lps_localdns_limits "${outcome}" "${baked_cpu}" "${baked_memory}" "${previous_cpu}" "${previous_memory}"
            ;;
        notFound|noCorefileData)
            echo "LocalDNS LPS config fetch outcome: ${outcome}; LPS has no corefile for this node."
            if [ -e "${LIVEPATCHED_LOCALDNS_CORE_FILE}" ]; then
                had_patch=true
                revoked_version="$(localdns_committed_corefile_version)"
            fi
            if ! discard_livepatched_localdns_corefile "LPS outcome ${outcome}"; then
                localdns_emit_lps_event Failed "LPS outcome ${outcome}, but the live-patched corefile could not be removed and is still served" Error
            elif [ "${had_patch}" = true ]; then
                localdns_emit_lps_event Revoked "corefileVersion=${revoked_version:-uncommitted} revoked (LPS outcome ${outcome}); serving the baked corefile"
            fi
            reset_localdns_limits_to_baked "${baked_cpu}" "${baked_memory}"
            ;;
        failed)
            echo "LocalDNS LPS config fetch outcome: ${outcome}; continuing with existing corefile."
            ;;
        *)
            echo "Unexpected LocalDNS LPS config fetch outcome: ${outcome}; continuing with existing corefile."
            ;;
    esac
    return 0
}

localdns_corefile_version_file() {
    echo "${LIVEPATCHED_LOCALDNS_CORE_FILE}.version"
}

# Prints the committed corefileVersion, or nothing when no version is committed.
localdns_committed_corefile_version() {
    if [ -s "$(localdns_corefile_version_file)" ]; then
        tr -d '[:space:]' < "$(localdns_corefile_version_file)"
    fi
}

# Records what a bootstrap start did with the LPS patch as a guest agent event,
# AKS.LivePatching.localDNS.<outcome>, the event the runtime live-patching handler writes too; the
# message's path= tells them apart. A failure to write it is logged and never fails the start.
localdns_emit_lps_event() {
    local outcome="$1"
    local message="$2"
    local level="${3:-Informational}"
    if ! localdns_write_guest_agent_event "AKS.LivePatching.localDNS.${outcome}" "$level" "path=bootstrap ${message}"; then
        echo "WARNING: Failed to write the localDNS ${outcome} event to ${LOCALDNS_EVENTS_DIR}."
    fi
}

# Applies the CPU and memory limits of the corefileVersion LPS returned, before CoreDNS starts.
# A failure must not fail localdns.service or provisioning: the limits go back to what the slice ran
# with, the live-patched corefile is discarded, and CoreDNS starts on the baked corefile and limits.
# The runtime handler retries the patch once the node has joined. On success, records the version for
# commit_localdns_corefile_version.
apply_lps_localdns_limits() {
    local outcome="$1"
    local baked_cpu="$2"
    local baked_memory="$3"
    local previous_cpu="$4"
    local previous_memory="$5"
    local desired
    local desired_version
    local desired_cpu
    local desired_memory
    local limits_error
    local reverted
    local revert_state

    if ! desired="$(localdns_limits_from_anc_output "${outcome}" "${baked_cpu}" "${baked_memory}")"; then
        echo "WARNING: ${desired}; discarding the LPS corefile."
        discard_livepatched_localdns_corefile "unreadable aks-node-controller output" || true
        localdns_emit_lps_event Failed "${desired}; serving the baked corefile" Error
        return 0
    fi
    read -r desired_version desired_cpu desired_memory <<< "${desired}"
    if ! { limits_error="$(localdns_limits_apply "${desired_cpu}" "${desired_memory}" "${baked_cpu}" "${baked_memory}")"; } 2>&1; then
        echo "WARNING: live patching ${limits_error}."
        if { reverted="$(localdns_limits_revert "${previous_cpu}" "${previous_memory}" "${baked_cpu}" "${baked_memory}")"; } 2>&1; then
            echo "Reverted the localdns.slice limits to ${reverted}."
            revert_state="limits reverted to ${reverted}"
        else
            echo "WARNING: Reverting the localdns.slice limits also failed; ${reverted}."
            revert_state="reverting the limits also failed: ${reverted}"
        fi
        discard_livepatched_localdns_corefile "limits of corefileVersion ${desired_version} could not be applied" || true
        localdns_emit_lps_event Failed "corefileVersion=${desired_version}; live patching ${limits_error}; ${revert_state}; serving the baked corefile" Error
        return 0
    fi
    LOCALDNS_PENDING_COREFILE_VERSION="${desired_version}"
    return 0
}

# Resets the limits to the baked ones when LPS revokes the live patch. Best effort, like the revoke.
reset_localdns_limits_to_baked() {
    local baked_cpu="$1"
    local baked_memory="$2"
    local state

    if ! { state="$(localdns_limits_revert "${baked_cpu}" "${baked_memory}" "${baked_cpu}" "${baked_memory}")"; } 2>&1; then
        echo "WARNING: Resetting the localdns.slice limits to the baked ones failed; ${state}."
    fi
    return 0
}

# Commits the LPS patch this start applied: the .version file says its corefile and limits are in
# effect. Called once CoreDNS is ready; a start that fetched nothing has no version to write.
commit_localdns_corefile_version() {
    if [ -z "${LOCALDNS_PENDING_COREFILE_VERSION}" ]; then
        return 0
    fi
    if ! localdns_write_corefile_version "$(localdns_corefile_version_file)" "${LOCALDNS_PENDING_COREFILE_VERSION}"; then
        echo "WARNING: Failed to write $(localdns_corefile_version_file); the runtime live patching retries it."
        localdns_emit_lps_event Failed "corefileVersion=${LOCALDNS_PENDING_COREFILE_VERSION} is served, but its .version could not be written; the runtime live patching commits it" Error
        return 0
    fi
    echo "Committed LocalDNS corefileVersion ${LOCALDNS_PENDING_COREFILE_VERSION}."
    localdns_emit_lps_event Succeeded "corefileVersion=${LOCALDNS_PENDING_COREFILE_VERSION}"
    return 0
}

# Undoes the LPS patch this start applied when CoreDNS did not come up on it, so the restart serves the
# baked corefile and limits instead of fetching the same patch, failing again, and failing provisioning.
# A no-op on a start that applied no LPS patch.
abandon_lps_localdns_patch() {
    local reason="$1"
    local version="${LOCALDNS_PENDING_COREFILE_VERSION}"
    local baked
    local baked_cpu
    local baked_memory

    if [ -z "${version}" ]; then
        return 0
    fi
    LOCALDNS_PENDING_COREFILE_VERSION=""
    echo "CoreDNS ${reason} on LPS corefileVersion ${version}; the next start serves the baked corefile and limits."
    localdns_emit_lps_event Failed "corefileVersion=${version}; CoreDNS ${reason} on it; the next start serves the baked corefile and limits" Error
    if ! discard_livepatched_localdns_corefile "CoreDNS ${reason} on corefileVersion ${version}"; then
        echo "WARNING: corefileVersion ${version} could not be removed, so the next start serves it again."
    fi
    if baked="$(localdns_limits_read_baked)"; then
        read -r baked_cpu baked_memory <<< "${baked}"
        reset_localdns_limits_to_baked "${baked_cpu}" "${baked_memory}"
    else
        echo "WARNING: ${baked}; the localdns.slice limits stay at corefileVersion ${version}'s."
    fi
    if ! mkdir -p "$(dirname "${LOCALDNS_LPS_REJECTED_MARKER}")" ||
        ! printf '%s\n' "${version}" > "${LOCALDNS_LPS_REJECTED_MARKER}"; then
        echo "WARNING: Failed to write ${LOCALDNS_LPS_REJECTED_MARKER}; the next start fetches from LPS again."
    fi
    return 0
}

# Build iptables rules to skip conntrack for DNS traffic to and from localdns.
build_localdns_iptable_rules() {
    # These rules skip conntrack for DNS requests to, and responses from, the local DNS service IPs to save conntrack table space.
    # OUTPUT destination rules affect node services and hostNetwork: true pods.
    # PREROUTING destination rules affect traffic from regular pods.
    # Loop over chains, IPs, and protocols to create the rules.
    for CHAIN in OUTPUT PREROUTING; do
        for IP in ${LOCALDNS_NODE_LISTENER_IP} ${LOCALDNS_CLUSTER_LISTENER_IP}; do
            for PROTO in tcp udp; do
                IPTABLES_RULES+=("${CHAIN} -p ${PROTO} -d ${IP} --dport 53 -j NOTRACK")
            done
        done
    done

    # Localdns responses are generated by the local coredns process, so response packets traverse OUTPUT.
    # They do not traverse PREROUTING, which only handles packets arriving from the network before local routing.
    for IP in ${LOCALDNS_NODE_LISTENER_IP} ${LOCALDNS_CLUSTER_LISTENER_IP}; do
        for PROTO in tcp udp; do
            IPTABLES_RULES+=("OUTPUT -p ${PROTO} -s ${IP} --sport 53 -j NOTRACK")
        done
    done
}

# Verify that the default route interface is set and not empty.
verify_default_route_interface() {
    if [ -z "${DEFAULT_ROUTE_INTERFACE:-}" ]; then
        echo "Unable to determine the default route interface for ${AZURE_DNS_IP}."

        # Extracting default route interface using AzureDNSIP should work in most of the cases.
        # But if user or some process blackholes the route to AzureDNSIP, then -
        # Attempt to determine the default route interface using the upstream VNET DNS servers.
        # This will typically be eth0.
        VNET_DNS_SERVERS=$(awk '/^nameserver/ {print $2}' "$RESOLV_CONF" | paste -sd' ')

        # Extract first DNS server for route determination.
        FIRST_DNS_SERVER=$(echo "${VNET_DNS_SERVERS}" | awk '{print $1}')

        if [ -n "${FIRST_DNS_SERVER}" ] && [ "${FIRST_DNS_SERVER}" != "${LOCALDNS_NODE_LISTENER_IP}" ]; then
            echo "Using upstream VNET DNS server: ${FIRST_DNS_SERVER} to determine default route interface."
            DEFAULT_ROUTE_INTERFACE="$(ip -j route get "${FIRST_DNS_SERVER}" 2>/dev/null | jq -r 'if type == "array" and length > 0 then .[0].dev else empty end')"
        fi

        if [ -z "${DEFAULT_ROUTE_INTERFACE:-}" ]; then
            echo "Unable to determine the default route interface using fallback method with ${FIRST_DNS_SERVER}."
            return 1
        fi
    fi
    return 0
}

# Verify that the network file exists and is not empty.
verify_network_file() {
    if [ ! -f "${NETWORK_FILE:-}" ]; then
        echo "Unable to determine network file for interface."
        return 1
    fi
    return 0
}

# Verify that the network drop-in directory exists and is not empty.
verify_network_dropin_dir() {
    if [ -z "${NETWORK_DROPIN_DIR:-}" ]; then
        echo "NETWORK_DROPIN_DIR is not set or is empty."
        return 1
    fi

    if [ ! -d "${NETWORK_DROPIN_DIR}" ]; then
        echo "Network drop-in directory does not exist."
        return 1
    fi
    return 0
}

# Initialize network variables that may not be set during restarts or cleanup traps.
# This function can be called both during startup and in cleanup functions to ensure variables are available.
initialize_network_variables() {
    local alternate_nameserver
    # Determine the default route interface if not already set.
    # This will typically be eth0.
    if [ -z "${DEFAULT_ROUTE_INTERFACE:-}" ]; then
        DEFAULT_ROUTE_INTERFACE="$(ip -j route get "${AZURE_DNS_IP}" 2>/dev/null | jq -r 'if type == "array" and length > 0 then .[0].dev else empty end')"
        if ! verify_default_route_interface; then
            echo "Failed to determine default route interface during variable initialization."
            alternate_nameserver=unavailable
            if [ -n "${FIRST_DNS_SERVER:-}" ] && [ "${FIRST_DNS_SERVER}" != "${LOCALDNS_NODE_LISTENER_IP}" ]; then
                alternate_nameserver=present
            fi
            localdns_emit_runtime_failure startup \
                "Unable to determine the default route interface. alternate_nameserver=${alternate_nameserver}"
            return 1
        fi
    fi

    # Get the network file associated with the default route interface if not already set.
    # This will typically be /run/systemd/network/10-netplan-eth0.network.
    if [ -z "${NETWORK_FILE:-}" ]; then
        NETWORK_FILE="$(networkctl --json=short status "${DEFAULT_ROUTE_INTERFACE}" 2>/dev/null | jq -r '.NetworkFile')"
        if ! verify_network_file; then
            echo "Failed to determine network file during variable initialization."
            localdns_emit_runtime_failure startup "Failed to determine network file during variable initialization."
            return 1
        fi
    fi

    # Get the network drop-in directory.
    # This will typically be /run/systemd/network/10-netplan-eth0.network.d
    if [ -z "${NETWORK_DROPIN_DIR:-}" ]; then
        NETWORK_DROPIN_DIR="/run/systemd/network/${NETWORK_FILE##*/}.d"
    fi

    # Set the network drop-in file path if not already set.
    # 70-localdns.conf file is written later in disable_dhcp_use_clusterlistener function.
    # disable_dhcp_use_clusterlistener function is called after the cleanup function.
    if [ -z "${NETWORK_DROPIN_FILE:-}" ]; then
        NETWORK_DROPIN_FILE="${NETWORK_DROPIN_DIR}/70-localdns.conf"
    fi

    return 0
}

# Start localdns service.
start_localdns() {
    echo "Starting localdns: ${COREDNS_COMMAND}."
    rm -f "${LOCALDNS_PID_FILE}"
    # '&' is needed to put the command in the background.
    # This is because systemd will wait for the process to exit before continuing.
    # This is not what we want, as we want to run in the background.
    # The PID file will be created by coredns when it starts.
    # The PID file is used to track the process ID of coredns.
    # This is needed to send a SIGINT to coredns when we want to stop it.
    ${COREDNS_COMMAND} &

    # Wait until the PID file is created.
    local elapsed=0
    while [ ! -f "${LOCALDNS_PID_FILE}" ]; do
        sleep 1
        elapsed=$((elapsed + 1))
        if [ "$elapsed" -ge "$START_LOCALDNS_TIMEOUT" ]; then
            echo "Timed out waiting for CoreDNS to create PID file at ${LOCALDNS_PID_FILE}."
            return 1
        fi
    done

    COREDNS_PID="$(cat ${LOCALDNS_PID_FILE})"
    echo "Localdns PID is ${COREDNS_PID}."
    return 0
}

# Sentinel file: presence means "this node may already have the hosts-plugin annotation,
# so reconcile it on startup." Created after a successful annotation set, removed after
# a successful annotation removal. Avoids unnecessary kubeconfig waits on nodes that
# never used the feature.
LOCALDNS_HOSTS_PLUGIN_ANNOTATION_MARKER="${LOCALDNS_HOSTS_PLUGIN_ANNOTATION_MARKER:-/opt/azure/containers/localdns-hosts-plugin-annotation.present}"

# Set node annotation to indicate hosts plugin is in use if the hosts file has contents.
annotate_node_with_hosts_plugin_status() {
    # Check if the running localdns corefile actually contains the hosts plugin block.
    # This is the ground truth - we check the actual corefile being used by the service,
    # not just what was selected during CSE, in case the file was modified or regenerated.
    local corefile_path="${UPDATED_LOCALDNS_CORE_FILE:-/opt/azure/containers/localdns/updated.localdns.corefile}"
    local should_annotate=false

    if [ ! -f "${corefile_path}" ]; then
        echo "Localdns corefile not found at ${corefile_path}, skipping annotation."
        return 0
    fi

    # Determine whether hosts plugin is active based on corefile and hosts file state
    if grep -q "hosts /etc/localdns/hosts" "${corefile_path}"; then
        # Additionally verify that the hosts file exists and has content
        local hosts_file="${LOCALDNS_HOSTS_FILE:-/etc/localdns/hosts}"
        if [ -f "${hosts_file}" ] && grep -qE '^[0-9a-fA-F.:]+[[:space:]]+[[:alnum:]]' "${hosts_file}"; then
            echo "Localdns is using hosts plugin and hosts file has $(grep -cE '^[0-9a-fA-F.:]+[[:space:]]+[[:alnum:]]' "${hosts_file}" 2>/dev/null || echo 0) entries."
            should_annotate=true
        else
            echo "Corefile has hosts plugin block but hosts file is missing or empty, skipping annotation."
            return 0
        fi
    else
        echo "Localdns corefile does not contain hosts plugin block."
    fi

    # Only proceed if we have the necessary kubectl binary and configuration
    if [ ! -x /opt/bin/kubectl ]; then
        echo "kubectl binary not found at /opt/bin/kubectl, skipping annotation."
        return 0
    fi

    local kubeconfig="${KUBECONFIG:-/var/lib/kubelet/kubeconfig}"
    # Wait for kubelet to finish TLS bootstrapping and create the kubeconfig file
    # This is necessary because localdns starts in basePrep(), before kubelet starts in nodePrep()
    local wait_count=0
    local max_wait="${KUBECONFIG_WAIT_ATTEMPTS:-60}"  # Default: wait up to 3 minutes (60 * 3 seconds), but configurable for testing
    while [ ! -f "${kubeconfig}" ]; do
        if [ $wait_count -ge $max_wait ]; then
            echo "Timeout waiting for kubeconfig at ${kubeconfig} after ${max_wait} attempts, skipping annotation."
            return 0
        fi
        echo "Waiting for TLS bootstrapping to complete (attempt $((wait_count + 1))/${max_wait})..."
        sleep 3
        wait_count=$((wait_count + 1))
    done
    echo "Kubeconfig found at ${kubeconfig}"

    # Get node name
    local node_name
    node_name=$(hostname)
    if [ -z "${node_name}" ]; then
        echo "Cannot get node name, skipping annotation."
        return 0
    fi

    # Azure cloud provider assigns node name as the lower case of the hostname
    node_name=$(echo "$node_name" | tr '[:upper:]' '[:lower:]')

    # Wait for node to be registered in the cluster
    # The kubeconfig exists but the node might not be registered yet
    echo "Waiting for node ${node_name} to be registered in the cluster..."
    local node_wait_count=0
    local max_node_wait="${NODE_REGISTRATION_WAIT_ATTEMPTS:-30}"  # Default: wait up to 90 seconds (30 * 3 seconds)
    while [ $node_wait_count -lt $max_node_wait ]; do
        if /opt/bin/kubectl --kubeconfig "${kubeconfig}" get node "${node_name}" >/dev/null 2>&1; then
            echo "Node ${node_name} is registered in the cluster."
            break
        fi
        echo "Waiting for node registration (attempt $((node_wait_count + 1))/${max_node_wait})..."
        sleep 3
        node_wait_count=$((node_wait_count + 1))
    done

    # Check if we timed out waiting for node registration
    if [ $node_wait_count -ge $max_node_wait ]; then
        echo "Timeout waiting for node ${node_name} to be registered after ${max_node_wait} attempts, skipping annotation."
        return 0
    fi

    # Set or remove annotation based on hosts plugin state
    if [ "${should_annotate}" = "true" ]; then
        echo "Setting annotation to indicate hosts plugin is in use for node ${node_name}."
        if /opt/bin/kubectl --kubeconfig "${kubeconfig}" annotate --overwrite node "${node_name}" kubernetes.azure.com/localdns-hosts-plugin=enabled; then
            echo "Successfully set hosts plugin annotation."
            touch "${LOCALDNS_HOSTS_PLUGIN_ANNOTATION_MARKER}"
        else
            echo "Warning: Failed to set hosts plugin annotation (this is non-fatal)."
        fi
    else
        # Remove stale annotation after rollback to avoid advertising hosts plugin as enabled
        # when it's no longer in use. The - suffix tells kubectl to remove the annotation.
        echo "Removing hosts plugin annotation for node ${node_name} (hosts plugin not active)."
        if /opt/bin/kubectl --kubeconfig "${kubeconfig}" annotate --overwrite node "${node_name}" kubernetes.azure.com/localdns-hosts-plugin-; then
            echo "Successfully removed hosts plugin annotation."
            rm -f "${LOCALDNS_HOSTS_PLUGIN_ANNOTATION_MARKER}"
        else
            # Keep marker so the next restart retries removal
            echo "Warning: Failed to remove hosts plugin annotation (this is non-fatal, annotation may not have existed)."
        fi
    fi

    return 0
}

# Add iptables rules to skip conntrack for DNS traffic to localdns.
add_iptable_rules_to_skip_conntrack_from_pods(){
    # Check if the localdns interface already exists and delete it.
    if ip link show localdns >/dev/null 2>&1; then
        echo "Interface localdns already exists, deleting it."
        ip link delete localdns
    fi

    ip link add name localdns type dummy
    ip link set up dev localdns
    ip addr add ${LOCALDNS_NODE_LISTENER_IP}/32 dev localdns
    ip addr add ${LOCALDNS_CLUSTER_LISTENER_IP}/32 dev localdns

    # Add IPtables rules that skip conntrack for DNS connections coming from pods.
    echo "Adding iptables rules to skip conntrack for queries to localdns."
    for RULE in "${IPTABLES_RULES[@]}"; do
        eval "${IPTABLES}" -A "${RULE}"
    done
}

# Wait for localdns IP to be removed from resolv.conf after networkctl reload.
# Arguments:
#   $1: max_wait_seconds - Maximum time to wait for the change (default: 5).
wait_for_localdns_removed_from_resolv_conf() {
    local max_wait_seconds="${1:-5}"
    local sleep_interval=0.25
    local max_iterations=$((max_wait_seconds * 4))  # 4 iterations per second with 0.25s sleep
    local iteration=0

    echo "Waiting for localdns (${LOCALDNS_NODE_LISTENER_IP}) to be removed from resolv.conf..."

    while [ "$iteration" -lt "$max_iterations" ]; do
        local current_dns
        current_dns=$(awk '/^nameserver/ {print $2}' "$RESOLV_CONF" 2>/dev/null | paste -sd' ')

        # Use word boundary matching (-w) with fixed string (-F) to avoid partial IP matches.
        if [ -n "$current_dns" ] && ! grep -qwF "$LOCALDNS_NODE_LISTENER_IP" <<< "$current_dns"; then
            echo "DNS configuration refreshed successfully. Current DNS: ${current_dns}"
            return 0
        fi

        sleep $sleep_interval
        iteration=$((iteration + 1))
    done

    echo "Timed out waiting for localdns to be removed from resolv.conf after ${max_wait_seconds} seconds."
    echo "Current DNS: $(awk '/^nameserver/ {print $2}' "$RESOLV_CONF" 2>/dev/null | paste -sd' ')"
    return 1
}

# Keep the default route interface's DHCPv4 lease when localdns adds or removes its drop-in.
#
# Adding or removing 70-localdns.conf changes the interface's .network config, so the
# 'networkctl reload' that follows makes systemd-networkd reconfigure the link. With the default
# KeepConfiguration=no, that reconfigure drops the DHCPv4 lease: the node's address and every route on
# the interface are deleted until a new lease arrives. This happens on every localdns start and stop.
# The gap is usually under 100ms but has been seen at 10s in CI. During it the whole node has no IPv4
# egress, not only DNS, and a localdns start that lands in it fails with no route and no upstream
# nameserver.
#
# On systemd 255 and later, KeepConfiguration=dhcp makes the reconfigure keep the DHCPv4 address and
# routes (networkd logs "DHCPv4 connection considered critical") and only re-apply the DHCP options, so
# the UseDNS change still takes effect. Measured with 'ip monitor' on Ubuntu 24.04 and Azure Linux 3:
# 0 address and route deletions per localdns restart, against 2 and 14 without it.
#
# Only written on systemd 255 and 256:
#   - systemd 249 (Ubuntu 22.04): its reconfigure deletes every managed address and route
#     unconditionally, so KeepConfiguration=dhcp there only hides the "DHCP lease lost" log line while
#     the gap remains. Start-path tolerance of the gap is what covers those nodes.
#   - systemd 257 and later: a reload keeps the DHCPv4 lease without any KeepConfiguration setting
#     (link_drop_dhcp4_config keeps the lease on reconfigure), so the drop-in would add only its side
#     effects. The E2E check still measures the outcome on those versions.
#
# networkd checks the setting in the config it is reconfiguring *from*, so the drop-in is never removed.
# It lives under /etc rather than /run so it is already in effect from early boot after a reboot. Only
# the first start on a freshly provisioned node reconfigures from the base config and drops the lease once.
#
# Trade-offs. With KeepConfiguration=dhcp, networkd also ignores DHCPv4 lease expiry and IP change events,
# and installs the DHCP address with an infinite lifetime. An AKS node's private IP does not change while
# the node is running, and reimaging replaces /etc. DHCPv6 is not covered: networkd still restarts DHCPv6
# on a reconfigure.
#
# Best effort: localdns works without it, as it did before, so failures are logged, not fatal.
write_keep_dhcp_dropin() {
    local network_file_name="${NETWORK_FILE##*/}"
    local keep_dhcp_dropin_dir="${LOCALDNS_KEEP_DHCP_DROPIN_ROOT}/${network_file_name}.d"
    local keep_dhcp_dropin_file="${keep_dhcp_dropin_dir}/${LOCALDNS_KEEP_DHCP_DROPIN_NAME}"
    local systemd_version merged_network_config

    if [ -z "${network_file_name}" ]; then
        echo "WARNING: NETWORK_FILE is not set; not writing ${LOCALDNS_KEEP_DHCP_DROPIN_NAME}."
        return 1
    fi

    systemd_version="$(networkctl --version 2>/dev/null | awk 'NR == 1 {print $2}')"
    if ! [[ "${systemd_version}" =~ ^[0-9]+$ ]] || [ "${systemd_version}" -lt 255 ]; then
        echo "systemd-networkd ${systemd_version:-of unknown version} deletes DHCP addresses on a reconfigure regardless of KeepConfiguration; not writing ${keep_dhcp_dropin_file}."
        return 0
    fi
    if [ "${systemd_version}" -ge 257 ]; then
        echo "systemd-networkd ${systemd_version} keeps the DHCP lease on a reconfigure by default; not writing ${keep_dhcp_dropin_file}."
        return 0
    fi

    # Checked before the merged config on purpose: once localdns has written it, a KeepConfiguration=yes
    # added later in a drop-in that sorts earlier does not displace it. That is the intended result,
    # because =yes does not keep the DHCP address on a reconfigure.
    if [ -f "${keep_dhcp_dropin_file}" ]; then
        return 0
    fi

    # Do not override a KeepConfiguration that any part of the node's own config for this link already
    # sets, in the .network file or in a drop-in under /etc, /run or /usr/lib. 'networkctl cat' prints
    # the merged result.
    if ! merged_network_config="$(networkctl cat "${network_file_name}" 2>/dev/null)"; then
        echo "WARNING: Failed to read the merged network config for ${network_file_name}; not writing ${keep_dhcp_dropin_file}."
        return 1
    fi
    if grep -qiE '^[[:space:]]*KeepConfiguration[[:space:]]*=' <<< "${merged_network_config}"; then
        echo "The network config for ${network_file_name} already sets KeepConfiguration; not writing ${keep_dhcp_dropin_file}."
        return 0
    fi

    if ! mkdir -p "${keep_dhcp_dropin_dir}" || ! cat > "${keep_dhcp_dropin_file}" <<EOF
# Written by localdns. Keeps the DHCPv4 address and routes in place when localdns adds or removes
# 70-localdns.conf and reloads systemd-networkd. Intentionally never removed: networkd applies it from
# the config it is reconfiguring from. See write_keep_dhcp_dropin in localdns.sh.
[Network]
KeepConfiguration=dhcp
EOF
    then
        echo "WARNING: Failed to write ${keep_dhcp_dropin_file}; reloading networkd may briefly drop the DHCP lease."
        return 1
    fi
    chmod -R ugo+rX "${keep_dhcp_dropin_dir}" ||
        echo "WARNING: Failed to set permissions on ${keep_dhcp_dropin_dir}."
    echo "Wrote ${keep_dhcp_dropin_file}."
    return 0
}

# Wait for a default route and upstream DNS servers, extending the systemd start timeout meanwhile.
# Arguments:
#   $1: max_wait_seconds - Maximum time to wait for the network.
wait_for_upstream_network() {
    local max_wait_seconds="$1"
    local deadline=$((SECONDS + max_wait_seconds))

    if initialize_network_variables && wait_for_localdns_removed_from_resolv_conf 5; then
        return 0
    fi

    echo "Waiting up to ${max_wait_seconds} seconds for a default route and upstream DNS servers."
    while [ "${SECONDS}" -lt "${deadline}" ]; do
        if [ -n "${NOTIFY_SOCKET:-}" ]; then
            systemd-notify "${SYSTEMD_NOTIFY_FLAGS[@]}" EXTEND_TIMEOUT_USEC=90000000
        fi
        sleep 2
        if { initialize_network_variables && wait_for_localdns_removed_from_resolv_conf 1; } >/dev/null 2>&1; then
            echo "Network is available. Default route interface: ${DEFAULT_ROUTE_INTERFACE}."
            return 0
        fi
    done

    echo "Timed out after ${max_wait_seconds} seconds waiting for the network."
    initialize_network_variables && wait_for_localdns_removed_from_resolv_conf 1
}

# Disable DNS provided by DHCP and point the system at localdns.
disable_dhcp_use_clusterlistener() {
    mkdir -p "${NETWORK_DROPIN_DIR}"
    # verify that the network drop-in directory was created successfully.
    verify_network_dropin_dir || return 1

    # Written in the same reload as the DNS drop-in, so it costs no extra reconfigure.
    # Failure is already logged as a WARNING, and localdns works without it.
    if ! write_keep_dhcp_dropin; then
        echo "Continuing without ${LOCALDNS_KEEP_DHCP_DROPIN_NAME}."
    fi

cat > "${NETWORK_DROPIN_FILE}" <<EOF
# Set DNS server to localdns cluster listernerIP.
[Network]
DNS=${LOCALDNS_NODE_LISTENER_IP}

# Disable DNS provided by DHCP to ensure local DNS is used.
[DHCP]
UseDNS=false
EOF

    # Set permissions on the drop-in directory and file.
    chmod -R ugo+rX "${NETWORK_DROPIN_DIR}"

    eval "$NETWORKCTL_RELOAD_CMD"
    if [ "$?" -ne 0 ]; then
        echo "Failed to reload networkctl."
        return 1
    fi
    return 0
}

# Return 0 only if every upstream DNS server in $1 currently has a usable route.
# 'ip route get' exits non-zero ("Network is unreachable") while networkd has the link's
# DHCP state torn down, which is exactly the window this is here to observe.
# Arguments:
#   $1: upstream_dns_servers - Space separated upstream DNS server IPs.
upstream_dns_servers_routable() {
    local upstream_dns_servers="$1"
    local server
    for server in ${upstream_dns_servers}; do
        if ! ip route get "${server}" > /dev/null 2>&1; then
            return 1
        fi
    done
    return 0
}

# Return 0 if any upstream DNS server in $1 is still listed in the nameserver list $2.
# Arguments:
#   $1: upstream_dns_servers - Space separated upstream DNS server IPs.
#   $2: current_dns - Space separated nameserver IPs currently in resolv.conf.
upstream_dns_servers_listed() {
    local upstream_dns_servers="$1"
    local current_dns="$2"
    local server
    for server in ${upstream_dns_servers}; do
        # Word boundary matching (-w) with fixed string (-F) to avoid partial IP matches.
        if grep -qwF "${server}" <<< "${current_dns}"; then
            return 0
        fi
    done
    return 1
}

# Wait for systemd-networkd to finish applying the localdns drop-in after a reload.
#
# 'networkctl reload' is asynchronous - it returns as soon as networkd accepts the request.
# networkd then re-configures the default route interface, which drops and re-acquires its DHCP
# lease and so briefly removes the route to the upstream DNS servers. By that point localdns is
# already listening and resolv.conf already points at it, so any query arriving in that gap is
# forwarded onto an unreachable network and fails immediately. Since localdns.service is
# Type=notify, returning from startup here is what unblocks 'systemctl start localdns' - which
# is why a freshly provisioned node can see a SERVFAIL on its very first DNS query.
#
# The reload is treated as converged once resolv.conf shows the state the drop-in asks for AND
# the upstream servers are routable again:
#   - resolv.conf is non-empty, lists the localdns listener, and no longer lists any upstream
#     server. 'DNS=<listener>' plus 'UseDNS=false' makes that networkd's deterministic end
#     state, so this is the applied-the-drop-in signal, not a heuristic.
#   - every upstream server has a route, so localdns has egress to forward to.
#
# The non-empty requirement carries its weight: during a reload resolv.conf can transiently
# contain no nameservers at all. Returning then would signal ready with no resolver configured
# and release containerd and kubelet (both ordered After= this unit) onto a node that cannot
# resolve anything. See PR #9361 for the same bug on the teardown path.
#
# One limit worth naming: nothing observable here separates "the reload already converged" from
# "the reload has not started yet". If networkd has written the post-drop-in resolv.conf but has
# not yet begun re-configuring the link, both conditions hold on the very first sample and this
# returns immediately with the tear-down still ahead of it. That is why the wait is bounded and
# advisory rather than a gate: when it misfires the result is exactly the pre-fix ordering - one
# transient SERVFAIL - so the worst case is that it fails to help, not a new failure mode.
#
# This is best effort. The caller logs and continues on failure: traffic is already pointed at
# localdns by this point, so failing the unit would be a far worse outcome than a brief gap.
#
# Arguments:
#   $1: upstream_dns_servers - Space separated upstream DNS server IPs to check routes for.
#   $2: max_wait_seconds - Maximum time to wait for the reload to converge (default: 5).
wait_for_network_reload_settled() {
    local upstream_dns_servers="$1"
    local max_wait_seconds="${2:-5}"
    local sleep_interval=0.25
    local max_iterations=$((max_wait_seconds * 4))  # 4 iterations per second with 0.25s sleep
    local iteration=0
    local current_dns=""

    if [ -z "${upstream_dns_servers}" ]; then
        echo "No upstream DNS servers to check, skipping wait for systemd-networkd reload."
        return 0
    fi

    echo "Waiting for systemd-networkd reload to converge. Upstream DNS servers: ${upstream_dns_servers}"

    while [ "$iteration" -lt "$max_iterations" ]; do
        current_dns=$(awk '/^nameserver/ {print $2}' "$RESOLV_CONF" 2>/dev/null | paste -sd' ')

        # Word boundary matching (-w) with fixed string (-F) to avoid partial IP matches.
        if [ -n "$current_dns" ] &&
           grep -qwF "$LOCALDNS_NODE_LISTENER_IP" <<< "$current_dns" &&
           ! upstream_dns_servers_listed "$upstream_dns_servers" "$current_dns" &&
           upstream_dns_servers_routable "$upstream_dns_servers"; then
            echo "systemd-networkd reload converged, upstream DNS servers are routable. Current DNS: ${current_dns}"
            return 0
        fi

        sleep $sleep_interval
        iteration=$((iteration + 1))
    done

    echo "Timed out after ${max_wait_seconds} seconds waiting for the systemd-networkd reload to converge."
    echo "Current DNS: ${current_dns}"
    return 1
}

# Remove iptables rules and revert DNS configuration.
cleanup_iptables_and_dns() {
    # Track failures across all cleanup steps so that a failure in one step
    # (e.g. removing an iptables rule) does not skip the more important DNS
    # restoration steps below. Restoring node DNS is the priority: if we return
    # early on an iptables error we could leave the node pointed at a dead
    # localdns listener via the network drop-in.
    local cleanup_failed=false

    # Do not derive the route/interface during post-exit cleanup. At this point
    # network state may already be torn down, so ip route/networkctl discovery
    # can fail and leave the node pointed at the dead LocalDNS listener. Remove
    # the configured drop-in and any matching drop-ins directly; this also works
    # when NETWORK_DROPIN_FILE was never initialized in this process.
    # Revert DNS configuration before touching iptables. Keep the dummy interface
    # and its .10/.11 addresses here: if an orphaned CoreDNS child survived a
    # failed cgroup teardown, removing the interface would break a listener
    # that may still be serving pods. The service-recovery path handles the
    # next-start interface lifecycle separately.
    # Only 70-localdns.conf is removed. The keep-DHCP drop-in under /etc stays, because it must already
    # be in effect when this reload reconfigures the link (see write_keep_dhcp_dropin).
    local network_dropin_file
    for network_dropin_file in "${NETWORK_DROPIN_FILE:-}" /run/systemd/network/*.d/70-localdns.conf; do
        [ -e "$network_dropin_file" ] || continue
        echo "Removing network drop-in file ${network_dropin_file}."
        if ! rm -f "$network_dropin_file"; then
            echo "Failed to remove network drop-in file ${network_dropin_file}."
            cleanup_failed=true
        else
            echo "Successfully removed network drop-in file."
        fi
    done

    echo "Attempt to reload network configuration."
    if ! eval "$NETWORKCTL_RELOAD_CMD"; then
        echo "Failed to reload network after removing the DNS configuration."
        cleanup_failed=true
    else
        echo "Reloading network configuration succeeded."
    fi

    # Remove any existing localdns iptables rules by searching for our comment.
    # This runs after DNS restoration so an xtables lock cannot delay removal of
    # the network drop-in that points the node at the LocalDNS listener.
    echo "Cleaning up any existing localdns iptables rules..."

    # Get list of existing localdns rules by searching for our comment.
    existing_rules=$(iptables -w -t raw -L --line-numbers -n | grep "localdns: skip conntrack" | awk '{print $1}' | sort -nr)

    if [ -n "$existing_rules" ]; then
        echo "Found existing localdns iptables rules, removing them..."
        failure_occurred=false
        for chain in OUTPUT PREROUTING; do
            # Get rule numbers for this chain and remove them (in reverse order to maintain line numbers)
            chain_rules=$(iptables -w -t raw -L "$chain" --line-numbers -n | grep "localdns: skip conntrack" | awk '{print $1}' | sort -nr)
            for rule_num in $chain_rules; do
                if iptables -w -t raw -D "$chain" "$rule_num" 2>/dev/null; then
                    echo "Successfully removed existing localdns iptables rule from $chain chain (rule $rule_num)."
                else
                    echo "Failed to remove existing localdns iptables rule from $chain chain (rule $rule_num)."
                    failure_occurred=true
                fi
            done
        done
        if [ "$failure_occurred" = true ]; then
            cleanup_failed=true
        fi
    else
        echo "No existing localdns iptables rules found."
    fi

    if [ "$cleanup_failed" = true ]; then
        return 1
    fi

    return 0
}

# localdns_cleanup_mode is the entry point for `localdns.sh cleanup`, invoked by
# localdns.service ExecStopPost after both graceful and unexpected exits. It only
# restores node DNS configuration. It intentionally does not delete the dummy
# localdns interface or its .10/.11 addresses: if an orphaned CoreDNS child
# survives a failed cgroup teardown, removing the interface could break a
# listener that is still serving pods and turn a fast failure into default-route
# DNS timeouts. Service/process recovery handles the next-start interface
# lifecycle separately. It always exits 0 so that a best-effort cleanup failure
# cannot wedge systemd's recovery. Cleanup failures are logged.
localdns_cleanup_mode() {
    cleanup_iptables_and_dns || echo "LocalDNS cleanup failed: network drop-in may not have been removed; node DNS may still point at the dead listener ${LOCALDNS_NODE_LISTENER_IP}."
    exit 0
}

# Cleanup function to remove localdns related configurations.
cleanup_localdns_configs() {
    # Disable error handling so that we don't get into a recursive loop.
    set +e

    # Kill orphaned background annotation process if still running.
    if [ -n "${ANNOTATION_PID:-}" ] && kill -0 "${ANNOTATION_PID}" 2>/dev/null; then
        echo "Killing background annotation process (PID: ${ANNOTATION_PID})"
        kill "${ANNOTATION_PID}" 2>/dev/null || true
    fi

    # Remove iptables rules and revert DNS configuration
    cleanup_iptables_and_dns || return 1

    # Trigger localdns shutdown, if running.
    if [ ! -z "${COREDNS_PID:-}" ]; then
        # Check if the process exists by using `ps`.
        if ps -p "${COREDNS_PID}" >/dev/null 2>&1; then
            if [ "${LOCALDNS_SHUTDOWN_DELAY}" -gt 0 ]; then
                # Wait after removing iptables rules and DNS configuration so that we can let connections transition.
                echo "Sleeping ${LOCALDNS_SHUTDOWN_DELAY} seconds to allow connections to terminate."
                sleep "${LOCALDNS_SHUTDOWN_DELAY}"
            fi
            echo "Sending SIGINT to localdns and waiting for it to terminate."

            # Send SIGINT to localdns to trigger a graceful shutdown.
            kill -SIGINT "${COREDNS_PID}"
            kill_status=$?
            if [ "$kill_status" -eq 0 ]; then
                echo "Successfully sent SIGINT to localdns."
            else
                echo "Failed to send SIGINT to localdns. Exit status: $kill_status."
                return 1
            fi

            # Wait for the process to terminate.
            if wait "${COREDNS_PID}"; then
                echo "Localdns terminated successfully."
            else
                echo "Localdns failed to terminate properly."
                return 1
            fi
        fi
    fi

    # Delete the dummy interface if present.
    if ip link show dev localdns >/dev/null 2>&1; then
        echo "Removing localdns dummy interface."
        ip link del name localdns
        if [ "$?" -eq 0 ]; then
            echo "Successfully removed localdns dummy interface."
        else
            echo "Failed to remove localdns dummy interface."
            return 1
        fi
    fi

    # Indicate successful cleanup.
    echo "Successfully cleanup localdns related configurations."
    return 0
}

# Export resource metrics (CPU, memory, status) to a .prom file for the metrics exporter.
# Reads CPU and memory directly from the cgroup v2 filesystem to avoid the
# systemctl → D-Bus → systemd overhead. The exporter (DynamicUser=yes) cannot
# query systemd over D-Bus, so we write a world-readable .prom file from the
# root-privileged localdns.sh — the same pattern used for forward_ips.prom.
# This function is called once at startup and periodically from the watchdog loop.
# Failures are non-fatal to avoid affecting DNS service availability.
export_resource_metrics() {
    local resources_prom_file="${LOCALDNS_SCRIPT_PATH}/resources.prom"
    local raw_cpu raw_mem cpu_sec mem_bytes service_status tmp

    # Determine service status by checking if the CoreDNS child process is alive.
    # Note: systemctl is-active would always return "active" here because this function
    # runs inside localdns.sh which IS the localdns.service ExecStart process.
    if [ -n "${COREDNS_PID:-}" ] && kill -0 "$COREDNS_PID" 2>/dev/null; then
        service_status="active"
    else
        service_status="inactive"
    fi

    # Read resource values directly from cgroup v2 filesystem (all supported distros use cgroupv2).
    # This avoids the systemctl → D-Bus → systemd → cgroup round-trip.
    # localdns.service runs in localdns.slice (see localdns.service Slice= directive).
    local cgroup_dir="${LOCALDNS_CGROUP_DIR}"
    raw_cpu=$(awk '/^usage_usec/ {print $2}' "$cgroup_dir/cpu.stat" 2>/dev/null || echo "0")
    raw_mem=$(cat "$cgroup_dir/memory.current" 2>/dev/null || echo "0")

    # Convert CPU microseconds → seconds (%.9f preserves sub-microsecond precision for rate() calculations)
    # Memory is already in bytes from cgroup — expose as-is per Prometheus base-unit convention
    cpu_sec=$(awk -v val="$raw_cpu" 'BEGIN {printf "%.9f", val / 1000000}')
    mem_bytes="$raw_mem"

    # Write Prometheus metrics to temp file, then atomically rename
    if ! tmp="$(mktemp "${resources_prom_file}.XXXXXX")"; then
        echo "WARNING: Failed to create temp file for ${resources_prom_file}. Resource metrics export skipped."
        return 0
    elif ! {
        echo "# HELP localdns_service_status CoreDNS process status (1=active, 0=inactive)"
        echo "# TYPE localdns_service_status gauge"
        if [ "$service_status" = "active" ]; then
            echo "localdns_service_status{status=\"active\"} 1"
        else
            echo "localdns_service_status{status=\"inactive\"} 0"
        fi
        echo "# HELP localdns_memory_usage_bytes Current memory usage in bytes"
        echo "# TYPE localdns_memory_usage_bytes gauge"
        echo "localdns_memory_usage_bytes $mem_bytes"
        echo "# HELP localdns_cpu_usage_seconds_total Total CPU time consumed in Seconds"
        echo "# TYPE localdns_cpu_usage_seconds_total counter"
        echo "localdns_cpu_usage_seconds_total $cpu_sec"
        echo "# HELP localdns_metrics_last_update_timestamp_seconds Unix timestamp of last metrics generation"
        echo "# TYPE localdns_metrics_last_update_timestamp_seconds gauge"
        echo "localdns_metrics_last_update_timestamp_seconds $(date +%s)"
    } > "$tmp"; then
        echo "WARNING: Failed to write resource metrics to temp file $tmp. Export skipped."
        rm -f "$tmp"
        return 0
    elif ! chmod 0644 "$tmp"; then
        echo "WARNING: Failed to set permissions on temp file $tmp. Export skipped."
        rm -f "$tmp"
        return 0
    elif ! mv -f "$tmp" "${resources_prom_file}"; then
        echo "WARNING: Failed to move temp file to ${resources_prom_file}. Export skipped."
        rm -f "$tmp"
        return 0
    fi

    return 0
}

# Start the localdns watchdog.
# This function is used to check the health of localdns and restart it if necessary.
# It uses systemd-notify to send a watchdog ping to the systemd service manager.
# The watchdog interval is set in the systemd unit file and is passed to the script via the WATCHDOG_USEC environment variable.
# The health check is a DNS request to the localdns service IPs.
# The health check is run at 20% of the WATCHDOG_USEC interval.
# If the health check fails, the script will exit and systemd will restart the service.
# Kill the backgrounded watchdog sleep, if one is in flight.
#
# start_localdns_watchdog waits by backgrounding 'sleep' and waiting on it, so that a
# signal can interrupt the wait rather than being deferred until the sleep returns. With
# KillMode=mixed systemd sends SIGTERM to this script only, so without killing the child
# explicitly the sleep survives as an orphan in the unit's cgroup: systemd then holds the
# unit in stop-sigterm until the sleep finishes on its own (up to HEALTH_CHECK_INTERVAL)
# or TimeoutStopSec expires and it is SIGKILLed -- delaying the stop, and with it the
# next start.
stop_watchdog_sleep() {
    if [ -n "${WATCHDOG_SLEEP_PID:-}" ]; then
        kill "${WATCHDOG_SLEEP_PID}" 2>/dev/null || true
        wait "${WATCHDOG_SLEEP_PID}" 2>/dev/null || true
        WATCHDOG_SLEEP_PID=""
    fi
}

start_localdns_watchdog() {
    local failed_checks failed_diagnostics previous_failed_checks=""
    local listener_ip dig_output dig_status failure_message
    if [ -n "${NOTIFY_SOCKET:-}" ] && [ -n "${WATCHDOG_USEC:-}" ]; then
        # Health check at 20% of WATCHDOG_USEC; this means that we should check.
        # five times in every watchdog interval, and thus need to fail five checks to get restarted.
        HEALTH_CHECK_INTERVAL=$((${WATCHDOG_USEC:-5000000} * 20 / 100 / 1000000))
        echo "Starting watchdog loop at ${HEALTH_CHECK_INTERVAL} second intervals."

        # Sliding window failure detection: 10 failures in 10 minutes (600 seconds).
        # This catches intermittent but frequent failures that might not be consecutive.
        max_sliding_window_failures=10
        sliding_window_duration_in_seconds=600
        sliding_window_failure_count=0
        sliding_window_start_time=0

        # If health check failed 5 consecutive times or failed 10 times in a 10 minute sliding window, watchdog restarts the systemd unit.
        while true; do
            failed_checks=""
            failed_diagnostics=""
            if ! localdns_ready; then
                failure_message="Health check failed: HTTP ready endpoint not responding."
                echo "$failure_message"
                failed_checks+="http "
                failed_diagnostics+="${failure_message} "
            fi
            for listener_ip in "${LOCALDNS_NODE_LISTENER_IP}" "${LOCALDNS_CLUSTER_LISTENER_IP}"; do
                # dig can report errors on either stream. Keep each failure in one journal entry.
                dig_output=$(dig +short "+timeout=${DNS_HEALTH_CHECK_TIMEOUT}" "+tries=${DNS_HEALTH_CHECK_TRIES}" \
                    health-check.localdns.local "@${listener_ip}" 2>&1) || {
                    dig_status=$?
                    dig_output=${dig_output//$'\n'/ }
                    failure_message="Health check failed: DNS query to ${listener_ip} failed. dig exit code ${dig_status}"
                    echo "${failure_message}${dig_output:+: $dig_output}"
                    failed_checks+="${listener_ip} "
                    failed_diagnostics+="${failure_message}${dig_output:+: ${dig_output:0:1024}} "
                }
            done

            if [ -z "$failed_checks" ]; then
                previous_failed_checks=""
                systemd-notify "${SYSTEMD_NOTIFY_FLAGS[@]}" WATCHDOG=1
            else
                echo "localdns health check failed - will be restarted if failures persist."
                if [ "$failed_checks" != "$previous_failed_checks" ]; then
                    localdns_emit_runtime_failure watchdog "${failed_diagnostics% }"
                    previous_failed_checks="$failed_checks"
                fi

                current_time=$(date +%s)
                # If this is the first failure or window has expired, start a new window
                if [ "$sliding_window_start_time" -eq 0 ] || [ $((current_time - sliding_window_start_time)) -gt "$sliding_window_duration_in_seconds" ]; then
                    sliding_window_start_time=$current_time
                    sliding_window_failure_count=1
                else
                    sliding_window_failure_count=$((sliding_window_failure_count + 1))
                fi

                # Check if sliding window threshold is exceeded
                if [ "$sliding_window_failure_count" -ge "$max_sliding_window_failures" ]; then
                    echo "max sliding window failures (${max_sliding_window_failures} in ${sliding_window_duration_in_seconds}s) reached. Triggering restart."
                    systemd-notify "${SYSTEMD_NOTIFY_FLAGS[@]}" WATCHDOG=trigger
                    exit $ERR_LOCALDNS_FAIL
                fi
            fi
            # Update resource metrics .prom file for the exporter (best-effort, non-fatal)
            export_resource_metrics

            # Wait for the next watchdog interval. Run sleep in a child so SIGTERM can
            # interrupt the wait and let the service's signal/exit cleanup run promptly.
            # The pid is recorded so the SIGTERM handler can reap the child instead of
            # leaving it in the cgroup holding the unit's stop open.
            sleep "${HEALTH_CHECK_INTERVAL}" &
            WATCHDOG_SLEEP_PID=$!
            wait "${WATCHDOG_SLEEP_PID}"
            WATCHDOG_SLEEP_PID=""
        done
    else
        # No watchdog configured — write metrics once then wait for CoreDNS to exit
        export_resource_metrics
        wait "${COREDNS_PID}"
    fi
}

# Selects the appropriate corefile variant based on feature flags.
# Reads globals from the localdns environment file:
#   LOCALDNS_COREFILE_BASE         — base corefile (no hosts plugin)
#   LOCALDNS_COREFILE_WITH_HOSTS   — corefile with hosts plugin
#   SHOULD_ENABLE_HOSTS_PLUGIN       — whether hosts plugin is enabled
#
# Selection logic:
#   1. If both BASE and WITH_HOSTS are available, select based on SHOULD_ENABLE_HOSTS_PLUGIN.
#      The WITH_HOSTS corefile includes `hosts /etc/localdns/hosts { reload 5s; fallthrough }`,
#      so CoreDNS will start immediately and hot-reload the hosts file when it's populated
#      by aks-localdns-hosts-setup (no need to poll/wait here).
#   2. If only BASE is available, use it (no dynamic selection).
#   3. If nothing is available, return failure (caller handles error).
#
# Echoes the selected base64-encoded corefile to stdout.
# All diagnostic messages go to stderr.
select_localdns_corefile() {
    # Case 1: Both corefile variants available — feature-flag-based selection
    if [ -n "${LOCALDNS_COREFILE_WITH_HOSTS:-}" ] && \
       [ -n "${LOCALDNS_COREFILE_BASE:-}" ]; then
        echo "Both corefile variants available, selecting based on feature flag..." >&2
        echo "LocalDNS corefile selection: SHOULD_ENABLE_HOSTS_PLUGIN=${SHOULD_ENABLE_HOSTS_PLUGIN:-<unset>}" >&2

        if [ "${SHOULD_ENABLE_HOSTS_PLUGIN:-}" = "true" ]; then
            # Defensive guard: if the hosts file doesn't exist on disk,
            # enableAKSLocalDNSHostsSetup may have bailed early (e.g. LOCALDNS_CRITICAL_FQDNS
            # was empty, or touch failed) without creating the file, while generateLocalDNSFiles
            # still wrote SHOULD_ENABLE_HOSTS_PLUGIN=true to the env file. Fall back to BASE
            # corefile to avoid CoreDNS referencing a missing hosts file.
            local hosts_file="${LOCALDNS_HOSTS_FILE:-/etc/localdns/hosts}"
            if [ ! -f "${hosts_file}" ]; then
                echo "SHOULD_ENABLE_HOSTS_PLUGIN=true but ${hosts_file} is missing — falling back to BASE corefile" >&2
                echo "${LOCALDNS_COREFILE_BASE}"
                return 0
            fi
            echo "Hosts plugin is enabled, using corefile with hosts plugin (reload will pick up hosts file when populated)" >&2
            echo "${LOCALDNS_COREFILE_WITH_HOSTS}"
            return 0
        else
            echo "Hosts plugin is not enabled, using corefile without hosts plugin" >&2
            echo "${LOCALDNS_COREFILE_BASE}"
            return 0
        fi
    fi

    # Case 2: Only BASE available — no dynamic selection
    if [ -n "${LOCALDNS_COREFILE_BASE:-}" ]; then
        echo "Using LOCALDNS_COREFILE_BASE (no dynamic selection)" >&2
        echo "${LOCALDNS_COREFILE_BASE}"
        return 0
    fi

    # Case 2.5: Legacy fallback — support older CSE versions that only set
    # LOCALDNS_BASE64_ENCODED_COREFILE (new VHD + old CSE compatibility).
    if [ -n "${LOCALDNS_BASE64_ENCODED_COREFILE:-}" ]; then
        echo "Using legacy LOCALDNS_BASE64_ENCODED_COREFILE" >&2
        echo "${LOCALDNS_BASE64_ENCODED_COREFILE}"
        return 0
    fi

    # Case 3: Nothing available — signal failure so callers don't proceed with empty corefile
    echo "No corefile variants available in environment." >&2
    return 1
}

${__SOURCED__:+return}

# ExecStopPost invokes this mode after both graceful and unexpected exits.
# Only restore node DNS configuration here; systemd owns process cleanup.
# Always exit successfully so a cleanup error cannot wedge systemd recovery.
if [ "${1:-}" = "cleanup" ]; then
    localdns_cleanup_mode
fi

# --------------------------------------- Main Execution starts here --------------------------------------------------

# Regenerate corefile on every startup to enable dynamic variant selection.
# ---------------------------------------------------------------------------------------------------------------------
# This allows switching between WITH_HOSTS and BASE corefile variants based on feature flags.
# When the hosts plugin is enabled, the WITH_HOSTS corefile uses `reload 5s` so CoreDNS
# will hot-reload the hosts file when aks-localdns-hosts-setup populates it — no polling needed.
regenerate_localdns_corefile || exit $ERR_LOCALDNS_COREFILE_NOTFOUND

# Verify localdns required files exists.
# ---------------------------------------------------------------------------------------------------------------------
# Verify that generated corefile exists and is not empty.
verify_localdns_corefile || exit $ERR_LOCALDNS_COREFILE_NOTFOUND

# Verify that slice file exists and is not empty.
verify_localdns_slicefile || exit $ERR_LOCALDNS_SLICEFILE_NOTFOUND

# Verify that coredns binary is cached in VHD and is executable.
# Coredns binary is extracted from cached coredns image and pre-installed in the VHD -
# /opt/azure/containers/localdns/binary/coredns.
verify_localdns_binary || exit $ERR_LOCALDNS_BINARY_ERR

# Systemd notify: pass --no-block where systemd-notify supports it.
# ---------------------------------------------------------------------------------------------------------------------
SYSTEMD_NOTIFY_FLAGS=()
case "$(systemd-notify --help 2>&1)" in
    *--no-block*) SYSTEMD_NOTIFY_FLAGS=(--no-block) ;;
esac

# Clean up any existing iptables rules and DNS configuration before starting.
# ---------------------------------------------------------------------------------------------------------------------
cleanup_iptables_and_dns || exit $ERR_LOCALDNS_FAIL

# Set required network environment variables, and wait for the DNS configuration to be fully refreshed.
# ---------------------------------------------------------------------------------------------------------------------
# This ensures systemd-resolved has removed localdns from resolv.conf before we read upstream DNS servers.
# The wait is necessary because networkctl reload is async - there's a delay before systemd-resolved
# updates /run/systemd/resolve/resolv.conf. The next step (replace_azurednsip_in_corefile) reads
# resolv.conf to get upstream DNS servers. Without this wait, we might still see 169.254.10.10
# (localdns IP) as a nameserver, which would create a circular dependency in the corefile.
# Note: the shutdown path does not need this wait because it doesn't read from resolv.conf afterward -
# it just cleans up and exits, so systemd-resolved can complete the update asynchronously.
# The wait is bounded below the restart budget threshold in localdns.service.
if ! wait_for_upstream_network 120; then
    echo "Error: default route or upstream DNS servers not available within timeout."
    localdns_emit_runtime_failure startup "Default route or upstream DNS servers not available within timeout."
    exit $ERR_LOCALDNS_FAIL
fi

# Fetch LocalDNS config from LPS on a bootstrap start. This is fail-open: no config or fetch errors keep
# the locally generated corefile. If LPS returns a usable profile/corefile, LIVEPATCHED_LOCALDNS_CORE_FILE
# is written and its CPU/memory limits applied to localdns.slice before VNET DNS replacement builds
# UPDATED_LOCALDNS_CORE_FILE for CoreDNS. Later starts skip the fetch and reuse whatever live-patched
# corefile is on disk.
# ---------------------------------------------------------------------------------------------------------------------
refresh_localdns_corefile_from_lps

# Replace AzureDNSIP in corefile with VNET DNS ServerIPs.
# ---------------------------------------------------------------------------------------------------------------------
replace_azurednsip_in_corefile || exit $ERR_LOCALDNS_FAIL

# Build IPtable rules.
# ---------------------------------------------------------------------------------------------------------------------
IPTABLES='iptables -w -t raw -m comment --comment "localdns: skip conntrack"'
IPTABLES_RULES=()
build_localdns_iptable_rules

# Setup traps to trigger cleanup_localdns_configs if anything goes wrong.
# ---------------------------------------------------------------------------------------------------------------------
# cleanup_localdns_configs function will be run on script exit/crash to revert config.
# Ensure cleanup runs before exiting on an error.
trap 'echo "Error occurred. Cleaning up..."; cleanup_localdns_configs; exit $ERR_LOCALDNS_FAIL' ABRT ERR INT PIPE

# Always cleanup when exiting.
# SIGTERM is how systemd stops this unit. It was previously untrapped, so bash died on the
# default action: the EXIT cleanup below never ran, and any in-flight watchdog sleep was
# left orphaned in the cgroup. Handle it so the child is reaped and cleanup runs. Exit 0
# because a requested stop is not a failure -- Restart=on-failure must not fire for it.
#
# Deliberate consequence: 'exit 0' fires the EXIT trap below, so cleanup_localdns_configs now
# runs IN-PROCESS on every stop, where previously bash died first and only ExecStopPost ran.
# A stop takes 5-6s instead of being immediate -- essentially all of it LOCALDNS_SHUTDOWN_DELAY
# draining connections before CoreDNS is SIGINTed -- against the 'timeout 30' bound that
# _systemctl_retry_svc_operation (cse_helpers.sh) puts on a restart, leaving ~22-24s of headroom.
# It does not affect the restart-budget cycle math: the worst cycle is a hung start, where this
# trap cannot run at all because bash defers a trapped signal until the foreground command
# returns, so systemd spends the full TimeoutStopSec regardless.
#
# It also means the dummy interface carrying 169.254.10.10/.11 is now torn down on a stop.
# It was not before: localdns_cleanup_mode (the ExecStopPost path) deliberately leaves the link
# alone in case an orphaned CoreDNS is still answering on .11. Note this for the pod-DNS
# fallback (#9486): its idempotent-interface-creation requirement is now the common case on a
# clean stop, not the exception.
#
# The graceful path is kept rather than trimmed because the cost is affordable at the only
# bound that matters and the behaviour is better than the alternative -- without it CoreDNS
# is SIGKILLed by the cgroup on every stop, dropping in-flight queries.
trap 'echo "Received SIGTERM, shutting down."; stop_watchdog_sleep; exit 0' TERM

trap 'echo "Executing cleanup function."; cleanup_localdns_configs || echo "Cleanup failed with error code: $ERR_LOCALDNS_FAIL."' EXIT

# Configure interface listening on Node listener and cluster listener IPs.
# --------------------------------------------------------------------------------------------------------------------
# Create a dummy interface listening on the link-local IP and cluster DNS service IP.
echo "Setting up localdns dummy interface with IPs ${LOCALDNS_NODE_LISTENER_IP} and ${LOCALDNS_CLUSTER_LISTENER_IP}."
add_iptable_rules_to_skip_conntrack_from_pods

# Start localdns service.
# --------------------------------------------------------------------------------------------------------------------
COREDNS_COMMAND="${COREDNS_BINARY_PATH} -conf ${UPDATED_LOCALDNS_CORE_FILE} -pidfile ${LOCALDNS_PID_FILE}"
if [ -n "${SYSTEMD_EXEC_PID:-}" ]; then
    # We're running in systemd, so pass the coredns output via systemd-cat.
    COREDNS_COMMAND="systemd-cat --identifier=localdns-coredns --stderr-priority=3 -- ${COREDNS_COMMAND}"
fi
# Start localdns.
if ! start_localdns; then
    abandon_lps_localdns_patch "did not start"
    localdns_emit_runtime_failure startup "CoreDNS did not start."
    exit $ERR_LOCALDNS_FAIL
fi

# Wait to direct traffic to localdns until it's ready.
if ! wait_for_localdns_ready 60 60; then
    abandon_lps_localdns_patch "did not become ready"
    localdns_emit_runtime_failure startup "CoreDNS did not become ready."
    exit $ERR_LOCALDNS_FAIL
fi

# Commit the LPS patch this start applied, now that CoreDNS is ready on it.
commit_localdns_corefile_version

# Disable DNS from DHCP and point the system at localdns.
# --------------------------------------------------------------------------------------------------------------------
echo "Updating network DNS configuration to point to localdns via ${NETWORK_DROPIN_FILE}."
disable_dhcp_use_clusterlistener || exit $ERR_LOCALDNS_FAIL

# The reload above is asynchronous, and re-configuring the link briefly takes out the route to
# the upstream DNS servers. Hold off on declaring startup complete until that has settled, so we
# do not hand traffic to localdns while its egress is still down.
wait_for_network_reload_settled "${UPSTREAM_VNET_DNS_SERVERS}" "${NETWORK_RELOAD_SETTLE_TIMEOUT}" ||
    echo "WARNING: Could not confirm the systemd-networkd reload converged, DNS queries may fail briefly."

echo "Startup complete - serving node and pod DNS traffic."

# Export initial resource metrics so the exporter has data before the first watchdog tick.
export_resource_metrics

# Set node annotation to indicate hosts plugin is in use (if applicable).
# --------------------------------------------------------------------------------------------------------------------
# Only run when hosts plugin is currently enabled or was previously enabled (marker exists).
# The marker avoids unnecessary kubeconfig waits on nodes that never used the feature.
if [ "${SHOULD_ENABLE_HOSTS_PLUGIN:-false}" = "true" ] || [ -f "${LOCALDNS_HOSTS_PLUGIN_ANNOTATION_MARKER}" ]; then
    annotate_node_with_hosts_plugin_status &
    ANNOTATION_PID=$!
    echo "Started hosts plugin annotation in background (PID: ${ANNOTATION_PID})"
else
    echo "Hosts plugin not enabled and no prior annotation marker found, skipping annotation."
fi

# Systemd notify: send ready if service is Type=notify.
# --------------------------------------------------------------------------------------------------------------------
if [ -n "${NOTIFY_SOCKET:-}" ]; then
   systemd-notify "${SYSTEMD_NOTIFY_FLAGS[@]}" --ready
fi

# Systemd watchdog: send pings so we get restarted if we go unhealthy.
# --------------------------------------------------------------------------------------------------------------------
# If the watchdog is defined, we check status and pass success to systemd.
start_localdns_watchdog

# The cleanup function is called on exit, so it will be run after the
# wait ends (which will be when a signal is sent or localdns crashes) or the script receives a terminal signal.
# --------------------------------------- Main execution ends here ---------------------------------------------------
# end of line
