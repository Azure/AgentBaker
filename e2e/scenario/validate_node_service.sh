#!/bin/bash
# Exercises the aks-node-service POC against the real node-problem-detector.service.
# Runs as root. Requires NODE_SERVICE_URL (signed link to a test-built binary).
# The managed config is /etc/node-problem-detector.d/public-settings.json; its only toggle,
# npd-validate-in-prod, adds or removes the rx-buffer/intrusive-probe custom monitors.
# A test-only drop-in makes NPD fail to start when the toggle is true, so that value acts
# as a "valid but unhealthy" candidate. Teardown restores the file, drop-in and service.
set -euo pipefail

: "${NODE_SERVICE_URL:?NODE_SERVICE_URL is required}"

NS=/opt/bin/aks-node-service-e2e
STATE=/var/lib/aks-node-service-e2e
RUN=/run/aks-node-service-e2e
CFG=/etc/node-problem-detector.d/public-settings.json
UNIT=node-problem-detector.service
DROPIN=/etc/systemd/system/$UNIT.d/99-aks-node-service-e2e-fault.conf
HEALTHZ=http://127.0.0.1:20256/healthz
MONITOR=custom-rx-buffer-errors-monitor.json
WORK=$(mktemp -d)
APPLY_PID=""

GOOD='{"npd-validate-in-prod": false}'
REJECTED='{"npd-unknown-toggle": true}'
BAD='{"npd-validate-in-prod": true}'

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
    rm -f "$DROPIN" "$RUN/hang"
    systemctl daemon-reload
    if [ -f "$RUN/orig" ]; then
        cp -a "$RUN/orig" "$CFG"
    elif [ -f "$RUN/absent" ]; then
        rm -f "$CFG"
    fi
    systemctl reset-failed "$UNIT" 2>/dev/null
    systemctl restart "$UNIT"
    for _ in $(seq 1 60); do
        healthy && break
        sleep 2
    done
    if ! healthy; then
        echo "ERROR: $UNIT is not healthy after teardown"
        systemctl status "$UNIT" --no-pager -l
        [ "$status" -eq 0 ] && status=1
    fi
    rm -rf "$STATE" "$WORK" "$NS" "$RUN"
    exit "$status"
}
trap teardown EXIT

desired() { # revision config-json
    local f="$WORK/$1.json"
    jq -n --arg rev "$1" --arg cfg "$2"$'\n' '{component: "node-problem-detector", revision: $rev, config: $cfg}' > "$f"
    echo "$f"
}
nsm() { "$NS" "$1" -state-dir "$STATE" "${@:2}"; }
applied() { nsm status | jq -r '.applied.revision'; }
pending() { nsm status | jq -r '.pending.to.revision // ""'; }
healthy() {
    systemctl is-active --quiet "$UNIT" &&
        [ "$(curl --noproxy '*' -fsS --max-time 5 "$HEALTHZ" 2>/dev/null)" = ok ]
}
monitor_loaded() { # is the toggle-controlled monitor on the running NPD command line?
    local pid
    pid=$(systemctl show -p MainPID --value "$UNIT")
    [ "$pid" -gt 0 ] && grep -q "$MONITOR" < <(tr '\0' ' ' < "/proc/$pid/cmdline")
}
expect_config() {
    [ "$(cat "$CFG" 2>/dev/null)" = "$1" ] || fail "$2: $CFG is '$(cat "$CFG" 2>/dev/null)', want '$1'"
}
expect_healthy() { healthy || fail "$1: $UNIT is not active or $HEALTHZ is not ok"; }

# --- setup ---------------------------------------------------------------------
mkdir -p "$RUN" "$(dirname "$DROPIN")"
if [ -f "$CFG" ]; then cp -a "$CFG" "$RUN/orig"; else touch "$RUN/absent"; fi
curl -fsSL --retry 10 --retry-delay 2 --retry-connrefused "$NODE_SERVICE_URL" -o "$NS"
chmod 0755 "$NS"
expect_healthy "precondition"
monitor_loaded || fail "precondition: $MONITOR is not loaded, so disabling it would not be observable"
# Fault injection: toggle=true fails start; with $RUN/hang present it blocks instead.
cat > "$RUN/fault.sh" <<EOF
#!/bin/sh
jq -e '."npd-validate-in-prod" == true' "$CFG" >/dev/null 2>&1 || exit 0
[ -e "$RUN/hang" ] && exec sleep 600
echo "aks-node-service e2e: injected start failure" >&2
exit 1
EOF
chmod 0755 "$RUN/fault.sh"
printf '[Service]\nExecStartPre=%s\n' "$RUN/fault.sh" > "$DROPIN"
systemctl daemon-reload
echo "OK: precondition: $UNIT healthy with $MONITOR loaded; fault drop-in installed"

# --- 1. valid config update is applied and takes effect ------------------------
nsm apply -f "$(desired e2e-good "$GOOD")" -health-timeout 120s || fail "valid update was not applied"
[ "$(applied)" = e2e-good ] || fail "applied revision is '$(applied)', want e2e-good"
[ "$(nsm status | jq -r '.previous.revision')" = baseline ] || fail "baseline was not retained as previous revision"
expect_config "$GOOD" "valid update"
expect_healthy "valid update"
monitor_loaded && fail "valid update: $MONITOR is still loaded"
echo "OK: valid update applied, NPD restarted without $MONITOR"

# --- 2. disallowed config is rejected before touching the node -----------------
pid_before=$(systemctl show -p MainPID --value "$UNIT")
if nsm apply -f "$(desired e2e-rejected "$REJECTED")"; then
    fail "update with an unknown toggle was accepted"
fi
[ "$(systemctl show -p MainPID --value "$UNIT")" = "$pid_before" ] || fail "rejected update restarted $UNIT"
[ "$(applied)" = e2e-good ] || fail "rejected update changed applied revision to '$(applied)'"
expect_config "$GOOD" "rejected update"
echo "OK: unknown toggle rejected without restarting $UNIT"

# --- 3. candidate failing health is rolled back automatically -----------------
if nsm apply -f "$(desired e2e-bad "$BAD")" -health-timeout 30s; then
    fail "update with injected start failure reported success"
fi
[ "$(applied)" = e2e-good ] || fail "failed update left applied revision '$(applied)'"
nsm status | jq -e '.lastError | contains("rolled back to e2e-good")' >/dev/null || fail "lastError does not report rollback"
nsm status | jq -e '.history | map(select(.revision == "e2e-bad" and .outcome == "rolled-back")) | length == 1' >/dev/null ||
    fail "history does not record the rolled-back candidate"
expect_config "$GOOD" "failed-health rollback"
expect_healthy "failed-health rollback"
monitor_loaded && fail "failed-health rollback: $MONITOR is loaded"
echo "OK: unhealthy candidate rolled back to e2e-good"

# --- 4. crash during activation is recovered -----------------------------------
touch "$RUN/hang"
"$NS" apply -state-dir "$STATE" -f "$(desired e2e-crash "$BAD")" -health-timeout 300s &
APPLY_PID=$!
for _ in $(seq 1 60); do
    [ "$(cat "$CFG" 2>/dev/null)" = "$BAD" ] && [ "$(pending)" = e2e-crash ] && break
    sleep 1
done
expect_config "$BAD" "crash setup"
[ "$(pending)" = e2e-crash ] || fail "crash setup: no pending transaction recorded before activation"
kill -9 "$APPLY_PID"
wait "$APPLY_PID" 2>/dev/null || true
APPLY_PID=""
rm -f "$RUN/hang"
echo "OK: killed manager mid-activation with pending transaction to e2e-crash"

nsm recover -health-timeout 120s || fail "recover failed"
[ -z "$(pending)" ] || fail "pending transaction remains after recover"
[ "$(applied)" = e2e-good ] || fail "recover left applied revision '$(applied)'"
nsm status | jq -e '.history[-1].outcome == "recovered"' >/dev/null || fail "history does not record recovery"
expect_config "$GOOD" "crash recovery"
expect_healthy "crash recovery"
echo "OK: interrupted transaction recovered to e2e-good"

# --- 5. explicit rollback restores the VHD baseline ----------------------------
nsm rollback -health-timeout 120s || fail "rollback failed"
[ "$(applied)" = baseline ] || fail "rollback left applied revision '$(applied)'"
if [ -f "$RUN/orig" ]; then
    cmp -s "$RUN/orig" "$CFG" || fail "rollback: $CFG differs from the baseline"
else
    [ ! -e "$CFG" ] || fail "rollback: $CFG should be absent, as on the baseline"
fi
expect_healthy "rollback"
monitor_loaded || fail "rollback: $MONITOR is not loaded again"
echo "OK: rollback restored the baseline configuration"

echo "PASS: aks-node-service node-problem-detector lifecycle"
