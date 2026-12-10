#!/bin/bash
# Exercises the aks-node-service POC against the real node-exporter.service.
# Runs as root. Requires NODE_SERVICE_URL (signed link to a test-built binary).
# Every scenario mutates /etc/default/node-exporter; teardown restores the original
# file and a healthy node-exporter so later validation sees the node unchanged.
set -euo pipefail

: "${NODE_SERVICE_URL:?NODE_SERVICE_URL is required}"

NS=/opt/bin/aks-node-service-e2e
STATE=/var/lib/aks-node-service-e2e
CFG=/etc/default/node-exporter
ORIG=/run/aks-node-service-e2e/node-exporter.orig
UNIT=node-exporter.service
WORK=$(mktemp -d)
APPLY_PID=""
IP=$(hostname -I | awk '{print $1}')

GOOD='NODE_EXPORTER_EXTRA_ARGS=--collector.processes'
REJECTED='NODE_EXPORTER_EXTRA_ARGS=--web.listen-address=0.0.0.0:9999'
BAD='NODE_EXPORTER_EXTRA_ARGS=--collector.does-not-exist'

fail() {
    echo "FAIL: $*"
    "$NS" status -state-dir "$STATE" 2>/dev/null || true
    journalctl -u "$UNIT" -n 30 --no-pager 2>/dev/null || true
    exit 1
}

teardown() {
    local status=$?
    trap - EXIT
    set +e
    [ -n "$APPLY_PID" ] && kill -9 "$APPLY_PID" 2>/dev/null
    if [ -f "$ORIG" ]; then
        cp -a "$ORIG" "$CFG"
    elif [ -f "$(dirname "$ORIG")/absent" ]; then
        rm -f "$CFG"
    fi
    systemctl reset-failed "$UNIT" 2>/dev/null
    systemctl restart "$UNIT"
    for _ in $(seq 1 30); do
        systemctl is-active --quiet "$UNIT" && curl -fsS --max-time 5 "http://$IP:19100/metrics" | grep '^node_' >/dev/null && break
        sleep 2
    done
    if ! systemctl is-active --quiet "$UNIT"; then
        echo "ERROR: $UNIT is not active after teardown"
        systemctl status "$UNIT" --no-pager -l
        [ "$status" -eq 0 ] && status=1
    fi
    rm -rf "$STATE" "$WORK" "$NS" "$(dirname "$ORIG")"
    exit "$status"
}
trap teardown EXIT

desired() { # revision config-line
    local f="$WORK/$1.json"
    jq -n --arg rev "$1" --arg cfg "$2"$'\n' '{component: "node-exporter", revision: $rev, config: $cfg}' > "$f"
    echo "$f"
}
nsm() { "$NS" "$1" -state-dir "$STATE" "${@:2}"; }
applied() { nsm status | jq -r '.applied.revision'; }
pending() { nsm status | jq -r '.pending.to.revision // ""'; }
metrics() { curl -fsS --max-time 10 "http://$IP:19100/metrics"; }
has_processes_collector() { metrics | grep '^node_processes_threads ' >/dev/null; }
expect_config() { [ "$(cat "$CFG" 2>/dev/null)" = "$1" ] || fail "$2: $CFG is '$(cat "$CFG" 2>/dev/null)', want '$1'"; }
expect_healthy() {
    systemctl is-active --quiet "$UNIT" || fail "$1: $UNIT is not active"
    metrics | grep '^node_' >/dev/null || fail "$1: no node_ metrics on $IP:19100"
}

# --- setup ---------------------------------------------------------------------
mkdir -p "$(dirname "$ORIG")"
if [ -f "$CFG" ]; then cp -a "$CFG" "$ORIG"; else touch "$(dirname "$ORIG")/absent"; fi
curl -fsSL --retry 10 --retry-delay 2 --retry-connrefused "$NODE_SERVICE_URL" -o "$NS"
chmod 0755 "$NS"
expect_healthy "precondition"
if has_processes_collector; then
    fail "precondition: processes collector is already enabled, so the update would not be observable"
fi
ORIG_CONTENT=$(cat "$CFG" 2>/dev/null || true)
echo "OK: precondition: $UNIT healthy, processes collector disabled"

# --- 1. valid config update is applied and takes effect ------------------------
nsm apply -f "$(desired e2e-good "$GOOD")" -health-timeout 90s || fail "valid update was not applied"
[ "$(applied)" = e2e-good ] || fail "applied revision is '$(applied)', want e2e-good"
[ "$(nsm status | jq -r '.previous.revision')" = baseline ] || fail "baseline was not retained as previous revision"
expect_config "$GOOD" "valid update"
expect_healthy "valid update"
has_processes_collector || fail "valid update: processes collector metrics are missing"
echo "OK: valid update applied, node-exporter serves processes collector metrics"

# --- 2. disallowed config is rejected before touching the node -----------------
pid_before=$(systemctl show -p MainPID --value "$UNIT")
if nsm apply -f "$(desired e2e-rejected "$REJECTED")" -health-timeout 90s; then
    fail "update overriding --web.listen-address was accepted"
fi
[ "$(systemctl show -p MainPID --value "$UNIT")" = "$pid_before" ] || fail "rejected update restarted $UNIT"
[ "$(applied)" = e2e-good ] || fail "rejected update changed applied revision to '$(applied)'"
expect_config "$GOOD" "rejected update"
echo "OK: disallowed setting rejected without restarting $UNIT"

# --- 3. candidate failing health is rolled back automatically -----------------
if nsm apply -f "$(desired e2e-bad "$BAD")" -health-timeout 30s; then
    fail "update with an unknown collector reported success"
fi
[ "$(applied)" = e2e-good ] || fail "failed update left applied revision '$(applied)'"
nsm status | jq -e '.lastError | contains("rolled back to e2e-good")' >/dev/null || fail "lastError does not report rollback"
nsm status | jq -e '.history | map(select(.revision == "e2e-bad" and .outcome == "rolled-back")) | length == 1' >/dev/null ||
    fail "history does not record the rolled-back candidate"
expect_config "$GOOD" "failed-health rollback"
expect_healthy "failed-health rollback"
has_processes_collector || fail "failed-health rollback: previous revision's collectors are not active"
echo "OK: unhealthy candidate rolled back to e2e-good"

# --- 4. crash during activation is recovered -----------------------------------
"$NS" apply -state-dir "$STATE" -f "$(desired e2e-crash "$BAD")" -health-timeout 300s &
APPLY_PID=$!
for _ in $(seq 1 60); do
    [ "$(cat "$CFG" 2>/dev/null)" = "$BAD" ] && break
    sleep 1
done
expect_config "$BAD" "crash setup"
[ "$(pending)" = e2e-crash ] || fail "crash setup: no pending transaction recorded before activation"
kill -9 "$APPLY_PID"
wait "$APPLY_PID" 2>/dev/null || true
APPLY_PID=""
echo "OK: killed manager mid-activation with pending transaction to e2e-crash"

nsm recover -health-timeout 90s || fail "recover failed"
[ -z "$(pending)" ] || fail "pending transaction remains after recover"
[ "$(applied)" = e2e-good ] || fail "recover left applied revision '$(applied)'"
nsm status | jq -e '.history[-1].outcome == "recovered"' >/dev/null || fail "history does not record recovery"
expect_config "$GOOD" "crash recovery"
expect_healthy "crash recovery"
echo "OK: interrupted transaction recovered to e2e-good"

# --- 5. explicit rollback restores the VHD baseline ----------------------------
nsm rollback -health-timeout 90s || fail "rollback failed"
[ "$(applied)" = baseline ] || fail "rollback left applied revision '$(applied)'"
expect_config "$ORIG_CONTENT" "rollback"
expect_healthy "rollback"
if has_processes_collector; then
    fail "rollback: processes collector is still enabled"
fi
echo "OK: rollback restored the baseline configuration"

echo "PASS: aks-node-service node-exporter lifecycle"
