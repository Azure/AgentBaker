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

# The egress check is telemetry only, so it runs after provision.complete instead of on the boot path.
Describe 'cse_start.sh egress endpoint check'
    CSE_START=./parts/linux/cloud-init/artifacts/cse_start.sh

    # Runs the PROVISION_ALREADY_COMPLETE detection block from cse_start.sh against an optional marker file.
    provision_already_complete_with() {
        local has_marker=$1
        root="$(mktemp -d)"
        mkdir -p "${root}/opt/azure/containers"
        if [ "${has_marker}" = "true" ]; then
            touch "${root}/opt/azure/containers/provision.complete"
        fi
        block=$(
            awk '/^PROVISION_ALREADY_COMPLETE=false$/{p=1} p{print} p && /^fi$/{exit}' "${CSE_START}" |
                sed "s|/opt/azure/containers|${root}/opt/azure/containers|g"
        )
        bash -c "${block}"'
printf "already_complete=%s\n" "${PROVISION_ALREADY_COMPLETE}"'
        rm -rf "${root}"
    }

    # Runs the cloud-name resolution block from cse_start.sh against an optional IMDS cache file.
    egress_cloud_with() {
        local imds_json=$1
        shift
        root="$(mktemp -d)"
        mkdir -p "${root}/opt/azure/containers"
        if [ -n "${imds_json}" ]; then
            printf '%s\n' "${imds_json}" > "${root}/opt/azure/containers/imds_instance_metadata_cache.json"
        fi
        block=$(
            awk '/^# The egress check below runs after this cache is deleted/{p=1} p{print} p && /^fi$/{exit}' "${CSE_START}" |
                sed "s|/opt/azure/containers|${root}/opt/azure/containers|g"
        )
        env -u IS_CUSTOM_CLOUD -u TARGET_ENVIRONMENT -u LOCATION "$@" \
            bash -c "${block}"'
printf "cloud=%s\n" "${EGRESS_AZ_ENVIRONMENT}"'
        rm -rf "${root}"
    }

    # Runs the egress block from cse_start.sh with a stub helpers file. Prints the block's own exit status,
    # then waits for the background check and prints its log. The stub waits STUB_DELAY seconds, then
    # reports the cloud it received and the proxy variables curl would see. With REPORT_RETURN set, it also
    # reports when the block returned before the check wrote anything.
    egress_check_with() {
        root="$(mktemp -d)"
        mkdir -p "${root}/var/log/azure"
        cat > "${root}/helpers.sh" <<'EOF'
checkEgressEndpoints() {
    sleep "${STUB_DELAY:-0}"
    echo "checked cloud=$1"
    echo "proxy=${HTTPS_PROXY-}|${https_proxy-}|${HTTP_PROXY-}|${http_proxy-}|${NO_PROXY-}|${no_proxy-}"
}
EOF
        block=$(
            awk '/^# Telemetry only: records the endpoints/{p=1} p{print} p && /^fi$/{exit}' "${CSE_START}" |
                sed "s|/var/log/azure|${root}/var/log/azure|g"
        )
        env -u HTTPS_PROXY -u https_proxy -u HTTP_PROXY -u http_proxy -u NO_PROXY -u no_proxy \
            CSE_HELPERS_FILEPATH="${root}/helpers.sh" EGRESS_AZ_ENVIRONMENT=AzurePublicCloud PROVISION_ALREADY_COMPLETE=false OUTBOUND_COMMAND="curl x" "$@" \
            bash -c "${block}"'
echo "exit=$?"
if [ -n "${REPORT_RETURN:-}" ] && [ ! -s "$1" ]; then echo "returned before the check finished"; fi
wait' _ "${root}/var/log/azure/cluster-provision.log"
        cat "${root}/var/log/azure/cluster-provision.log" 2>/dev/null
        rm -rf "${root}"
    }

    # Prints "ordered" when provision.complete is checked before provision.sh runs, the cloud name is
    # saved before the IMDS cache is deleted, and the check runs after provision.complete is written.
    egress_check_order() {
        rerun_check=$(grep -n '^PROVISION_ALREADY_COMPLETE=false$' "${CSE_START}" | cut -d: -f1)
        provision_run=$(grep -n '/opt/azure/containers/provision\.sh' "${CSE_START}" | cut -d: -f1)
        save=$(grep -n 'imds_instance_metadata_cache\.json 2>/dev/null' "${CSE_START}" | cut -d: -f1)
        cleanup=$(grep -n '^rm -f /opt/azure/containers/imds_instance_metadata_cache.json' "${CSE_START}" | cut -d: -f1)
        marker=$(grep -n '^touch /opt/azure/containers/provision.complete$' "${CSE_START}" | cut -d: -f1)
        check=$(grep -n 'checkEgressEndpoints "' "${CSE_START}" | cut -d: -f1)
        [ "${rerun_check}" -lt "${provision_run}" ] && [ "${save}" -lt "${cleanup}" ] && [ "${marker}" -lt "${check}" ] && echo ordered
    }

    It 'checks egress with the saved cloud name on a normal provisioning run'
        When call egress_check_with PRE_PROVISION_ONLY=false
        The line 1 of output should equal "exit=0"
        The line 2 of output should equal "checked cloud=AzurePublicCloud"
        The line 3 of output should equal "proxy=|||||"
    End

    It 'passes the cluster HTTP proxy settings to the probes'
        When call egress_check_with PRE_PROVISION_ONLY=false HTTP_PROXY_URLS=http://proxy.example:3128 HTTPS_PROXY_URLS=http://proxy.example:3128 NO_PROXY_URLS=localhost,169.254.169.254
        The line 1 of output should equal "exit=0"
        The line 3 of output should equal "proxy=http://proxy.example:3128|http://proxy.example:3128|http://proxy.example:3128|http://proxy.example:3128|localhost,169.254.169.254|localhost,169.254.169.254"
    End

    It 'detects a rerun when provision.complete already exists before provision.sh runs'
        When call provision_already_complete_with "true"
        The output should equal "already_complete=true"
    End

    It 'treats a missing provision.complete marker as a fresh provisioning run'
        When call provision_already_complete_with "false"
        The output should equal "already_complete=false"
    End

    It 'skips the check on a rerun when provision.complete already existed'
        When call egress_check_with PRE_PROVISION_ONLY=false PROVISION_ALREADY_COMPLETE=true
        The output should equal "exit=0"
    End

    It 'skips the check when no cloud name is available'
        When call egress_check_with PRE_PROVISION_ONLY=false EGRESS_AZ_ENVIRONMENT=
        The output should equal "exit=0"
    End

    It 'falls back to TARGET_ENVIRONMENT when a fresh run exits before IMDS is cached'
        When call egress_cloud_with "" IS_CUSTOM_CLOUD=false TARGET_ENVIRONMENT=AzurePublicCloud
        The output should equal "cloud=AzurePublicCloud"
    End

    It 'falls back to TARGET_ENVIRONMENT when IMDS cache JSON is malformed'
        When call egress_cloud_with "{not valid json" IS_CUSTOM_CLOUD=false TARGET_ENVIRONMENT=AzurePublicCloud
        The output should equal "cloud=AzurePublicCloud"
    End

    Describe 'preserves sovereign clouds from LOCATION when IMDS is not cached'
        Parameters
            "usnateast" "USNatCloud"
            "USNat West" "USNatCloud"
            "usseceast" "USSecCloud"
            "bleufrancecentral" "AzureBleuCloud"
            "deloscloudgermanycentral" "AzureGermanyCloud"
            "singaporenorth" "AzureSingaporeCloud"
        End

        It "maps LOCATION=$1 to $2 instead of AzurePublicCloud"
            When call egress_cloud_with "" IS_CUSTOM_CLOUD=false LOCATION="$1" TARGET_ENVIRONMENT=AzurePublicCloud
            The output should equal "cloud=$2"
        End
    End

    It 'uses TARGET_ENVIRONMENT instead of IMDS for custom-cloud nodes'
        When call egress_cloud_with '{"compute":{"azEnvironment":"AzurePublicCloud"}}' IS_CUSTOM_CLOUD=true TARGET_ENVIRONMENT=akscustom
        The output should equal "cloud=akscustom"
    End

    It 'prefers the IMDS cloud name over TARGET_ENVIRONMENT for non-custom clouds'
        When call egress_cloud_with '{"compute":{"azEnvironment":"AzureUSGovernmentCloud"}}' IS_CUSTOM_CLOUD=false TARGET_ENVIRONMENT=AzurePublicCloud
        The output should equal "cloud=AzureUSGovernmentCloud"
    End

    It 'returns before the check finishes, so CSE does not wait for it'
        When call egress_check_with PRE_PROVISION_ONLY=false STUB_DELAY=2 REPORT_RETURN=1
        The line 1 of output should equal "exit=0"
        The line 2 of output should equal "returned before the check finished"
        The line 3 of output should equal "checked cloud=AzurePublicCloud"
    End

    It 'skips the check for a pre-provision bake'
        When call egress_check_with PRE_PROVISION_ONLY=true
        The output should equal "exit=0"
    End

    It 'skips the check for a bootstrap-profile cluster without outbound access'
        When call egress_check_with PRE_PROVISION_ONLY=false BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER=myacr.azurecr.io
        The output should equal "exit=0"
    End

    It 'skips the check when no outbound command is configured'
        When call egress_check_with PRE_PROVISION_ONLY=false OUTBOUND_COMMAND=
        The output should equal "exit=0"
    End

    It 'never fails provisioning when the helpers cannot be loaded'
        When call egress_check_with PRE_PROVISION_ONLY=false CSE_HELPERS_FILEPATH=/nonexistent/helpers.sh
        The line 1 of output should equal "exit=0"
    End

    It 'saves the cloud name before the IMDS cache is deleted and checks after provision.complete'
        When call egress_check_order
        The output should equal "ordered"
    End
End
