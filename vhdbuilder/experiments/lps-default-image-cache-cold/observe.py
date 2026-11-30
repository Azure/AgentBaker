#!/usr/bin/env python3
"""Read-only, fail-closed coldness evidence; never read layer bytes or change runtime state."""
import datetime
import glob
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
import time
import tomllib

BASE = Path("/opt/azure/containers/lps-default-image-cache-cold")
ROOT = Path("/var/lib/containerd")
SNAPSHOTTER = "overlayfs"
SOCKET = "/run/containerd/containerd.sock"
CONFIG = Path("/etc/containerd/config.toml")


def stamp():
    return dict(
        observed_at=datetime.datetime.now(datetime.timezone.utc).isoformat(),
        monotonic_ns=time.monotonic_ns(),
        boottime_ns=time.clock_gettime_ns(time.CLOCK_BOOTTIME),
        boot_id=Path("/proc/sys/kernel/random/boot_id").read_text().strip())


def snapshotter_from_config(config):
    plugins = config.get("plugins", {})
    if "io.containerd.cri.v1.images" in plugins:
        images = plugins["io.containerd.cri.v1.images"]
        runtime = plugins.get("io.containerd.cri.v1.runtime", {}).get("containerd", {})
        override = images.get("runtime_platforms", {}).get(runtime.get("default_runtime_name"), {})
        return override.get("snapshotter") or images.get("snapshotter")
    cri = plugins.get("io.containerd.grpc.v1.cri", {}).get("containerd", {})
    override = cri.get("runtimes", {}).get(cri.get("default_runtime_name"), {})
    return override.get("snapshotter") or cri.get("snapshotter")


def validate_socket(config, effective):
    # Current v4 dumps omit grpc; retain the raw address and reject imported drift.
    inputs = [config, effective]
    for pattern in effective.get("imports", []):
        path = Path(pattern)
        if not path.is_absolute():
            path = CONFIG.parent / path
        for name in sorted(glob.glob(str(path))):
            inputs.append(tomllib.loads(Path(name).read_text()))
    if (any(item.get("grpc", {}).get("address", SOCKET) != SOCKET for item in inputs) or
            os.environ.get("CONTAINERD_SOCKET", SOCKET) != SOCKET or
            os.environ.get("CONTAINERD_NAMESPACE", "k8s.io") != "k8s.io"):
        raise ValueError("unqualified containerd address or namespace")


def qualify(inventory, result):
    if inventory.get("schemaVersion") != 1 or inventory.get("platform") != "linux/amd64":
        raise ValueError("unqualified inventory")
    images = inventory["images"]
    if len(images) != 7 or len({image["reference"] for image in images}) != 7:
        raise ValueError("incomplete selected inventory")
    content = {item["digest"]: item["size"] for item in result["content"]}
    committed = {
        snapshot["Name"]
        for namespace in result["namespaces"] for snapshot in namespace["snapshots"]
        if snapshot["Kind"] == "Committed"
    }
    selected = []
    shared = {}
    for image in images:
        if not image["layers"] or len(image["diff_ids"]) != len(image["layers"]):
            raise ValueError("incomplete layer metadata")
        chains = []
        for diff_id in image["diff_ids"]:
            if not re.fullmatch(r"sha256:[0-9a-f]{64}", diff_id):
                raise ValueError("invalid diff ID")
            chains.append(diff_id if not chains else "sha256:" + hashlib.sha256(
                (chains[-1] + " " + diff_id).encode()).hexdigest())
        if image["chain_ids"] != chains:
            raise ValueError("invalid unpack chain metadata")
        descriptors = [image["manifest"], image["config"], *image["layers"]]
        for descriptor in [image["index"], *descriptors]:
            digest = descriptor["digest"]
            if not re.fullmatch(r"sha256:[0-9a-f]{64}", digest) or descriptor["size"] <= 0:
                raise ValueError("invalid content descriptor")
            if digest in content and content[digest] != descriptor["size"]:
                raise ValueError("selected descriptor size mismatch")
        present = [layer for layer in image["layers"] if layer["digest"] in content]
        shared.update({layer["digest"]: layer["size"] for layer in present})
        selected.append(dict(
            reference=image["reference"],
            # Stat-only presence is conservative: never assert a readable/hash-verified graph.
            native_graph_all_blobs_present=all(item["digest"] in content for item in descriptors),
            final_committed_unpack_chain_present=chains[-1] in committed,
            present_layer_count=len(present), total_layer_count=len(image["layers"]),
            present_layer_bytes=sum(item["size"] for item in present),
            missing_native_digests=sorted({item["digest"] for item in descriptors} - content.keys())))
    return dict(
        selected_images=selected, shared_layer_digests=sorted(shared),
        shared_layer_count=len(shared), shared_layer_bytes=sum(shared.values()),
        selected_cold=all(not image["native_graph_all_blobs_present"] and
                          not image["final_committed_unpack_chain_present"] for image in selected))


def capture():
    result = dict(schemaVersion=1, **stamp(), containerd_root=str(ROOT),
                  snapshotter=SNAPSHOTTER, containerd_socket=SOCKET,
                  content=[], namespaces=[], errors=[])

    def command(*args):
        return subprocess.check_output(
            ["ctr", "--address", SOCKET, "--timeout", "3s", *args], text=True, timeout=4,
            stderr=subprocess.DEVNULL).strip()

    try:
        config_bytes = CONFIG.read_bytes()
        result["containerd_config_sha256"] = hashlib.sha256(config_bytes).hexdigest()
        # Use the installed runtime's effective configuration, including its default imports.
        effective = subprocess.check_output(
            ["containerd", "--config", str(CONFIG), "config", "dump"],
            stderr=subprocess.DEVNULL, timeout=4)
        result["containerd_effective_config_sha256"] = hashlib.sha256(effective).hexdigest()
        config = tomllib.loads(effective.decode())
        validate_socket(tomllib.loads(config_bytes.decode()), config)
        if (config.get("root") != str(ROOT) or
                snapshotter_from_config(config) != SNAPSHOTTER):
            raise ValueError("unqualified containerd root, socket or snapshotter")
        inventory_bytes = (BASE / "expected-inventory.json").read_bytes()
        result["expected_inventory_sha256"] = hashlib.sha256(inventory_bytes).hexdigest()
        inventory = json.loads(inventory_bytes)
        blobs = ROOT / "io.containerd.content.v1.content" / "blobs" / "sha256"
        # Stat only: no open/hash/get of content blobs, including shared layers.
        for blob in sorted(blobs.iterdir()):
            info = blob.lstat()
            if not stat.S_ISREG(info.st_mode) or not re.fullmatch(r"[0-9a-f]{64}", blob.name):
                raise ValueError("unexpected content-store entry")
            result["content"].append(dict(digest="sha256:" + blob.name, size=info.st_size))
        namespaces = command("namespaces", "list", "--quiet").splitlines()
        if "k8s.io" not in namespaces:
            raise ValueError("missing CRI namespace")
        for namespace in namespaces:
            entry = dict(name=namespace, images=command("-n", namespace, "images", "list"),
                         snapshots=[], snapshot_listing=command(
                             "-n", namespace, "snapshots", "--snapshotter", SNAPSHOTTER, "list"))
            result["namespaces"].append(entry)
            lines = entry["snapshot_listing"].splitlines()
            if not lines or lines[0].split() != ["KEY", "PARENT", "KIND"]:
                raise ValueError("unrecognized snapshot listing")
            for line in lines[1:]:
                key = line.split()[0]
                info = json.loads(command("-n", namespace, "snapshots", "--snapshotter",
                                          SNAPSHOTTER, "info", key))
                if info.get("Name") != key or info.get("Kind") not in {"Committed", "Active", "View"}:
                    raise ValueError("unrecognized snapshot metadata")
                entry["snapshots"].append(info)
        result["physical_snapshot_ids"] = sorted(
            item.name for item in (ROOT / "io.containerd.snapshotter.v1.overlayfs" / "snapshots").iterdir()
            if item.is_dir())
        result.update(qualify(inventory, result))
    except Exception as exc:
        result["errors"].append(type(exc).__name__)
    result["finished"] = stamp()
    result["valid"] = not result["errors"]
    if not result["valid"]:
        result["selected_cold"] = False
    return result


def main():
    phase = sys.argv[1]
    if phase not in {"before-prefetch", "before-kubelet"}:
        raise ValueError("invalid observation phase")
    os.umask(0o077)
    result = capture()
    result.update(phase=phase, native_mode=os.environ.get("ANC_IMAGE_CACHE_MODE"))
    # Never overwrite earlier evidence on CSE retries.
    with (BASE / (phase + ".json")).open("x") as stream:
        json.dump(result, stream, sort_keys=True)
        stream.write("\n")
    return 0 if result["valid"] else 1


if __name__ == "__main__":
    sys.exit(main())
