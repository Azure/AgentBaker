#!/usr/bin/env bash
# Entry points select a component in a subshell so components stay isolated.
# shellcheck disable=SC2030,SC2031

# NPD handlers for the RP npdConfig and npdBinary contracts on Ubuntu and Azure Linux 3.
# npdConfig owns node-problem-detector-aks-config, npdBinary owns node-problem-detector-kubernetes; each has its
# own transaction marker, rollback package and status, and never touches the other's package.
# The generic updaters own goal/checkpoint/status. The transaction is shared; only package primitives differ by OS
# and only the hooks set by npd_select_component differ by component.
: "${NPD_OS_RELEASE_FILE:=/etc/os-release}"
: "${NPD_SKIP_FILE:=/etc/node-problem-detector.d/skip_vhd_npd}"
: "${NPD_PACKAGE_CACHE:=/opt/node-problem-detector/downloads}"
: "${NPD_UPDATE_DIR:=/var/lib/aks/npd-update}"
: "${NPD_TDNF_CONFIG:=/etc/tdnf/tdnf.conf}"
: "${NPD_TDNF_LOCK_FILE:=/etc/tdnf/locks.d/node-problem-detector.conf}"
: "${NPD_CONFIG_DIR:=/etc/node-problem-detector.d}"
: "${NPD_UNIT_FILE:=/etc/systemd/system/node-problem-detector.service}"
: "${NPD_REPORT_ATTEMPTS:=24}"

# ----------------------------------------------------------------------------
# Component selection
# ----------------------------------------------------------------------------

# Set by npd_select_component. Empty by default so nothing acts on a package unselected.
NPD_COMPONENT=""
NPD_PACKAGE=""
NPD_PENDING_FILE=""
NPD_REQUIRED_PACKAGES=""
NPD_RELEASE_HOOK=""
NPD_VALIDATE_HOOK=""
NPD_POST_INSTALL_HOOK=""
NPD_ACTIVATION_CHECK=""

# Selects the component for this subshell: package, transaction marker and hooks. Does no work itself.
# Returns 1, never exits (this file is sourced into the updaters), on an unknown component or missing hook.
#   NPD_REQUIRED_PACKAGES  other packages that must be installed; the config package owns the unit and startup
#                          script, so the binary can't be restarted or rolled back without it
#   NPD_RELEASE_HOOK       <distro> <node release> -> release whose payload entry and repo this node follows
#   NPD_VALIDATE_HOOK      <extracted package dir> -> success when the content is usable
#   NPD_POST_INSTALL_HOOK  runs after every install, including rollback
#   NPD_ACTIVATION_CHECK   <node json> <baseline epoch> -> success when restarted NPD works beyond healthz
npd_select_component() {
    local hook
    NPD_COMPONENT="$1"
    case "${NPD_COMPONENT}" in
        npdConfig)
            NPD_PACKAGE=node-problem-detector-aks-config
            NPD_PENDING_FILE="${NPD_UPDATE_DIR}/pending"
            NPD_REQUIRED_PACKAGES=""
            NPD_RELEASE_HOOK=npd_config_release
            NPD_VALIDATE_HOOK=npd_validate_config_stage
            NPD_POST_INSTALL_HOOK=npd_post_install_config
            NPD_ACTIVATION_CHECK=:
            ;;
        npdBinary)
            NPD_PACKAGE=node-problem-detector-kubernetes
            NPD_PENDING_FILE="${NPD_UPDATE_DIR}/pending-binary"
            NPD_REQUIRED_PACKAGES=node-problem-detector-aks-config
            NPD_RELEASE_HOOK=npd_node_release
            NPD_VALIDATE_HOOK=npd_validate_binary_stage
            NPD_POST_INSTALL_HOOK=:
            NPD_ACTIVATION_CHECK=npd_check_reporting
            ;;
        *)
            echo "unsupported NPD component: ${NPD_COMPONENT:-<none>}" >&2
            NPD_COMPONENT=""
            return 1
            ;;
    esac
    for hook in "${NPD_RELEASE_HOOK}" "${NPD_VALIDATE_HOOK}" "${NPD_POST_INSTALL_HOOK}" "${NPD_ACTIVATION_CHECK}"; do
        if [ "${hook}" != : ] && ! declare -F "${hook}" >/dev/null; then
            echo "${NPD_COMPONENT}: missing hook ${hook}" >&2
            return 1
        fi
    done
}

knead_emit_npd_event() {
    if declare -F knead_emit_event >/dev/null; then
        knead_emit_event "AKS.LivePatching.${NPD_COMPONENT}.$1" "$2" "${3:-Informational}" || true
    fi
}

npd_fail() {
    echo "${NPD_COMPONENT} failed: $1"
    knead_emit_npd_event Failed "reason=$1" Error
    return 1
}

# ----------------------------------------------------------------------------
# Shared: platform, versions and payload
# ----------------------------------------------------------------------------

# Prints "<ubuntu|azurelinux> <VERSION_ID>" for OS families that can own baked NPD.
npd_platform() (
    # shellcheck disable=SC1090
    source "${NPD_OS_RELEASE_FILE}" || return 1
    case "${ID:-}" in
        ubuntu) ;;
        # Azure Container Linux reports ID=azurelinux but is not RPM-managed.
        azurelinux) [ "${VARIANT_ID:-}" != azurecontainerlinux ] || return 1 ;;
        *) return 1 ;;
    esac
    [ -n "${VERSION_ID:-}" ] || return 1
    printf '%s %s' "${ID}" "${VERSION_ID}"
)

npd_package_format() {
    case "$(npd_platform)" in
        ubuntu\ *) printf deb ;;
        azurelinux\ *) printf rpm ;;
        *) return 1 ;;
    esac
}

npd_installed_version() {
    local status
    case "$(npd_package_format)" in
        deb)
            status="$(dpkg-query -W -f='${db:Status-Status}' "${NPD_PACKAGE}" 2>/dev/null)" || return 1
            [ "${status}" = installed ] || return 1
            dpkg-query -W -f='${Version}' "${NPD_PACKAGE}"
            ;;
        rpm) rpm -q --qf '%{VERSION}-%{RELEASE}' "${NPD_PACKAGE}" 2>/dev/null ;;
        *) return 1 ;;
    esac
}

# Returns success when installed version $1 is at least desired version $2.
npd_version_ge() {
    local result
    case "$(npd_package_format)" in
        deb) dpkg --compare-versions "$1" ge "$2" ;;
        rpm)
            result="$(rpm --define "_npd_installed $1" --define "_npd_desired $2" \
                --eval '%{lua: print(rpm.vercmp(rpm.expand("%{_npd_installed}"), rpm.expand("%{_npd_desired}")))}')" || return 1
            [ "${result}" -ge 0 ] 2>/dev/null
            ;;
        *) return 1 ;;
    esac
}

# Release hook for components built per release: the node follows its own.
npd_node_release() {
    printf '%s' "$2"
}

# Prints the version selected for this node, or nothing when it is not targeted.
# Ubuntu: ubuntuPackageVersions["22.04"] = "1.0.0-ubuntu22.04u1".
# Azure Linux: azureLinuxPackageVersions["3.0"] = "1.0.0-1.azl3".
npd_desired_version() {
    local payload="$1" distro="$2" release="$3" key pattern version
    case "${distro}" in
        ubuntu)
            key=ubuntuPackageVersions
            pattern='^[0-9]+\.[0-9]+\.[0-9]+-ubuntu[0-9]{2}\.[0-9]{2}u[1-9][0-9]*\z'
            ;;
        azurelinux)
            key=azureLinuxPackageVersions
            pattern='^[0-9]+\.[0-9]+\.[0-9]+-[1-9][0-9]*\.azl[0-9]+\z'
            ;;
        *) return 1 ;;
    esac
    # Validate the JSON string before Bash command substitution can drop trailing newlines.
    version="$(printf '%s' "${payload}" | jq -er --arg key "${key}" --arg release "${release}" --arg pattern "${pattern}" '
        if type != "object" then error("invalid NPD config")
        elif .[$key] == null then ""
        elif (.[$key] | type) != "object" then error("invalid version map")
        elif .[$key][$release] == null then ""
        elif (.[$key][$release] | type) != "string" then error("invalid version")
        elif (.[$key][$release] | test($pattern) | not) then error("invalid version")
        else .[$key][$release] end')" || return 1
    if [ -n "${version}" ]; then
        [ "${#version}" -le 128 ] || return 1
        # The package release must match the node release that selected it.
        case "${distro}" in
            ubuntu)
                [[ "${version}" =~ -ubuntu([0-9]{2}\.[0-9]{2})u[1-9][0-9]*$ ]] || return 1
                [ "${BASH_REMATCH[1]}" = "${release}" ] || return 1
                ;;
            azurelinux)
                [[ "${version}" =~ \.azl([0-9]+)$ ]] || return 1
                [ "${BASH_REMATCH[1]}.0" = "${release}" ] || return 1
                ;;
        esac
    fi
    printf '%s' "${version}"
}

# ----------------------------------------------------------------------------
# Shared: package primitives
# ----------------------------------------------------------------------------

npd_package_fields() {
    case "$(npd_package_format)" in
        deb) printf '%s\t%s\t%s' "$(dpkg-deb -f "$1" Package)" "$(dpkg-deb -f "$1" Version)" "$(dpkg-deb -f "$1" Architecture)" ;;
        rpm) rpm -qp --qf '%{NAME}\t%{VERSION}-%{RELEASE}\t%{ARCH}' "$1" 2>/dev/null ;;
        *) return 1 ;;
    esac
}

npd_native_arch() {
    case "$(npd_package_format)" in
        deb) dpkg --print-architecture ;;
        rpm) uname -m ;;
        *) return 1 ;;
    esac
}

npd_find_cached_package() {
    local version="$1" format arch package
    format="$(npd_package_format)" || return 1
    arch="$(npd_native_arch)" || return 1
    for package in "${NPD_PACKAGE_CACHE}"/*."${format}"; do
        [ -f "${package}" ] || continue
        if [ "$(npd_package_fields "${package}")" = "$(printf '%s\t%s\t%s' "${NPD_PACKAGE}" "${version}" "${arch}")" ]; then
            printf '%s' "${package}"
            return 0
        fi
    done
    return 1
}

# Prints the first required package that isn't installed; fails when all are.
npd_missing_required_package() (
    local required
    for required in ${NPD_REQUIRED_PACKAGES}; do
        NPD_PACKAGE="${required}"
        npd_installed_version >/dev/null || { printf '%s' "${required}"; return 0; }
    done
    return 1
)

# After a successful update only the installed version is a rollback target. Best effort: removes the selected
# component's other cached versions, matched on package fields so the other component's packages are untouched.
npd_remove_other_cached_packages() {
    local keep="$1" format arch package name version package_arch
    format="$(npd_package_format)" || return 1
    arch="$(npd_native_arch 2>/dev/null)" || return 1
    for package in "${NPD_PACKAGE_CACHE}"/*."${format}"; do
        [ -f "${package}" ] || continue
        IFS=$'\t' read -r name version package_arch <<< "$(npd_package_fields "${package}" 2>/dev/null)" || continue
        if [ "${name}" = "${NPD_PACKAGE}" ] && [ "${package_arch}" = "${arch}" ] && [ "${version}" != "${keep}" ]; then
            rm -f -- "${package}" || return 1
        fi
    done
}

# The tdnf lock holds NPD against security patching. tdnf reads locks.d next to its config, so downloads use a
# copy of the config without it. Installs go through rpm, which ignores tdnf locks.
npd_tdnf() {
    local config_dir="${NPD_UPDATE_DIR}/tdnf"
    mkdir -p "${config_dir}" || return 1
    cp "${NPD_TDNF_CONFIG}" "${config_dir}/tdnf.conf" || return 1
    tdnf -c "${config_dir}/tdnf.conf" "$@"
}

# Prints a private apt config reading only the Microsoft repo of the release this component follows, or nothing
# when that's the node's own release. System apt state is untouched; signatures are still checked.
npd_apt_conf() {
    local platform node_release followed source source_release codename dir
    platform="$(npd_platform)" || return 1
    [ "${platform%% *}" = ubuntu ] || return 0
    node_release="${platform#* }"
    followed="$("${NPD_RELEASE_HOOK}" ubuntu "${node_release}")" || return 1
    [ "${followed}" != "${node_release}" ] || return 0
    # The config source mapping is the only cross-release mapping and carries the repo codename.
    source="$(npd_ubuntu_config_source "${node_release}")"
    read -r source_release codename <<< "${source}"
    if [ "${source_release}" != "${followed}" ] || [ -z "${codename}" ]; then
        echo "${NPD_COMPONENT}: no repository for ${followed} on ${node_release}" >&2
        return 1
    fi
    dir="${NPD_UPDATE_DIR}/apt"
    mkdir -p "${dir}/lists/partial" "${dir}/cache/archives/partial" || return 1
    printf 'deb [arch=amd64,arm64] https://packages.microsoft.com/ubuntu/%s/prod %s main\n' \
        "${followed}" "${codename}" > "${dir}/sources.list" || return 1
    printf 'Dir::Etc::SourceList "%s/sources.list";\nDir::Etc::SourceParts "-";\nDir::State::Lists "%s/lists";\nDir::Cache "%s/cache";\n' \
        "${dir}" "${dir}" "${dir}" > "${dir}/apt.conf" || return 1
    printf '%s' "${dir}/apt.conf"
}

# apt-get for metadata and downloads, through the private config when following another release.
npd_apt_get() {
    local conf
    conf="$(npd_apt_conf)" || return 1
    if [ -n "${conf}" ]; then
        APT_CONFIG="${conf}" apt-get "$@"
    else
        apt-get "$@"
    fi
}

npd_refresh_metadata() {
    case "$(npd_package_format)" in
        deb)
            npd_apt_get -o Acquire::Retries=3 -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 \
                -o APT::Update::Error-Mode=any update
            ;;
        rpm) npd_tdnf makecache --refresh ;;
        *) return 1 ;;
    esac
}

npd_download_package() {
    local version="$1"
    case "$(npd_package_format)" in
        deb)
            (cd "${NPD_PACKAGE_CACHE}" && npd_apt_get -o Acquire::Retries=3 \
                -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 \
                download "${NPD_PACKAGE}=${version}")
            ;;
        rpm)
            npd_tdnf install -y --downloadonly --downloaddir "${NPD_PACKAGE_CACHE}" \
                "${NPD_PACKAGE}-${version}"
            ;;
        *) return 1 ;;
    esac
}

npd_extract_package() {
    case "$(npd_package_format)" in
        deb) dpkg-deb -x "$1" "$2" ;;
        rpm) rpm2archive - < "$1" | tar -xzf - -C "$2" ;;
        *) return 1 ;;
    esac
}

# Extracts the package to a scratch dir for the component's validate hook.
npd_validate_package() {
    local package="$1" stage result=0
    stage="$(mktemp -d "${NPD_UPDATE_DIR}/validate.XXXXXX")" || return 1
    if npd_extract_package "${package}" "${stage}"; then
        "${NPD_VALIDATE_HOOK}" "${stage}" || result=1
    else
        result=1
    fi
    rm -rf "${stage}"
    return "${result}"
}

npd_hold_packages() {
    case "$(npd_package_format)" in
        # dpkg selections avoid apt's slow initialization (see holdWALinuxAgent).
        deb) printf '%s hold\n' "${NPD_PACKAGE}" | dpkg --set-selections ;;
        rpm)
            mkdir -p "$(dirname "${NPD_TDNF_LOCK_FILE}")" || return 1
            grep -qsx "${NPD_PACKAGE}" "${NPD_TDNF_LOCK_FILE}" ||
                printf '%s\n' "${NPD_PACKAGE}" >> "${NPD_TDNF_LOCK_FILE}"
            ;;
        *) return 1 ;;
    esac
}

npd_install_package() {
    local package="$1"
    # NPD packages are held; this transaction is allowed to change one, including restoring the old one.
    case "$(npd_package_format)" in
        deb)
            DEBIAN_FRONTEND=noninteractive apt-get -y --no-remove --no-install-recommends \
                --allow-change-held-packages --allow-downgrades --reinstall \
                -o Acquire::Retries=3 -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 \
                -o DPkg::Lock::Timeout=120 -o Dpkg::Options::=--force-confnew \
                -o Dpkg::Options::=--force-confmiss install "${package}" || return 1
            ;;
        rpm)
            rpm -U --oldpackage --replacepkgs "${package}" || return 1
            npd_remove_stale_rpm_entries "${package}" || return 1
            ;;
        *) return 1 ;;
    esac
    npd_hold_packages || return 1
    "${NPD_POST_INSTALL_HOOK}"
}

# An interrupted rpm upgrade can leave both versions in the rpm db. The just-installed package owns the files, so
# only the stale db entries are removed.
npd_remove_stale_rpm_entries() {
    local keep entry
    keep="$(rpm -qp --qf '%{NAME}-%{VERSION}-%{RELEASE}.%{ARCH}' "$1" 2>/dev/null)" || return 1
    while IFS= read -r entry; do
        if [ -n "${entry}" ] && [ "${entry}" != "${keep}" ]; then
            rpm -e --justdb --nodeps --noscripts "${entry}" || return 1
        fi
    done < <(rpm -q --qf '%{NAME}-%{VERSION}-%{RELEASE}.%{ARCH}\n' "${NPD_PACKAGE}" 2>/dev/null)
}

# An interrupted dpkg run blocks all later apt transactions. Finish it with safe conffile defaults since unrelated
# packages may be pending; NPD is reinstalled with its own options afterwards.
npd_repair_package_state() {
    case "$(npd_package_format)" in
        deb)
            DEBIAN_FRONTEND=noninteractive timeout 300 dpkg --force-confdef --force-confold --configure -a
            ;;
        rpm) return 0 ;;
        *) return 1 ;;
    esac
}

# ----------------------------------------------------------------------------
# Shared: service control
# ----------------------------------------------------------------------------

# Stops NPD and prints the reporting baseline (epoch seconds). Heartbeats are second-granular, so the baseline is
# the first full second after the stop: older heartbeats are the old process's, the same or newer are the new one's.
npd_stop_for_reporting_baseline() {
    local stopped
    systemctl stop node-problem-detector.service || return 1
    stopped="$(date +%s)" || return 1
    while [ "$(date +%s)" -le "${stopped}" ]; do
        sleep 0.1
    done
    date +%s
}

npd_restart_and_check() {
    systemctl daemon-reload || return 1
    systemctl restart node-problem-detector.service || return 1
    local attempt
    for ((attempt=0; attempt<30; attempt++)); do
        if systemctl is-active --quiet node-problem-detector.service &&
           curl --noproxy '*' -fsS --max-time 2 http://127.0.0.1:20256/healthz >/dev/null; then
            return 0
        fi
        sleep 2
    done
    return 1
}

# ----------------------------------------------------------------------------
# Shared: transaction
# ----------------------------------------------------------------------------

# The pending file records the version to restore. Reinstalling its cached package repairs package state and files.
npd_recover_pending() {
    local old_version package
    [ -f "${NPD_PENDING_FILE}" ] || return 0
    old_version="$(cat "${NPD_PENDING_FILE}")" || return 1
    package="$(npd_find_cached_package "${old_version}")" || return 1
    # Roll back even if repair fails (e.g. a broken maintainer script); pending stays until install + health pass.
    npd_repair_package_state || echo "${NPD_COMPONENT}: package-manager repair failed; attempting rollback"
    npd_install_package "${package}" && npd_restart_and_check || return 1
    rm -f "${NPD_PENDING_FILE}"
}

# Never current while a transaction is pending, even if the package manager shows the new version.
npd_component_is_current() {
    local desired="$1" current="$2" platform distro release version installed
    [ ! -f "${NPD_PENDING_FILE}" ] || return 1
    [ -f "${NPD_SKIP_FILE}" ] || return 1
    platform="$(npd_platform)" || return 1
    read -r distro release <<< "${platform}"
    release="$("${NPD_RELEASE_HOOK}" "${distro}" "${release}")" || return 1
    version="$(npd_desired_version "${desired}" "${distro}" "${release}")" || return 1
    [ -n "${version}" ] || return 1
    [ "${version}" = "$(npd_desired_version "${current}" "${distro}" "${release}")" ] || return 1
    installed="$(npd_installed_version)" || return 1
    npd_version_ge "${installed}" "${version}"
}

# The shared transaction for the selected component.
npd_update_component() {
    # Ubuntu securityPatch shares this process and exports APT_CONFIG; keep its snapshot repos out of NPD.
    unset APT_CONFIG
    local payload="$1" node_json="${2:-}" platform distro release desired installed package since missing
    if [ ! -f "${NPD_SKIP_FILE}" ] || ! platform="$(npd_platform)"; then
        echo "${NPD_COMPONENT}: no action for an unsupported or extension-managed node"
        knead_emit_npd_event NoAction 'Node does not own baked NPD'
        return 0
    fi
    read -r distro release <<< "${platform}"
    # Require the baked package, unless a pending transaction left package state partial.
    if [ ! -f "${NPD_PENDING_FILE}" ] && ! npd_installed_version >/dev/null; then
        echo "${NPD_COMPONENT}: no AgentBaker ${NPD_PACKAGE} package; no action"
        return 0
    fi
    if missing="$(npd_missing_required_package)"; then
        echo "${NPD_COMPONENT}: required ${missing} package is not installed; no action"
        knead_emit_npd_event NoAction "Required ${missing} package is not installed"
        return 0
    fi
    mkdir -p "${NPD_UPDATE_DIR}" "${NPD_PACKAGE_CACHE}" || { npd_fail WorkDirectory; return 1; }
    npd_recover_pending || { npd_fail RecoveryFailed; return 1; }
    release="$("${NPD_RELEASE_HOOK}" "${distro}" "${release}")" || { npd_fail InvalidConfig; return 1; }
    desired="$(npd_desired_version "${payload}" "${distro}" "${release}")" || { npd_fail InvalidConfig; return 1; }
    if [ -z "${desired}" ]; then
        echo "${NPD_COMPONENT}: no package selected for ${distro} ${release}; no action"
        knead_emit_npd_event NoAction "No package selected for ${distro} ${release}"
        return 0
    fi
    installed="$(npd_installed_version)" || { npd_fail InstalledVersion; return 1; }
    if npd_version_ge "${installed}" "${desired}"; then
        echo "${NPD_COMPONENT}: installed ${installed} satisfies ${desired}; no action"
        knead_emit_npd_event NoAction "Installed ${installed} satisfies ${desired}"
        return 0
    fi
    # The old package is cached during baking or the previous successful update.
    npd_find_cached_package "${installed}" >/dev/null || { npd_fail RecoveryPackageMissing; return 1; }
    if ! package="$(npd_find_cached_package "${desired}")"; then
        if ! npd_refresh_metadata || ! npd_download_package "${desired}"; then
            npd_fail PackageDownload
            return 1
        fi
        package="$(npd_find_cached_package "${desired}")" || { npd_fail PackageIdentity; return 1; }
    fi
    npd_validate_package "${package}" || { npd_fail PackageValidation; return 1; }
    if ! printf '%s\n' "${installed}" > "${NPD_PENDING_FILE}.tmp" ||
       ! mv "${NPD_PENDING_FILE}.tmp" "${NPD_PENDING_FILE}"; then
        npd_fail TransactionState
        return 1
    fi
    # Stop the old process before the baseline so nothing it reports can pass the new package's activation check.
    if ! npd_install_package "${package}" ||
       ! since="$(npd_stop_for_reporting_baseline)" ||
       ! npd_restart_and_check ||
       ! "${NPD_ACTIVATION_CHECK}" "${node_json}" "${since}"; then
        npd_recover_pending || knead_emit_npd_event Failed 'reason=RecoveryFailed' Error
        npd_fail PackageActivation
        return 1
    fi
    rm -f "${NPD_PENDING_FILE}" || { npd_fail TransactionState; return 1; }
    npd_remove_other_cached_packages "${desired}" || echo "${NPD_COMPONENT}: failed to remove older cached packages"
    echo "${NPD_COMPONENT} updated successfully: ${desired}"
    knead_emit_npd_event Succeeded "Installed ${desired}"
}

# ----------------------------------------------------------------------------
# npdConfig hooks
# ----------------------------------------------------------------------------

# Config package content is identical across releases. Ubuntu releases without their own config build use another
# release's payload entry and repo. Prints "<release> <codename>" of the source, or nothing for their own build.
npd_ubuntu_config_source() {
    case "$1" in
        26.04) printf '24.04 noble' ;;
    esac
}

# Release hook: the release whose config payload entry and package this node follows.
npd_config_release() {
    local distro="$1" release="$2" source
    if [ "${distro}" = ubuntu ]; then
        source="$(npd_ubuntu_config_source "${release}")"
        [ -z "${source}" ] || release="${source%% *}"
    fi
    printf '%s' "${release}"
}

npd_validate_config_stage() {
    local stage="$1" file result=0
    test -x "${stage}/opt/bin/node-problem-detector-startup.sh" || result=1
    test -s "${stage}/etc/systemd/system/node-problem-detector.service" || result=1
    test -s "${stage}/etc/node-problem-detector.d/custom-plugin-monitor/custom-kubelet-monitor.json" || result=1
    while IFS= read -r -d '' file; do
        case "${file}" in
            *.json) jq -e 'type == "object"' "${file}" >/dev/null || result=1 ;;
            *.sh) bash -n "${file}" || result=1 ;;
        esac
    done < <(find "${stage}" -type f -print0)
    return "${result}"
}

# Package-manager backups of NPD config files and the unit.
npd_find_config_backups() {
    find "${NPD_CONFIG_DIR}" "$(dirname "${NPD_UNIT_FILE}")" -maxdepth 4 \
        \( -path "${NPD_CONFIG_DIR}/*" -o -path "${NPD_UNIT_FILE}.*" \) \
        \( "$@" \) -print0 2>/dev/null
}

# Post-install hook. NPD loads every monitor JSON in its dir, so leftover package configs must not survive an
# upgrade or rollback. Never delete unrelated files such as the marker.
npd_remove_obsolete_configs() {
    local conffiles path _checksum obsolete file
    case "$(npd_package_format)" in
        deb)
            # dpkg retains removed conffiles.
            conffiles="$(dpkg-query -W -f='${Conffiles}' "${NPD_PACKAGE}")" || return 1
            while read -r path _checksum obsolete; do
                if [ "${obsolete}" = obsolete ]; then
                    case "${path}" in
                        "${NPD_SKIP_FILE}") return 1 ;;
                        "${NPD_CONFIG_DIR}"/*) rm -f -- "${path}" || return 1 ;;
                    esac
                fi
            done <<< "${conffiles}"
            # --force-confnew keeps locally modified files as *.dpkg-old.
            while IFS= read -r -d '' file; do
                rm -f -- "${file}" || return 1
            done < <(npd_find_config_backups -name '*.dpkg-old' -o -name '*.dpkg-dist')
            ;;
        rpm)
            # rpm already drops unmodified files; match dpkg --force-confnew for modified %config(noreplace) files.
            while IFS= read -r -d '' file; do
                case "${file}" in
                    *.rpmnew) mv -f -- "${file}" "${file%.rpmnew}" || return 1 ;;
                    *.rpmsave) rm -f -- "${file}" || return 1 ;;
                esac
            done < <(npd_find_config_backups -name '*.rpmnew' -o -name '*.rpmsave')
            ;;
        *) return 1 ;;
    esac
}

# check_dns_issues.sh historically derives CoreDNS from kube-proxy iptables and
# can fall back to 10.0.0.10. On Cilium/no-kube-proxy clusters with a custom
# dnsServiceIp this points to the wrong destination. Patch the script in place
# to prefer kubelet --cluster-dns from /etc/default/kubelet and fall back to
# clusterDNS in /etc/default/kubeletconfig.json.
npd_patch_dns_issues_plugin() {
    local script="${NPD_CONFIG_DIR}/plugin/check_dns_issues.sh" tmp rc
    [ -f "${script}" ] || return 0
    grep -q 'AKS AgentBaker: prefer kubelet --cluster-dns' "${script}" && return 0

    tmp="$(mktemp "${NPD_UPDATE_DIR}/check_dns_issues.sh.XXXXXX")" || return 1
    awk '
        BEGIN { injected = 0 }
        {
            print
            if (!injected && $0 ~ /^[[:space:]]*(function[[:space:]]+)?get_coredns_ip[[:space:]]*\(\)[[:space:]]*\{[[:space:]]*$/) {
                print "    # AKS AgentBaker: prefer kubelet --cluster-dns over kube-proxy iptables."
                print "    local coredns_ip"
                print "    coredns_ip=$(grep -Eo -- \"--cluster-dns(=|[[:space:]]+)[^\\\"[:space:]]+\" /etc/default/kubelet 2>/dev/null \\"
                print "        | head -n1 \\"
                print "        | sed -E \"s/^--cluster-dns(=|[[:space:]]+)//\" \\"
                print "        | cut -d, -f1 || true)"
                print "    if [ -z \"${coredns_ip}\" ]; then"
                print "        coredns_ip=$(grep -Eo -- \"\\\"clusterDNS\\\"[[:space:]]*:[[:space:]]*\\[[^]]+\\]\" /etc/default/kubeletconfig.json 2>/dev/null \\"
                print "            | grep -Eo \"([0-9]{1,3}\\.){3}[0-9]{1,3}\" \\"
                print "            | head -n1 || true)"
                print "    fi"
                print "    if [ -n \"${coredns_ip}\" ]; then"
                print "        echo \"${coredns_ip}\""
                print "        return"
                print "    fi"
                injected = 1
            }
        }
        END { if (!injected) exit 3 }
    ' "${script}" > "${tmp}" || rc=$?

    if [ "${rc:-0}" -ne 0 ]; then
        rm -f "${tmp}"
        # If the script shape changed upstream and there is no compatible
        # get_coredns_ip function, keep NPD updates non-fatal but log clearly.
        if [ "${rc}" -eq 3 ]; then
            echo "${NPD_COMPONENT:-npdConfig}: warning: could not patch ${script}; no compatible get_coredns_ip function found" >&2
            knead_emit_npd_event Warning "No compatible get_coredns_ip function found in ${script}" Warning
            return 0
        fi
        return 1
    fi

    if [ -x "${script}" ]; then
        chmod +x "${tmp}" || return 1
    fi
    mv "${tmp}" "${script}" || return 1
}

npd_post_install_config() {
    npd_remove_obsolete_configs || return 1
    npd_patch_dns_issues_plugin
}

# ----------------------------------------------------------------------------
# npdBinary hooks
# ----------------------------------------------------------------------------

# The package must carry the NPD executables, and the new binary must run here before it replaces the old one.
npd_validate_binary_stage() {
    local stage="$1" executable version
    for executable in node-problem-detector npd-log-counter npd-health-checker; do
        test -x "${stage}/usr/bin/${executable}" || return 1
    done
    # Check the binary's own exit status (the updaters don't set pipefail); a hang fails after 30s.
    version="$(timeout 30 "${stage}/usr/bin/node-problem-detector" --version 2>&1)" || return 1
    [[ "${version}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+ ]]
}

# Activation check. NPD can be healthy on /healthz while every apiserver call fails (e.g. a TLS incompatibility
# with the node's OpenSSL), so require a fresh node condition heartbeat.
npd_check_reporting() {
    local node_json="$1" since="$2" node_name heartbeat attempt
    local kubectl_cmd="${KUBECTL:-/opt/bin/kubectl --kubeconfig /var/lib/kubelet/kubeconfig}"
    node_name="$(printf '%s' "${node_json}" | jq -r '.metadata.name // empty')" || return 1
    [ -n "${node_name}" ] || return 1
    for ((attempt=0; attempt<NPD_REPORT_ATTEMPTS; attempt++)); do
        # Bounded so a stalled apiserver connection still reaches rollback.
        # shellcheck disable=SC2086
        heartbeat="$(${kubectl_cmd} get node "${node_name}" -o json --request-timeout=10s 2>/dev/null | jq -r '
            [.status.conditions[]? | select(.type == "KernelDeadlock" or .type == "ReadonlyFilesystem")
             | .lastHeartbeatTime | fromdateiso8601] | max // 0' 2>/dev/null)" || heartbeat=0
        if [ "${heartbeat:-0}" -ge "${since}" ] 2>/dev/null; then
            return 0
        fi
        sleep 5
    done
    echo "${NPD_COMPONENT}: NPD did not report node conditions after the update" >&2
    return 1
}

# ----------------------------------------------------------------------------
# Entry points called by the generic updaters
# ----------------------------------------------------------------------------

npdConfigsIsCurrent() (
    npd_select_component npdConfig || return 1
    npd_component_is_current "$@"
)

npdBinaryIsCurrent() (
    npd_select_component npdBinary || return 1
    npd_component_is_current "$@"
)

updateNPDConfigs() (
    npd_select_component npdConfig || return 1
    npd_update_component "$@"
)

updateNPDBinary() (
    npd_select_component npdBinary || return 1
    npd_update_component "$@"
)
