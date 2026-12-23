#!/bin/bash

# provision.complete is what `aks-node-controller provision-wait` waits for, so it must be written
# for a pre-provision run as well as a normal one. base_prep.complete is durable phase state and is
# written only by a bake, so a node created from the image skips basePrep.

Describe 'cse_start.sh completion markers'
    markers_for() {
        root="$(mktemp -d)"
        mkdir -p "${root}/var/log/azure"
        PRE_PROVISION_ONLY="${1}" bash -c "$(
            awk '/^# Create the marker for the completed provisioning stage\.$/,/^touch .*provision\.complete$/' \
                ./parts/linux/cloud-init/artifacts/cse_start.sh |
                sed "s|/opt/azure/containers|${root}/opt/azure/containers|g; s|/var/log/azure|${root}/var/log/azure|g"
        )"
        ls "${root}/opt/azure/containers" | sort
        rm -rf "${root}"
    }

    It 'writes base_prep.complete and provision.complete for a pre-provision run'
        When call markers_for "true"
        The line 1 of output should equal "base_prep.complete"
        The line 2 of output should equal "provision.complete"
        The lines of output should equal 2
    End

    Describe 'cse_start.sh Phase 3 outcome telemetry'
        phase3_outcome() {
            local root="${SHELLSPEC_WORKDIR}/phase3-outcome-${SHELLSPEC_EXAMPLE_NO}"
            local status
            mkdir -p "${root}/opt/azure/containers" "${root}/var/log/azure"
            printf 'exit %s\n' "$1" >"${root}/opt/azure/containers/provision.sh"
            printf '#!/bin/sh\nexit 0\n' >"${root}/opt/azure/containers/aks-log-collector.sh"
            chmod +x "${root}/opt/azure/containers/aks-log-collector.sh"
            if AKS_SCRIPTLESS_MODE=phase3 PRE_PROVISION_ONLY=false bash -c "
                systemctl() {
                    case \"\$*\" in
                        *KernelTimestamp*) echo 'KernelTimestamp=2026-01-01 00:00:00 UTC';;
                        *ExecMainStartTimestamp*) echo 'ExecMainStartTimestamp=2026-01-01 00:00:00 UTC';;
                    esac
                }
                journalctl() { echo 'Jan 01 00:00:00 NodeReady'; }
                systemd-analyze() { :; }
                $(sed "s|/opt/azure/containers|${root}/opt/azure/containers|g; s|/var/log/azure|${root}/var/log/azure|g" \
                    ./parts/linux/cloud-init/artifacts/cse_start.sh)
            " >"${root}/output" 2>"${root}/error"; then
                status=0
            else
                status=$?
            fi
            jq -r '.Message | fromjson | [.ScriptlessMode, .ExitCode] | join(":")' \
                "${root}"/var/log/azure/Microsoft.Azure.Extensions.CustomScript/events/*.json
            return "${status}"
        }

        Parameters
            0
            7
        End

        It "reports Phase 3 and preserves provisioning exit code $1"
            When call phase3_outcome "$1"
            The status should equal "$1"
            The output should equal "phase3:$1"
        End
    End

    It 'writes only provision.complete for a normal provisioning run'
        When call markers_for "false"
        The output should equal "provision.complete"
    End
End

Describe 'cse_start.sh scriptless mode'
    scriptless_mode_for() {
        local root="${SHELLSPEC_WORKDIR}/scriptless-mode-${SHELLSPEC_EXAMPLE_NO}"
        mkdir -p "${root}"
        if [ "${2}" = "true" ]; then
            touch "${root}/scriptless-cse-overrides.txt"
        fi
        if [ "${3}" = "true" ]; then
            touch "${root}/aks-node-controller-nbc-cmd.sh"
        fi
        AKS_SCRIPTLESS_MODE="${1}" bash -c "$(
            awk '/^SCRIPTLESS_MODE="none"$/ { capture=1 } /^JSON_STRING=/ { capture=0 } capture' \
                ./parts/linux/cloud-init/artifacts/cse_start.sh |
                sed "s|/opt/azure/containers|${root}|g"
        )
        printf '%s\n' \"\$SCRIPTLESS_MODE\""
    }

    Parameters
        "" false false none
        "" true false cse_cmd
        "" false true nbc_cse_cmd
        "" true true nbc_cse_cmd
        none true true none
        cse_cmd false false cse_cmd
        cse_cmd true true cse_cmd
        nbc_cse_cmd false false nbc_cse_cmd
        nbc_cse_cmd true false nbc_cse_cmd
        phase3 false false phase3
        phase3 true false phase3
        phase3 true true phase3
        unknown false true nbc_cse_cmd
    End

    It "reports $4 for marker '$1', overrides=$2 and NBC=$3"
        When call scriptless_mode_for "$1" "$2" "$3"
        The status should be success
        The output should equal "$4"
    End
End
