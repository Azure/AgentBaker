# aks-node-service (POC)

Minimal proof of concept for the
[AKS Node Service manager design](https://msazure.visualstudio.com/CloudNativeCompute/_wiki/wikis/CloudNativeCompute.wiki/1243296),
using node-problem-detector (NPD) as the reference component. **Not wired into VHD build or CSE; test only.**

## What it does

One CLI, one registered component (`node-problem-detector`), one transaction:

```
validate -> record pending -> activate -> health check -> commit
                                            \-> fail: restore previous revision, re-check health, report
```

| Capability | POC behavior |
|---|---|
| Registration | Hard-coded in `component.go`. Desired state can only pick a revision and config; unit, paths and commands are platform-owned. |
| Ownership | Acts only on AgentBaker-owned NPD (`/etc/node-problem-detector.d/skip_vhd_npd` present). Otherwise `apply`/`rollback` refuse and `recover` is a no-op, so extension-managed NPD is never touched. |
| Config validation | Manages `/etc/node-problem-detector.d/public-settings.json`. Must be one JSON object; the only allowed key is `npd-validate-in-prod` (boolean). |
| Activation | Writes config atomically, runs `systemctl reset-failed` (so back-to-back candidate/restore restarts cannot hit systemd's start rate limit), then restarts `node-problem-detector.service`. Packages and binaries are never changed. |
| Health | Unit active **and** `GET http://127.0.0.1:20256/healthz` returns `ok`, within `-health-timeout` (default 90s). |
| Recovery | Failed activation/health restores the previous revision. `rollback` re-applies the previous committed revision; the VHD baseline "file absent" is restored by deleting the file. |
| Crash safety | Pending transaction is persisted before activation; `recover` (boot unit) or the next `apply` restores the `from` revision. |
| State | `/var/lib/aks-node-service/node-problem-detector/state.json`: applied, previous, pending, last error, history. |

Out of scope: fleet/LPC delivery, rollout gating, container images, multi-component scheduling,
telemetry, VHD baking.

## Build and unit test

```bash
cd node-service
go test ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/aks-node-service .
```

## Try it on an AKS node

Requires a node with AgentBaker-owned NPD (`skip_vhd_npd` marker and the
`node-problem-detector-aks-config` package). Use a test cluster.

```bash
# Copy files to the node (e.g. via kubectl debug node/... and kubectl cp to /host/tmp/nsm), then on the node as root:
install -m 0755 /tmp/nsm/aks-node-service /opt/bin/aks-node-service
install -m 0644 /tmp/nsm/aks-node-service-recover.service /etc/systemd/system/
systemctl daemon-reload && systemctl enable aks-node-service-recover.service

NS=/opt/bin/aks-node-service
MON=custom-rx-buffer-errors-monitor.json
npd_cmdline() { tr '\0' ' ' < /proc/$(systemctl show -p MainPID --value node-problem-detector)/cmdline; }

npd_cmdline | grep -c $MON                          # 1: monitor loaded on baseline
$NS apply -f /tmp/nsm/01-disable-validate-in-prod.json
npd_cmdline | grep -c $MON                          # 0: toggle removed the monitor
$NS apply -f /tmp/nsm/02-rejected-unknown-toggle.json   # rejected, NPD not restarted
$NS status
$NS rollback                                       # back to baseline: file removed, monitor loaded
```

Cleanup: `systemctl disable aks-node-service-recover.service`, remove
`/var/lib/aks-node-service`, `/opt/bin/aks-node-service`, the unit and
`public-settings.json` (if it was absent before), then restart NPD. Reimaging also restores the baseline.

## E2E

`NodeServiceNPD/Ubuntu2404` builds this module, uploads it at test time (no VHD change) and runs
[`e2e/scenario/validate_node_service.sh`](../e2e/scenario/validate_node_service.sh) against the baked
`node-problem-detector.service`. A test-only systemd drop-in makes NPD fail to start when
`npd-validate-in-prod` is `true`, giving a valid-but-unhealthy candidate:

1. `false` commits and NPD restarts without the rx-buffer monitor;
2. an unknown key is rejected without restarting NPD;
3. `true` fails health and is rolled back automatically;
4. the manager is `kill -9`'d mid-activation and `recover` restores the last good revision;
5. `rollback` restores the VHD baseline (file absent, monitor loaded again).

The script restores the original file, removes the drop-in and its state on exit. Run it with:

```bash
cd e2e && ./e2e-local.sh NodeServiceNPD/Ubuntu2404
```

## Known POC limitations

- Health is healthz only; it does not check node-condition heartbeats like `npd-update.sh` does.
- Host mode only; the NPD binary/config packages stay owned by `npd-update.sh` live patching.
- Health is a single successful probe; there is no post-commit observation window.
- The baseline is snapshotted on first use.
