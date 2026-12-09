#!/bin/bash
set -euo pipefail

root=/opt/azure/containers
config="$root/aks-node-controller-hotfix.json"
original="$root/aks-node-controller"
hotfix="$root/aks-node-controller-hotfix"
candidate="${1:-}"
launcher_log=/var/log/azure/aks-node-controller.output
provision_status=/var/log/azure/aks/provision.json

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
skip() { printf 'SKIP: %s\n' "$*"; exit 0; }

[[ -z "$candidate" || "$candidate" =~ ^[0-9]{6}\.[0-9]{2}\.[0-9]+$ ]] ||
    fail "Invalid pre-publication target: $candidate"

[[ -e "$config" || -L "$config" ]] || skip "No hotfix config"
[[ -f "$config" ]] || fail "Hotfix config is not a regular file: $config"
json=$(cat "$config") || fail "Cannot read $config"
if [[ -z "${json//[[:space:]]/}" ]]; then
    [[ -z "$candidate" ]] || fail "Empty hotfix config"
    skip "Empty hotfix config"
fi

command -v jq >/dev/null || fail "jq is required to validate the hotfix config"
jq -e -s '
    length == 1 and (.[0] |
        type == "object" and
        ((.version == null) or (.version | type == "string")) and
        ((.hotfixes == null) or
         (.hotfixes | type == "object" and all(.[]; type == "string"))))
' <<<"$json" >/dev/null || fail "Invalid hotfix config"

count=$(jq '(.hotfixes // {}) | length' <<<"$json")
legacy=$(jq -r '.version // "" | gsub("^\\s+|\\s+$"; "")' <<<"$json")
[[ "$count" != 0 || -n "$legacy" ]] || skip "No binary hotfix requested"

current=$("$original" version) || fail "Cannot read baked ANC version"

# Preserve the literal base, including leading zeros in the day.
version_pattern='^([0-9]+)\.([0-9]+)\.([0-9]+)([-+].*)?$'
[[ "$current" =~ $version_pattern ]] ||
    fail "Unrecognized baked ANC version: $current"
major=${BASH_REMATCH[1]}
minor=${BASH_REMATCH[2]}
patch=${BASH_REMATCH[3]}
base="$major.$minor"

if (( count > 0 )); then
    # Exact base lookup matches the baked version's prefix at a dot boundary.
    # A populated map takes precedence, even when this base has no entry.
    target=$(jq -r --arg base "$base" '.hotfixes[$base] // "" | gsub("^\\s+|\\s+$"; "")' <<<"$json")
else
    target=$legacy
fi
[[ -n "$target" ]] || skip "No hotfix override for baked ANC $current"

[[ "$target" =~ $version_pattern ]] ||
    fail "Unrecognized hotfix target: $target"
target_major=${BASH_REMATCH[1]}
target_minor=${BASH_REMATCH[2]}
target_patch=${BASH_REMATCH[3]}

# ANC downloads only same-base, strictly-higher-patch hotfixes.
if (( 10#$major != 10#$target_major ||
      10#$minor != 10#$target_minor ||
      10#$target_patch <= 10#$patch )); then
    skip "Target $target is not a patch upgrade for baked ANC $current"
fi

if [[ ! -x "$hotfix" ]]; then
    [[ "$target" == "$candidate" && -n "$candidate" ]] ||
        fail "Baked ANC $current requires $target, but $hotfix is missing or not executable"
    [[ ! -e "$hotfix" && ! -L "$hotfix" ]] ||
        fail "Non-executable hotfix exists at $hotfix"
    [[ -f "$launcher_log" ]] || fail "Missing ANC launcher log: $launcher_log"
    [[ -f "$root/provision.complete" ]] || fail "Provisioning did not complete"
    [[ -f "$provision_status" ]] || fail "Missing provisioning status: $provision_status"
    jq -e -s 'length == 1 and (.[0] | type == "object" and .ExitCode == "0" and .Error == "")' \
        "$provision_status" >/dev/null || fail "Provisioning status is not successful"
    # Match the last launcher attempt, including the requested version and the
    # baked-binary selection, rather than accepting an unrelated old success.
    jq -e -R -s --arg current "$current" --arg target "$target" --arg original "$original" '
        reduce (split("\n")[]) as $line (0;
            (try ($line | fromjson) catch null) as $entry |
            if $line == "Found ANC hotfix config at /opt/azure/containers/aks-node-controller-hotfix.json; running download-hotfix" then 1
            elif . == 1 and ($entry | type == "object" and .msg == "downloading ANC hotfix" and .current == $current and .target == $target) then 2
            elif . == 2 and $line == "ANC download-hotfix failed; binary selection follows" then 3
            elif $line | startswith("Using ") then
                if . == 3 and $line == ("Using VHD-baked binary: " + $original) then 4 else 0 end
            elif $line | startswith("Launching aks-node-controller with ") then
                if . == 4 then 5 else 0 end
            elif $line == "aks-node-controller completed successfully" then
                if . == 5 then 6 else 0 end
            else . end
        ) == 6
    ' "$launcher_log" >/dev/null || fail "No verified fail-open for baked ANC $current and target $target"
    printf 'PASS: pre-publication target=%s; baked ANC=%s successfully provisioned after download failure\n' "$target" "$current"
    exit 0
fi

actual=$("$hotfix" version) || fail "Cannot read hotfix ANC version (baked ANC=$current expected=$target)"
[[ "$actual" == "$target" ]] ||
    fail "Baked ANC=$current expected hotfix=$target actual hotfix=$actual"

printf 'PASS: baked ANC=%s hotfix ANC=%s\n' "$current" "$actual"
