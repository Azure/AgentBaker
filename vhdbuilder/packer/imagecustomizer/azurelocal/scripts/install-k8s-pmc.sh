#!/bin/bash
set -euo pipefail

: "${K8S_VERSIONS:?Specify the Kubernetes versions to cache}"
read -r -a versions <<< "${K8S_VERSIONS//,/ }"
if (( ${#versions[@]} == 0 )); then
    echo "No Kubernetes versions requested" >&2
    exit 1
fi
packages=(kubeadm kubelet kubectl)
root=/opt/kubernetes
mkdir -p "$root" /opt/bin
scratch=$(mktemp -d "$root/.rpm.XXXXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
rpm --dbpath "$scratch/keys" --import /etc/pki/rpm-gpg/MICROSOFT-RPM-GPG-KEY

for version in "${versions[@]}"; do
    version=${version#v}
    if [[ ! $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
        echo "Invalid Kubernetes version: $version" >&2
        exit 1
    fi
    dest="$root/$version/bin"
    mkdir -p "$dest"
    tdnf install -y --downloadonly --downloaddir "$scratch" \
        "kubeadm-$version" "kubelet-$version" "kubectl-$version"
    for pkg in "${packages[@]}"; do
        files=("$scratch/$pkg-$version-"*.rpm)
        if [[ ${#files[@]} != 1 || ! -f ${files[0]} ]]; then
            echo "Expected one $pkg RPM for $version" >&2
            exit 1
        fi
        if ! LC_ALL=C rpm --dbpath "$scratch/keys" -K "${files[0]}" | grep -F 'signatures OK'; then
            echo "RPM signature verification failed: ${files[0]}" >&2
            exit 1
        fi
        # Match AgentBaker's cacheVersionedKubernetesPackageBinary without sourcing CSE.
        rpm2cpio "${files[0]}" | cpio -i --to-stdout "./usr/bin/$pkg" "./usr/local/bin/$pkg" > "$dest/$pkg"
        chmod 0755 "$dest/$pkg"
    done
    "$dest/kubeadm" version -o short | grep -Fx "v$version"
    "$dest/kubelet" --version | grep -Fx "Kubernetes v$version"
    "$dest/kubectl" version --client -o json | python3 -c '
import json, sys
if json.load(sys.stdin)["clientVersion"]["gitVersion"] != sys.argv[1]:
    sys.exit("Unexpected kubectl version")
' "v$version"
    rm -f "$scratch"/*.rpm
done

# First boot switches all three binaries together by replacing one symlink.
for pkg in "${packages[@]}"; do
    ln -s "$root/current/bin/$pkg" "/opt/bin/$pkg"
done
printf '%s\n' 'osguard-v1' > "$root/layout"
