#!/usr/bin/env shellspec

# Unit tests for select_localdns_corefile() function
# select_localdns_corefile() reads globals from the environment:
#   LOCALDNS_COREFILE_BASE         — base corefile (no hosts plugin)
#   LOCALDNS_COREFILE_WITH_HOSTS   — corefile with hosts plugin
#   SHOULD_ENABLE_HOSTS_PLUGIN       — whether hosts plugin is enabled
# Selection is purely based on the SHOULD_ENABLE_HOSTS_PLUGIN feature flag.
# The WITH_HOSTS corefile uses `reload 5s` so CoreDNS hot-reloads the hosts file
# when it gets populated — no polling/waiting is done in this function.

Describe 'select_localdns_corefile()'
    LOCALDNS_PATH="parts/linux/cloud-init/artifacts/localdns.sh"

    # Mock base64-encoded corefiles for testing
    COREFILE_WITH_HOSTS="aG9zdHMgL2V0Yy9sb2NhbGRucy9ob3N0cw=="  # "hosts /etc/localdns/hosts"
    COREFILE_NO_HOSTS="bm8gaG9zdHMgcGx1Z2lu"  # "no hosts plugin"

    setup() {
        # Source localdns.sh to get select_localdns_corefile function
        # We set __SOURCED__=1 to only source the functions, not run main execution
        # shellcheck disable=SC1090
        __SOURCED__=1 . "${LOCALDNS_PATH}"
        # Use a temp file for hosts file path so tests don't need root
        _TEST_HOSTS_FILE="$(mktemp)"
        export LOCALDNS_HOSTS_FILE="${_TEST_HOSTS_FILE}"
    }

    cleanup() {
        unset LOCALDNS_COREFILE_BASE
        unset LOCALDNS_COREFILE_WITH_HOSTS
        unset SHOULD_ENABLE_HOSTS_PLUGIN
        rm -f "${_TEST_HOSTS_FILE:-}" 2>/dev/null || true
        unset LOCALDNS_HOSTS_FILE
        unset _TEST_HOSTS_FILE
    }

    BeforeEach 'setup'
    AfterEach 'cleanup'

    Context 'when both corefile variants are available and hosts plugin is enabled'
        It 'returns WITH_HOSTS when hosts file exists'
            LOCALDNS_COREFILE_BASE="${COREFILE_NO_HOSTS}"
            LOCALDNS_COREFILE_WITH_HOSTS="${COREFILE_WITH_HOSTS}"
            SHOULD_ENABLE_HOSTS_PLUGIN="true"
            # _TEST_HOSTS_FILE already exists from setup (mktemp)

            When call select_localdns_corefile
            The output should equal "${COREFILE_WITH_HOSTS}"
            The status should be success
            The stderr should include "using corefile with hosts plugin"
            The stderr should include "reload will pick up hosts file when populated"
        End

        It 'falls back to BASE when hosts file is missing (enableAKSLocalDNSHostsSetup bailed early)'
            LOCALDNS_COREFILE_BASE="${COREFILE_NO_HOSTS}"
            LOCALDNS_COREFILE_WITH_HOSTS="${COREFILE_WITH_HOSTS}"
            SHOULD_ENABLE_HOSTS_PLUGIN="true"
            # Remove the hosts file to simulate enableAKSLocalDNSHostsSetup bailing early
            # (e.g. empty LOCALDNS_CRITICAL_FQDNS) without creating the hosts file
            rm -f "${_TEST_HOSTS_FILE}"

            When call select_localdns_corefile
            The output should equal "${COREFILE_NO_HOSTS}"
            The status should be success
            The stderr should include "falling back to BASE corefile"
        End
    End

    Context 'when both corefile variants are available and hosts plugin is disabled'
        It 'returns BASE when SHOULD_ENABLE_HOSTS_PLUGIN=false'
            LOCALDNS_COREFILE_BASE="${COREFILE_NO_HOSTS}"
            LOCALDNS_COREFILE_WITH_HOSTS="${COREFILE_WITH_HOSTS}"
            SHOULD_ENABLE_HOSTS_PLUGIN="false"

            When call select_localdns_corefile
            The output should equal "${COREFILE_NO_HOSTS}"
            The status should be success
            The stderr should include "Hosts plugin is not enabled"
        End

        It 'returns BASE when SHOULD_ENABLE_HOSTS_PLUGIN is empty'
            LOCALDNS_COREFILE_BASE="${COREFILE_NO_HOSTS}"
            LOCALDNS_COREFILE_WITH_HOSTS="${COREFILE_WITH_HOSTS}"
            SHOULD_ENABLE_HOSTS_PLUGIN=""

            When call select_localdns_corefile
            The output should equal "${COREFILE_NO_HOSTS}"
            The status should be success
            The stderr should include "Hosts plugin is not enabled"
        End

        It 'returns BASE when SHOULD_ENABLE_HOSTS_PLUGIN is any value other than "true"'
            LOCALDNS_COREFILE_BASE="${COREFILE_NO_HOSTS}"
            LOCALDNS_COREFILE_WITH_HOSTS="${COREFILE_WITH_HOSTS}"
            SHOULD_ENABLE_HOSTS_PLUGIN="yes"

            When call select_localdns_corefile
            The output should equal "${COREFILE_NO_HOSTS}"
            The status should be success
            The stderr should include "Hosts plugin is not enabled"
        End
    End

    Context 'when only BASE is available (no dynamic selection)'
        It 'returns BASE when WITH_HOSTS is not set'
            LOCALDNS_COREFILE_BASE="${COREFILE_NO_HOSTS}"
            unset LOCALDNS_COREFILE_WITH_HOSTS

            When call select_localdns_corefile
            The output should equal "${COREFILE_NO_HOSTS}"
            The status should be success
            The stderr should include "Using LOCALDNS_COREFILE_BASE (no dynamic selection)"
        End
    End

    Context 'when no corefile variants are available'
        It 'returns failure when neither variant is set'
            unset LOCALDNS_COREFILE_BASE
            unset LOCALDNS_COREFILE_WITH_HOSTS

            When call select_localdns_corefile
            The output should equal ""
            The status should be failure
            The stderr should include "No corefile variants available in environment"
        End
    End
End

Describe 'NVIDIA Fabric Manager startup timeout'
    It 'allows NVSwitch fabric initialization to finish before retrying the service'
        When run awk -F'"' '/logs_to_events "AKS\.CSE\.nvidia-fabricmanager"/ { print $4 }' parts/linux/cloud-init/artifacts/cse_main.sh
        The output should equal "systemctlEnableAndStart nvidia-fabricmanager 60"
        The status should be success
    End
End

Describe 'image pre-pull integration'
    Include "./parts/linux/cloud-init/artifacts/cse_helpers.sh"

    setup() {
        unset ENABLE_NETWORKING_IMAGE_CACHE
        ANC_IMAGE_CACHE_MODE=json
        ANC_IMAGE_CACHE_INPUT='/opt/azure/config with spaces.json'
        ANC_SELECTED_BIN_PATH=/opt/azure/containers/selected-anc
        SYSTEMD_TEST_EXIT=0
        TEST_EVENTS_DIR="${TMPDIR:?}/image-cache-events-${BASHPID}-${RANDOM}"
        mkdir -p "${TEST_EVENTS_DIR}" || return 1
        EVENTS_LOGGING_DIR="${TEST_EVENTS_DIR}/"
    }

    cleanup() {
        [ -n "${TEST_EVENTS_DIR:-}" ] || return 0
        rm -f -- "${TEST_EVENTS_DIR}"/*.json
        rmdir -- "${TEST_EVENTS_DIR}"
    }

    launch_and_read_events() {
        prepullImages
        local event
        for event in "${TEST_EVENTS_DIR}"/*.json; do
            [ -f "${event}" ] || continue
            jq -c '{TaskName, Message}' "${event}"
        done
    }

    timeout() {
        printf 'timeout:%s\n' "$*"
        shift 3
        "$@"
    }

    systemd-run() {
        printf 'systemd-run:%s\n' "$*"
        printf 'context:%s:%s\n' \
            "$(printenv ANC_IMAGE_CACHE_MODE)" \
            "$(printenv ANC_IMAGE_CACHE_INPUT)"
        return "${SYSTEMD_TEST_EXIT}"
    }

    BeforeEach 'setup'
    AfterEach 'cleanup'

    Describe 'launch outcome events'
        Parameters
            0   "AKS.CSE.prepullImages.launchSucceeded" "ANC async image pre-pull launched"
            7   "AKS.CSE.prepullImages.launchFailed"    "exit 7"
            124 "AKS.CSE.prepullImages.launchFailed"    "exit 124"
        End

        It "records the launch outcome for exit $1 without failing provisioning"
            SYSTEMD_TEST_EXIT="$1"
            When call launch_and_read_events
            The output should include "\"TaskName\":\"$2\""
            The output should include "$3"
            The status should be success
        End
    End

    Describe 'event logging failure'
        Parameters
            0
            7
        End

        It "remains fail-open when event logging fails after launch exit $1"
            SYSTEMD_TEST_EXIT="$1"
            logs_to_events() {
                echo "event-write-failed" >&2
                return 1
            }

            When call prepullImages
            The output should include 'systemd-run:'
            The stderr should include 'event-write-failed'
            The status should be success
        End
    End

    It 'places launch after the containerd health check and before kubelet setup'
        ordering_is_valid() {
            containerd_line="$(grep -n 'checkServiceHealth containerd' parts/linux/cloud-init/artifacts/cse_main.sh | cut -d: -f1)"
            prepull_line="$(grep -n '^    logs_to_events "AKS.CSE.prepullImages.launch" prepullImages || true$' parts/linux/cloud-init/artifacts/cse_main.sh | cut -d: -f1)"
            kubelet_line="$(grep -n 'logs_to_events "AKS.CSE.ensureKubelet"' parts/linux/cloud-init/artifacts/cse_main.sh | cut -d: -f1)"
            [ "${containerd_line}" -lt "${prepull_line}" ] && [ "${prepull_line}" -lt "${kubelet_line}" ]
        }

        When call ordering_is_valid
        The status should be success
    End

    It 'launches the selected ANC independently with the JSON bootstrap context'
        When call prepullImages
        The output should include '/opt/azure/containers/selected-anc prepull-images --source image-cache'
        The output should include '--unit=aks-image-prefetch'
        The output should include '--property=Type=exec'
        The output should include '--property=ExecStartPre='
        The output should include 'systemctl is-active --quiet containerd.service'
        The output should include '--property=RuntimeMaxSec=330'
        The output should include '--property=TimeoutStopSec=10'
        The output should include '--property=KillMode=control-group'
        The output should include 'context:json:/opt/azure/config with spaces.json'
        The output should not include '--setenv=ENABLE_NETWORKING_IMAGE_CACHE'
        The output should not include '--wait'
        The output should not include '--scope'
        The output should not include '--pipe'
        The output should include 'async image pre-pull launched'
        The output should include 'image-cache-status.json'
        The status should be success
    End

    It 'preserves NBC provisioning precedence in the worker context'
        ANC_IMAGE_CACHE_MODE=nbc
        ANC_IMAGE_CACHE_INPUT=/opt/azure/containers/nbc.sh
        When call prepullImages
        The output should include 'context:nbc:/opt/azure/containers/nbc.sh'
        The output should include 'async image pre-pull launched'
        The status should be success
    End

    It 'forwards runtime and registry environment without putting values in arguments'
        export HTTP_PROXY='http://proxy.example:3128'
        export SSL_CERT_FILE='/etc/custom certificates.pem'
        export CONTAINERD_SOCKET=/run/containerd/custom.sock
        When call prepullImages
        The output should include '--setenv=HTTP_PROXY'
        The output should include '--setenv=SSL_CERT_FILE'
        The output should include '--setenv=CONTAINERD_SOCKET'
        The output should not include 'proxy.example'
        The output should not include 'custom certificates.pem'
        The output should not include '--setenv=INVOCATION_ID'
        The output should not include '--setenv=KUBELET_CLIENT_KEY'
        The status should be success
    End

    It 'remains fail-open when the service cannot start'
        SYSTEMD_TEST_EXIT=7
        When call prepullImages
        The output should include 'launch failed or timed out'
        The output should include 'continuing (fail-open)'
        The output should not include 'async image pre-pull launched'
        The status should be success
    End

    It 'bounds service launch without falling back to synchronous prefetch'
        SYSTEMD_TEST_EXIT=124
        When call prepullImages
        The output should include 'timeout:--signal=TERM --kill-after=2s 15s systemd-run'
        The output should include 'continuing (fail-open)'
        The output should not include 'async image pre-pull launched'
        The status should be success
    End

    It 'makes no invocation in classic provisioning despite an enabled flag'
        ANC_IMAGE_CACHE_MODE=
        When call prepullImages
        The output should be blank
        The status should be success
    End

    Describe 'ignores explicit legacy flags'
        Parameters
            true
            false
        End
        It "launches by default with legacy flag $1 without forwarding it"
            ENABLE_NETWORKING_IMAGE_CACHE="$1"
            When call prepullImages
            The output should include 'prepull-images --source image-cache'
            The output should not include '--setenv=ENABLE_NETWORKING_IMAGE_CACHE'
            The status should be success
        End
    End
End

Describe 'proxy environment exports'
    setup() {
        unset HTTP_PROXY http_proxy HTTPS_PROXY https_proxy NO_PROXY no_proxy
        HTTP_PROXY_URLS=""
        HTTPS_PROXY_URLS=""
        NO_PROXY_URLS=""
        proxy_exports="$(sed -n '/^# configureEtcEnvironment persists/,/^# Disable a single kernel module/p' parts/linux/cloud-init/artifacts/cse_main.sh)"
    }

    cleanup() {
        unset HTTP_PROXY http_proxy HTTPS_PROXY https_proxy NO_PROXY no_proxy
        unset HTTP_PROXY_URLS HTTPS_PROXY_URLS NO_PROXY_URLS
    }

    exported_proxy_environment() {
        eval "${proxy_exports}"
        /bin/bash -c 'printf "%s\n" "${HTTP_PROXY-<unset>}" "${http_proxy-<unset>}" "${HTTPS_PROXY-<unset>}" "${https_proxy-<unset>}" "${NO_PROXY-<unset>}" "${no_proxy-<unset>}"'
    }

    proxy_environment_matches() {
        actual="$(exported_proxy_environment)"
        expected="$(printf '%s\n' "$@")"
        [ "${actual}" = "${expected}" ]
    }

    BeforeEach 'setup'
    AfterEach 'cleanup'

    It 'exports HTTP proxy values only'
        HTTP_PROXY_URLS="http://proxy.example.com:8080"

        When call proxy_environment_matches \
            "http://proxy.example.com:8080" "http://proxy.example.com:8080" \
            "<unset>" "<unset>" "<unset>" "<unset>"
        The status should be success
    End

    It 'exports HTTPS proxy values only'
        HTTPS_PROXY_URLS="https://proxy.example.com:8443"

        When call proxy_environment_matches \
            "<unset>" "<unset>" \
            "https://proxy.example.com:8443" "https://proxy.example.com:8443" \
            "<unset>" "<unset>"
        The status should be success
    End

    It 'exports no-proxy values only'
        NO_PROXY_URLS="127.0.0.1,localhost,.svc"

        When call proxy_environment_matches \
            "<unset>" "<unset>" "<unset>" "<unset>" \
            "127.0.0.1,localhost,.svc" "127.0.0.1,localhost,.svc"
        The status should be success
    End

    It 'exports all proxy values simultaneously'
        HTTP_PROXY_URLS="http://proxy.example.com:8080"
        HTTPS_PROXY_URLS="https://proxy.example.com:8443"
        NO_PROXY_URLS="127.0.0.1,localhost,.svc"

        When call proxy_environment_matches \
            "http://proxy.example.com:8080" "http://proxy.example.com:8080" \
            "https://proxy.example.com:8443" "https://proxy.example.com:8443" \
            "127.0.0.1,localhost,.svc" "127.0.0.1,localhost,.svc"
        The status should be success
    End

    It 'leaves existing values unchanged when proxy URLs are empty'
        export HTTP_PROXY="existing-http-upper"
        export http_proxy="existing-http-lower"
        export HTTPS_PROXY="existing-https-upper"
        export https_proxy="existing-https-lower"
        export NO_PROXY="existing-no-proxy-upper"
        export no_proxy="existing-no-proxy-lower"

        When call proxy_environment_matches \
            "existing-http-upper" "existing-http-lower" \
            "existing-https-upper" "existing-https-lower" \
            "existing-no-proxy-upper" "existing-no-proxy-lower"
        The status should be success
    End
End

Describe 'connectivity preflight timeouts'
    It 'exports proxy values before package resolution and the outbound check'
        proxy_consumer_order() {
            awk '
                /export HTTP_PROXY=/ && !proxy_exports { proxy_exports = NR }
                /^[[:space:]]*resolve_packages_source_url$/ { package_resolution = NR }
                /retrycmd_if_failure 20 1 15 \$OUTBOUND_COMMAND/ { outbound_check = NR }
                END {
                    if (proxy_exports > 0 && package_resolution > 0 && outbound_check > 0 &&
                        proxy_exports < package_resolution && proxy_exports < outbound_check) {
                        print "true"
                    } else {
                        print "false"
                    }
                }
            ' parts/linux/cloud-init/artifacts/cse_main.sh
        }

        When call proxy_consumer_order
        The output should equal "true"
    End

    It 'does not evaluate PROXY_VARS'
        When run grep -F 'eval $PROXY_VARS' parts/linux/cloud-init/artifacts/cse_main.sh
        The status should be failure
        The output should equal ""
    End

    It 'allows DNS failover during the outbound check'
        When run awk '/retrycmd_if_failure [0-9]+ [0-9]+ [0-9]+ \$OUTBOUND_COMMAND/ { print $2, $3, $4 }' parts/linux/cloud-init/artifacts/cse_main.sh
        The output should eq "20 1 15"
        The status should be success
    End

    It 'allows DNS failover during the API server check'
        When run grep -F 'retrycmd_if_failure ${API_SERVER_CONN_RETRIES} 1 15 curl' parts/linux/cloud-init/artifacts/cse_main.sh
        The output should include 'retrycmd_if_failure ${API_SERVER_CONN_RETRIES} 1 15 curl'
        The status should be success
    End
End
