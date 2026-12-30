#!/bin/bash
# Ordinary ACL nodes must keep IPE inactive and use overlayfs.
set -euo pipefail

fail() {
    printf 'ACL baseline validation failed: %s\n' "$*" >&2
    exit 1
}

acl_check_ipe_inactive() {
    local policies="$1" cmdline="$2" policy active
    # The initrd loads (but must not activate) the policy when the UKI provides
    # its hash. Older images without that boot token need not have a policy.
    if [[ "$cmdline" =~ (^|[[:space:]])acl\.ipe\.policy_sha256= ]]; then
        [[ -r "$policies/acl_ipe_boot_policy/active" ]] ||
            fail "boot advertised IPE but acl_ipe_boot_policy/active is missing or unreadable"
    fi
    if [[ -d "$policies" && ( ! -r "$policies" || ! -x "$policies" ) ]]; then
        fail "cannot enumerate $policies"
    fi
    for policy in "$policies"/* "$policies"/.[!.]* "$policies"/..?*; do
        [[ -d "$policy" ]] || continue
        active=$(cat "$policy/active") || fail "cannot read $policy/active"
        [[ "$active" == 0 ]] || fail "expected inactive IPE policy ${policy##*/}, got active=$active"
    done
}

acl_check_overlayfs_config() {
    # Match the CRI image default, not a runtime-specific snapshotter override.
    awk '
        { gsub(/\047/, "\""); sub(/^[[:space:]]+/, ""); sub(/[[:space:]]+$/, "") }
        /^\[/ { section = $0 }
        section == "[plugins.\"io.containerd.cri.v1.images\"]" &&
            /^snapshotter =/ { found = 1; actual = $0; overlayfs = ($0 == "snapshotter = \"overlayfs\"") }
        END {
            if (!found) {
                print "Missing CRI images snapshotter; expected overlayfs" > "/dev/stderr"
                exit 1
            }
            if (!overlayfs) {
                print "Expected CRI images snapshotter = \"overlayfs\", got: " actual > "/dev/stderr"
                exit 1
            }
        }
    '
}

# Unit tests source the predicates without inspecting a live node.
if [[ -n "${BASH_SOURCE[0]:-}" && "${BASH_SOURCE[0]}" != "$0" ]]; then
    return 0
fi

findmnt -n -t securityfs --mountpoint /sys/kernel/security >/dev/null ||
    fail "cannot inspect IPE state without securityfs"
cmdline=$(cat /proc/cmdline) || fail "cannot read the boot command line"
acl_check_ipe_inactive /sys/kernel/security/ipe/policies "$cmdline"
echo "No active IPE policy on the untagged node"

systemctl is-active --quiet containerd || fail "containerd is not active"
pid=$(systemctl show containerd --property=MainPID --value) || fail "cannot read containerd MainPID"
[[ "$pid" =~ ^[1-9][0-9]*$ ]] || fail "expected a positive containerd PID, got '$pid'"
binary=$(readlink -e "/proc/$pid/exe") || fail "cannot resolve containerd executable for PID $pid"
mapfile -d '' -t args < "/proc/$pid/cmdline" || fail "cannot read containerd arguments for PID $pid"
[[ "${#args[@]}" -gt 0 ]] || fail "containerd command line is empty for PID $pid"

# No flag means containerd uses its standard configuration path.
config=/etc/containerd/config.toml
for ((i=1; i<${#args[@]}; i++)); do
    case "${args[i]}" in
        --config|-c)
            i=$((i + 1))
            [[ "$i" -lt "${#args[@]}" ]] || fail "containerd config flag has no path"
            config="${args[i]}"
            ;;
        --config=*|-c=*) config="${args[i]#*=}" ;;
        -c?*) config="${args[i]#-c}" ;;
        --) break ;;
    esac
done

[[ -r "$config" ]] || fail "containerd config is not readable: '$config'"
dump=$("$binary" --config "$config" config dump) || fail "cannot dump containerd config: '$config'"
printf 'Running containerd config: %s\n%s\n' "$config" "$dump"
acl_check_overlayfs_config <<< "$dump"
