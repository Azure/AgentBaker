#!/bin/bash
# POC: postCustomization for the Azure Local edge node-image variant.
#
# Runs inside the OSGuard chroot. Do not run the AKS CSE installer.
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

# Match the AKS OSGuard repart fix and /usr/local/bin system extension.
sed -i 's/Type=usr/Type=linux-generic/' /etc/repart.d/12-usr-a.conf
rm -f /etc/repart.d/{15-boot-b,16-usr-b,17-usr-hash-b}.conf
mkdir -p /etc/extensions/lg-redirect-sysext/usr/local /opt/bin
ln -s /opt/bin /etc/extensions/lg-redirect-sysext/usr/local/bin

for tool in containerd runc crictl conntrack socat; do
    command -v "$tool" || { echo "Missing OSGuard prerequisite: $tool" >&2; exit 1; }
done
python3 -c 'import yaml'
K8S_VERSIONS="${K8S_VERSIONS}" bash "${SCRIPT_DIR}/install-k8s-pmc.sh"

echo "[azurelocal] OSGuard POC: apply the private bootstrap overlay before provisioning"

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
