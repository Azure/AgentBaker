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

    It 'writes only provision.complete for a normal provisioning run'
        When call markers_for "false"
        The output should equal "provision.complete"
    End
End

Describe 'cse_start.sh span tracing'
    Mock systemctl
        echo '2026-01-01 00:00:00 UTC'
    End
    Mock journalctl
        echo 'Jan 01 00:00:00 NodeReady'
    End
    Mock systemd-analyze
        exit 0
    End

    run_failed_provision() {
        local root="${SHELLSPEC_WORKDIR}/cse-start-tracing" status=0
        mkdir -p "${root}/opt/azure/containers" "${root}/var/log/azure"
        sed "s|/opt/azure/containers|${root}/opt/azure/containers|g; s|/var/log/azure|${root}/var/log/azure|g" \
            ./parts/linux/cloud-init/artifacts/cse_start.sh > "${root}/cse_start.sh"
        cat > "${root}/opt/azure/containers/provision.sh" <<'PROVISION'
echo "${AKS_EVENT_PARENT_SPAN_ID}" > "${0%/*}/child-parent-id"
exit 42
PROVISION
        printf '#!/bin/bash\nexit 0\n' > "${root}/opt/azure/containers/aks-log-collector.sh"
        chmod +x "${root}/opt/azure/containers/aks-log-collector.sh"

        bash "${root}/cse_start.sh" > /dev/null || status=$?
        jq -e --arg boot "$(cat /proc/sys/kernel/random/boot_id)" \
            --arg parent "$(cat "${root}/opt/azure/containers/child-parent-id")" '
                select(.TaskName == "AKS.CSE.cse_start") | .Message | fromjson |
                .ExitCode == "42" and .ScriptlessMode == "none" and .bootId == $boot and
                (.spanId | test("^[0-9a-f]{16}$")) and .spanId == $parent and .parentSpanId == ""
            ' "${root}/var/log/azure/Microsoft.Azure.Extensions.CustomScript/events/"*.json || return 1
        return "${status}"
    }

    It 'emits the parent span even when provisioning fails'
        When call run_failed_provision
        The status should equal 42
        The output should equal true
    End
End
