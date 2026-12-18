#!/bin/bash
# This script handles Inspektor Gadget package installation during VHD build.
# Baseline files (helper scripts, systemd service) are copied by packer_source.sh.

set -euo pipefail

IG_SERVICE_NAME="ig-import-gadgets.service"
IG_SKIP_FILE="/etc/ig.d/skip_vhd_ig"

# ig-gadgets is built independently from ig (separate Dalec specs).
# The gadgets are eBPF programs for ig, agnostic to OS version.
# Debs are only published to the 20.04 repo on PMC; the 20.04 deb is compatible
# with 22.04 and 24.04. Maintainers: ebpf-tools within Azure org on GitHub.
#
# ig and ig-gadgets must share the same upstream IG version (X.Y.Z), but their
# distro/package revisions can differ. The PMC feeds typically publish multiple
# ig revisions per OS while ig-gadgets is published once per upstream release.
# Example: ig 0.51.0-4.azl3 is compatible with ig-gadgets 0.51.0-1.azl3.
# Since ig-gadgets has a different publishing pattern, keep it out of
# components.json and let Renovate track the upstream version in the PMC feeds.
# renovate: datasource=custom.deb2004 depName=ig-gadgets versioning=deb
IG_GADGETS_DEB_VERSION="0.57.0"
# renovate: datasource=rpm depName=ig-gadgets registryUrl=https://packages.microsoft.com/azurelinux/3.0/prod/cloud-native/x86_64/repodata
IG_GADGETS_RPM_VERSION="0.57.0"

ig_detect_arch() {
    CPU_ARCH=$(getCPUArch)
    case "${CPU_ARCH}" in
        amd64)
            IG_DEB_ARCH="amd64"
            IG_RPM_ARCH="x86_64"
            ;;
        arm64)
            IG_DEB_ARCH="arm64"
            IG_RPM_ARCH="aarch64"
            ;;
        *)
            echo "[ig] Unsupported CPU architecture: ${CPU_ARCH}"
            return 1
            ;;
    esac
}

ig_extract_upstream_version() {
    local version="${1:-}"

    if [[ "${version}" =~ ^([0-9]+\.[0-9]+\.[0-9]+) ]]; then
        echo "${BASH_REMATCH[1]}"
        return 0
    fi

    echo "[ig] Could not parse upstream version from '${version}'" >&2
    return 1
}

ig_validate_version_compatibility() {
    local ig_gadgets_version ig_upstream ig_gadgets_upstream

    if [[ "${OS}" == "${AZURELINUX_OS_NAME}" ]]; then
        ig_gadgets_version="${IG_GADGETS_RPM_VERSION}"
    else
        ig_gadgets_version="${IG_GADGETS_DEB_VERSION}"
    fi

    ig_upstream=$(ig_extract_upstream_version "${IG_VERSION}") || return 1
    ig_gadgets_upstream=$(ig_extract_upstream_version "${ig_gadgets_version}") || return 1

    if [[ "${ig_upstream}" != "${ig_gadgets_upstream}" ]]; then
        echo "[ig] ig (${IG_VERSION}) and ig-gadgets (${ig_gadgets_version}) must share upstream version, found ${ig_upstream} vs ${ig_gadgets_upstream}" >&2
        return 1
    fi
}

ig_download_file() {
    local url="$1"
    local dest="$2"

    if [[ -f "${dest}" ]]; then
        return 0
    fi

    echo "[ig] Downloading ${url}"
    mkdir -p "$(dirname "${dest}")"
    if ! retrycmd_curl_file 10 5 60 "${dest}" "${url}"; then
        echo "[ig] Failed to download ${url}"
        return 1
    fi
}

ig_enable_service_unit() {
    local unit_path="/usr/lib/systemd/system/${IG_SERVICE_NAME}"

    if [[ ! -f "${unit_path}" ]]; then
        echo "[ig] ${IG_SERVICE_NAME} not present; skipping enablement"
        return 0
    fi

    if ! systemctl daemon-reload; then
        echo "[ig] systemctl daemon-reload failed"
        return 1
    fi

    if ! systemctl enable "${IG_SERVICE_NAME}"; then
        echo "[ig] Failed to enable ${IG_SERVICE_NAME}"
        return 1
    fi

    return 0
}

ig_disable_service_unit() {
    local unit_path="/usr/lib/systemd/system/${IG_SERVICE_NAME}"

    if [[ ! -f "${unit_path}" ]]; then
        echo "[ig] ${IG_SERVICE_NAME} not present; skipping disablement"
        return 0
    fi

    if ! systemctl daemon-reload; then
        echo "[ig] systemctl daemon-reload failed"
        return 1
    fi

    if ! systemctl disable --now "${IG_SERVICE_NAME}"; then
        echo "[ig] Failed to disable ${IG_SERVICE_NAME}"
        return 1
    fi

    return 0
}

ig_import_gadgets() {
    if [[ ! -x /usr/share/inspektor-gadget/import_gadgets.sh ]]; then
        echo "[ig] import_gadgets.sh not found"
        return 1
    fi

    echo "[ig] Running gadget import"
    if ! /usr/share/inspektor-gadget/import_gadgets.sh; then
        echo "[ig] Gadget import script failed"
        return 1
    fi
}

ig_install_deb_stack() {
    # ig deb was already downloaded via downloadPkgFromVersion to IG_BUILD_ROOT
    local version_regex="${IG_VERSION//./\\.}"
    local ig_deb
    ig_deb=$(find "${IG_BUILD_ROOT}" -maxdepth 1 -type f -name "ig_*_${IG_DEB_ARCH}.deb" |
        grep -E "/ig_${version_regex}([^0-9]|$)" |
        sort -V |
        tail -n 1) || ig_deb=""
    if [[ -z "${ig_deb}" ]]; then
        echo "[ig] ig deb not found for upstream version ${IG_VERSION}"
        return 1
    fi

    # ig-gadgets: always from ubuntu 20.04 repo, version managed independently
    local ig_gadgets_repo="https://packages.microsoft.com/ubuntu/20.04/prod/pool/main/i/ig-gadgets"
    local ig_gadgets_index="${IG_BUILD_ROOT}/ig-gadgets-index.html"
    local ig_gadgets_full_version
    local ig_gadgets_deb
    local ig_gadgets_url

    retrycmd_curl_file 10 5 60 "${ig_gadgets_index}" "${ig_gadgets_repo}/" || return 1
    ig_gadgets_full_version=$(grep -oE "ig-gadgets_[^\"<]+_${IG_DEB_ARCH}\\.deb" "${ig_gadgets_index}" |
        sed -E "s/^ig-gadgets_(.*)_${IG_DEB_ARCH}\\.deb$/\\1/" |
        awk -v desired="${IG_GADGETS_DEB_VERSION}" '
            $0 == desired || index($0, desired "-") == 1 || index($0, desired "+") == 1
        ' |
        sort -V |
        tail -n 1) || ig_gadgets_full_version=""
    rm -f "${ig_gadgets_index}"
    if [[ -z "${ig_gadgets_full_version}" ]]; then
        echo "[ig] Failed to resolve ig-gadgets deb revision for ${IG_GADGETS_DEB_VERSION}"
        return 1
    fi

    logResolvedPackageVersion "ig-gadgets" "${IG_GADGETS_DEB_VERSION}" "${ig_gadgets_full_version}"
    ig_gadgets_deb="${IG_BUILD_ROOT}/ig-gadgets_${ig_gadgets_full_version}_${IG_DEB_ARCH}.deb"
    ig_gadgets_url="${ig_gadgets_repo}/ig-gadgets_${ig_gadgets_full_version}_${IG_DEB_ARCH}.deb"

    ig_download_file "${ig_gadgets_url}" "${ig_gadgets_deb}" || return 1

    if ! apt_get_install 30 1 600 "${ig_deb}" "${ig_gadgets_deb}"; then
        echo "[ig] Failed to install IG deb packages"
        return 1
    fi
}

ig_install_rpm_stack() {
    local download_dir="${IG_BUILD_ROOT}/downloads"
    mkdir -p "${download_dir}"

    local rpm_arch_dir="${IG_RPM_ARCH}"
    local rpm_repo="https://packages.microsoft.com/azurelinux/3.0/prod/cloud-native"

    local ig_full_version
    local ig_gadgets_full_version
    ig_full_version=$(getLatestRPMPackageVersion "ig" "${IG_VERSION}") || return 1
    ig_gadgets_full_version=$(getLatestRPMPackageVersion "ig-gadgets" "${IG_GADGETS_RPM_VERSION}") || return 1

    logResolvedPackageVersion "ig" "${IG_VERSION}" "${ig_full_version}"
    logResolvedPackageVersion "ig-gadgets" "${IG_GADGETS_RPM_VERSION}" "${ig_gadgets_full_version}"
    local ig_rpm="${download_dir}/ig-${ig_full_version}.${IG_RPM_ARCH}.rpm"
    local ig_url="${rpm_repo}/${rpm_arch_dir}/Packages/i/ig-${ig_full_version}.${IG_RPM_ARCH}.rpm"
    ig_download_file "${ig_url}" "${ig_rpm}" || return 1

    # ig-gadgets: version managed independently from ig
    local ig_gadgets_rpm="${download_dir}/ig-gadgets-${ig_gadgets_full_version}.${IG_RPM_ARCH}.rpm"
    local ig_gadgets_url="${rpm_repo}/${rpm_arch_dir}/Packages/i/ig-gadgets-${ig_gadgets_full_version}.${IG_RPM_ARCH}.rpm"
    ig_download_file "${ig_gadgets_url}" "${ig_gadgets_rpm}" || return 1

    if ! dnf_install 30 1 600 "${ig_rpm}" "${ig_gadgets_rpm}"; then
        echo "[ig] Failed to install IG rpm packages"
        return 1
    fi
}

ig_cleanup_build_artifacts() {
    if [[ -n "${IG_BUILD_ROOT:-}" && -d "${IG_BUILD_ROOT}" ]]; then
        rm -rf "${IG_BUILD_ROOT}"
    fi
}

ig_log_version() {
    if [[ -n "${VHD_LOGS_FILEPATH:-}" ]]; then
        echo "  - ig version ${IG_VERSION}" >> "${VHD_LOGS_FILEPATH}"
    fi
}

ig_prepare_diagnostics() {
    if [[ "${OS}" == "${AZURELINUX_KATA_OS_NAME:-AZURELINUXKATA}" || "${IS_KATA:-false}" == true ]]; then
        return 0
    fi
    local unit="/usr/lib/systemd/system/ig-diagnostics.service"
    local config="${IG_DIAGNOSTICS_CONFIG_DIR:-/etc/ig.d}"
    if [ -e "${IG_DIAGNOSTICS_PROVISION_COMPLETE_FILE:-/opt/azure/containers/provision.complete}" ]; then
        echo "[ig] Real-node provisioning sentinel must not be captured" >&2
        return 1
    fi
    if ! test -s "${unit}" ||
       ! test -s /usr/lib/systemd/system/ig-diagnostics-recovery.service ||
       ! test -s /usr/lib/systemd/system/ig-diagnostics-recovery.timer ||
       ! test -x /usr/share/inspektor-gadget/diagnostics.sh ||
       ! test -x /usr/share/inspektor-gadget/diagnostics-recovery.sh ||
       ! test -s /etc/ig.d/diagnostics.yaml; then
        echo "[ig] Required continuous diagnostics assets are missing" >&2
        return 1
    fi
    systemctl daemon-reload || return 1
    systemctl stop ig-diagnostics-recovery.timer || return 1
    systemctl stop ig-diagnostics-recovery.service || return 1
    systemctl disable --now ig-diagnostics.service || return 1
    # Enable without starting: the next boot must not depend on new CSE code.
    systemctl enable ig-diagnostics-recovery.timer || return 1
    printf '1\n' > "${config}/diagnostics-version" || return 1
    chmod 0644 "${config}/diagnostics-version"
}

installIG() {
    local version="$1"
    local download_dir="$2"

    if [[ -z "${version}" || "${version}" == "null" ]]; then
        echo "[ig] Invalid or empty Inspektor Gadget version"
        return 1
    fi

    IG_VERSION="${version}"
    ig_validate_version_compatibility || return 1

    IG_BUILD_ROOT="${download_dir}"
    if [[ -z "${IG_BUILD_ROOT}" || "${IG_BUILD_ROOT}" == "null" ]]; then
        echo "[ig] download_dir is required"
        return 1
    fi

    ig_detect_arch || return 1

    mkdir -p "${IG_BUILD_ROOT}"

    # For Mariner, OSGuard, Flatcar, and ACL, skip IG installation entirely during VHD build
    # install-ig.sh is only present for sourcing by install-dependencies.sh
    if [[ "${OS}" == "${MARINER_OS_NAME}" || ("${OS}" == "${AZURELINUX_OS_NAME}" && "${OS_VARIANT}" == "${AZURELINUX_OSGUARD_OS_VARIANT}") || "${OS}" == "${FLATCAR_OS_NAME}" ]] || isACL "${OS}" "${OS_VARIANT}"; then
        echo "[ig] Skipping IG installation for ${OS} ${OS_VARIANT:-default} - no files will be staged in VHD"
        ig_cleanup_build_artifacts
        return 0
    fi

    if [[ "${OS}" == "${AZURELINUX_OS_NAME}" ]]; then
        echo "[ig] Installing IG via RPM"
        if ! ig_install_rpm_stack; then
            ig_cleanup_build_artifacts
            return 1
        fi
    else
        echo "[ig] Installing IG via DEB"
        if ! ig_install_deb_stack; then
            ig_cleanup_build_artifacts
            return 1
        fi
    fi

    # disable the systemd service (baseline files copied by packer_source.sh)
    ig_disable_service_unit || echo "[ig] Failed to disable ${IG_SERVICE_NAME}"
    ig_import_gadgets || echo "[ig] Gadget import failed during build"

    # Create skip sentinel file to indicate IG was installed from VHD
    mkdir -p /etc/ig.d
    touch "${IG_SKIP_FILE}"
    chmod 644 "${IG_SKIP_FILE}"
    ig_prepare_diagnostics || return 1

    ig_log_version
    ig_cleanup_build_artifacts
}
