"""Shared evidence model. Scheduler accounting is per thread, never per service."""

import collections
import datetime
import json
import math
import re

from events import ftrace_events


NETWORK_EVENTS = {
    "net_dev_xmit": "tx",
    "netif_receive_skb_entry": "rx",
    "netif_receive_skb_list_entry": "rx",
    "netif_rx_entry": "rx",
}


def utc_seconds(value):
    parsed = datetime.datetime.fromisoformat(value.replace("Z", "+00:00"))
    if parsed.tzinfo is None:
        raise ValueError("Evidence timestamps must include an explicit timezone")
    return parsed.timestamp()


def number(value):
    result = float(value)
    if not math.isfinite(result):
        raise ValueError("Non-finite timestamp or duration")
    return result


def analyze(bundle):
    metadata = json.loads((bundle / "metadata.json").read_text(encoding="utf-8"))
    if metadata.get("schema") != 1:
        raise ValueError("Unsupported capture schema")
    diagnostics = list(metadata.get("warnings", []))
    if metadata.get("status") != "stopped" or "finalized_at" not in metadata:
        diagnostics.append("Guest capture was not successfully finalized; results are partial.")
    clock = metadata["clock_start"]
    realtime_origin = number(clock["realtime"]) - number(clock["monotonic"])
    uncertainty = number(clock["sample_span_seconds"])
    end_clock = metadata.get("clock_end")
    if end_clock:
        end_origin = number(end_clock["realtime"]) - number(end_clock["monotonic"])
        if abs(end_origin - realtime_origin) > max(0.05, uncertainty):
            diagnostics.append("Realtime/monotonic mapping changed during capture.")
    readiness_path = bundle / "readiness.json"
    readiness = json.loads(readiness_path.read_text()) if readiness_path.exists() else None
    ready = None
    if readiness:
        if readiness["boot_id"] != metadata["boot_id"]:
            raise ValueError("Kubernetes BootID does not match the captured boot")
        ready = utc_seconds(readiness["transition_time"]) - realtime_origin
        if ready < 0:
            raise ValueError("NodeReady precedes the mapped boot origin")
        diagnostics.append(
            "Ready uses the kubelet-reported LastTransitionTime, not an exact "
            "apiserver acceptance timestamp. Cross-host clock error is not measured."
        )
    else:
        diagnostics.append("No Kubernetes readiness evidence; boot-to-Ready is unknown.")
    backend = metadata["backend"]
    if backend != "ftrace":
        raise ValueError(f"Unknown backend: {backend}")
    binary = metadata.get("ftrace_format") == "trace-cmd" or (bundle / "trace.dat").exists()
    stream = ftrace_events(bundle / ("trace.dat" if binary else "ftrace.txt"), diagnostics)
    stats_path = bundle / "ftrace-stats.json"
    if stats_path.exists():
        stats = json.loads(stats_path.read_text())
        for name, text in stats.items():
            if re.search(r"(?:overrun|dropped events|commit overrun):\s*[1-9]", text):
                diagnostics.append(f"Ring buffer loss reported in {name}.")

    threads = {}
    generations = collections.defaultdict(int)
    running = {}
    wakeups = {}
    lanes = collections.defaultdict(lambda: collections.defaultdict(float))
    counts = collections.Counter()
    first = last = None
    stream_last = None
    max_order_error = 0.0
    io_events = 0
    io_bins = collections.defaultdict(collections.Counter)
    network_bins = collections.defaultdict(collections.Counter)
    discontinuities = 0

    def thread(tid, comm):
        key = (tid, generations[tid])
        if key not in threads:
            threads[key] = {
                "tid": tid, "generation": key[1], "comm": comm,
                "cpu_seconds": 0.0, "runnable_seconds": 0.0,
                "switches": 0, "first": last, "last": last,
            }
        row = threads[key]
        if comm:
            row["comm"] = comm
        row["last"] = last
        return key, row

    def span(key, start, end):
        if end <= start or key[0] == 0:
            return
        threads[key]["cpu_seconds"] += end - start
        # Fixed 100 ms bins bound HTML size without claiming event-level rendering.
        for bucket in range(int(start * 10), math.ceil(end * 10)):
            occupied = min(end, (bucket + 1) / 10) - max(start, bucket / 10)
            if occupied > 0:
                lanes[key][bucket] += occupied

    for event in stream:
        t = number(event["t"])
        if t < 0:
            raise ValueError("Negative boot timestamp; check the trace clock mapping")
        if stream_last is not None and t < stream_last:
            max_order_error = max(max_order_error, stream_last - t)
            continue
        stream_last = t
        if event.get("gap"):
            running.clear()
            wakeups.clear()
            discontinuities += 1
        if ready is not None and t > ready:
            continue
        counts[event["name"]] += 1
        first = t if first is None else first
        last = t
        name, data, cpu = event["name"], event["data"], event["cpu"]
        if name == "sched_switch":
            match = re.search(
                r"prev_comm=(.*?) prev_pid=(\d+).*?prev_state=(\S+).*?"
                r"next_comm=(.*?) next_pid=(\d+)", data
            )
            if not match:
                raise ValueError(f"Unrecognized sched_switch fields: {data}")
            prev_comm, prev, state, next_comm, nxt = match.groups()
            prev, nxt = int(prev), int(nxt)
            prev_key, prev_row = thread(prev, prev_comm)
            next_key, next_row = thread(nxt, next_comm)
            if cpu in running:
                key, started = running[cpu]
                if key != prev_key:
                    discontinuities += 1
                else:
                    span(key, started, t)
            # A switch-out proves this task was running, even if its switch-in
            # was outside coverage. Do not retain an older pending wakeup.
            wakeups.pop(prev_key, None)
            # Linux TASK_RUNNING is 0; textual ftrace uses R or R+.
            if state in ("0", "R", "R+"):
                wakeups.setdefault(prev_key, t)
            if next_key in wakeups:
                next_row["runnable_seconds"] += t - wakeups.pop(next_key)
            running[cpu] = (next_key, t)
            prev_row["switches"] += 1
        elif name in ("sched_wakeup", "sched_wakeup_new"):
            match = re.search(r"comm=(.*?) pid=(\d+)", data)
            if match:
                key, _ = thread(int(match[2]), match[1])
                if key not in (value[0] for value in running.values()):
                    wakeups.setdefault(key, t)
        elif name == "sched_process_exit":
            match = re.search(r"(?:^| )pid=(\d+)", data)
            if match:
                tid = int(match[1])
                key = (tid, generations[tid])
                # The final switch-out can follow sched_process_exit.
                wakeups.pop(key, None)
        elif name == "sched_process_fork":
            match = re.search(r"child_comm=(.*?) child_pid=(\d+)", data)
            if match:
                tid = int(match[2])
                if (tid, generations[tid]) in threads:
                    old_key = (tid, generations[tid])
                    wakeups.pop(old_key, None)
                    for active_cpu, (key, _started) in list(running.items()):
                        if key == old_key:
                            del running[active_cpu]
                            discontinuities += 1
                    generations[tid] += 1
                thread(tid, match[1])
        elif name.startswith("block_"):
            io_events += 1
            io_bins[int(t * 10)][name] += 1
        elif name in NETWORK_EVENTS:
            network_bins[int(t * 10)][name] += 1
    if max_order_error:
        raise ValueError(
            f"Trace is not chronologically merged (up to {max_order_error:.6f}s). "
            "Merge per-CPU streams before import."
        )
    if discontinuities:
        diagnostics.append(
            f"{discontinuities} scheduler discontinuities; affected intervals were not charged."
        )
    if first is None:
        raise ValueError("No decoded events in the boot-to-Ready interval")
    stop = min(ready, stream_last) if ready is not None else last
    for key, started in running.values():
        span(key, started, stop)
    for key, started in wakeups.items():
        if key[0] and key in threads:
            threads[key]["runnable_seconds"] += max(0.0, stop - started)
    if not counts["sched_switch"]:
        diagnostics.append("No scheduler switches; CPU and runnable time are unavailable.")
    if io_events:
        diagnostics.append(
            "Block events are counted, not attributed to a thread or converted to "
            "I/O wait. Request merging and asynchronous I/O prevent naive attribution."
        )
    else:
        diagnostics.append("No block I/O events decoded; I/O activity is unknown.")
    enabled_events = {
        name.rsplit(":", 1)[-1]
        for name in metadata.get("enabled_events", [])
    }
    network_coverage = {
        direction: any(
            name in enabled_events or counts.get(name, 0) > 0
            for name, lane in NETWORK_EVENTS.items() if lane == direction
        )
        for direction in ("tx", "rx")
    }
    missing_network = [direction.upper() for direction, covered in network_coverage.items() if not covered]
    if missing_network:
        diagnostics.append(
            "Network " + "/".join(missing_network)
            + " tracing was not recorded or confirmed enabled; activity is unknown."
        )
    if any(network_coverage.values()):
        diagnostics.append(
            "Network bins count device TX/RX tracepoint events, not packets, delivery, "
            "request latency or network wait. Receive batching and multiple receive "
            "paths prevent packet accounting. Traffic includes Bastion/SSH and tracing "
            "control connections; gaps do not prove inactivity or a network problem."
        )
    if ready is not None and stream_last < ready:
        diagnostics.append(
            "Last trace event precedes Ready; capture end metadata must also be "
            "checked to distinguish inactivity from missing coverage."
        )
    diagnostics.append(
        "CPU/runnable values cover observed scheduler intervals only. Sleeping "
        "time is not classified as disk or network wait. Per-thread sums can "
        "overlap across CPUs; they are not additive boot phases."
    )
    milestones, services = semantic_evidence(
        bundle, realtime_origin, ready, stream_last,
    )
    command_start_path = bundle / "cse-command-start.json"
    if command_start_path.exists():
        command_start = json.loads(command_start_path.read_text(encoding="utf-8"))
        if command_start["boot_id"] != metadata["boot_id"]:
            raise ValueError("CSE command start belongs to a different boot")
        timestamp = number(command_start["start"])
        if timestamp < 0:
            raise ValueError("Invalid CSE command start timestamp")
        if ready is None or timestamp <= ready:
            milestones.append({
                "name": "CSE command start (cse_cmd.sh)",
                "t": timestamp,
                "source": "Boot-trace command entry /proc/uptime "
                          "(10 ms resolution; assumes no suspend)",
            })
        else:
            diagnostics.append("CSE command start occurs after Ready and was omitted.")
    else:
        diagnostics.append(
            "No measured CSE command entry (older capture or failed instrumentation); "
            "cse_start.sh entry is a later, separate milestone."
        )
    targeted = {}
    wait_path = bundle / "containerd-waits.json"
    if wait_path.exists():
        targeted["containerd_waits"] = json.loads(wait_path.read_text())
    csr_path = bundle / "bootstrap-csr.json"
    if csr_path.exists():
        targeted["bootstrap_csr"] = json.loads(csr_path.read_text())
        if targeted["bootstrap_csr"]["status"] != "available":
            diagnostics.append(
                "Bootstrap CSR diagnostics are " + targeted["bootstrap_csr"]["status"]
                + ": " + targeted["bootstrap_csr"]["error"]
            )
    cloud_path = bundle / "cloud-timings.jsonl"
    if cloud_path.exists():
        targeted["cloud_timings"] = []
        for line in cloud_path.read_text().splitlines():
            item = json.loads(line)
            start, end = number(item["start"]), number(item["end"])
            if start < 0 or end < start:
                raise ValueError("Invalid certificate timing interval")
            targeted["cloud_timings"].append(item)
            if item["exit_status"]:
                diagnostics.append(f"Certificate task {item['task']} exited with status {item['exit_status']}.")
    cse_task_path = bundle / "cse-task-timings.jsonl"
    cse_task_names = set()
    if cse_task_path.exists():
        cse_task_count = 0
        for line in cse_task_path.read_text(encoding="utf-8").splitlines():
            if not line:
                continue
            cse_task_count += 1
            if cse_task_count > 512:
                raise ValueError("CSE task timings exceed the 512-interval limit")
            item = json.loads(line)
            task = item.get("task") if isinstance(item, dict) else None
            if not isinstance(task, str) or not task.startswith("AKS.CSE.") or len(task) > 256:
                raise ValueError("Invalid CSE task name")
            start, end = number(item["start"]), number(item["end"])
            if end < start:
                raise ValueError("Invalid CSE task timing interval")
            if start < 0:
                diagnostics.append(f"CSE task {task} mapped before the boot origin and was omitted.")
                continue
            if ready is None or start <= ready:
                services.append({
                    "kind": "cse_task", "name": task, "start": start, "end": end,
                    "source": "Custom Script event Timestamp/OperationId mapped to monotonic "
                              "(node-local timestamps, 1 ms resolution; assumes no suspend)",
                })
                cse_task_names.add(task)
        if not cse_task_names:
            diagnostics.append(
                "No CSE event task timings were collected; task bars are limited to "
                "targeted cloud instrumentation."
            )
    else:
        diagnostics.append(
            "No CSE event task timings were collected; task bars are limited to "
            "targeted cloud instrumentation."
        )
    runtime_events = []
    runtime_path = bundle / "runtime-events.jsonl"
    if runtime_path.exists():
        for line in runtime_path.read_text(encoding="utf-8").splitlines():
            if not line:
                continue
            item = json.loads(line)
            if not isinstance(item, dict):
                raise ValueError("Invalid AKS.Runtime event record")
            if item.get("boot_id") != metadata["boot_id"]:
                raise ValueError("AKS.Runtime event belongs to a different boot")
            task = item.get("task")
            if not isinstance(task, str) or not task.startswith("AKS.Runtime.") or len(task) > 256:
                raise ValueError("Invalid AKS.Runtime event task name")
            kind = item.get("kind")
            if kind not in ("runtime_task", "runtime_event"):
                raise ValueError("Invalid AKS.Runtime event kind")
            source_file = item.get("source_file")
            source_path = item.get("source_path")
            if not isinstance(source_file, str) or not isinstance(source_path, str):
                raise ValueError("AKS.Runtime event provenance is missing")
            raw_event = item.get("event")
            if not isinstance(raw_event, dict):
                raise ValueError("AKS.Runtime event payload is missing")
            provenance = (
                f"GuestAgent event {source_file} "
                f"(Timestamp/OperationId mapped to monotonic; boot {metadata['boot_id']})"
            )
            if kind == "runtime_task":
                if item.get("start") is None or item.get("end") is None:
                    raise ValueError("AKS.Runtime interval has an unknown endpoint")
                start = number(item["start"])
                end = number(item["end"])
                if start < 0 or end <= start or not math.isfinite(start) or not math.isfinite(end):
                    raise ValueError("Invalid AKS.Runtime task interval")
                if ready is None or start <= ready:
                    services.append({
                        "kind": "runtime_task", "name": task,
                        "start": start, "end": end, "source": provenance,
                        "source_file": source_file, "source_path": source_path,
                        "boot_id": metadata["boot_id"],
                    })
            else:
                timestamp = item.get("time")
                if timestamp is None:
                    milestone_time = None
                    diagnostics.append(
                        f"AKS.Runtime event {task} in {source_file} has unknown timestamps."
                    )
                    milestones.append({
                        "kind": "runtime_event", "name": task, "t": milestone_time,
                        "source": provenance,
                        "source_file": source_file, "source_path": source_path,
                        "boot_id": metadata["boot_id"],
                    })
                else:
                    milestone_time = number(timestamp)
                    if milestone_time < 0 or not math.isfinite(milestone_time):
                        raise ValueError("Invalid AKS.Runtime point timestamp")
                    if ready is not None and milestone_time > ready:
                        diagnostics.append(
                            f"AKS.Runtime event {task} occurs after Ready and was omitted."
                        )
                    else:
                        milestones.append({
                            "kind": "runtime_event", "name": task, "t": milestone_time,
                            "source": provenance,
                            "source_file": source_file, "source_path": source_path,
                            "boot_id": metadata["boot_id"],
                        })
            runtime_events.append({
                "kind": kind, "name": task,
                "time": item.get("time"),
                "start": item.get("start"),
                "end": item.get("end"),
                "source_file": source_file, "source_path": source_path,
                "boot_id": metadata["boot_id"], "event": raw_event,
            })
    else:
        diagnostics.append(
            "No AKS.Runtime event timings were collected; runtime boot evidence is unavailable."
        )
    for item in targeted.get("cloud_timings", []):
        if item["task"] not in cse_task_names and (ready is None or item["start"] <= ready):
            services.append({
                "kind": "task", "name": item["task"], "start": item["start"], "end": item["end"],
                "source": f"init-aks-cloud.sh /proc/uptime (10 ms resolution; "
                          f"exit status {item['exit_status']}; assumes no suspend)",
            })
    if not targeted.get("cloud_timings"):
        diagnostics.append(
            "No targeted cloud certificate timings were collected; "
            "the certificate path may not have run or its instrumentation is unavailable."
        )
    milestones.insert(0, {"name": "Linux boot (clock origin)", "t": 0.0, "source": "clock mapping"})
    if ready is not None:
        milestones.append({
            "name": "First observed Ready=True transition", "t": ready,
            "source": "Kubernetes NodeCondition.LastTransitionTime",
        })
    services.sort(key=lambda service: (
        service.get("start") if service.get("start") is not None else
        service.get("active_start") if service.get("active_start") is not None else
        service.get("exec_exit") if service.get("exec_exit") is not None else
        float("inf"),
        service["name"],
    ))
    rows = sorted(
        (row for row in threads.values() if row["tid"]),
        key=lambda row: row["cpu_seconds"], reverse=True,
    )
    for row in rows:
        key = (row["tid"], row["generation"])
        row["cpu_bins"] = [[bucket / 10, value] for bucket, value in sorted(lanes[key].items())]
        row["observed_span_seconds"] = row["last"] - row["first"]
        if not counts["sched_switch"]:
            row["cpu_seconds"] = row["runnable_seconds"] = None
    return {
        "schema": 1, "metadata": metadata, "readiness": readiness,
        "ready_seconds": ready, "trace_first": first, "trace_last": stream_last,
        "clock_sample_uncertainty_seconds": uncertainty,
        "event_counts": dict(counts), "block_event_count": io_events,
        "io_bins": [[bucket / 10, dict(value)] for bucket, value in sorted(io_bins.items())],
        "network_bins": [
            [bucket / 10, dict(value)] for bucket, value in sorted(network_bins.items())
        ],
        "network_coverage": network_coverage,
        "network_event_directions": NETWORK_EVENTS,
        "threads": rows, "services": services, "milestones": milestones,
        "runtime_events": runtime_events,
        "targeted_diagnostics": targeted,
        "warnings": list(dict.fromkeys(diagnostics)),
    }


def semantic_evidence(bundle, origin, ready, trace_last):
    milestones, services = [], []
    path = bundle / "services.json"
    if path.exists():
        for unit in json.loads(path.read_text()):
            if "ExecMainStartTimestampMonotonic" not in unit:
                start = number(unit["start_monotonic_us"]) / 1e6
                active = number(unit["active_monotonic_us"]) / 1e6
                if start > 0 and (ready is None or start <= ready):
                    services.append({
                        "kind": "unit", "name": unit["name"], "start": start,
                        "active_start": active if active > 0 else None,
                        "active_end": None, "inactive": None, "exec_exit": None,
                        "active_state": "unknown", "sub_state": "",
                        "active_at_cutoff": False,
                        "source": "legacy systemctl data; stop-state timestamps unavailable",
                    })
                continue

            def monotonic_seconds(property_name):
                raw = unit.get(property_name, "0")
                if raw in (None, ""):
                    return None
                value = number(raw)
                if value < 0:
                    raise ValueError(f"Negative {property_name} for {unit['name']}")
                return value / 1e6 if value > 0 else None

            start = monotonic_seconds("ExecMainStartTimestampMonotonic")
            active_start = monotonic_seconds("ActiveEnterTimestampMonotonic")
            inactive = monotonic_seconds("InactiveEnterTimestampMonotonic")
            exec_exit = monotonic_seconds("ExecMainExitTimestampMonotonic")
            cutoff = ready if ready is not None else trace_last
            observed_events = [
                event for event in (start, active_start, exec_exit, inactive)
                if event is not None and (cutoff is None or event <= cutoff)
            ]
            if not observed_events:
                continue

            active_end = None
            active_at_cutoff = False
            if active_start is not None and cutoff is not None:
                if inactive is not None and inactive > active_start:
                    active_end = min(inactive, cutoff)
                    active_at_cutoff = inactive > cutoff
                elif unit.get("active_state") == "active":
                    active_end = cutoff
                    active_at_cutoff = True
                if active_end is not None and active_end <= active_start:
                    active_end = None
                    active_at_cutoff = False

            services.append({
                "kind": "unit", "name": unit["name"],
                "start": start, "active_start": active_start,
                "active_end": active_end, "inactive": inactive,
                "exec_exit": exec_exit,
                "active_state": unit.get("active_state", "unknown"),
                "sub_state": unit.get("sub_state", ""),
                "type": unit.get("type", ""),
                "remain_after_exit": unit.get("remain_after_exit", "no"),
                "active_at_cutoff": active_at_cutoff,
                "source": "systemctl show (most recent recorded invocation; "
                          "unit timestamps may not retain earlier restarts)",
            })
    path = bundle / "milestones.json"
    if path.exists():
        for item in json.loads(path.read_text()):
            if not item.get("source"):
                raise ValueError("An imported milestone needs its source/provenance")
            t = number(item["boot_seconds"]) if "boot_seconds" in item else (
                utc_seconds(item["timestamp"]) - origin
            )
            if t < 0:
                raise ValueError("Milestone precedes this boot")
            milestones.append({"name": item["name"], "t": t, "source": item["source"]})
    return milestones, services
