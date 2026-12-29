package scenario

import (
	"context"
	"time"

	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"
	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/e2e/logging"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v8"
)

func init() {
	tests := []struct {
		name            string
		vhd             *config.Image
		vmConfigMutator func(*armcompute.VirtualMachineScaleSet)
	}{
		{name: "Ubuntu2204", vhd: config.VHDUbuntu2204Gen2Containerd},
		{name: "Ubuntu2404", vhd: config.VHDUbuntu2404Gen2Containerd},
		{name: "Ubuntu2604Minimal", vhd: config.VHDUbuntu2604MinimalGen2Containerd},
		{name: "AzureLinuxV3", vhd: config.VHDAzureLinuxV3Gen2},
		{name: "ACL", vhd: config.VHDACLGen2TL, vmConfigMutator: func(vmss *armcompute.VirtualMachineScaleSet) {
			vmss.Properties = aclVMSSSecurityProfile(vmss.Properties, config.Config.ACLBaseImageSigned)
		}},
	}

	for _, tt := range tests {
		tt := tt
		cluster := ClusterKubenet
		if tt.name == "Ubuntu2604Minimal" {
			cluster = ClusterLatestKubernetesVersionKubenet
		}
		Register(&Scenario{
			Name:        "LocalDNS/" + tt.name,
			Description: "Tests localdns end to end on " + tt.name + ": hosts plugin, service lifecycle, restart budget, and the pod-DNS fallback",
			Config: Config{
				Cluster: cluster,
				VHD:     tt.vhd,
				BootstrapConfigMutator: func(_ *Cluster, nbc *datamodel.NodeBootstrappingConfiguration) {
					nbc.AgentPoolProfile.LocalDNSProfile.EnableHostsPlugin = true
					nbc.AgentPoolProfile.LocalDNSProfile.EnableLocalDNS = true
					// Enabling LocalDNS is only half of what the RP does for a LocalDNS
					// pool; it also points kubelet at the cluster listener, which is what
					// bakes 169.254.10.11 into every pod's resolv.conf. Without this the
					// node runs LocalDNS but no pod on it ever uses .11, so every
					// pod-level assertion skips and the premise of the fallback goes
					// untested.
					nbc.KubeletConfig["--cluster-dns"] = localDNSClusterListenerIP
				},
				AKSNodeConfigMutator: func(_ *Cluster, config *aksnodeconfigv1.Configuration) {
					config.LocalDnsProfile.EnableHostsPlugin = true
					config.LocalDnsProfile.EnableLocalDns = true
					if config.KubeletConfig.EnableKubeletConfigFile {
						config.KubeletConfig.KubeletConfigFileConfig.ClusterDns = []string{localDNSClusterListenerIP}
					} else {
						config.KubeletConfig.KubeletFlags["--cluster-dns"] = localDNSClusterListenerIP
					}
				},
				VMConfigMutator: tt.vmConfigMutator,
				Validator: func(ctx context.Context, s *Scenario) error {
					// The hosts-plugin functionality itself is covered by the scenario's
					// default provisioning validation (ValidateCommonLocalDNS). What runs
					// here is the failure behaviour, on the distros that carry it.
					if tt.name != "Ubuntu2204" && tt.name != "Ubuntu2404" && tt.name != "AzureLinuxV3" {
						return nil
					}
					if err := validateLocalDNSLifecycle(ctx, s); err != nil {
						return err
					}
					// One fault, asserted twice: that the restart budget bounds it in
					// terminal 'failed', and that the fallback keeps pod and node DNS
					// working while it sits there.
					return validateLocalDNSFailureAndFallback(ctx, s)
				},
			},
		})
	}
}

// validateLocalDNSLifecycle exercises localdns.service end to end on the node: a normal
// stop/start, three supervisor kills recovered by Restart=on-failure, and the terminal
// dead-service case that #9360's ExecStopPost hook exists to handle.
//
// The Bastion transport splits outgoing writes, so this script needs no
// transport-specific size guard or restrictions on comments.
//
// # The EXIT trap
//
// Installed before any service mutation so 'set -e' cannot leave the node carrying the
// temporary Restart=no override or a failed unit.
//
// The override is removed unconditionally rather than behind '[ -f "$NORESTART" ]'. That
// test runs unprivileged, but sudo creates the drop-in inside a directory that root's umask
// makes 0750 root:root, so the guard could not stat the file, returned false, and skipped
// its own removal -- leaving Restart=no in effect for everything that ran afterwards on the
// node. 'rm -f' is already a no-op when the file is absent, so the guard bought nothing.
// The post-removal check uses 'sudo test -f' for the same reason.
//
// The restore retries rather than firing a single start. The kill block above can leave an
// orphaned CoreDNS holding 169.254.10.10:53 for a moment (the "Failed to kill control
// group" warning this test tolerates), and an immediate start then fails to bind. That is
// the exact transient RestartSec=2 exists to wait out in production, so wait for it here
// rather than failing the scenario on a cleanup race.
//
// # Kill/recovery cycles
//
// reset-failed runs before every kill. The budget (StartLimitBurst=5 within
// StartLimitIntervalSec=720) belongs to the unit and is shared by every actor that starts
// it -- CSE at provisioning, the validations above, and systemd's own Restart=on-failure.
// Without the reset, too few slots remain and the third kill's restart is refused with
// "Start request repeated too quickly", failing this loop for the wrong reason. What is
// under test here is Restart=on-failure, not the rate limiter.
//
// Recovery requires a genuinely new MainPID: immediately after kill -9 systemd may still
// report the killed invocation as active/running until it processes SIGCHLD, so checking
// active/running alone can observe the old process and falsely declare recovery.
//
// NRestarts is asserted >=1, not 3, because reset-failed zeroes it too -- it therefore
// reports the final cycle only. The three cycles are already proven individually by the
// new-MainPID requirement; this is a last check that the final kill was recovered by
// Restart=on-failure and not by something else.
//
// The restart counter (localdns_service_restarts_total, see
// scenario_localdns_restart_counter.go) is checked three times: unchanged after the planned
// restart and stop/start, which end with SERVICE_RESULT=success, and up by exactly 3
// reason="signal" after the kills. reset-failed does not touch it, which is why the
// counter is built on ExecStopPost and not on NRestarts.
//
// # CoreDNS child kill
//
// Last, the CoreDNS child (not localdns.sh) is killed once. localdns.sh never restarts
// CoreDNS itself: the health checks fail, the WATCHDOG=1 pings stop, and systemd kills the
// unit at WatchdogSec=60. So recovery takes up to about 100s, and the stop must count as
// reason="watchdog", not "signal". Skipped by the same gate as the other counter checks.
//
// The StartLimit journal check is scoped with --since to these cycles: deliberately
// exhausting the budget is the expected outcome of driveLocalDNSToTerminalFailed, which
// runs after this returns. The cgroup teardown warning is surfaced but not failed on --
// fixing it is out of scope for this PR.
//
// # Terminal dead-service case
//
// The dead state is reached with a transient Restart=no drop-in and one kill, rather than
// by tripping StartLimit with rapid kills, which is timing-dependent and flaky.
// ExecStopPost runs on the SIGKILL path regardless of Restart=.
//
// Termination is awaited on ActiveState, not SubState: SubState passes through transitional
// values such as stop-post while ExecStopPost is still running the cleanup under test, so
// asserting on drop-in removal then would race it. ActiveState only becomes failed/inactive
// after ExecStopPost completes.
//
// The drop-in absence check uses 'sudo ls' because it concludes "absent" from a failed
// glob. If that directory were ever created root-only -- as this test's own drop-in
// directory is -- an unprivileged ls would fail, the check would read that as success, and
// the regression under test would pass silently. It is 0755 today; the assertion should not
// depend on that.
//
// The resolver check polls because networkctl reload propagates to systemd-resolved
// asynchronously, and it rejects empty or unreadable snapshots rather than treating them as
// "restored" -- a failed read would otherwise mask the regression. Removing the address is
// not sufficient on its own, so a working resolver is verified with getent afterwards.
func validateLocalDNSLifecycle(ctx context.Context, s *Scenario) (err error) {
	// A failed systemctl start reports one line -- "Job for localdns.service failed
	// because a timeout was exceeded" -- and the script's own stdout is empty,
	// because set -eu aborts it mid-call before it can print anything. A start-limit
	// refusal, a bind conflict and a genuinely slow start all look identical that
	// way, which is why build 185670984 could not be diagnosed. Result and the
	// journal both outlive the failure, so collecting them here is enough; only live
	// port ownership would have to be captured in-script.
	defer func() {
		if err == nil {
			return
		}
		diagCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		state, stateErr := runLocalDNSNodeCommand(diagCtx, s,
			"systemctl show localdns.service -p Result -p ActiveState -p SubState -p NRestarts -p ExecMainStatus -p TimeoutStartUSec")
		journal, journalErr := runLocalDNSNodeCommand(diagCtx, s,
			"sudo journalctl -u localdns.service --no-pager -n 50")
		logging.Logf(ctx, "LocalDNS lifecycle failure diagnostics:\n%s\n%s\n(state err=%v, journal err=%v)",
			state, journal, stateErr, journalErr)
	}()

	_, err = execScriptOnVMForScenarioValidateExitCode(ctx, s,
		localdnsLifecycleScript(), 0, "LocalDNS lifecycle validation failed")
	return err
}

// localdnsLifecycleScript renders the script validateLocalDNSLifecycle runs on the node.
// Split out from the caller so the assembled result can be measured by a size guard -- see
// this file's doc comment for why the size matters.
func localdnsLifecycleScript() string {
	return localdnsRestartCounterHelpers() + `
set -eu


NORESTART=/run/systemd/system/localdns.service.d/99-e2e-no-restart.conf

restore_localdns_test_state() {
    test_status=$?
    trap - EXIT
    set +e
    cleanup_status=0
    # Unconditional: an unprivileged [ -f ] cannot stat inside the 0750 root-owned dir.
    sudo rm -f "$NORESTART" || { echo "ERROR: failed to remove $NORESTART"; cleanup_status=1; }
    sudo systemctl daemon-reload || { echo "ERROR: systemd daemon-reload failed during test cleanup"; cleanup_status=1; }
    if sudo test -f "$NORESTART"; then
        echo "ERROR: $NORESTART still present after cleanup"
        cleanup_status=1
    fi
    # Retry: an orphaned CoreDNS can still hold 169.254.10.10:53 for a moment.
    for cleanup_attempt in 1 2 3 4 5 6; do
        sudo systemctl is-active --quiet localdns.service && break
        sudo systemctl reset-failed localdns.service || true
        sudo systemctl start localdns.service && break
        sleep 3
    done
    if ! sudo systemctl is-active --quiet localdns.service; then
        echo "ERROR: localdns.service is not active after test cleanup"
        sudo systemctl status localdns.service --no-pager -l || true
        cleanup_status=1
    fi
    if [ "$test_status" -eq 0 ] && [ "$cleanup_status" -ne 0 ]; then
        test_status=$cleanup_status
    fi
    exit "$test_status"
}
trap restore_localdns_test_state EXIT

sudo systemctl is-active --quiet localdns.service
control_group=$(sudo systemctl show localdns.service -p ControlGroup --value)
test "$control_group" = "/localdns.slice/localdns.service" || {
    echo "FAIL: expected LocalDNS ControlGroup=/localdns.slice/localdns.service, got $control_group"
    exit 1
}

# Restart counter: planned restarts must not count, each kill -9 must count once.
counter_checked=false
if [ "$SKIP_RESTART_COUNTER" = true ]; then
    echo "WARNING: this lane selected a default-branch image, which may predate the restart counter; skipping restart counter checks"
else
    signal_before=$(restart_counter signal) || {
        echo "FAIL: could not read localdns_service_restarts_total{reason=\"signal\"} before the restarts"
        restart_counter_diagnostics
        exit 1
    }
    counter_checked=true
fi

# A normal stop must complete cleanup and return success.
sudo systemctl restart localdns.service
sudo systemctl is-active --quiet localdns.service
sudo systemctl stop localdns.service
test "$(sudo systemctl show localdns.service -p ActiveState --value)" = inactive
sudo systemctl start localdns.service
sudo systemctl is-active --quiet localdns.service

if [ "$counter_checked" = true ]; then
    expect_restart_count signal "$signal_before" "after a planned restart and a stop/start"
fi

# Kill the supervisor three times; each must recover with a new MainPID.
test_start=$(date +%s)

for i in 1 2 3; do
    sudo systemctl reset-failed localdns.service || true
    killed=$(sudo systemctl show -p MainPID --value localdns.service)
    test "$killed" -gt 0
    sudo kill -9 "$killed"

    recovered=false
    for attempt in 1 2 3 4 5 6 7 8 9 10 11 12; do
        state=$(sudo systemctl show localdns.service -p ActiveState -p SubState --value)
        main=$(sudo systemctl show -p MainPID --value localdns.service)
        if [ "$state" = $'active\nrunning' ] && [ "$main" -gt 0 ] && [ "$main" != "$killed" ]; then
            recovered=true
            break
        fi
        sleep 1
    done
    test "$recovered" = true
done

# reset-failed zeroes NRestarts too, so this reports the final cycle only.
restarts_after=$(sudo systemctl show localdns.service -p NRestarts --value)
test "$restarts_after" -ge 1 || {
    echo "FAIL: expected >=1 systemd restart after the final kill, got $restarts_after"
    exit 1
}

# Unlike NRestarts, the counter is not zeroed by reset-failed, so all three kills show.
if [ "$counter_checked" = true ]; then
    expect_restart_count signal "$((signal_before + 3))" "after three kill -9 cycles"
fi

# Kill the CoreDNS child once: systemd's watchdog must stop the unit (reason="watchdog").
if [ "$counter_checked" = true ]; then
    watchdog_before=$(restart_counter watchdog) || {
        echo "FAIL: could not read localdns_service_restarts_total{reason=\"watchdog\"} before the CoreDNS kill"
        restart_counter_diagnostics
        exit 1
    }
    sudo systemctl reset-failed localdns.service || true
    supervisor=$(sudo systemctl show -p MainPID --value localdns.service)
    coredns=$(sudo cat /run/localdns.pid)
    test "$coredns" -gt 0
    sudo kill -9 "$coredns"

    # WatchdogSec=60, then stop (up to TimeoutStopSec=30), RestartSec=2 and a new start.
    recovered=false
    for attempt in $(seq 1 150); do
        state=$(sudo systemctl show localdns.service -p ActiveState -p SubState --value)
        main=$(sudo systemctl show -p MainPID --value localdns.service)
        if [ "$state" = $'active\nrunning' ] && [ "$main" -gt 0 ] && [ "$main" != "$supervisor" ]; then
            recovered=true
            break
        fi
        sleep 1
    done
    test "$recovered" = true || {
        echo "FAIL: localdns did not recover within 150s after kill -9 on the CoreDNS child"
        restart_counter_diagnostics
        exit 1
    }
    expect_restart_count watchdog "$((watchdog_before + 1))" "after kill -9 on the CoreDNS child"
    expect_restart_count signal "$((signal_before + 3))" "after kill -9 on the CoreDNS child"
fi

state=$(sudo systemctl show localdns.service -p ActiveState -p SubState -p Result -p ControlGroup)
printf '%s\n' "$state"
printf '%s\n' "$state" | grep -q '^ActiveState=active$'
printf '%s\n' "$state" | grep -q '^SubState=running$'
printf '%s\n' "$state" | grep -q '^Result=success$'
# Diagnostic only; not failed on.
if sudo journalctl -u localdns.service --since "@$test_start" --no-pager | grep -q 'Failed to kill control group'; then
    echo "WARNING: LocalDNS cgroup teardown warning observed"
fi
# Scoped by --since: budget exhaustion belongs to the restart-budget validation, not here.
if sudo journalctl -u localdns.service --since "@$test_start" --no-pager | grep -q 'Start request repeated too quickly'; then
    echo "LocalDNS reached systemd StartLimit during the kill/recovery cycles"
    exit 1
fi
dig +short +time=5 +tries=1 mcr.microsoft.com @169.254.10.10 | grep -q .

# Assert the hook; do not use its presence as permission to look.
if ! sudo systemctl show localdns.service -p ExecStopPost --value | grep -q 'localdns.sh cleanup'; then
    echo "FAIL: ExecStopPost=localdns.sh cleanup is missing from localdns.service"
    sudo systemctl show localdns.service -p ExecStopPost || true
    exit 1
fi
# Terminal dead-service case: Restart=no drop-in, then one kill.
sudo mkdir -p "$(dirname "$NORESTART")"
printf '[Service]\nRestart=no\n' | sudo tee "$NORESTART" >/dev/null
sudo systemctl daemon-reload

dead_main=$(sudo systemctl show -p MainPID --value localdns.service)
test "$dead_main" -gt 0
sudo kill -9 "$dead_main"

# ActiveState, not SubState: SubState passes through stop-post mid-cleanup.
dead=false
for attempt in 1 2 3 4 5 6 7 8 9 10 11 12; do
    active_state=$(sudo systemctl show localdns.service -p ActiveState --value)
    if [ "$active_state" = failed ] || [ "$active_state" = inactive ]; then
        dead=true
        break
    fi
    sleep 1
done
test "$dead" = true

# sudo ls: "absent" concluded from a failed glob must not come from a permission error.
if sudo ls /run/systemd/network/*.d/70-localdns.conf >/dev/null 2>&1; then
    echo "FAIL: 70-localdns.conf still present after localdns died"
    exit 1
fi

# Poll: networkctl reload reaches systemd-resolved asynchronously. Empty reads are retried.
dns_reverted=false
resolver_state_readable=false
localdns_listener_present=false
for attempt in 1 2 3 4 5 6 7 8 9 10 11 12; do
    if command -v resolvectl >/dev/null 2>&1; then
        current_dns=$(resolvectl status 2>/dev/null) || current_dns=""
    else
        current_dns=$(cat /run/systemd/resolve/resolv.conf 2>/dev/null) || current_dns=""
    fi
    if [ -z "$current_dns" ]; then
        resolver_state_readable=false
    else
        resolver_state_readable=true
        if printf '%s' "$current_dns" | grep -q '169\.254\.10\.10'; then
            localdns_listener_present=true
        else
            localdns_listener_present=false
            dns_reverted=true
            break
        fi
    fi
    sleep 1
done
if [ "$dns_reverted" != true ]; then
    if [ "$resolver_state_readable" != true ]; then
        echo "FAIL: resolver state was empty or unreadable after localdns died"
    elif [ "$localdns_listener_present" = true ]; then
        echo "FAIL: link DNS still points at 169.254.10.10 after localdns died"
    else
        echo "FAIL: node DNS was not restored after localdns died"
    fi
    exit 1
fi

# Address removal alone is not sufficient; the node must actually resolve.
if ! getent hosts mcr.microsoft.com >/dev/null 2>&1; then
    echo "FAIL: node cannot resolve DNS after localdns died"
    exit 1
fi
`
}
