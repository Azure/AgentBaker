package scenario

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/e2e/logging"
)

// preferHostGAPluginFeature mirrors the EnabledFeatures key consumed by the VHD-baked
// aks-waagent-prefer-hostgaplugin.py hook.
const preferHostGAPluginFeature = "PREFER_HOSTGAPLUGIN"

const waagentPreferHostGAPluginHook = "/opt/azure/containers/aks-waagent-prefer-hostgaplugin.py"
const directDownloadFailure = "[HTTP Failed] GET https://"

// waagentAllowedDestinations are the only endpoints WALinuxAgent may connect to when it uses the
// HostGAPlugin channel: WireServer/HostGAPlugin and IMDS.
var waagentAllowedDestinations = map[string]bool{
	"168.63.129.16":   true,
	"169.254.169.254": true,
}

var waagentEgressLineRe = regexp.MustCompile(`^\s*(\d+)\s+DST=([0-9.]+)\s*$`)

// waagentEgressCaptureScript restarts the guest agent with an iptables LOG rule that records every
// outbound TCP connection attempt made from the agent's own cgroup (daemon + extension handler,
// which is where goal state, manifest, and extension package downloads happen). A restart makes the
// agent re-run protocol detection and goal state initialization, which is exactly where the direct
// storage download is attempted first by default. It prints "<count> DST=<ip>" per destination.
//
// The cgroup match binds to the cgroup object at rule insertion time and systemd recreates the unit
// cgroup on restart, so the rule is installed from a runtime ExecStartPre drop-in, i.e. inside the
// freshly created cgroup and before the agent process starts.
const waagentEgressCaptureScript = `set -uo pipefail
UNIT=walinuxagent.service
systemctl cat "$UNIT" >/dev/null 2>&1 || UNIT=waagent.service
PREFIX="E2EWAAGENTSYN:"
IPT=$(command -v iptables)
LOG="/var/log/waagent.log"
DROPIN="/run/systemd/system/$UNIT.d/99-e2e-egress-capture.conf"
DIR=$(sudo mktemp -d /run/waagent-egress.XXXXXXXX) || exit 1
CG=""
cleanup() {
  sudo rm -f "$DROPIN"
  sudo systemctl daemon-reload
  if [ -z "$CG" ]; then CG=$(sudo cat "$DIR/path" 2>/dev/null); fi
  sudo rm -f "$DIR/path" "$DIR/install"
  sudo rmdir "$DIR"
  [ -n "$CG" ] || return
  # bounded, so a rule that cannot be deleted cannot hang the validator
  for _ in 1 2 3 4 5; do
    rule -C 2>/dev/null || break
    rule -D || break
  done
}
rule() {
  sudo "$IPT" -w 10 "$1" OUTPUT -p tcp --syn -m cgroup --path "$CG" -j LOG --log-prefix "$PREFIX"
}
trap cleanup EXIT
sudo mkdir -p "$(dirname "$DROPIN")"
# Resolve the new unit's actual cgroup from inside ExecStartPre, not the previous boot's slice.
sudo tee "$DIR/install" >/dev/null <<'INSTALL'
set -eu
cg=$(sed -n 's|^0::/||p' /proc/self/cgroup)
[ -n "$cg" ] || exit 1
printf '%s\n' "$cg" > "$1"
exec "$2" -w 10 -I OUTPUT 1 -p tcp --syn -m cgroup --path "$cg" -j LOG --log-prefix "$3"
INSTALL
printf '[Service]\nExecStartPre=-/bin/sh %s/install %s/path %s %s\n' "$DIR" "$DIR" "$IPT" "$PREFIX" | sudo tee "$DROPIN" >/dev/null
sudo systemctl daemon-reload
OFFSET=$(sudo stat -c %s "$LOG")
START=$(date +%s)
sudo systemctl restart "$UNIT" || exit 1
CG=$(sudo cat "$DIR/path")
if [ -z "$CG" ] || ! rule -C; then
  echo "iptables cgroup LOG rule for $CG was not installed by the ExecStartPre drop-in" >&2
  sudo systemctl status "$UNIT" --no-pager >&2 || true
  exit 2
fi
READY=0
for _ in $(seq 1 72); do
  # no grep -q: an early exit would SIGPIPE tail and fail the pipeline under pipefail
  if sudo tail -c +$((OFFSET + 1)) "$LOG" | grep -F "Goal state initialization completed" >/dev/null; then READY=1; break; fi
  sleep 5
done
if [ "$READY" != 1 ]; then
  echo "guest agent did not finish goal state initialization within 6 minutes after restart" >&2
  sudo tail -c +$((OFFSET + 1)) "$LOG" >&2
  exit 3
fi
# let the agent run a few goal state / status reporting iterations
sleep 20
echo "=== egress ==="
sudo journalctl -k -o cat --since "@$START" | grep -F "$PREFIX" | grep -o 'DST=[0-9.]*' | sort | uniq -c || true
echo "=== waagent.log since restart ==="
sudo tail -c +$((OFFSET + 1)) "$LOG" | grep -E "Fetch failed|HTTP Failed|Default channel changed" || true
`

type waagentEgress struct {
	destinations map[string]int
	logExcerpt   string
}

func (e waagentEgress) hasDownloadFailure() bool {
	return strings.Contains(e.logExcerpt, "Default channel changed") || strings.Contains(e.logExcerpt, directDownloadFailure)
}

func (e waagentEgress) disallowed() []string {
	var out []string
	for ip, count := range e.destinations {
		if !waagentAllowedDestinations[ip] {
			out = append(out, fmt.Sprintf("%s (%d SYN)", ip, count))
		}
	}
	return out
}

func captureWaagentEgressAcrossRestart(ctx context.Context, s *Scenario) (waagentEgress, error) {
	res, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, waagentEgressCaptureScript, 0, "capture guest agent egress across restart")
	if err != nil {
		return waagentEgress{}, err
	}
	logging.Logf(ctx, "guest agent egress capture:\n%s", res.stdout)
	return parseWaagentEgress(res.stdout), nil
}

func parseWaagentEgress(stdout string) waagentEgress {
	egress := waagentEgress{destinations: map[string]int{}}
	section := ""
	var excerpt []string
	for _, line := range strings.Split(stdout, "\n") {
		switch strings.TrimSpace(line) {
		case "=== egress ===":
			section = "egress"
			continue
		case "=== waagent.log since restart ===":
			section = "log"
			continue
		}
		switch section {
		case "egress":
			if m := waagentEgressLineRe.FindStringSubmatch(line); m != nil {
				n, _ := strconv.Atoi(m[1])
				egress.destinations[m[2]] += n
			}
		case "log":
			if strings.TrimSpace(line) != "" {
				excerpt = append(excerpt, line)
			}
		}
	}
	egress.logExcerpt = strings.Join(excerpt, "\n")
	return egress
}

// ValidateWaagentUsesHostGAPluginOnly proves that, with PREFER_HOSTGAPLUGIN enabled, the guest agent
// never tries to reach storage (umsa*/md-*.blob...) directly:
//  1. the boot-time agent log has no direct-download failure and never had to fall back,
//  2. across an agent restart, every TCP connection attempt from the agent cgroup goes to
//     WireServer/HostGAPlugin (168.63.129.16) or IMDS only.
func ValidateWaagentUsesHostGAPluginOnly(ctx context.Context, s *Scenario) error {
	// The hook is baked into the VHD, so a lane that resolves the latest default-branch image may run
	// an image built before the hook existed. Drop this skip once default-branch images carry it.
	if laneResolvedDefaultBranchImage() {
		logging.Logf(ctx, "SKIPPING ValidateWaagentUsesHostGAPluginOnly: this lane selected a default-branch image (%s=%s), which may predate the prefer-hostgaplugin hook baked into the VHD; run against the PR's VHD build to exercise it",
			config.Config.SIGVersionTagName, config.Config.SIGVersionTagValue)
		return nil
	}
	hookCheck, err := execScriptOnVMForScenario(ctx, s, "test -f "+waagentPreferHostGAPluginHook)
	if err != nil {
		return fmt.Errorf("check for prefer-hostgaplugin hook: %w", err)
	}
	if hookCheck.exitCode != "0" {
		return fmt.Errorf("%s is missing; run against a VHD built from a commit that bakes the prefer-hostgaplugin hook", waagentPreferHostGAPluginHook)
	}

	var errs []error

	// A pre-provisioned clone need not have a new mutation log.
	errs = append(errs,
		ValidateFileExcludesContent(ctx, s, "/var/log/waagent.log", "Default channel changed to HostGAPlugin channel"),
		ValidateFileExcludesContent(ctx, s, "/var/log/waagent.log", directDownloadFailure),
	)

	egress, err := captureWaagentEgressAcrossRestart(ctx, s)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	if len(egress.destinations) == 0 {
		errs = append(errs, errors.New("expected to observe guest agent connections to 168.63.129.16 across the restart, saw none; the egress capture is not working"))
	}
	if bad := egress.disallowed(); len(bad) > 0 {
		errs = append(errs, fmt.Errorf("guest agent attempted direct connections outside WireServer/IMDS: %s\nwaagent.log:\n%s", strings.Join(bad, ", "), egress.logExcerpt))
	}
	if egress.hasDownloadFailure() {
		errs = append(errs, fmt.Errorf("guest agent fell back from a direct download after restart:\n%s", egress.logExcerpt))
	}
	return errors.Join(errs...)
}

// ValidateWaagentAttemptsDirectStorage is the negative control for ValidateWaagentUsesHostGAPluginOnly:
// without PREFER_HOSTGAPLUGIN, the same capture must observe the agent's blocked direct storage
// connection attempt, proving the capture can detect it.
func ValidateWaagentAttemptsDirectStorage(ctx context.Context, s *Scenario) error {
	egress, err := captureWaagentEgressAcrossRestart(ctx, s)
	if err != nil {
		return err
	}
	if len(egress.disallowed()) == 0 {
		return fmt.Errorf("expected the guest agent to attempt a direct (non-WireServer) connection without %s, observed destinations: %v\nwaagent.log:\n%s",
			preferHostGAPluginFeature, egress.destinations, egress.logExcerpt)
	}
	return nil
}
