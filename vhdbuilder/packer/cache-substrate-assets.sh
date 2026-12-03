#!/bin/bash

installSubstrateAssets() {
    local entries=$1 manifest=$2 digest file key
    sha256sum --strict --check "$manifest" || return 1
    while read -r digest file; do
        # atelet v1.0.1 names the entry by hashing "sha256:<file digest>" without a newline.
        key=$(printf 'sha256:%s' "$digest" | sha256sum) || return 1
        install -D -m 0555 -- "$file" "$entries/${key%% *}/data" || return 1
    done < "$manifest"
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
    set -euo pipefail
    # The standard Ubuntu 24.04 Gen2 amd64 build used by the Substrate backing pool.
    [[ ${SKU_NAME:-} == 2404gen2containerd ]] || exit 0

    entries=$(realpath -m -- "${1:-/var/lib/ate/sandbox-asset-cache/entries}")
    # Keep the 974 MiB release archive off the image disk when the builder has a temp disk.
    if [[ -z ${TMPDIR:-} ]] && mountpoint -q /mnt; then
        export TMPDIR=/mnt
    fi
    workdir=$(mktemp -d)
    trap 'rm -rf -- "$workdir"' EXIT
    cd "$workdir"

    # The archive and the four amd64 assets are pinned to Substrate v1.0.1.
    # https://github.com/agent-substrate/substrate/blob/v1.0.1/manifests/ate-install/sandboxconfig-microvm.yaml.tmpl
    archive=kata-static-4.3.1-amd64.tar.zst
    curl_flags=(--fail --location --silent --show-error --retry 3 --connect-timeout 30)
    curl "${curl_flags[@]}" --output "$archive" \
        "https://github.com/kata-containers/kata-containers/releases/download/4.3.1/$archive"
    printf '%s  %s\n' 1463a2b86845f4d3d8e87f2f764ec59856fc0fee3520967a79ade32762be2e97 "$archive" | sha256sum --strict --check

    virtiofsd=./opt/kata/libexec/virtiofsd
    kernel=./opt/kata/share/kata-containers/vmlinux-6.18.56-208
    rootfs=./opt/kata/share/kata-containers/kata-ubuntu-resolute.image
    tar --zstd --no-same-owner -xf "$archive" "$virtiofsd" "$kernel" "$rootfs"
    rm -- "$archive"
    curl "${curl_flags[@]}" --output cloud-hypervisor \
        https://github.com/cloud-hypervisor/cloud-hypervisor/releases/download/v53.0/cloud-hypervisor-static

    cat > assets.sha256 <<EOF
448af3d4e59b22c2987f7df94c213ad40fb53a10d437e42b5ee6c4fce7c29ecc  cloud-hypervisor
15b2e72a78cc08a9bd8a6943e89fb69c88cb3cbeb63069efceade835342ac7d4  $virtiofsd
f87d8359035cb7557b16a319e6431ea09b183e62268aef436bf8dc6530d786b6  $kernel
6770db2cca5710593f27c9ac5e1d9d7aab836422695a5e5c4807496a92a0f24d  $rootfs
EOF
    installSubstrateAssets "$entries" assets.sha256
fi
