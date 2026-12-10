#!/bin/bash
# Runs node-exporter as a containerd task owned by this systemd unit.
# IMAGE comes from /etc/aks-node-service/node-exporter/container.env (written by
# aks-node-service); NODE_EXPORTER_EXTRA_ARGS from /etc/default/node-exporter.
set -euo pipefail

NS=aks-node-service
ID=node-exporter
: "${IMAGE:?IMAGE must be set in /etc/aks-node-service/node-exporter/container.env}"

if [ "$(grep ^ID= /etc/os-release | cut -c 4-)" = "flatcar" ]; then
    NODE_IP=$(ip -o -4 addr show dev eth0 | awk '{print $4}' | cut -d '/' -f 1)
else
    NODE_IP=$(hostname -I | awk '{print $1}')
fi

# Clean up a task left behind by a crash so the container ID can be reused.
ctr -n "$NS" tasks kill -s SIGKILL "$ID" >/dev/null 2>&1 || true
ctr -n "$NS" containers delete "$ID" >/dev/null 2>&1 || true

read -ra EXTRA <<< "${NODE_EXPORTER_EXTRA_ARGS:-}"

# Read-only host views so the exporter reports host metrics, not container metrics.
exec ctr -n "$NS" run --rm --net-host \
    --mount type=bind,src=/proc,dst=/host/proc,options=rbind:ro \
    --mount type=bind,src=/sys,dst=/host/sys,options=rbind:ro \
    --mount type=bind,src=/,dst=/host/root,options=rbind:ro:rslave \
    "$IMAGE" "$ID" \
    /bin/node_exporter \
    --path.procfs=/host/proc \
    --path.sysfs=/host/sys \
    --path.rootfs=/host/root \
    --web.listen-address="${NODE_IP}:19100" \
    --no-collector.wifi \
    --no-collector.hwmon \
    --collector.cpu.info \
    --collector.filesystem.mount-points-exclude="^/(dev|proc|sys|run/containerd/.+|var/lib/docker/.+|var/lib/kubelet/.+)($|/)" \
    --collector.netclass.ignored-devices="^(azv.*|veth.*|[a-f0-9]{15})$" \
    --collector.netdev.device-exclude="^(azv.*|veth.*|[a-f0-9]{15})$" \
    "${EXTRA[@]}"
