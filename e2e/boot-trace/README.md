# AKS node boot trace collection

This branch prepares experimental Linux VHD images and E2E scenarios that collect
first-boot tracing data. It does not generate or publish HTML reports; a separate
viewer repository consumes the collected artifacts.

## Scope

- Ubuntu 26.04 Minimal Gen2 x64 and Azure Linux 3 Gen2 x64 ftrace VHD paths.
- Fresh-node E2E capture matrices for 2-vCPU and 4-vCPU VM sizes.
- CA retrieval, CA update, Rust updater, and CSE task experiment markers.
- Raw bundle transfer, metadata, readiness, ftrace, diagnostics, and JUnit artifacts.

## Collection

Enable `runBootTraceE2E` or `runBootTraceE2E4CPU` in the manual VHD release pipeline.
The E2E stage publishes matrix fixtures and capture bundles as pipeline artifacts.
No standalone HTML report stage is run by this repository.
Alternatively, `runBootTraceCollectionE2E` runs one baseline capture per image.

The guest bundle includes files such as:

- `metadata.json`: backend, boot ID, kernel, and capture provenance.
- `readiness.json`: VM size and experiment/readiness configuration.
- `result.json`: collection status.
- `trace.dat` or `ftrace.txt`: kernel trace data.
- `cse-command-start.json`: CSE command entry marker.
- `cse-task-timings.jsonl`: per-task CSE timings.
- `cloud-timings.jsonl`: targeted cloud/CSE timings.
- `runtime-events.jsonl`: retained `AKS.Runtime.*` boot events and intervals.
- diagnostics and CSE datapoint JSON files.

### Runtime event format

`runtime-events.jsonl` is append-free evidence, with one JSON object per source
event file and occurrence:

- `boot_id` identifies the captured Linux boot.
- `source_file` and `source_path` preserve the GuestAgent event provenance.
- `event` retains only the GuestAgent event fields; `Message` is intentionally
  omitted because runtime messages may contain operational arguments.
- `task` is the original `TaskName`.
- `kind: "runtime_task"` with numeric `start` and `end` describes an interval
  from `Timestamp` to `OperationId`.
- `kind: "runtime_event"` with numeric `time` describes a punctual event.
- Missing or invalid timestamps use `time`, `start`, or `end` as `null`.
- Known boot seconds use the same realtime-to-monotonic mapping and boot origin
  as CSE task timings. Intervals and points remain distinct in `report.json`.

Periodic resource observations whose task names start with
`AKS.Runtime.cpu_usage_telemetry`, `AKS.Runtime.memory_telemetry`,
`AKS.Runtime.pressure_telemetry`, or
`AKS.Runtime.systemd_service_execution` are deliberately excluded; they are
samples, not known-duration boot tasks.

In `report.json`, interval occurrences appear in `services` as
`{"kind":"runtime_task", ...}` and punctual or timestamp-unknown occurrences
appear in `milestones` as `{"kind":"runtime_event", "t": ...}`. The top-level
`runtime_events` array retains normalized fields and bounded provenance for
offline consumers. Existing `schema: 1` fields remain unchanged for readers
that do not understand the new kind.

## Local preparation

```bash
python3 -B e2e/boot-trace/prepare_vhd.py --help
python3 -B e2e/boot-trace/prepare_matrix.py --help
python3 -B e2e/boot-trace/trace_boot.py collect --help
python3 -B e2e/boot-trace/trace_boot.py import-cse --help
```

Tracing changes boot behavior and adds overhead. Captures are experimental evidence,
not production performance verdicts. Bundle content contains operational metadata
and should remain private until reviewed.
