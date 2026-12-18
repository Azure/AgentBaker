cse_cmd_start_time=$(date +"%F %T.%3N");
cse_cmd_span_id=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n');
emit_cse_cmd_span() {
    cse_cmd_end_time=$(date +"%F %T.%3N");
    cse_cmd_boot_id="";
    if [ -r /proc/sys/kernel/random/boot_id ]; then read -r cse_cmd_boot_id < /proc/sys/kernel/random/boot_id || true; fi;
    cse_cmd_events_logging_dir="/var/log/azure/Microsoft.Azure.Extensions.CustomScript/events";
    cse_cmd_event_file_name="$(date +%s%N)${BASHPID:-$$}";
    cse_cmd_event_filter='{Timestamp: $startTime, OperationId: $endTime, Version: "1.23", TaskName: "AKS.CSE.cse_cmd", EventLevel: (if $exitCode == "0" then "Informational" else "Error" end), Message: ({bootId: $bootId, spanId: $spanId, parentSpanId: "", exitCode: $exitCode} | tojson), EventPid: "0", EventTid: "0"}';
    if ! cse_cmd_event=$(jq -cn --arg startTime "$cse_cmd_start_time" --arg endTime "$cse_cmd_end_time" --arg bootId "$cse_cmd_boot_id" --arg spanId "$cse_cmd_span_id" --arg exitCode "$1" "$cse_cmd_event_filter") ||
        ! mkdir -p "$cse_cmd_events_logging_dir" ||
        ! printf '%s\n' "$cse_cmd_event" > "$cse_cmd_events_logging_dir/$cse_cmd_event_file_name.json"; then
        printf '%s\n' 'ERROR: failed to write AKS.CSE.cse_cmd event' >&2;
    fi;
};
export "AKS_EVENT_PARENT_SPAN_ID=$cse_cmd_span_id";
trap 'emit_cse_cmd_span "$?"' EXIT;

echo $(date),$(hostname) > ${PROVISION_OUTPUT};
if [ -f "${INIT_AKS_CLOUD_FILEPATH}" ]; then
	"${INIT_AKS_CLOUD_FILEPATH}" >> /var/log/azure/cluster-provision.log 2>&1 || exit $?;
fi;
/usr/bin/nohup /bin/bash -c "/bin/bash /opt/azure/containers/provision_start.sh"
