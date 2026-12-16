#!/bin/bash
# POC: stage MULTIPLE k8s versions into the Azure Local edge node image.
#
#   kubeadm / kubelet / kubectl (+ runtime deps: cni-plugins / containerd /
#   cri-tools) are DOWNLOADED (not installed) from PMC prod/cloud-native into
#   /etc/k8s/<ver>/bin on the roomy rootfs. The node installs the selected
#   version's local RPMs at bring-up.
#
# All three k8s binaries come from PMC (the same source the Aks-Arc-Assembly
# AzureLocal VHD build uses). We intentionally do NOT pull the kubelet-sysext
# image via oras: the build agent routes outbound through a proxy that tdnf
# honours but a direct `oras ... mcr.microsoft.com` call does not, so the tag
# lookup fails. PMC already ships kubelet for every target version.
set -euo pipefail

: "${K8S_VERSIONS:?K8S_VERSIONS must be set (space- or comma-separated list)}"

# Normalize: accept commas or spaces, strip any leading 'v' (v1.35.8 -> 1.35.8).
read -r -a _raw <<< "${K8S_VERSIONS//,/ }"
versions=()
for v in "${_raw[@]}"; do
  [ -z "$v" ] && continue
  versions+=("${v#v}")
done
echo "[azurelocal] staging k8s versions: ${versions[*]}"

tdnf clean all

for version in "${versions[@]}"; do
  # kubeadm/kubelet/kubectl (+ all runtime deps: cni-plugins, containerd,
  # cri-tools) DOWNLOADED (not installed) from PMC cloud-native to rootfs.
  target_dir="/etc/k8s/${version}/bin"
  echo "[azurelocal] PMC: downloading kubeadm/kubelet/kubectl ${version} (+deps) -> ${target_dir}"
  mkdir -p "${target_dir}"
  for pkg in kubeadm kubelet kubectl; do
    tdnf -v install --downloadonly --alldeps --assumeyes \
        --downloaddir "${target_dir}" "${pkg}-${version}" || {
      echo "[azurelocal] ERROR: failed to download ${pkg}-${version} from PMC" >&2
      exit 1
    }
  done
  for pkg in kubeadm kubelet kubectl; do
    if ! compgen -G "$target_dir/$pkg-$version-*.rpm" >/dev/null; then
      echo "Missing $pkg $version in $target_dir" >&2
      exit 1
    fi
  done
  rpms=("$target_dir"/*.rpm)
  echo "[azurelocal] staged ${#rpms[@]} RPM(s) for ${version}"
  createrepo_c "$target_dir"
  # Enable only the requested version at bootstrap, never during staging.
  cat > "/etc/yum.repos.d/k8s-$version.repo" <<EOF
[k8s-$version]
name=Kubernetes $version
baseurl=file://$target_dir
enabled=0
gpgcheck=1
gpgkey=file:///etc/pki/rpm-gpg/MICROSOFT-RPM-GPG-KEY
EOF
  tdnf --disablerepo '*' --enablerepo "k8s-$version" makecache
done

echo "[azurelocal] staged ${#versions[@]} k8s version(s): ${versions[*]}"
