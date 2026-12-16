#!/bin/bash
# POC: postCustomization for the Azure Local edge node-image variant.
#
# Runs inside the Azure Linux Core chroot. Do not run the AKS CSE installer.
set -euo pipefail

VHD_LOGS_FILEPATH=/opt/azure/vhd-install.complete

: "${IMG_SKU:?}" "${BOOTSTRAP_MODE:?}" "${AGENT_SET:?}" "${PUBLISH_TARGET:?}" "${K8S_VERSIONS:?}"

# --- POC scope guard: this config only implements the edge combination. -------
if [ "${BOOTSTRAP_MODE}" != "kubeadm-nocloud" ]; then
    echo "ERROR: azurelocal POC only supports BOOTSTRAP_MODE=kubeadm-nocloud (got '${BOOTSTRAP_MODE}')" >&2
    exit 1
fi
if [ "${AGENT_SET}" != "edge" ]; then
    echo "ERROR: azurelocal POC only supports AGENT_SET=edge (got '${AGENT_SET}')" >&2
    exit 1
fi

SCRIPT_DIR="$( cd "$( dirname "${BASH_SOURCE[0]}" )" &> /dev/null && pwd )"

mkdir -p /opt/azure
echo "Starting azurelocal edge build on $(date)" > "${VHD_LOGS_FILEPATH}"
echo "bootstrapMode=${BOOTSTRAP_MODE} agentSet=${AGENT_SET} publishTarget=${PUBLISH_TARGET}" >> "${VHD_LOGS_FILEPATH}"

tdnf install -y openssh-server containerd2-2.3.7-1.azl3 moby-runc createrepo_c \
    kubernetes-cri-tools conntrack-tools socat iptables-services
systemctl enable sshd containerd cloud-init-local cloud-init cloud-config cloud-final
K8S_VERSIONS="${K8S_VERSIONS}" bash "${SCRIPT_DIR}/install-k8s-pmc.sh"

echo "[azurelocal] Core POC only: Azure Local bootstrap, container cache and edge agents not included"

# Keep the edge bootstrap independent of AKS CSE.
for forbidden in \
    /etc/systemd/system/aks-node-controller.service \
    /etc/systemd/system/secure-tls-bootstrap.service \
    /opt/azure/containers/aks-node-controller \
    /opt/azure/containers/provision.sh; do
    if [ -e "${forbidden}" ]; then
        echo "ERROR: AKS CSE bootstrap artifact present in edge image: ${forbidden}" >&2
        exit 1
    fi
done

echo "azurelocal edge postinstall completed on $(date)" >> "${VHD_LOGS_FILEPATH}"
