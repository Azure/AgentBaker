# aks-node-service (POC)

Minimal proof of concept for the
[AKS Node Service manager design](https://msazure.visualstudio.com/CloudNativeCompute/_wiki/wikis/CloudNativeCompute.wiki/1243296),
using node-exporter as the reference component. **Not wired into VHD build or CSE; test only.**

## What it does

One CLI, one registered component (`node-exporter`), one transaction:

```
validate -> stage (pull image if any) -> record pending -> activate -> health check -> commit
                                                                         \-> fail: restore previous revision, re-check health, report
```

| Capability | POC behavior |
|---|---|
| Registration | Hard-coded in `component.go`. Desired state can only pick a revision, config values and an image; units, paths and commands are platform-owned. |
| Config validation | `/etc/default/node-exporter` keys are allow-listed; `NODE_EXPORTER_EXTRA_ARGS` accepts only `--collector.*` / `--no-collector.*` flags. |
| Host-service mode | Writes config atomically, runs `systemctl reset-failed` (so back-to-back candidate/restore restarts cannot hit systemd's start rate limit), restarts `node-exporter.service`. The host binary is never changed. |
| Container mode | Pulls a digest-pinned image into containerd namespace `aks-node-service` (outside kubelet's `k8s.io` GC), writes `IMAGE=` to `/etc/aks-node-service/node-exporter/container.env`, stops the host unit and restart watcher, starts `aks-node-service-node-exporter.service`. |
| Health | Unit active **and** `GET http://<node-ip>:19100/metrics` returns 200 with `node_` metrics, within `-health-timeout`. |
| Recovery | Failed activation/health restores the previous revision (config + execution mode + image). `rollback` re-applies the previous committed revision. |
| Crash safety | Pending transaction is persisted before activation; `recover` (or the next `apply`) restores the `from` revision. |
| State | `/var/lib/aks-node-service/node-exporter/state.json`: applied, previous, pending, last error, history. |

Out of scope: fleet/LPC delivery, rollout gating, signature verification, multi-component scheduling,
telemetry, disk budgets, VHD baking. Registries are allow-listed via a CLI flag only for testing.

## Build and unit test

```bash
cd node-service
go test ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/aks-node-service .
```

## Try it on an AKS node

Requires a Linux node image with AgentBaker-installed node-exporter
(`systemctl status node-exporter.service` works). Use a test cluster.

```bash
# 1. Get a root shell on a node
NODE=$(kubectl get nodes -o name | head -1)
kubectl debug "$NODE" -it --image=mcr.microsoft.com/cbl-mariner/busybox:2.0 -- sh
#    inside the debug pod, in a second terminal copy files in:
POD=$(kubectl get pods -o name | grep node-debugger | head -1)
kubectl exec "${POD#pod/}" -- mkdir -p /host/tmp/nsm
for f in bin/aks-node-service systemd/* examples/*; do kubectl cp "$f" "${POD#pod/}:/host/tmp/nsm/$(basename "$f")"; done

# 2. On the node (chroot /host), install
chroot /host
cd /tmp/nsm
install -m 0755 aks-node-service /opt/bin/aks-node-service
install -m 0755 node-exporter-container-start.sh /opt/bin/
install -m 0644 aks-node-service-node-exporter.service aks-node-service-recover.service /etc/systemd/system/
systemctl daemon-reload
systemctl enable aks-node-service-recover.service   # crash recovery at boot
cp -a /etc/default/node-exporter /tmp/nsm/node-exporter.orig 2>/dev/null || true   # for cleanup
```

### Scenarios

```bash
NS=/opt/bin/aks-node-service
IP=$(hostname -I | awk '{print $1}')

# Host config update -> applied, healthy
$NS apply -f 01-host-config.json
$NS status | head -20
curl -s "http://$IP:19100/metrics" | grep -c node_systemd_unit_state     # > 0

# Rejected before touching the node
$NS apply -f 03-rejected-config.json        # error: config rejected

# Bad config -> service fails to start -> automatic rollback (~health-timeout)
$NS apply -f 02-host-bad-health.json -health-timeout 30s
$NS status | grep -A3 lastError
cat /etc/default/node-exporter                # back to 01's config

# Migrate host service -> container (allow quay.io for the test)
$NS apply -f 04-container-v1.8.2.json -allowed-registries quay.io
systemctl is-active node-exporter.service aks-node-service-node-exporter.service   # inactive / active
ctr -n aks-node-service tasks ls
curl -s "http://$IP:19100/metrics" | grep node_exporter_build_info              # version 1.8.2

# Live image + config update A -> B
$NS apply -f 05-container-v1.9.1.json -allowed-registries quay.io
curl -s "http://$IP:19100/metrics" | grep node_exporter_build_info              # version 1.9.1

# Roll back to previous committed revision (1.8.2 container)
$NS rollback -allowed-registries quay.io

# Simulated crash mid-update: kill apply during activation, then recover
$NS apply -f 01-host-config.json & sleep 1; kill -9 $!
$NS status | grep -A2 pending
$NS recover && $NS status | grep -A3 '"applied"'
```

### Return the node to its original state

```bash
systemctl disable --now aks-node-service-node-exporter.service aks-node-service-recover.service
ctr -n aks-node-service images ls -q | xargs -r ctr -n aks-node-service images rm
if [ -f /tmp/nsm/node-exporter.orig ]; then cp -a /tmp/nsm/node-exporter.orig /etc/default/node-exporter; else rm -f /etc/default/node-exporter; fi
systemctl enable --now node-exporter.service node-exporter-restart.path
rm -rf /var/lib/aks-node-service /etc/aks-node-service /opt/bin/aks-node-service /opt/bin/node-exporter-container-start.sh \
  /etc/systemd/system/aks-node-service-*.service && systemctl daemon-reload
```

Reimaging the node also restores the VHD baseline.

## E2E

`NodeServiceNodeExporter/Ubuntu2404` builds this module, uploads it at test time (no VHD change)
and runs [`e2e/scenario/validate_node_service.sh`](../e2e/scenario/validate_node_service.sh) on a
real node against the baked `node-exporter.service`:

1. a valid update (`--collector.processes`) commits and the new metrics are served;
2. a disallowed setting is rejected without restarting the service;
3. an unknown collector fails health and is rolled back automatically;
4. the manager is `kill -9`'d mid-activation and `recover` restores the last good revision;
5. `rollback` restores the VHD baseline.

The script restores the original config and removes its state on exit. Run it with:

```bash
cd e2e && ./e2e-local.sh NodeServiceNodeExporter/Ubuntu2404
```

Container mode is not covered by e2e because it pulls a non-MCR image.

## Known POC limitations

- Container mode disables `node-exporter-restart.path`, so TLS certificate rotation restarts are not handled.
- Health is a single successful probe; there is no post-commit observation window.
- Running image digest is not re-verified after start; `ctr images pull` verifies the pulled content against the digest.
- The baseline snapshot happens on first use; on a node that already had a container revision applied by other means it would be wrong.
