#!/bin/bash

Describe 'mariner-package-update.sh'
    setup_azurelinux3() {
        node_name="test-node"
        export DUAL_KERNEL=false
        export MOCK_KERNEL_VERSION="6.6.150.1-1.azl3"
        export MOCK_HWE_VERSION="6.18.43.1-2.azl3"
        export MOCK_GRUB_VERSION="2.06-27.azl3"
        cat <<EOF > "${OS_RELEASE_FILE}"
NAME="Microsoft Azure Linux"
VERSION="3.0.20250702"
ID=azurelinux
VERSION_ID="3.0"
PRETTY_NAME="Microsoft Azure Linux 3.0"
ANSI_COLOR="1;34"
HOME_URL="https://aka.ms/azurelinux"
BUG_REPORT_URL="https://aka.ms/azurelinux"
SUPPORT_URL="https://aka.ms/azurelinux"
EOF
    }

    setup_mariner2() {
        cat <<EOF > "${OS_RELEASE_FILE}"
NAME="Common Base Linux Mariner"
VERSION="2.0.20250701"
ID=mariner
VERSION_ID="2.0"
PRETTY_NAME="CBL-Mariner/Linux"
ANSI_COLOR="1;34"
HOME_URL="https://aka.ms/cbl-mariner"
BUG_REPORT_URL="https://aka.ms/cbl-mariner"
SUPPORT_URL="https://aka.ms/cbl-mariner"
EOF
    }

    setup() {
        Include "./parts/linux/cloud-init/artifacts/mariner/mariner-package-update.sh"
        Include "./parts/linux/cloud-init/artifacts/mariner/security-update.sh"
        # The handler sources the limit functions from next to it on a node; here, from the repo.
        LOCALDNS_LIMITS_SCRIPT=./parts/linux/cloud-init/artifacts/localdns-limits.sh
        # Sourced at runtime after the ${__SOURCED__:+return} guard, like security-update.sh.
        Include "./parts/linux/cloud-init/artifacts/localdns-livepatch-handler.sh"
        TEST_DIR="/tmp/live-patching-test"
        mkdir -p ${TEST_DIR}
        KNEAD_EVENTS_LOGGING_DIR="${TEST_DIR}/events"
        OS_RELEASE_FILE="${TEST_DIR}/os-release"
        SECURITY_PATCH_REPO_DIR="${TEST_DIR}"
        SECURITY_PATCH_WORK_ROOT="${TEST_DIR}/work"
        KUBECONFIG="${TEST_DIR}/kubeconfig"
        touch "${KUBECONFIG}"
        KUBECTL="kubectl"
    }
    cleanup() {
        rm -rf "${TEST_DIR}"
    }

    BeforeEach 'setup'
    AfterEach 'cleanup'

    Describe 'generic Azure Linux 3 reconciliation'
        setup_generic() {
            setup_azurelinux3
            TEST_CONFIG_FILE="${TEST_DIR}/live-patching-config.json"
            TEST_CALLS_FILE="${TEST_DIR}/calls"
            LIVE_PATCHING_STATE_FILE="${TEST_DIR}/state/current.json"
            TEST_GOAL=""
            TEST_STATUS=""
            TEST_LEGACY_GOLDEN=""
            LIVE_PATCHING_GOAL_ANNOTATION="test.azure.com/live-patching-goal"
            : > "${TEST_CALLS_FILE}"
            printf '%s' '{"components":[]}' > "${TEST_CONFIG_FILE}"
            export TEST_CONFIG_FILE TEST_CALLS_FILE LIVE_PATCHING_STATE_FILE
            export TEST_GOAL TEST_STATUS TEST_LEGACY_GOLDEN
        }

        set_generic_payload() {
            printf '%s' "$1" > "${TEST_CONFIG_FILE}"
            TEST_GOAL=$(sha256sum "${TEST_CONFIG_FILE}" | awk '{print $1}')
            export TEST_GOAL
        }

        BeforeEach 'setup_generic'

        Mock hostname
            echo 'AKS-NODE-1'
        End

        Mock kubectl
            case "$*" in
                *"live-patching-golden-timestamp"*) printf '%s' "${TEST_LEGACY_GOLDEN}" ;;
                *"get node"*"-o json")
                    jq -nc --arg goal "${TEST_GOAL}" --arg status "${TEST_STATUS}" \
                        '{metadata:{name:"aks-node-1",labels:{"kubernetes.azure.com/agentpool":"ap1"},annotations:{"test.azure.com/live-patching-goal":$goal,"kubernetes.azure.com/live-patching-status":$status}}}'
                    ;;
                *"get cm"*) cat "${TEST_CONFIG_FILE}" ;;
                *"annotate --overwrite node"*) echo "annotate $*" >> "${TEST_CALLS_FILE}" ;;
            esac
        End

        Mock tdnf
            echo "tdnf mock called with args: $*"
        End

        Mock dnf
            echo "dnf mock called with args: $*"
        End

        It 'fails when tdnf exits nonzero without an error-looking message'
            Mock tdnf
                echo 'package manager stopped'
                return 1
            End
            Mock sleep
                :
            End
            golden_timestamp='20260815T000000Z'

            When call dnf_update
            The status should be failure
            The output should include 'package manager stopped'
            The output should not include 'Executed dnf update'
        End

        find_work_files() {
            find "${TEST_DIR}/work" -mindepth 1 2>/dev/null
        }

        It 'writes the update log to a private file and removes it afterwards'
            golden_timestamp='20260815T000000Z'

            When call dnf_update
            The status should be success
            The output should include 'tdnf mock called with args: --snapshottime 1786752000 update'
            The output should include 'Executed dnf update'
            The result of function find_work_files should equal ''
        End

        It 'dispatches a generic securityPatch profile on Azure Linux 3'
            set_generic_payload '{"components":[{"name":"securityPatch","nodeConfig":"{\"agentPools\":{\"ap1\":{\"goldenTimestamp\":\"20260815T000000Z\"}}}"}]}'
            # A localDNS patch is applied on this node; securityPatch must not report its version.
            LOCALDNS_LIVEPATCHED_COREFILE="${TEST_DIR}/localdns/livepatched.localdns.corefile"
            mkdir -p "${TEST_DIR}/localdns"
            echo "v9" > "${LOCALDNS_LIVEPATCHED_COREFILE}.version"

            When call main
            The status should be success
            The output should include 'applying component: securityPatch'
            The output should include 'generic live-patching completed successfully'
            The output should include 'tdnf mock called with args: --snapshottime 1786752000 update'
            The contents of file "${TEST_CALLS_FILE}" should include 'live-patching-current-timestamp=20260815T000000Z'
            The contents of file "${TEST_CALLS_FILE}" should include 'live-patching-status={"currentHash"'
            # securityPatch registers no reporter, so its status entry stays {code}.
            The contents of file "${TEST_CALLS_FILE}" should include '"components":{"securityPatch":{"code":"Succeeded"}}}'
            The contents of file "${LIVE_PATCHING_STATE_FILE}" should include '20260815T000000Z'
        End

        # Points the real localDNS handler at this test's directory. The handler's own behavior
        # (reload, fallback restart, revocation) is covered by localdns-livepatch-handler_spec.sh;
        # these cases only pin how the reconciler dispatches to it and records the result.
        use_test_localdns_paths() {
            LOCALDNS_AKS_NODE_CONTROLLER="${TEST_DIR}/aks-node-controller"
            LOCALDNS_LIVEPATCHED_COREFILE="${TEST_DIR}/localdns/livepatched.localdns.corefile"
            LOCALDNS_BAKED_COREFILE="${TEST_DIR}/localdns/localdns.corefile"
            LOCALDNS_SERVED_COREFILE="${TEST_DIR}/localdns/updated.localdns.corefile"
            LOCALDNS_VNET_DNS_FORWARD_SERVERS_FILE="${TEST_DIR}/run/vnet-dns-forward-servers"
            LOCALDNS_READY_TIMEOUT_SECONDS=1
            mkdir -p "${TEST_DIR}/localdns"
            # CSE opted this node's agent pool into live patching.
            LOCALDNS_ENVIRONMENT_FILE="${TEST_DIR}/localdns/environment"
            echo "SHOULD_ENABLE_LOCALDNS_LIVE_PATCHING=true" > "${LOCALDNS_ENVIRONMENT_FILE}"
            # A running localdns.slice already on the limits the payloads below leave at the baked values.
            Include ./spec/parts/linux/cloud-init/artifacts/localdns_limits_fakes.sh
            setup_fake_localdns_slice "${TEST_DIR}/slice"
            # localdns-limits.sh's systemctl calls go to the fake slice, the handler's to the test's Mock.
            systemctl() {
                case "$1" in
                    show|set-property) fake_localdns_systemctl "$@" ;;
                    *) command systemctl "$@" ;;
                esac
            }
            # CoreDNS's /ready.
            curl() {
                case "$*" in
                    */ready) echo OK ;;
                    *) command curl "$@" ;;
                esac
            }
        }

        It 'dispatches localDNS and writes successful status'
            use_test_localdns_paths
            cat > "${LOCALDNS_AKS_NODE_CONTROLLER}" <<EOF
#!/bin/bash
echo "aks-node-controller called with args: \$*"
cat > "${TEST_DIR}/localdns-livepatch-payload"
echo "version: localdns-v1"
echo rendered
EOF
            chmod +x "${LOCALDNS_AKS_NODE_CONTROLLER}"
            Mock systemctl
                # localdns.service's ActiveState, which the handler checks before serving.
                if [ "$*" = "show --property=ActiveState --value localdns.service" ]; then
                    echo active
                    exit 0
                fi
                echo "systemctl called with args: $*"
                # localdns.service is running; with no forward servers recorded the handler restarts it.
                true
            End
            set_generic_payload '{"components":[{"name":"localDNS","nodeConfig":"{\"agentPools\":{\"ap1\":{\"corefileVersion\":\"localdns-v1\"}}}"}]}'

            When call main
            The status should be success
            The output should include 'applying component: localDNS'
            The output should include "aks-node-controller called with args: localdns apply-config --config-file - --output ${LOCALDNS_LIVEPATCHED_COREFILE} --agent-pool ap1"
            The contents of file "${TEST_DIR}/localdns-livepatch-payload" should include '"corefileVersion":"localdns-v1"'
            The output should include 'committed localDNS corefileVersion localdns-v1'
            The output should include 'localDNS update completed successfully'
            The contents of file "${TEST_CALLS_FILE}" should include '"localDNS":{"code":"Succeeded","current":"localdns-v1"}'
            The contents of file "${LIVE_PATCHING_STATE_FILE}" should include '"localDNS"'
        End

        It 'marks localDNS failed when the fallback restart fails'
            use_test_localdns_paths
            cat > "${LOCALDNS_AKS_NODE_CONTROLLER}" <<'EOF'
#!/bin/bash
echo "version: localdns-v1"
echo rendered
EOF
            chmod +x "${LOCALDNS_AKS_NODE_CONTROLLER}"
            Mock systemctl
                # localdns.service's ActiveState, which the handler checks before serving.
                if [ "$*" = "show --property=ActiveState --value localdns.service" ]; then
                    echo active
                    exit 0
                fi
                echo "systemctl called with args: $*"
                # Running, but no forward servers were recorded, so the handler falls back to a
                # restart -- which fails.
                [ "$1" != "restart" ]
            End
            set_generic_payload '{"components":[{"name":"localDNS","nodeConfig":"{\"agentPools\":{\"ap1\":{\"corefileVersion\":\"localdns-v1\"}}}"}]}'

            When call main
            The status should be failure
            The output should include 'failed to restart localdns.service'
            The output should include 'component failed: localDNS'
            The contents of file "${TEST_CALLS_FILE}" should include '"localDNS":{"code":"Failed","message":"localdns.service restart failed; reverted to the previous corefile and limits: cpu 200.8%, memory 128M"}'
        End

        It 'converges localDNS when no config applies to this node'
            use_test_localdns_paths
            cat > "${LOCALDNS_AKS_NODE_CONTROLLER}" <<'EOF'
#!/bin/bash
echo noCorefileData
EOF
            chmod +x "${LOCALDNS_AKS_NODE_CONTROLLER}"
            Mock systemctl
                # localdns.service's ActiveState, which the handler checks before serving.
                if [ "$*" = "show --property=ActiveState --value localdns.service" ]; then
                    echo inactive
                    exit 0
                fi
                echo "systemctl called with args: $*"
                [ "$1" != "is-active" ]
            End
            set_generic_payload '{"components":[{"name":"localDNS","nodeConfig":"{\"agentPools\":{\"other-pool\":{\"corefileVersion\":\"localdns-v1\"}}}"}]}'

            When call main
            The status should be success
            The output should include 'localDNS has no config applicable to this node'
            The output should not include 'systemctl called with args: restart localdns.service'
            The contents of file "${TEST_CALLS_FILE}" should include '"localDNS":{"code":"Succeeded"}'
        End

        # The localDNS payload carries every agent pool, so a change to another pool must be
        # filtered out by the comparator before the handler runs on this node.
        It 'does not rerun localDNS when only another agent pool changes'
            use_test_localdns_paths
            cat > "${LOCALDNS_AKS_NODE_CONTROLLER}" <<'EOF'
#!/bin/bash
echo "aks-node-controller called with args: $*"
echo "version: v2"
echo rendered
EOF
            chmod +x "${LOCALDNS_AKS_NODE_CONTROLLER}"
            set_generic_payload '{"components":[{"name":"localDNS","nodeConfig":"{\"agentPools\":{\"ap1\":{\"corefileVersion\":\"v1\"},\"ap2\":{\"corefileVersion\":\"v2\"}}}"}]}'
            mkdir -p "$(dirname "${LIVE_PATCHING_STATE_FILE}")"
            jq -n --arg nodeConfig '{"agentPools":{"ap1":{"corefileVersion":"v1"},"ap2":{"corefileVersion":"v1"}}}' \
                '{components:[{name:"localDNS",nodeConfig:$nodeConfig}]}' > "${LIVE_PATCHING_STATE_FILE}"

            When call main
            The status should be success
            The output should include 'component is already current: localDNS'
            The output should not include 'aks-node-controller called'
            The contents of file "${TEST_CALLS_FILE}" should include '"localDNS":{"code":"Succeeded"}'
        End

        It 'reruns localDNS when this agent pool changes'
            use_test_localdns_paths
            cat > "${LOCALDNS_AKS_NODE_CONTROLLER}" <<'EOF'
#!/bin/bash
echo "aks-node-controller called with args: $*"
echo "version: v2"
echo rendered
EOF
            chmod +x "${LOCALDNS_AKS_NODE_CONTROLLER}"
            Mock systemctl
                # localdns.service's ActiveState, which the handler checks before serving.
                if [ "$*" = "show --property=ActiveState --value localdns.service" ]; then
                    echo active
                    exit 0
                fi
                echo "systemctl called with args: $*"
                true
            End
            set_generic_payload '{"components":[{"name":"localDNS","nodeConfig":"{\"agentPools\":{\"ap1\":{\"corefileVersion\":\"v2\"},\"ap2\":{\"corefileVersion\":\"v1\"}}}"}]}'
            mkdir -p "$(dirname "${LIVE_PATCHING_STATE_FILE}")"
            jq -n --arg nodeConfig '{"agentPools":{"ap1":{"corefileVersion":"v1"},"ap2":{"corefileVersion":"v1"}}}' \
                '{components:[{name:"localDNS",nodeConfig:$nodeConfig}]}' > "${LIVE_PATCHING_STATE_FILE}"

            When call main
            The status should be success
            The output should not include 'component is already current: localDNS'
            The output should include 'aks-node-controller called with args: localdns apply-config'
            The contents of file "${TEST_CALLS_FILE}" should include '"localDNS":{"code":"Succeeded","current":"v2"}'
            The contents of file "${LIVE_PATCHING_STATE_FILE}" should include 'v2'
        End

        # localDNS reports "current" from the .version file the handler writes once a patch is in effect.
        It 'reports the applied corefileVersion as localDNS current'
            use_test_localdns_paths
            cat > "${LOCALDNS_AKS_NODE_CONTROLLER}" <<'EOF'
#!/bin/bash
cat > /dev/null
output=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        --output) output="$2"; shift 2 ;;
        *) shift ;;
    esac
done
echo "patched-corefile" > "${output}"
echo "version: v2"
echo rendered
EOF
            chmod +x "${LOCALDNS_AKS_NODE_CONTROLLER}"
            Mock systemctl
                # localdns.service's ActiveState, which the handler checks before serving.
                if [ "$*" = "show --property=ActiveState --value localdns.service" ]; then
                    echo active
                    exit 0
                fi
                echo "systemctl called with args: $*"
                true
            End
            set_generic_payload '{"components":[{"name":"localDNS","nodeConfig":"{\"agentPools\":{\"ap1\":{\"corefileVersion\":\"v2\"}}}"}]}'

            When call main
            The status should be success
            The output should include 'localDNS update completed successfully'
            The contents of file "${TEST_CALLS_FILE}" should include '"localDNS":{"code":"Succeeded","current":"v2"}'
        End

        # LPC renders localDNS before npdConfig, so npdConfig must not inherit localDNS's reporters.
        It 'does not report localDNS current or message for npdConfig dispatched after it'
            use_test_localdns_paths
            updateNPDConfigs() { echo "updateNPDConfigs called"; }
            npdConfigsIsCurrent() { return 1; }
            cat > "${LOCALDNS_AKS_NODE_CONTROLLER}" <<'EOF'
#!/bin/bash
cat > /dev/null
output=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        --output) output="$2"; shift 2 ;;
        *) shift ;;
    esac
done
echo "patched-corefile" > "${output}"
echo "version: v2"
echo rendered
EOF
            chmod +x "${LOCALDNS_AKS_NODE_CONTROLLER}"
            Mock systemctl
                # localdns.service's ActiveState, which the handler checks before serving.
                if [ "$*" = "show --property=ActiveState --value localdns.service" ]; then
                    echo active
                    exit 0
                fi
                echo "systemctl called with args: $*"
                true
            End
            set_generic_payload '{"components":[{"name":"localDNS","nodeConfig":"{\"agentPools\":{\"ap1\":{\"corefileVersion\":\"v2\"}}}"},{"name":"npdConfig","nodeConfig":"{}"}]}'

            When call main
            The status should be success
            The output should include 'updateNPDConfigs called'
            The contents of file "${TEST_CALLS_FILE}" should include '"localDNS":{"code":"Succeeded","current":"v2"}'
            The contents of file "${TEST_CALLS_FILE}" should include '"npdConfig":{"code":"Succeeded"}'
        End

        It 'reports localDNS current when the handler is skipped as already current'
            use_test_localdns_paths
            echo "v1" > "${LOCALDNS_LIVEPATCHED_COREFILE}.version"
            set_generic_payload '{"components":[{"name":"localDNS","nodeConfig":"{\"agentPools\":{\"ap1\":{\"corefileVersion\":\"v1\"}}}"}]}'
            mkdir -p "$(dirname "${LIVE_PATCHING_STATE_FILE}")"
            jq -n --arg nodeConfig '{"agentPools":{"ap1":{"corefileVersion":"v1"}}}' \
                '{components:[{name:"localDNS",nodeConfig:$nodeConfig}]}' > "${LIVE_PATCHING_STATE_FILE}"

            When call main
            The status should be success
            The output should include 'component is already current: localDNS'
            The contents of file "${TEST_CALLS_FILE}" should include '"localDNS":{"code":"Succeeded","current":"v1"}'
        End

        It 'reports the failure reason and the previous localDNS current when the patch fails'
            use_test_localdns_paths
            echo "v1" > "${LOCALDNS_LIVEPATCHED_COREFILE}.version"
            cat > "${LOCALDNS_AKS_NODE_CONTROLLER}" <<'EOF'
#!/bin/bash
echo "error: no bootstrap source on this node carries the CoreDNS service IP"
echo failed
exit 1
EOF
            chmod +x "${LOCALDNS_AKS_NODE_CONTROLLER}"
            set_generic_payload '{"components":[{"name":"localDNS","nodeConfig":"{\"agentPools\":{\"ap1\":{\"corefileVersion\":\"v2\"}}}"}]}'

            When call main
            The status should be failure
            The output should include 'component failed: localDNS'
            The contents of file "${TEST_CALLS_FILE}" should include '"localDNS":{"code":"Failed","message":"aks-node-controller localdns apply-config failed: no bootstrap source on this node carries the CoreDNS service IP","current":"v1"}'
        End

        It 'reads kubeletVersion from the generic securityPatch profile'
            KUBELET_EXECUTABLE="${TEST_DIR}/missing-kubelet"
            set_generic_payload '{"components":[{"name":"securityPatch","nodeConfig":"{\"agentPools\":{\"ap1\":{\"goldenTimestamp\":\"20260815T000000Z\",\"kubeletVersion\":\"1.35.5\"}}}"}]}'

            When call main
            The status should be failure
            The output should include 'retrieved target kubelet version from securityPatch profile: 1.35.5'
            The output should include "kubelet executable not found at ${KUBELET_EXECUTABLE}"
            The contents of file "${TEST_CALLS_FILE}" should not include 'live-patching-current-timestamp'
            The contents of file "${TEST_CALLS_FILE}" should include '"code":"Failed"'
        End

        It 'reports success without package work for an untargeted node'
            set_generic_payload '{"components":[{"name":"securityPatch","nodeConfig":"{\"agentPools\":{\"ap2\":{\"goldenTimestamp\":\"20260815T000000Z\"}}}"}]}'

            When call main
            The status should be success
            The output should include 'no action needed'
            The output should not include 'tdnf mock called'
            The contents of file "${TEST_CALLS_FILE}" should not include 'live-patching-current-timestamp'
            The contents of file "${TEST_CALLS_FILE}" should include '"code":"Succeeded"'
        End

        It 'rejects malformed envelopes and hash mismatches'
            set_generic_payload '{"components":{}}'

            When call main
            The status should be failure
            The output should include 'live-patching goal is:'
            The stderr should include 'invalid envelope'
            The output should not include 'tdnf mock called'
        End

        Describe 'requires a single JSON envelope'
            Parameters
                'multiple documents' $'{"components":[]}\n{"components":[{"name":"securityPatch","nodeConfig":"{}"}]}'
                'no documents' ''
                'newline component alias' '{"components":[{"name":"securityPatch","nodeConfig":"{}"},{"name":"securityPatch\n","nodeConfig":"{}"}]}'
                'NUL component alias' '{"components":[{"name":"security\u0000Patch","nodeConfig":"{}"}]}'
            End

            It "rejects $1 before package work or status publication"
                set_generic_payload "$2"

                When call main
                The status should be failure
                The output should include 'live-patching goal is:'
                The stderr should include 'live-patching-config payload has invalid envelope'
                The output should not include 'tdnf mock called'
                The contents of file "${TEST_CALLS_FILE}" should equal ''
                The path "${LIVE_PATCHING_STATE_FILE}" should not be exist
            End
        End

        It 'accepts a single envelope with trailing newlines hashed exactly'
            set_generic_payload $'{"components":[{"name":"securityPatch","nodeConfig":"{}"}]}\n\n'

            When call main
            The status should be success
            The output should include 'no action needed'
            The contents of file "${TEST_CALLS_FILE}" should include "\"currentHash\":\"${TEST_GOAL}\""
            The contents of file "${TEST_CALLS_FILE}" should include '"securityPatch":{"code":"Succeeded"}'
        End

        It 'rejects trailing newline changes when the goal hashes only the trimmed payload'
            set_generic_payload '{"components":[]}'
            printf '\n' >> "${TEST_CONFIG_FILE}"

            When call main
            The status should be failure
            The output should include 'live-patching goal is:'
            The stderr should include 'goal hash does not match'
            The contents of file "${TEST_CALLS_FILE}" should equal ''
            The path "${LIVE_PATCHING_STATE_FILE}" should not be exist
        End

        It 'rejects a payload whose hash does not match the goal'
            printf '%s' '{"components":[]}' > "${TEST_CONFIG_FILE}"
            TEST_GOAL='aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
            export TEST_GOAL

            When call main
            The status should be failure
            The output should include 'live-patching goal is:'
            The stderr should include 'goal hash does not match'
        End

        It 'exits fast when generic status is converged'
            TEST_GOAL='aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
            TEST_STATUS='{"currentHash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","components":{"securityPatch":{"code":"Succeeded"}}}'
            export TEST_GOAL TEST_STATUS

            When call main
            The status should be success
            The output should include 'already converged'
            The output should not include 'tdnf mock called'
        End

        It 'writes failed component status when application fails'
            set_generic_payload '{"components":[{"name":"securityPatch","nodeConfig":"{\"agentPools\":{\"ap1\":{\"goldenTimestamp\":\"invalid\"}}}"}]}'

            When call main
            The status should be failure
            The output should include 'component failed: securityPatch'
            The contents of file "${TEST_CALLS_FILE}" should include '"code":"Failed"'
        End

        It 'repairs status from checkpoint without repeating package work'
            set_generic_payload '{"components":[{"name":"securityPatch","nodeConfig":"{\"agentPools\":{\"ap1\":{\"goldenTimestamp\":\"20260815T000000Z\",\"kubeletVersion\":\"1.30.5\"}}}"}]}'
            mkdir -p "$(dirname "${LIVE_PATCHING_STATE_FILE}")"
            jq -n --arg nodeConfig '{"agentPools":{"ap1":{"goldenTimestamp":"20260815T000000Z","kubeletVersion":"1.30.5"}}}' \
                '{components:[{name:"securityPatch",nodeConfig:$nodeConfig}]}' > "${LIVE_PATCHING_STATE_FILE}"

            When call main
            The status should be success
            The output should include 'component is already current: securityPatch'
            The output should not include 'tdnf mock called'
            The contents of file "${TEST_CALLS_FILE}" should not include 'live-patching-current-timestamp'
            The contents of file "${TEST_CALLS_FILE}" should include '"code":"Succeeded"'
        End

        Describe 'rejects malformed timestamps before changing repositories'
            Parameters
                'relative date suffix' $'20260815T000000Z\n1 day'
                'extra line prefix' $'1 day\n20260815T000000Z'
                'trailing newline' $'20260815T000000Z\n'
                'carriage return' $'20260815T000000Z\r'
                'CRLF' $'20260815T000000Z\r\n'
                'extra character' '20260815T000000Zx'
                'invalid calendar date' '20260230T000000Z'
            End

            It "fails without package work or checkpointing for $1"
                node_config=$(jq -nc --arg timestamp "$2" '{agentPools:{ap1:{goldenTimestamp:$timestamp}}}')
                set_generic_payload "$(jq -nc --arg nodeConfig "${node_config}" '{components:[{name:"securityPatch",nodeConfig:$nodeConfig}]}')"
                original_repo='baseurl=http://10.0.0.1/azurelinux/3.0/prod/base/aarch64'
                printf '%s\n' "${original_repo}" > "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo"

                When call main
                The status should be failure
                The output should include 'securityPatch goldenTimestamp is invalid'
                The output should not include 'tdnf mock called'
                The output should not include 'dnf mock called'
                The contents of file "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo" should equal "${original_repo}"
                The contents of file "${TEST_CALLS_FILE}" should include '"code":"Failed"'
                The contents of file "${TEST_CALLS_FILE}" should not include 'live-patching-current-timestamp'
                The path "${LIVE_PATCHING_STATE_FILE}" should not be exist
            End
        End

        It 'fails before package work when a repository rewrite fails'
            set_generic_payload '{"components":[{"name":"securityPatch","nodeConfig":"{\"agentPools\":{\"ap1\":{\"goldenTimestamp\":\"20260815T000000Z\"}}}"}]}'
            original_repo='baseurl=http://10.0.0.1/azurelinux/3.0/prod/base/aarch64'
            printf '%s\n' "${original_repo}" > "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo"
            Mock sed
                if [ "$1" = '-i' ] || [ "$1" = '-Ei' ]; then
                    echo 'repository write failed' >&2
                    exit 1
                fi
                /bin/sed "$@"
            End

            When call main
            The status should be failure
            The output should include 'failed to rewrite security patch repositories'
            The stderr should include 'repository write failed'
            The output should not include 'tdnf mock called'
            The contents of file "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo" should equal "${original_repo}"
            The contents of file "${TEST_CALLS_FILE}" should include '"code":"Failed"'
            The contents of file "${TEST_CALLS_FILE}" should not include 'live-patching-current-timestamp'
            The path "${LIVE_PATCHING_STATE_FILE}" should not be exist
        End

        It 'treats an omitted and empty kubeletVersion as the same selected profile'
            set_generic_payload '{"components":[{"name":"securityPatch","nodeConfig":"{\"agentPools\":{\"ap1\":{\"goldenTimestamp\":\"20260815T000000Z\",\"kubeletVersion\":\"\"}}}"}]}'
            mkdir -p "$(dirname "${LIVE_PATCHING_STATE_FILE}")"
            jq -n --arg nodeConfig '{"agentPools":{"ap1":{"goldenTimestamp":"20260815T000000Z"}}}' \
                '{components:[{name:"securityPatch",nodeConfig:$nodeConfig}]}' > "${LIVE_PATCHING_STATE_FILE}"

            When call main
            The status should be success
            The output should include 'component is already current: securityPatch'
            The output should not include 'tdnf mock called'
        End

        It 'preserves sibling checkpoint state after securityPatch succeeds'
            set_generic_payload '{"components":[{"name":"securityPatch","nodeConfig":"{\"agentPools\":{\"ap1\":{\"goldenTimestamp\":\"20260815T000000Z\"}}}"}]}'
            mkdir -p "$(dirname "${LIVE_PATCHING_STATE_FILE}")"
            printf '%s' '{"components":[{"name":"npd","nodeConfig":"{\"version\":\"v1\"}"}]}' > "${LIVE_PATCHING_STATE_FILE}"

            When call main
            The status should be success
            The output should include 'generic live-patching completed successfully'
            The contents of file "${LIVE_PATCHING_STATE_FILE}" should include '"npd"'
            The contents of file "${LIVE_PATCHING_STATE_FILE}" should include '"securityPatch"'
        End

        It 'checkpoints arbitrary components without interpreting their payload'
            mkdir -p "$(dirname "${LIVE_PATCHING_STATE_FILE}")"
            printf '%s' '{"components":[{"name":"securityPatch","nodeConfig":"{}"}]}' > "${LIVE_PATCHING_STATE_FILE}"

            When call write_component_checkpoint testComponent '{"version":"v2"}'
            The status should be success
            The contents of file "${LIVE_PATCHING_STATE_FILE}" should include '"testComponent"'
            The contents of file "${LIVE_PATCHING_STATE_FILE}" should include '"securityPatch"'
            The contents of file "${LIVE_PATCHING_STATE_FILE}" should include 'v2'
            The contents of file "${LIVE_PATCHING_STATE_FILE}" should include '"updatedAt"'
        End

        It 'delegates checkpoint comparison to the selected component comparator'
            mkdir -p "$(dirname "${LIVE_PATCHING_STATE_FILE}")"
            printf '%s' '{"components":[{"name":"testComponent","nodeConfig":"{\"version\":\"v1\"}"}]}' > "${LIVE_PATCHING_STATE_FILE}"
            compare_test_component() {
                [ "$1" = '{"version":"v2"}' ] && [ "$2" = '{"version":"v1"}' ] && [ "$3" = '{"metadata":{}}' ]
            }

            When call component_is_current testComponent '{"version":"v2"}' '{"metadata":{}}' compare_test_component
            The status should be success
        End

        It 'does not rerun when only another pool profile changes'
            set_generic_payload '{"components":[{"name":"securityPatch","nodeConfig":"{\"agentPools\":{\"ap1\":{\"goldenTimestamp\":\"20260815T000000Z\"},\"ap2\":{\"goldenTimestamp\":\"20260820T000000Z\"}}}"}]}'
            mkdir -p "$(dirname "${LIVE_PATCHING_STATE_FILE}")"
            jq -n --arg nodeConfig '{"agentPools":{"ap1":{"goldenTimestamp":"20260815T000000Z"},"ap2":{"goldenTimestamp":"20260801T000000Z"}}}' \
                '{components:[{name:"securityPatch",nodeConfig:$nodeConfig}]}' > "${LIVE_PATCHING_STATE_FILE}"

            When call main
            The status should be success
            The output should include 'component is already current: securityPatch'
            The output should not include 'tdnf mock called'
        End

        It 'falls back to legacy behavior on Mariner 2 despite a generic goal'
            setup_mariner2
            TEST_LEGACY_GOLDEN='20250815T000000Z'
            TEST_GOAL='aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
            export TEST_LEGACY_GOLDEN TEST_GOAL

            When call main
            The status should be success
            The output should include 'dnf mock called with args: update'
            The contents of file "${TEST_CALLS_FILE}" should not include 'live-patching-status'
        End
    End

    Describe 'Mariner 2.0'
        BeforeEach 'setup_mariner2'

        Mock dnf
            echo "dnf mock called with args: $@"
        End

        repo_config=$(cat <<'EOF'
[mariner-official-base]
name=CBL-Mariner Official Base $releasever $basearch
baseurl=https://packages.microsoft.com/cbl-mariner/$releasever/prod/base/$basearch
gpgkey=file:///etc/pki/rpm-gpg/MICROSOFT-RPM-GPG-KEY file:///etc/pki/rpm-gpg/MICROSOFT-METADATA-GPG-KEY
gpgcheck=1
repo_gpgcheck=1
enabled=1
skip_if_unavailable=True
sslverify=1
EOF
        )

        custom_cloud_repo_config=$(cat <<'EOF'
[mariner-official-base]
name=CBL-Mariner Official Base $releasever $basearch
baseurl=https://repodepot.azure.microsoft.fakecustomcloud/mariner/packages.microsoft.com/cbl-mariner/$releasever/prod/base/$basearch
gpgkey=file:///etc/pki/rpm-gpg/MICROSOFT-RPM-GPG-KEY file:///etc/pki/rpm-gpg/MICROSOFT-METADATA-GPG-KEY
gpgcheck=1
repo_gpgcheck=1
enabled=1
skip_if_unavailable=True
sslverify=1
EOF
        )

        ni_repo_config=$(cat <<'EOF'
# original_baseurl=https://packages.microsoft.com
[mariner-official-base]
name=CBL-Mariner Official Base $releasever $basearch
baseurl=http://10.0.0.1/cbl-mariner/$releasever/prod/base/$basearch
gpgkey=file:///etc/pki/rpm-gpg/MICROSOFT-RPM-GPG-KEY file:///etc/pki/rpm-gpg/MICROSOFT-METADATA-GPG-KEY
gpgcheck=1
repo_gpgcheck=1
enabled=1
skip_if_unavailable=True
sslverify=1
EOF
        )

        # repo service IP changes
        ni_repo_config_2=$(cat <<'EOF'
# original_baseurl=https://packages.microsoft.com
[mariner-official-base]
name=CBL-Mariner Official Base $releasever $basearch
baseurl=http://10.0.0.2/cbl-mariner/$releasever/prod/base/$basearch
gpgkey=file:///etc/pki/rpm-gpg/MICROSOFT-RPM-GPG-KEY file:///etc/pki/rpm-gpg/MICROSOFT-METADATA-GPG-KEY
gpgcheck=1
repo_gpgcheck=1
enabled=1
skip_if_unavailable=True
sslverify=1
EOF
        )

        # original_baseurl changes
        ni_repo_config_3=$(cat <<'EOF'
# original_baseurl=https://repodepot.azure.microsoft.fakecustomcloud/mariner/packages.microsoft.com
[mariner-official-base]
name=CBL-Mariner Official Base $releasever $basearch
baseurl=http://10.0.0.1/cbl-mariner/$releasever/prod/base/$basearch
gpgkey=file:///etc/pki/rpm-gpg/MICROSOFT-RPM-GPG-KEY file:///etc/pki/rpm-gpg/MICROSOFT-METADATA-GPG-KEY
gpgcheck=1
repo_gpgcheck=1
enabled=1
skip_if_unavailable=True
sslverify=1
EOF
        )

        It 'should update successfully for regular cluster'
            Mock kubectl
                if [[ "$@" == *"live-patching-golden-timestamp"* ]]; then
                    echo "20250815T000000Z"
                fi
            End

            echo "${repo_config}" > "${SECURITY_PATCH_REPO_DIR}/mariner-official-base.repo"

            When run main
            The status should be success
            The output should include 'live patching repo service is not set, use PMC repo'
            # repo config doesn't change
            The output should not include "${SECURITY_PATCH_REPO_DIR}/mariner-official-base.repo is updated"
            The output should include "dnf mock called with args: update --exclude mshv-linuxloader --exclude kernel-mshv --repo mariner-official-base --repo mariner-official-microsoft --repo mariner-official-extras --repo mariner-official-nvidia -y --refresh"
            The output should include "Executed dnf update -y --refresh 1 times"
            The contents of file "${SECURITY_PATCH_REPO_DIR}/mariner-official-base.repo" should eq "${repo_config}"
        End

        It 'should update successfully for ni cluster'
            Mock kubectl
                if [[ "$@" == *"live-patching-golden-timestamp"* ]]; then
                    echo "20250815T000000Z"
                elif [[ "$@" == *"live-patching-repo-service"* ]]; then
                    echo "10.0.0.1"
                fi
            End

            echo "${repo_config}" > "${SECURITY_PATCH_REPO_DIR}/mariner-official-base.repo"

            When run main
            The status should be success
            The output should include 'live patching repo service is: 10.0.0.1, use it to replace PMC repo'
            The output should include "${SECURITY_PATCH_REPO_DIR}/mariner-official-base.repo is updated"
            The output should include "dnf mock called with args: update --exclude mshv-linuxloader --exclude kernel-mshv --repo mariner-official-base --repo mariner-official-microsoft --repo mariner-official-extras --repo mariner-official-nvidia -y --refresh"
            The output should include "Executed dnf update -y --refresh 1 times"
            The contents of file "${SECURITY_PATCH_REPO_DIR}/mariner-official-base.repo" should eq "${ni_repo_config}"
        End

        It 'should update successfully for ni cluster when repo service changes'
            Mock kubectl
                if [[ "$@" == *"live-patching-golden-timestamp"* ]]; then
                    echo "20250815T000000Z"
                elif [[ "$@" == *"live-patching-repo-service"* ]]; then
                    echo "10.0.0.2"
                fi
            End

            echo "${ni_repo_config}" > "${SECURITY_PATCH_REPO_DIR}/mariner-official-base.repo"

            When run main
            The status should be success
            The output should include 'live patching repo service is: 10.0.0.2, use it to replace PMC repo'
            The output should include "${SECURITY_PATCH_REPO_DIR}/mariner-official-base.repo is updated"
            The output should include "dnf mock called with args: update --exclude mshv-linuxloader --exclude kernel-mshv --repo mariner-official-base --repo mariner-official-microsoft --repo mariner-official-extras --repo mariner-official-nvidia -y --refresh"
            The output should include "Executed dnf update -y --refresh 1 times"
            The contents of file "${SECURITY_PATCH_REPO_DIR}/mariner-official-base.repo" should eq "${ni_repo_config_2}"
        End

        It 'should update successfully when cluster changed from ni to regular'
            Mock kubectl
                if [[ "$@" == *"live-patching-golden-timestamp"* ]]; then
                    echo "20250815T000000Z"
                fi
            End

            echo "${ni_repo_config}" > "${SECURITY_PATCH_REPO_DIR}/mariner-official-base.repo"

            When run main
            The status should be success
            The output should include 'live patching repo service is not set, use PMC repo'
            The output should include "${SECURITY_PATCH_REPO_DIR}/mariner-official-base.repo is updated"
            The output should include "dnf mock called with args: update --exclude mshv-linuxloader --exclude kernel-mshv --repo mariner-official-base --repo mariner-official-microsoft --repo mariner-official-extras --repo mariner-official-nvidia -y --refresh"
            The output should include "Executed dnf update -y --refresh 1 times"
            The contents of file "${SECURITY_PATCH_REPO_DIR}/mariner-official-base.repo" should eq "${repo_config}"
        End

        It 'should update successfully for custom cloud cluster'
            Mock kubectl
                if [[ "$@" == *"live-patching-golden-timestamp"* ]]; then
                    echo "20250815T000000Z"
                elif [[ "$@" == *"live-patching-repo-service"* ]]; then
                    echo "10.0.0.1"
                fi
            End

            echo "${custom_cloud_repo_config}" > "${SECURITY_PATCH_REPO_DIR}/mariner-official-base.repo"

            When run main
            The status should be success
            The output should include 'live patching repo service is: 10.0.0.1, use it to replace PMC repo'
            The output should include "${SECURITY_PATCH_REPO_DIR}/mariner-official-base.repo is updated"
            The output should include "dnf mock called with args: update --exclude mshv-linuxloader --exclude kernel-mshv --repo mariner-official-base --repo mariner-official-microsoft --repo mariner-official-extras --repo mariner-official-nvidia -y --refresh"
            The output should include "Executed dnf update -y --refresh 1 times"
            The contents of file "${SECURITY_PATCH_REPO_DIR}/mariner-official-base.repo" should eq "${ni_repo_config_3}"
        End

        It 'should do nothing if golden timestamp is not set'
            Mock kubectl
                echo ""
            End
            When run main
            The status should be success
            The output should include 'golden timestamp is not set, skip live patching'
        End

        It 'should do nothing if golden timestamp equals current timestamp'
            Mock kubectl
                if [[ "$*" == *" -o json" ]]; then
                    echo '{"metadata":{"annotations":{}}}'
                else
                    echo "20250820T000000Z"
                fi
            End
            When run main
            The status should be success
            The output should include 'golden timestamp is: 20250820T000000Z'
            The output should include 'current timestamp is: 20250820T000000Z'
            The output should include 'golden and current timestamp is the same, nothing to patch'
        End
    End

    Describe 'AzureLinux 3.0'
        BeforeEach 'setup_azurelinux3'

        Mock tdnf
            echo "tdnf mock called with args: $@"
        End

        Mock uname
            echo "aarch64"
        End

        Mock rpm
            if [[ "$1" == "-q" && "$2" == "kernel" && "$3" == "kernel-hwe" ]]; then
                [[ "$DUAL_KERNEL" == "true" ]]
            elif [[ "$1" == "-q" && "$2" == "--queryformat" ]]; then
                shift 3
                for package in "$@"; do
                    case "$package" in
                        kernel) echo "$MOCK_KERNEL_VERSION" ;;
                        kernel-hwe) echo "$MOCK_HWE_VERSION" ;;
                        grub2|grub2-efi-binary|grub2-efi) echo "$MOCK_GRUB_VERSION" ;;
                    esac
                done
            else
                return 1
            fi
        End

        repo_config=$(cat <<'EOF'
[azurelinux-official-base]
name=Azure Linux Official Base $releasever $basearch
baseurl=https://packages.microsoft.com/azurelinux/$releasever/prod/base/$basearch
gpgkey=file:///etc/pki/rpm-gpg/MICROSOFT-RPM-GPG-KEY
gpgcheck=1
repo_gpgcheck=1
enabled=1
skip_if_unavailable=True
sslverify=1
EOF
        )

        custom_cloud_repo_config=$(cat <<'EOF'
[azurelinux-official-base]
name=Azure Linux Official Base $releasever $basearch
baseurl=https://repodepot.azure.microsoft.fakecustomcloud/mariner/packages.microsoft.com/azurelinux/$releasever/prod/base/$basearch
gpgkey=file:///etc/pki/rpm-gpg/MICROSOFT-RPM-GPG-KEY
gpgcheck=1
repo_gpgcheck=1
enabled=1
skip_if_unavailable=True
sslverify=1
EOF
        )

        ni_repo_config=$(cat <<'EOF'
# original_baseurl=https://packages.microsoft.com
[azurelinux-official-base]
name=Azure Linux Official Base $releasever $basearch
baseurl=http://10.0.0.1/azurelinux/$releasever/prod/base/$basearch
gpgkey=file:///etc/pki/rpm-gpg/MICROSOFT-RPM-GPG-KEY
gpgcheck=1
repo_gpgcheck=1
enabled=1
skip_if_unavailable=True
sslverify=1
EOF
        )

        # repo service IP changes
        ni_repo_config_2=$(cat <<'EOF'
# original_baseurl=https://packages.microsoft.com
[azurelinux-official-base]
name=Azure Linux Official Base $releasever $basearch
baseurl=http://10.0.0.2/azurelinux/$releasever/prod/base/$basearch
gpgkey=file:///etc/pki/rpm-gpg/MICROSOFT-RPM-GPG-KEY
gpgcheck=1
repo_gpgcheck=1
enabled=1
skip_if_unavailable=True
sslverify=1
EOF
        )

        # original_baseurl changes
        ni_repo_config_3=$(cat <<'EOF'
# original_baseurl=https://repodepot.azure.microsoft.fakecustomcloud/mariner/packages.microsoft.com
[azurelinux-official-base]
name=Azure Linux Official Base $releasever $basearch
baseurl=http://10.0.0.1/azurelinux/$releasever/prod/base/$basearch
gpgkey=file:///etc/pki/rpm-gpg/MICROSOFT-RPM-GPG-KEY
gpgcheck=1
repo_gpgcheck=1
enabled=1
skip_if_unavailable=True
sslverify=1
EOF
        )

        It 'should update successfully for regular cluster'
            Mock kubectl
                if [[ "$@" == *"live-patching-golden-timestamp"* ]]; then
                    echo "20250815T000000Z"
                fi
            End

            echo "${repo_config}" > "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo"

            When run main
            The status should be success
            The output should include 'live patching repo service is not set, use PMC repo'
            # repo config doesn't change
            The output should not include "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo is updated"
            # 1755216000 is the posix timestamp for 2025-08-15 00:00:00 UTC
            The output should include "tdnf mock called with args: --snapshottime 1755216000 update --exclude mshv-linuxloader --exclude kernel-mshv --repo azurelinux-official-base --repo azurelinux-official-ms-non-oss --repo azurelinux-official-ms-oss --repo azurelinux-official-nvidia -y --refresh"
            The output should include "Executed dnf update -y --refresh 1 times"
            The contents of file "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo" should eq "${repo_config}"
        End

        It 'should reconcile dual-kernel boot files without copying package-owned modules'
            export DUAL_KERNEL=true
            export BOOT_DIR="${TEST_DIR}/boot"
            export GRUB_MODULE_SOURCE="${TEST_DIR}/grub-modules"
            Mock kubectl
                if [[ "$@" == *"live-patching-golden-timestamp"* ]]; then
                    echo "20250815T000000Z"
                fi
            End
            Mock grub2-mkconfig
                printf 'linux /vmlinuz-%s\nlinux /vmlinuz-%s\n' "$MOCK_KERNEL_VERSION" "$MOCK_HWE_VERSION" > "$2"
                echo "grub2-mkconfig mock called with args: $@"
            End
            Mock grub2-script-check
                echo "grub2-script-check mock called with args: $@"
            End

            echo "${repo_config}" > "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo"
            mkdir -p "${BOOT_DIR}/grub2" "$GRUB_MODULE_SOURCE"
            for boot_file in \
                "${BOOT_DIR}/vmlinuz-${MOCK_KERNEL_VERSION}" \
                "${BOOT_DIR}/initramfs-${MOCK_KERNEL_VERSION}.img" \
                "${BOOT_DIR}/vmlinuz-${MOCK_HWE_VERSION}" \
                "${BOOT_DIR}/initramfs-${MOCK_HWE_VERSION}.img"; do
                echo "boot" > "$boot_file"
            done
            echo "smbios" > "${GRUB_MODULE_SOURCE}/smbios.mod"

            When run main
            The status should be success
            The output should include "tdnf mock called with args: --snapshottime 1755216000 update --exclude mshv-linuxloader --exclude kernel-mshv --repo azurelinux-official-base --repo azurelinux-official-ms-non-oss --repo azurelinux-official-ms-oss --repo azurelinux-official-nvidia -y --refresh"
            The output should include "grub2-mkconfig mock called"
            The output should include "grub2-script-check mock called"
            The output should include "Executed dnf update -y --refresh 1 times"
            The contents of file "${GRUB_MODULE_SOURCE}/smbios.mod" should eq "smbios"
            The path "${BOOT_DIR}/grub2/arm64-efi" should not be exist
        End

        It 'should update successfully for ni cluster'
            Mock kubectl
                if [[ "$@" == *"live-patching-golden-timestamp"* ]]; then
                    echo "20250815T000000Z"
                elif [[ "$@" == *"live-patching-repo-service"* ]]; then
                    echo "10.0.0.1"
                fi
            End

            echo "${repo_config}" > "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo"

            When run main
            The status should be success
            The output should include 'live patching repo service is: 10.0.0.1, use it to replace PMC repo'
            The output should include "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo is updated"
            # 1755216000 is the posix timestamp for 2025-08-15 00:00:00 UTC
            The output should include "tdnf mock called with args: --snapshottime 1755216000 update --exclude mshv-linuxloader --exclude kernel-mshv --repo azurelinux-official-base --repo azurelinux-official-ms-non-oss --repo azurelinux-official-ms-oss --repo azurelinux-official-nvidia -y --refresh"
            The output should include "Executed dnf update -y --refresh 1 times"
            The contents of file "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo" should eq "${ni_repo_config}"
        End

        It 'should update successfully for ni cluster when repo service changes'
            Mock kubectl
                if [[ "$@" == *"live-patching-golden-timestamp"* ]]; then
                    echo "20250815T000000Z"
                elif [[ "$@" == *"live-patching-repo-service"* ]]; then
                    echo "10.0.0.2"
                fi
            End

            echo "${ni_repo_config}" > "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo"

            When run main
            The status should be success
            The output should include 'live patching repo service is: 10.0.0.2, use it to replace PMC repo'
            The output should include "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo is updated"
            # 1755216000 is the posix timestamp for 2025-08-15 00:00:00 UTC
            The output should include "tdnf mock called with args: --snapshottime 1755216000 update --exclude mshv-linuxloader --exclude kernel-mshv --repo azurelinux-official-base --repo azurelinux-official-ms-non-oss --repo azurelinux-official-ms-oss --repo azurelinux-official-nvidia -y --refresh"
            The output should include "Executed dnf update -y --refresh 1 times"
            The contents of file "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo" should eq "${ni_repo_config_2}"
        End

        It 'should update successfully when cluster changed from ni to regular'
            Mock kubectl
                if [[ "$@" == *"live-patching-golden-timestamp"* ]]; then
                    echo "20250815T000000Z"
                fi
            End

            echo "${ni_repo_config}" > "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo"

            When run main
            The status should be success
            The output should include 'live patching repo service is not set, use PMC repo'
            The output should include "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo is updated"
            # 1755216000 is the posix timestamp for 2025-08-15 00:00:00 UTC
            The output should include "tdnf mock called with args: --snapshottime 1755216000 update --exclude mshv-linuxloader --exclude kernel-mshv --repo azurelinux-official-base --repo azurelinux-official-ms-non-oss --repo azurelinux-official-ms-oss --repo azurelinux-official-nvidia -y --refresh"
            The output should include "Executed dnf update -y --refresh 1 times"
            The contents of file "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo" should eq "${repo_config}"
        End

        It 'should update successfully for custom cloud cluster'
            Mock kubectl
                if [[ "$@" == *"live-patching-golden-timestamp"* ]]; then
                    echo "20250815T000000Z"
                elif [[ "$@" == *"live-patching-repo-service"* ]]; then
                    echo "10.0.0.1"
                fi
            End

            echo "${custom_cloud_repo_config}" > "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo"

            When run main
            The status should be success
            The output should include 'live patching repo service is: 10.0.0.1, use it to replace PMC repo'
            The output should include "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo is updated"
            # 1755216000 is the posix timestamp for 2025-08-15 00:00:00 UTC
            The output should include "tdnf mock called with args: --snapshottime 1755216000 update --exclude mshv-linuxloader --exclude kernel-mshv --repo azurelinux-official-base --repo azurelinux-official-ms-non-oss --repo azurelinux-official-ms-oss --repo azurelinux-official-nvidia -y --refresh"
            The output should include "Executed dnf update -y --refresh 1 times"
            The contents of file "${SECURITY_PATCH_REPO_DIR}/azurelinux-official-base.repo" should eq "${ni_repo_config_3}"
        End

        It 'should do nothing if golden timestamp is not set'
            Mock kubectl
                echo ""
            End
            When run main
            The status should be success
            The output should include 'golden timestamp is not set, skip live patching'
        End

        It 'should do nothing if golden timestamp equals current timestamp'
            Mock kubectl
                if [[ "$*" == *" -o json" ]]; then
                    echo '{"metadata":{"annotations":{}}}'
                else
                    echo "20250820T000000Z"
                fi
            End
            When run main
            The status should be success
            The output should include 'golden timestamp is: 20250820T000000Z'
            The output should include 'current timestamp is: 20250820T000000Z'
            The output should include 'golden and current timestamp is the same, nothing to patch'
        End
    End

    Describe 'kubelet_update function'
        setup_kubelet_executable() {
            local version="${1:-1.29.10}"
            KUBELET_EXECUTABLE="${TEST_DIR}/kubelet"

            # Create a mock kubelet executable
            cat <<EOF > "${KUBELET_EXECUTABLE}"
#!/bin/bash
if [ "\$1" = "--version" ]; then
    echo "Kubernetes v${version}"
elif [ "\$1" = "--version=raw" ]; then
    echo "{\"major\":\"1\",\"minor\":\"29\",\"gitVersion\":\"v${version}\",\"gitCommit\":\"abc123\",\"gitTreeState\":\"clean\",\"buildDate\":\"2024-01-01T00:00:00Z\",\"goVersion\":\"go1.21.5\",\"compiler\":\"gc\",\"platform\":\"linux/amd64\"}"
fi
EOF
            chmod +x "${KUBELET_EXECUTABLE}"
        }

        setup_target_kubelet_version() {
            local target_version="$1"
            export mock_version="$target_version"
            local custom_patching_enabled="$2"
            export mock_custom_patching_enabled="$custom_patching_enabled"

            Mock kubectl
                if [[ "$@" == *"live-patching-kubelet-version"* ]]; then
                    echo "$mock_version"
                elif [[ "$@" == *"live-patching-custom-patching"* ]]; then
                    echo "$mock_custom_patching_enabled"
                elif [[ "$@" == *"get svc kubernetes"* ]]; then
                    echo "10.0.0.1"
                fi
            End
        }

        setup_curl() {
            local patching_version="$1"
            export mock_patching_version="$patching_version"
            local status_code="${2:-200}"
            export mock_status_code="$status_code"
            Mock curl
                download_dir=$(echo "$@" | grep -oP -- '-o \K[^ ]+' | xargs -r dirname)
                if [[ "$@" == *"/metadata/attested/document"* ]]; then
                    echo '{"signature":"mock-signature"}'
                elif [[ "$@" == *"/v1/packages"* ]]; then
                    echo "{\"packages\":[{\"name\":\"kubelet\",\"version\":\"${mock_patching_version}\",\"url\":\"kubelet-${mock_patching_version}-1.azl3.x86_64.rpm\",\"token\":\"fake-token\"}]}${mock_status_code}"
                elif [[ "$@" == *"rpm"* ]]; then
                    # Create a mock RPM file (just a marker)
                    mkdir -p "$download_dir/usr/bin"

                    # Create mock kubelet binary in the download dir structure
                    cat <<KUBELET_EOF > "$download_dir/usr/bin/kubelet"
#!/bin/bash
if [ "\\\$1" = "--version" ]; then
    echo "Kubernetes v${mock_patching_version}"
elif [ "\\\$1" = "--version=raw" ]; then
    echo "{\"major\":\"1\",\"minor\":\"29\",\"gitVersion\":\"v${mock_patching_version}\",\"gitCommit\":\"def456\",\"gitTreeState\":\"clean\",\"buildDate\":\"2024-02-01T00:00:00Z\",\"goVersion\":\"go1.21.5\",\"compiler\":\"gc\",\"platform\":\"linux/amd64\"}"
fi
KUBELET_EOF
                    chmod +x "$download_dir/usr/bin/kubelet"

                    # Create a mock RPM file (just a marker)
                    touch "$download_dir/kubelet-${mock_patching_version}.x86_64.rpm"
                else
                    echo "curl mock called with args: $@"
                fi
            End
        }

        Mock systemctl
            echo "systemctl mock called with args: $@"
        End

        Mock tdnf
            # Mock tdnf download for kubelet package
            if [[ "$@" == *"install"* ]] && [[ "$@" == *"kubelet"* ]]; then
                package_name=$(echo "$@" | grep -oP 'kubelet-[\d.]+')
                download_dir=$(echo "$@" | grep -oP -- '--downloaddir \K[^ ]+')
                echo "tdnf mock: downloading $package_name to $download_dir"
                # Create a mock RPM file
                mkdir -p "$download_dir/usr/bin"

                # Extract version from package name
                version=$(echo "$package_name" | sed 's/kubelet-//')

                # Create mock kubelet binary in the download dir structure
                cat <<KUBELET_EOF > "$download_dir/usr/bin/kubelet"
#!/bin/bash
if [ "\\\$1" = "--version" ]; then
    echo "Kubernetes v${version}"
elif [ "\\\$1" = "--version=raw" ]; then
    echo "{\"major\":\"1\",\"minor\":\"29\",\"gitVersion\":\"v${version}\",\"gitCommit\":\"def456\",\"gitTreeState\":\"clean\",\"buildDate\":\"2024-02-01T00:00:00Z\",\"goVersion\":\"go1.21.5\",\"compiler\":\"gc\",\"platform\":\"linux/amd64\"}"
fi
KUBELET_EOF
                chmod +x "$download_dir/usr/bin/kubelet"

                # Create a mock RPM file (just a marker)
                touch "$download_dir/${package_name}.x86_64.rpm"
            else
                echo "tdnf mock called with args: $@"
            fi
        End

        Mock rpm2cpio
            # This is called to extract the RPM
            echo "rpm2cpio mock: extracting $@"
        End

        Mock cpio
            # Mock cpio extraction - files are already created by tdnf mock
            echo "cpio mock called with args: $@"
        End

        Mock rpmkeys
            echo "rpmkeys mock called with args: $@"
            if [[ "$*" == *"--checksig"* ]]; then
                echo "${@: -1}: digests signatures OK"
            fi
        End

        Describe 'on Mariner 2.0'
            BeforeEach 'setup_mariner2'

            It 'should skip kubelet update on Mariner 2.0'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "1.29.11" ""

                When run kubelet_update
                The status should be success
                The output should include "kubelet patch is only supported on azurelinux 3.0, skipping kubelet update"
            End
        End

        Describe 'on AzureLinux 3.0'
            BeforeEach 'setup_azurelinux3'

            list_work_dirs() {
                find "${TEST_DIR}/work" -mindepth 1 2>/dev/null
            }

            work_root_mode() {
                stat -c '%a' "${TEST_DIR}/work"
            }

            run_generic_kubelet_update() {
                read_generic_config() {
                    printf '%s' '{"components":[{"name":"securityPatch","nodeConfig":"{\"agentPools\":{\"ap1\":{\"goldenTimestamp\":\"20261007T000000Z\",\"kubeletVersion\":\"1.29.11\"}}}"}]}'
                }
                local goal
                goal=$(read_generic_config | sha256sum | cut -d' ' -f1)
                generic_main '{"metadata":{"name":"test-node","labels":{"kubernetes.azure.com/agentpool":"ap1"},"annotations":{}}}' "${goal}"
            }

            It 'reports failure without checkpointing when the custom-patching read fails'
                setup_kubelet_executable "1.29.10"
                LIVE_PATCHING_STATE_FILE="${TEST_DIR}/state/current.json"
                Mock kubectl
                    if [[ "$*" == *"live-patching-custom-patching"* ]]; then
                        echo 'API unavailable' >&2
                        exit 1
                    fi
                    echo "kubectl called: $*"
                End

                When call run_generic_kubelet_update
                The status should be failure
                The stderr should include 'API unavailable'
                The output should include 'failed to read custom patching annotation'
                The output should include '"securityPatch":{"code":"Failed"}'
                The output should not include 'tdnf mock: downloading'
                The output should not include 'systemctl mock called'
                The output should not include 'live-patching-current-timestamp='
                The contents of file "${KUBELET_EXECUTABLE}" should include 'Kubernetes v1.29.10'
                The path "${LIVE_PATCHING_STATE_FILE}" should not be exist
            End

            It 'reports failure without restarting or checkpointing when replacement fails'
                setup_kubelet_executable "1.29.10"
                LIVE_PATCHING_STATE_FILE="${TEST_DIR}/state/current.json"
                export KUBELET_EXECUTABLE
                Mock kubectl
                    if [[ "$*" == *"live-patching-custom-patching"* ]]; then
                        echo false
                    else
                        echo "kubectl called: $*"
                    fi
                End
                Mock mv
                    if [ "$2" = "${KUBELET_EXECUTABLE}" ]; then
                        echo 'replacement denied' >&2
                        exit 1
                    fi
                    /bin/mv "$@"
                End

                When call run_generic_kubelet_update
                The status should be failure
                The stderr should include 'replacement denied'
                The output should include 'failed to replace kubelet executable'
                The output should include '"securityPatch":{"code":"Failed"}'
                The output should not include 'systemctl mock called'
                The output should not include 'live-patching-current-timestamp='
                The contents of file "${KUBELET_EXECUTABLE}" should include 'Kubernetes v1.29.10'
                The path "${LIVE_PATCHING_STATE_FILE}" should not be exist
            End

            It 'should skip update when target version annotation is not set'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "" ""

                When run kubelet_update
                The status should be success
                The output should include "target kubelet version is not set, skip kubelet update"
            End

            It 'should fail when kubelet executable is not found'
                KUBELET_EXECUTABLE="${TEST_DIR}/nonexistent-kubelet"
                setup_target_kubelet_version "1.29.11" ""

                When run kubelet_update
                The status should be failure
                The output should include "kubelet executable not found at ${KUBELET_EXECUTABLE}"
            End

            It 'should fail when major.minor version mismatch'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "1.30.0" ""

                When run kubelet_update
                The status should be failure
                The output should include "current kubelet version is: 1.29.10"
                The output should include "kubelet major.minor version mismatch: current 1.29.10, target 1.30.0"
            End

            It 'should skip update when target version is older than current version'
                setup_kubelet_executable "1.29.12"
                setup_target_kubelet_version "1.29.10" ""

                When run kubelet_update
                The status should be success
                The output should include "current kubelet version is: 1.29.12"
                The output should include "custom patching is not enabled, retrieved target kubelet version from node annotation: 1.29.10"
                The output should include "Skip kubelet update since target_kubelet_version (1.29.10) is older than current_kubelet_version (1.29.12)"
            End

            It 'should skip update when binary sha256 is the same'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "1.29.10" ""
                export KUBELET_EXECUTABLE

                # Mock tdnf to copy the same kubelet binary
                Mock tdnf
                    if [[ "$@" == *"install"* ]] && [[ "$@" == *"kubelet"* ]]; then
                        download_dir=$(echo "$@" | grep -oP -- '--downloaddir \K[^ ]+')
                        mkdir -p "$download_dir/usr/bin"
                        # Copy the same kubelet to simulate same binary
                        cp "${KUBELET_EXECUTABLE}" "$download_dir/usr/bin/kubelet"
                        touch "$download_dir/kubelet-1.29.10.x86_64.rpm"
                    fi
                End

                When run kubelet_update
                The status should be success
                The output should include "Executed tdnf download kubelet-1.29.10 -y 1 times"
                The output should include "kubelet binary is the same, no need to update"
            End

            It 'should fall back to reinstall when package is already installed'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "1.29.11" ""

                # Mock tdnf: install says "already installed", reinstall creates the files
                Mock tdnf
                    if [[ "$@" == *"reinstall"* ]] && [[ "$@" == *"kubelet"* ]]; then
                        download_dir=$(echo "$@" | grep -oP -- '--downloaddir \K[^ ]+')
                        mkdir -p "$download_dir/usr/bin"
                        version=$(echo "$@" | grep -oP 'kubelet-\K[\d.]+')
                        cat <<KUBELET_EOF > "$download_dir/usr/bin/kubelet"
#!/bin/bash
if [ "\\\$1" = "--version" ]; then
    echo "Kubernetes v${version}"
elif [ "\\\$1" = "--version=raw" ]; then
    echo "{\"major\":\"1\",\"minor\":\"29\",\"gitVersion\":\"v${version}\",\"gitCommit\":\"def456\",\"gitTreeState\":\"clean\",\"buildDate\":\"2024-02-01T00:00:00Z\",\"goVersion\":\"go1.21.5\",\"compiler\":\"gc\",\"platform\":\"linux/amd64\"}"
fi
KUBELET_EOF
                        chmod +x "$download_dir/usr/bin/kubelet"
                        touch "$download_dir/kubelet-${version}.x86_64.rpm"
                    elif [[ "$@" == *"install"* ]] && [[ "$@" == *"kubelet"* ]]; then
                        echo "Package kubelet-1.29.11 is already installed. Nothing to do."
                    else
                        echo "tdnf mock called with args: $@"
                    fi
                End

                When run kubelet_update
                The status should be success
                The output should include "package already installed, falling back to tdnf reinstall"
                The output should include "updating kubelet from 1.29.10"
                The output should include "to version 1.29.11"
                The output should include "kubelet update completed successfully"
            End

            It 'should successfully update kubelet to newer patch version'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "1.29.11" ""

                When run kubelet_update
                The status should be success
                The output should include "custom patching is not enabled, retrieved target kubelet version from node annotation: 1.29.11"
                The output should include "current kubelet version is: 1.29.10"
                The output should include "updating kubelet from 1.29.10"
                The output should include "to version 1.29.11"
                The output should include "systemctl mock called with args: restart kubelet.service"
                The output should include "kubelet update completed successfully"
            End

            It 'should fail when kubelet restart fails'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "1.29.11" ""
                TEST_SYSTEMCTL_ATTEMPT=0
                export TEST_SYSTEMCTL_ATTEMPT
                Mock systemctl
                    TEST_SYSTEMCTL_ATTEMPT=$((TEST_SYSTEMCTL_ATTEMPT + 1))
                    echo "systemctl mock called with args: $@"
                    [ "${TEST_SYSTEMCTL_ATTEMPT}" -ge 2 ]
                End

                When run kubelet_update
                The status should be failure
                The output should include "failed to restart kubelet.service, restoring previous kubelet"
                The output should include "systemctl mock called with args: restart kubelet.service"
                The output should not include "kubelet update completed successfully"
                The contents of file "${KUBELET_EXECUTABLE}" should include "Kubernetes v1.29.10"
            End

            It 'should successfully update kubelet with same version but different release'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "1.29.10" ""

                # Mock tdnf to provide a different binary (different sha256)
                Mock tdnf
                    if [[ "$@" == *"install"* ]] && [[ "$@" == *"kubelet"* ]]; then
                        download_dir=$(echo "$@" | grep -oP -- '--downloaddir \K[^ ]+')
                        mkdir -p "$download_dir/usr/bin"
                        # Create a different binary content with a comment to make sha256 different
                        cat <<KUBELET_EOF > "$download_dir/usr/bin/kubelet"
#!/bin/bash
# This is a different kubelet binary with different sha256
if [ "\\\$1" = "--version" ]; then
    echo "Kubernetes v1.29.10"
elif [ "\\\$1" = "--version=raw" ]; then
    echo "{\"major\":\"1\",\"minor\":\"29\",\"gitVersion\":\"v1.29.10\",\"gitCommit\":\"xyz789\",\"gitTreeState\":\"clean\",\"buildDate\":\"2024-03-01T00:00:00Z\",\"goVersion\":\"go1.21.5\",\"compiler\":\"gc\",\"platform\":\"linux/amd64\"}"
fi
KUBELET_EOF
                        chmod +x "$download_dir/usr/bin/kubelet"
                        touch "$download_dir/kubelet-1.29.10.x86_64.rpm"
                        echo "Executed dnf install kubelet-1.29.10 -y 1 times"
                    fi
                End

                When run kubelet_update
                The status should be success
                The output should include "updating kubelet from 1.29.10"
                The output should include "to version 1.29.10"
                The output should include "kubelet update completed successfully"
            End

            It 'should fail when downloaded kubelet binary is not found'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "1.29.11" ""

                # Mock tdnf to not create the kubelet binary
                Mock tdnf
                    if [[ "$@" == *"install"* ]] && [[ "$@" == *"kubelet"* ]]; then
                        download_dir=$(echo "$@" | grep -oP -- '--downloaddir \K[^ ]+')
                        mkdir -p "$download_dir"
                        # Don't create the usr/bin/kubelet file
                        touch "$download_dir/kubelet-1.29.11.x86_64.rpm"
                        echo "Executed dnf install kubelet-1.29.11 -y 1 times"
                    fi
                End

                When run kubelet_update
                The status should be failure
                The output should include "kubelet binary not found in the downloaded package"
            End

            It 'should update from 1.29.10 to 1.29.15'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "1.29.15" ""

                When run kubelet_update
                The status should be success
                The output should include "custom patching is not enabled, retrieved target kubelet version from node annotation: 1.29.15"
                The output should include "current kubelet version is: 1.29.10"
                The output should include "updating kubelet from 1.29.10"
                The output should include "to version 1.29.15"
                The output should include "systemctl mock called with args: restart kubelet.service"
                The output should include "kubelet update completed successfully"
            End

            It 'should handle version comparison correctly for multi-digit patch versions'
                setup_kubelet_executable "1.29.9"
                setup_target_kubelet_version "1.29.10" ""

                When run kubelet_update
                The status should be success
                The output should include "updating kubelet from 1.29.9"
                The output should include "to version 1.29.10"
                The output should include "kubelet update completed successfully"
            End

            It 'should skip update when live patching service return an older version'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "" "true"
                setup_curl "1.29.9" 200

                When run kubelet_update
                The status should be success
                The output should include "custom patching is enabled, retrieving target kubelet version from custom patching service"
                The output should include "retrieved target kubelet version: 1.29.9 from custom patching service"
                The output should include "Skip kubelet update since target_kubelet_version (1.29.9) is older than current_kubelet_version (1.29.10)"
            End

            It 'should update successfully when live patching service return a newer version'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "" "true"
                setup_curl "1.29.11" 200

                When run kubelet_update
                The status should be success
                The output should include "custom patching is enabled, retrieving target kubelet version from custom patching service"
                The output should include "retrieved target kubelet version: 1.29.11 from custom patching service"
                The output should include "current kubelet version is: 1.29.10"
                The output should include "updating kubelet from 1.29.10"
                The output should include "to version 1.29.11"
                The output should include "systemctl mock called with args: restart kubelet.service"
                The output should include "kubelet update completed successfully"
            End

            It 'stages the package in a fresh private directory and ignores a pre-created /tmp/security-patch'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "1.29.11" ""
                mkdir -p "${TEST_DIR}/shared-tmp/security-patch"
                touch "${TEST_DIR}/shared-tmp/security-patch/kubelet-attacker.rpm"

                When run kubelet_update
                The status should be success
                The output should include "tdnf mock: downloading kubelet-1.29.11 to ${TEST_DIR}/work/kubelet."
                The output should include "rpmkeys mock called with args: --checksig -- ${TEST_DIR}/work/kubelet."
                The output should not include "rpmkeys mock called with args: --import"
                The output should include "cpio mock called with args: -idmv --no-absolute-filenames -D ${TEST_DIR}/work/kubelet."
                The output should include "kubelet update completed successfully"
                The path "${TEST_DIR}/shared-tmp/security-patch/kubelet-attacker.rpm" should be file
                The result of function list_work_dirs should equal ""
            End

            It 'creates the work root with mode 0700'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "1.29.11" ""

                When run kubelet_update
                The status should be success
                The output should include "kubelet update completed successfully"
                The result of function work_root_mode should equal "700"
            End

            It 'refuses to install an unsigned kubelet package'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "1.29.11" ""
                Mock rpmkeys
                    [[ "$*" == *"--checksig"* ]] && echo "${@: -1}: digests OK"
                    exit 0
                End

                When run kubelet_update
                The status should be failure
                The output should include "rpm is not signed by a trusted key"
                The output should not include "cpio mock called"
                The output should not include "systemctl mock called"
                The contents of file "${KUBELET_EXECUTABLE}" should include "Kubernetes v1.29.10"
                The result of function list_work_dirs should equal ""
            End

            It 'refuses to install a kubelet package whose signature check fails'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "1.29.11" ""
                Mock rpmkeys
                    [[ "$*" == *"--checksig"* ]] && { echo "${@: -1}: SIGNATURES NOT OK"; exit 1; }
                    exit 0
                End

                When run kubelet_update
                The status should be failure
                The output should include "rpm signature verification failed"
                The output should not include "systemctl mock called"
                The contents of file "${KUBELET_EXECUTABLE}" should include "Kubernetes v1.29.10"
            End

            It 'refuses a kubelet package signed by a key that is not imported'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "1.29.11" ""
                Mock rpmkeys
                    [[ "$*" == *"--import"* ]] && { echo "unexpected key import"; exit 1; }
                    echo "${@: -1}: digests SIGNATURES NOT OK"
                    echo "    Header V4 RSA/SHA256 Signature, key ID 3135ce90: NOKEY"
                    exit 1
                End

                When run kubelet_update
                The status should be failure
                The output should include "rpm signature verification failed"
                The output should include "NOKEY"
                The output should not include "unexpected key import"
                The output should not include "systemctl mock called"
                The contents of file "${KUBELET_EXECUTABLE}" should include "Kubernetes v1.29.10"
            End

            It 'fails when the download leaves more than one kubelet package'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "1.29.11" ""
                Mock tdnf
                    download_dir=$(echo "$@" | grep -oP -- '--downloaddir \K[^ ]+')
                    touch "$download_dir/kubelet-1.29.11.x86_64.rpm" "$download_dir/kubelet-extra.x86_64.rpm"
                End

                When run kubelet_update
                The status should be failure
                The output should include "expected exactly one kubelet package"
                The output should not include "systemctl mock called"
            End

            It 'fails without extracting when the kubelet download fails'
                setup_kubelet_executable "1.29.10"
                setup_target_kubelet_version "1.29.11" ""
                Mock tdnf
                    echo "Error: repo unavailable"
                End
                Mock sleep
                    :
                End

                When run kubelet_update
                The status should be failure
                The output should include "failed to download kubelet package"
                The output should not include "rpm2cpio mock"
                The result of function list_work_dirs should equal ""
            End
        End
    End
End
