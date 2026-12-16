package scenario

import (
	"fmt"

	"github.com/Azure/agentbaker/e2e/config"
)

// restartCounterSkipVar renders SKIP_RESTART_COUNTER for the node scripts. The callers skip
// their counter checks with a WARNING when it is true.
//
// Gate: the counter ships in the VHD's localdns.sh, and PR e2e runs on the latest
// default-branch VHD, which can predate it. The gate reads the lane's image selection
// (laneResolvedDefaultBranchImage), not the node. Probing the node's localdns.sh would key
// the skip on the code under test: if the counter were renamed or dropped, every check
// would skip and e2e would stay green, even on the VHD-build lane that tests this PR's
// own VHDs. That lane always asserts.
// A VHD metadata file (E2E_VHD_METADATA_FILE, used to rerun a VHD build's e2e) also selects
// that build's VHDs, even with the default tags, so it asserts too.
// TODO: remove the gate once every supported VHD ships the restart counter.
func restartCounterSkipVar() string {
	skip := laneResolvedDefaultBranchImage() && config.Config.VHDMetadataFile == ""
	return fmt.Sprintf("SKIP_RESTART_COUNTER=%t\n", skip)
}

// localdnsRestartCounterHelpers returns the LocalDNS restart counter shell helpers, shared by
// the lifecycle and restart-budget scripts. They start with SKIP_RESTART_COUNTER.
//
// localdns.sh counts unexpected unit stops in ExecStopPost (SERVICE_RESULT != success) and
// writes them to /run/localdns/restarts.prom, which the exporter serves on :9353 as
// localdns_service_restarts_total{reason="..."}. The checks scrape the exporter rather than
// read the state files, so they cover the whole path a real scraper sees.
//
// Timing: systemd finishes ExecStopPost before it schedules the automatic restart, and
// before it marks the unit 'failed'. So once a caller has seen a new MainPID, or the
// terminal 'failed' state, the stop it caused has already been counted.
func localdnsRestartCounterHelpers() string {
	return restartCounterSkipVar() + localdnsRestartCounterFunctions
}

const localdnsRestartCounterFunctions = `
# Prints localdns_service_restarts_total{reason="$1"} as served by the exporter.
# Only exit-code, watchdog and timeout start at 0; the other reasons appear on their
# first stop, so a missing series reads as 0. Fails when the scrape fails or the metric is absent.
restart_counter() {
    local listen metrics
    # Listen is "ADDR:9353 (Stream)". ADDR is 0.0.0.0 by default, or the node IP via a CSE drop-in.
    listen=$(systemctl show localdns-exporter.socket -p Listen --value | awk 'NR == 1 {print $1}')
    listen=$(printf '%s' "$listen" | sed 's/^0\.0\.0\.0:/127.0.0.1:/')
    metrics=$(curl -sf --connect-timeout 5 --max-time 10 "http://${listen}/metrics") || return 1
    grep -qx '# TYPE localdns_service_restarts_total counter' <<< "$metrics" || return 1
    awk -v want="localdns_service_restarts_total{reason=\"$1\"}" '$1 == want {v = $2} END {print (v == "" ? 0 : v)}' <<< "$metrics"
}

restart_counter_diagnostics() {
    echo "restart counter diagnostics:"
    sudo cat /run/localdns/restarts.prom 2>/dev/null || echo "  /run/localdns/restarts.prom is missing"
    sudo grep -H . /run/localdns/restarts/* 2>/dev/null || echo "  no counter state files"
    systemctl show localdns.service -p Result -p NRestarts || true
}

# expect_restart_count REASON EXPECTED CONTEXT
expect_restart_count() {
    local actual
    actual=$(restart_counter "$1") || actual="unreadable"
    if [ "$actual" != "$2" ]; then
        echo "FAIL: localdns_service_restarts_total{reason=\"$1\"} is $actual $3, expected $2"
        restart_counter_diagnostics
        exit 1
    fi
    echo "OK: localdns_service_restarts_total{reason=\"$1\"} is $2 $3"
}
`
