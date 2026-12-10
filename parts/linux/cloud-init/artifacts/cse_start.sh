#!/bin/bash

CSE_STARTTIME=$(date)
CSE_STARTTIME_FORMATTED=$(date +"%F %T.%3N")
export CSE_STARTTIME_SECONDS=$(date -d "$CSE_STARTTIME_FORMATTED" +%s) # Export for child processes, used in early retry loop exits

EVENTS_LOGGING_DIR=/var/log/azure/Microsoft.Azure.Extensions.CustomScript/events/
mkdir -p $EVENTS_LOGGING_DIR
PROVISION_ALREADY_COMPLETE=false
if [ -f /opt/azure/containers/provision.complete ]; then
    PROVISION_ALREADY_COMPLETE=true
fi
# this is the "global" CSE execution timeout - we allow CSE to run for some time (default 15 minutes) before timeout will attempt to kill the script. We exit early from some of the retry loops using `check_cse_timeout` in `cse_helpers.sh`.`
timeout -k5s "${CSE_TIMEOUT:-15m}" /bin/bash /opt/azure/containers/provision.sh >> /var/log/azure/cluster-provision.log 2>&1
EXIT_CODE=$?
systemctl --no-pager -l status kubelet >> /var/log/azure/cluster-provision-cse-output.log 2>&1
OUTPUT=$(tail -c 3000 "/var/log/azure/cluster-provision.log")
KERNEL_STARTTIME=$(systemctl show -p KernelTimestamp | sed -e  "s/KernelTimestamp=//g" || true)
KERNEL_STARTTIME_FORMATTED=$(date -d "${KERNEL_STARTTIME}" +"%F %T.%3N" )
CLOUDINITLOCAL_STARTTIME=$(systemctl show cloud-init-local -p ExecMainStartTimestamp | sed -e "s/ExecMainStartTimestamp=//g" || true)
CLOUDINITLOCAL_STARTTIME_FORMATTED=$(date -d "${CLOUDINITLOCAL_STARTTIME}" +"%F %T.%3N" )
CLOUDINIT_STARTTIME=$(systemctl show cloud-init -p ExecMainStartTimestamp | sed -e "s/ExecMainStartTimestamp=//g" || true)
CLOUDINIT_STARTTIME_FORMATTED=$(date -d "${CLOUDINIT_STARTTIME}" +"%F %T.%3N" )
CLOUDINITFINAL_STARTTIME=$(systemctl show cloud-final -p ExecMainStartTimestamp | sed -e "s/ExecMainStartTimestamp=//g" || true)
CLOUDINITFINAL_STARTTIME_FORMATTED=$(date -d "${CLOUDINITFINAL_STARTTIME}" +"%F %T.%3N" )
NETWORKD_STARTTIME=$(systemctl show systemd-networkd -p ExecMainStartTimestamp | sed -e "s/ExecMainStartTimestamp=//g" || true)
NETWORKD_STARTTIME_FORMATTED=$(date -d "${NETWORKD_STARTTIME}" +"%F %T.%3N" )
GUEST_AGENT_STARTTIME=$(systemctl show walinuxagent.service -p ExecMainStartTimestamp | sed -e "s/ExecMainStartTimestamp=//g" || true)
GUEST_AGENT_STARTTIME_FORMATTED=$(date -d "${GUEST_AGENT_STARTTIME}" +"%F %T.%3N" )
KUBELET_START_TIME=$(systemctl show kubelet.service -p ExecMainStartTimestamp | sed -e "s/ExecMainStartTimestamp=//g" || true)
KUBELET_START_TIME_FORMATTED=$(date -d "${KUBELET_START_TIME}" +"%F %T.%3N" )
KUBELET_READY_TIME_FORMATTED="$(date -d "$(journalctl -u kubelet | grep NodeReady | cut -d' ' -f1-3)" +"%F %T.%3N")"
SYSTEMD_SUMMARY=$(systemd-analyze || true)
CSE_ENDTIME_FORMATTED=$(date +"%F %T.%3N")
# The name must stay digits-only for WALinuxAgent to collect it. A nanosecond
# timestamp plus the emitting process's PID is unique by construction: two live
# processes cannot share a PID, and two forks of date cannot share a nanosecond.
EVENTS_FILE_NAME="$(date +%s%N)${BASHPID}"
EXECUTION_DURATION=$(($(date +%s) - $(date -d "$CSE_STARTTIME" +%s)))
SCRIPTLESS_MODE="none"

if [ -f "/opt/azure/containers/scriptless-cse-overrides.txt" ]; then
    SCRIPTLESS_MODE="cse_cmd"
fi

if [ -f "/opt/azure/containers/aks-node-controller-nbc-cmd.sh" ]; then
    SCRIPTLESS_MODE="nbc_cse_cmd"
fi

JSON_STRING=$( jq -n \
                  --arg ec "$EXIT_CODE" \
                  --arg op "$OUTPUT" \
                  --arg er "" \
                  --arg ed "$EXECUTION_DURATION" \
                  --arg ks "$KERNEL_STARTTIME" \
                  --arg cinitl "$CLOUDINITLOCAL_STARTTIME" \
                  --arg cinit "$CLOUDINIT_STARTTIME" \
                  --arg cf "$CLOUDINITFINAL_STARTTIME" \
                  --arg ns "$NETWORKD_STARTTIME" \
                  --arg cse "$CSE_STARTTIME" \
                  --arg ga "$GUEST_AGENT_STARTTIME" \
                  --arg ss "$SYSTEMD_SUMMARY" \
                  --arg kubelet "$KUBELET_START_TIME" \
                  '{ExitCode: $ec, Output: $op, Error: $er, ExecDuration: $ed, KernelStartTime: $ks, CloudInitLocalStartTime: $cinitl, CloudInitStartTime: $cinit, CloudFinalStartTime: $cf, NetworkdStartTime: $ns, CSEStartTime: $cse, GuestAgentStartTime: $ga, SystemdSummary: $ss, BootDatapoints: { KernelStartTime: $ks, CSEStartTime: $cse, GuestAgentStartTime: $ga, KubeletStartTime: $kubelet }}' )
mkdir -p /var/log/azure/aks
echo $JSON_STRING | tee /var/log/azure/aks/provision.json

# The egress check below runs after this cache is deleted, so keep the cloud name it needs.
# Custom clouds (such as akscustom running on public-cloud VMs) must use the configured cloud name
# rather than IMDS. When IMDS is missing or unreadable on a fresh run, preserve sovereign clouds from
# LOCATION before falling back to TARGET_ENVIRONMENT, because GetCloudTargetEnv and aks-node-controller
# default USNat/USSec (and Bleu/Delos/Singapore in the parser) to AzurePublicCloud.
if [ "${IS_CUSTOM_CLOUD}" = "true" ]; then
    EGRESS_AZ_ENVIRONMENT="${TARGET_ENVIRONMENT}"
else
    EGRESS_AZ_ENVIRONMENT=$(jq -r '.compute.azEnvironment // empty' /opt/azure/containers/imds_instance_metadata_cache.json 2>/dev/null)
    if [ -z "${EGRESS_AZ_ENVIRONMENT}" ]; then
        EGRESS_LOCATION_NORMALIZED="${LOCATION//[[:space:]]/}"
        case "${EGRESS_LOCATION_NORMALIZED,,}" in
            usnat*) EGRESS_AZ_ENVIRONMENT="USNatCloud" ;;
            ussec*) EGRESS_AZ_ENVIRONMENT="USSecCloud" ;;
            bleu*) EGRESS_AZ_ENVIRONMENT="AzureBleuCloud" ;;
            delos*) EGRESS_AZ_ENVIRONMENT="AzureGermanyCloud" ;;
            singapore*) EGRESS_AZ_ENVIRONMENT="AzureSingaporeCloud" ;;
            *) EGRESS_AZ_ENVIRONMENT="${TARGET_ENVIRONMENT}" ;;
        esac
    fi
fi

# Cleanup cache file
rm -f /opt/azure/containers/imds_instance_metadata_cache.json || true

# messsage_string is here because GA only accepts strings in Message.
message_string=$( jq -n \
--arg EXECUTION_DURATION                  "${EXECUTION_DURATION}" \
--arg EXIT_CODE                           "${EXIT_CODE}" \
--arg KERNEL_STARTTIME_FORMATTED          "${KERNEL_STARTTIME_FORMATTED}" \
--arg CLOUDINITLOCAL_STARTTIME_FORMATTED  "${CLOUDINITLOCAL_STARTTIME_FORMATTED}" \
--arg CLOUDINIT_STARTTIME_FORMATTED       "${CLOUDINIT_STARTTIME_FORMATTED}" \
--arg CLOUDINITFINAL_STARTTIME_FORMATTED  "${CLOUDINITFINAL_STARTTIME_FORMATTED}" \
--arg NETWORKD_STARTTIME_FORMATTED        "${NETWORKD_STARTTIME_FORMATTED}" \
--arg GUEST_AGENT_STARTTIME_FORMATTED     "${GUEST_AGENT_STARTTIME_FORMATTED}" \
--arg KUBELET_START_TIME_FORMATTED        "${KUBELET_START_TIME_FORMATTED}" \
 --arg KUBELET_READY_TIME_FORMATTED       "${KUBELET_READY_TIME_FORMATTED}" \
 --arg SCRIPTLESS_MODE                    "${SCRIPTLESS_MODE}" \
 '{ExitCode: $EXIT_CODE, E2E: $EXECUTION_DURATION, KernelStartTime: $KERNEL_STARTTIME_FORMATTED, CloudInitLocalStartTime: $CLOUDINITLOCAL_STARTTIME_FORMATTED, CloudInitStartTime: $CLOUDINIT_STARTTIME_FORMATTED, CloudFinalStartTime: $CLOUDINITFINAL_STARTTIME_FORMATTED, NetworkdStartTime: $NETWORKD_STARTTIME_FORMATTED, GuestAgentStartTime: $GUEST_AGENT_STARTTIME_FORMATTED, KubeletStartTime: $KUBELET_START_TIME_FORMATTED, KubeletReadyTime: $KUBELET_READY_TIME_FORMATTED, ScriptlessMode: $SCRIPTLESS_MODE} | tostring'
)
# this clean up brings me no joy, but removing extra "\" and then removing quotes at the end of the string
# allows parsing to happening without additional manipulation
message_string=$(echo $message_string | sed 's/\\//g' | sed 's/^.\(.*\).$/\1/')

# arg names are defined by GA and all these are required to be correctly read by GA
# EventPid, EventTid are required to be int. No use case for them at this point.
EVENT_JSON=$( jq -n \
    --arg Timestamp     "${CSE_STARTTIME_FORMATTED}" \
    --arg OperationId   "${CSE_ENDTIME_FORMATTED}" \
    --arg Version       "1.23" \
    --arg TaskName      "AKS.CSE.cse_start" \
    --arg EventLevel    "${eventlevel}" \
    --arg Message       "${message_string}" \
    --arg EventPid      "0" \
    --arg EventTid      "0" \
    '{Timestamp: $Timestamp, OperationId: $OperationId, Version: $Version, TaskName: $TaskName, EventLevel: $EventLevel, Message: $Message, EventPid: $EventPid, EventTid: $EventTid}'
)
echo ${EVENT_JSON} > ${EVENTS_LOGGING_DIR}${EVENTS_FILE_NAME}.json


# force a log upload to the host after the provisioning script finishes
# if we failed, wait for the upload to complete so that we don't remove
# the VM before it finishes.
upload_logs() {
    # if the VHD has the AKS log collector installed, use it instead. Otherwise
    # fall back to WALA collector
    if test -x /opt/azure/containers/aks-log-collector.sh; then
        # Call AKS Log Collector
        /opt/azure/containers/aks-log-collector.sh >/var/log/azure/aks/cse-aks-log-collector.log 2>&1
    else
        # find the most recent version of WALinuxAgent and use it to collect logs per
        # https://supportability.visualstudio.com/AzureIaaSVM/_wiki/wikis/AzureIaaSVM/495009/Log-Collection_AGEX?anchor=manually-collect-logs
        PYTHONPATH=$(find /var/lib/waagent -name WALinuxAgent\*.egg | sort -rV | head -n1)
        python3 $PYTHONPATH -collect-logs -full >/dev/null 2>&1
        python3 /opt/azure/containers/provision_send_logs.py >/dev/null 2>&1
    fi
}
# Create the marker for the completed provisioning stage.
mkdir -p /opt/azure/containers
if [ "${PRE_PROVISION_ONLY}" = "true" ]; then
    # Stage 1: Create marker indicating Stage 2 is needed
    touch /opt/azure/containers/base_prep.complete
    echo "Stage 1 complete - kubelet configuration skipped, Stage 2 required" >> /var/log/azure/cluster-provision.log
    echo "Created base_prep.complete marker file" >> /var/log/azure/cluster-provision.log
fi
# provision.complete signals that this CSE run finished, so `aks-node-controller provision-wait`
# reports the result of a pre-provision run as well as a normal one. Image generalization removes
# it before capture, so a node created from the image never inherits it.
touch /opt/azure/containers/provision.complete

# Telemetry only: records the endpoints node-problem-detector checks. It runs after provision.complete and in
# the background, so it never delays kubelet, the aks-node-controller result, or the classic CSE exit, and it
# cannot change EXIT_CODE. It writes to the log rather than this script's stdout and stderr, so a caller that
# reads those pipes does not wait for it either.
# A bake has no node to report on, bootstrap-profile clusters have no outbound path by design,
# and a rerun on an already-provisioned node skips re-emitting boot telemetry.
if [ "${PRE_PROVISION_ONLY}" != "true" ] && [ "${PROVISION_ALREADY_COMPLETE}" != "true" ] && [ -n "${OUTBOUND_COMMAND}" ] && [ -z "${BOOTSTRAP_PROFILE_CONTAINER_REGISTRY_SERVER}" ] && [ -n "${EGRESS_AZ_ENVIRONMENT}" ]; then
    (
        # provision.sh exports curl's proxy variables only for itself, so set them here too. Otherwise a
        # cluster that reaches the internet only through its HTTP proxy records every endpoint as blocked.
        if [ -n "${HTTP_PROXY_URLS}" ]; then export HTTP_PROXY="${HTTP_PROXY_URLS}" http_proxy="${HTTP_PROXY_URLS}"; fi
        if [ -n "${HTTPS_PROXY_URLS}" ]; then export HTTPS_PROXY="${HTTPS_PROXY_URLS}" https_proxy="${HTTPS_PROXY_URLS}"; fi
        if [ -n "${NO_PROXY_URLS}" ]; then export NO_PROXY="${NO_PROXY_URLS}" no_proxy="${NO_PROXY_URLS}"; fi
        source "${CSE_HELPERS_FILEPATH:-/opt/azure/containers/provision_source.sh}" &&
            checkEgressEndpoints "${EGRESS_AZ_ENVIRONMENT}"
    ) >> /var/log/azure/cluster-provision.log 2>&1 &
fi

if [ "$EXIT_CODE" -ne 0 ]; then
    upload_logs
fi

exit "$EXIT_CODE"
