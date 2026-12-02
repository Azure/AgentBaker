#!/bin/bash

set -euo pipefail

# remove this if we are no longer using promiscuous bridge mode for containerd
# background: we get duplicated packets from pod to serviceIP if both are on the same node (one from the cbr0 bridge and one from the pod ip itself via kernel due to promiscuous mode being on)
# we should filter out the one from pod ip
# this is exactly what kubelet does for dockershim+kubenet
# https://github.com/kubernetes/kubernetes/pull/28717

if [ ! -f /etc/cni/net.d/10-containerd-net.conflist ]; then
    echo "cni config not up yet...exiting early"
    exit 1
fi

if ! bridgeName=$(jq -er '.plugins[] | select(.type == "bridge") | .bridge // empty' /etc/cni/net.d/10-containerd-net.conflist) || [ -z "${bridgeName}" ]; then
    echo "could not determine the CNI bridge...exiting early"
    exit 1
fi
promiscMode=$(jq -r '.plugins[] | select(.type == "bridge") | .promiscMode' /etc/cni/net.d/10-containerd-net.conflist)
if [ "${promiscMode}" != "true" ]; then
    echo "bridge ${bridgeName} not in promiscuous mode...exiting early"
    exit 0
fi

if [ ! -f "/sys/class/net/${bridgeName}/address" ]; then
    echo "bridge ${bridgeName} not up yet...exiting early"
    exit 1
fi


if ! bridgeIP=$(ip addr show "${bridgeName}" | grep -Eo "inet ([0-9]*\.){3}[0-9]*" | grep -Eo "([0-9]*\.){3}[0-9]*") || [ -z "${bridgeIP}" ]; then
    echo "bridge ${bridgeName} does not have an ipv4 address...exiting early"
    exit 1
fi

if ! podSubnetAddr=$(jq -er '
    .plugins[] | select(.type == "bridge") | .ipam |
    first((.ranges[]?[]?.subnet, .subnet) | strings |
        select(test("^([0-9]+\\.){3}[0-9]+/[0-9]+$")) |
        select(split("/") as $cidr |
            ($cidr[1] | tonumber) <= 32 and
            ($cidr[0] | split(".") | all(tonumber <= 255))))
    ' /etc/cni/net.d/10-containerd-net.conflist); then
    echo "could not determine this node's IPv4 pod ipam subnet range from 10-containerd-net.conflist...exiting early"
    exit 1
fi

bridgeMAC=$(cat "/sys/class/net/${bridgeName}/address")

expectedRules=$(printf '%s\n' \
    "-p IPv4 -s ${bridgeMAC} -o veth+ --ip-src ${bridgeIP} -j ACCEPT" \
    "-p IPv4 -s ${bridgeMAC} -o veth+ --ip-src ${podSubnetAddr} -j DROP")

echo "reconciling AKS-DEDUP-PROMISC ebtable chain"
if ! currentRules=$(ebtables -t filter -L AKS-DEDUP-PROMISC --Lmac2 2>/dev/null); then
    ebtables -t filter -N AKS-DEDUP-PROMISC
    currentRules=""
fi
# --Lx differs between nft and legacy; normalize their regular listing instead.
currentRules=$(printf '%s\n' "${currentRules}" | sed -e '/^Bridge /d' -e '/^[[:space:]]*$/d' -e 's/[[:space:]]*$//')
if [ "${currentRules}" != "${expectedRules}" ]; then
    ebtables -t filter -F AKS-DEDUP-PROMISC
    ebtables -t filter -A AKS-DEDUP-PROMISC -p IPv4 -s "${bridgeMAC}" -o veth+ --ip-src "${bridgeIP}" -j ACCEPT
    ebtables -t filter -A AKS-DEDUP-PROMISC -p IPv4 -s "${bridgeMAC}" -o veth+ --ip-src "${podSubnetAddr}" -j DROP
fi

outputRules=$(ebtables -t filter -L OUTPUT --Lmac2)
if ! printf '%s\n' "${outputRules}" | grep -E -- '^-j AKS-DEDUP-PROMISC[[:space:]]*$' > /dev/null; then
    ebtables -t filter -A OUTPUT -j AKS-DEDUP-PROMISC
fi

echo "outputting AKS-DEDUP-PROMISC rules:"
ebtables -t filter -L OUTPUT
ebtables -t filter -L AKS-DEDUP-PROMISC
exit 0
#EOF