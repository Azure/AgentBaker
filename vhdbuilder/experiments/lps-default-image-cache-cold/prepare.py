#!/usr/bin/env python3
"""Test-only selected-image recipe derived from the qualified normal-cache source."""
import hashlib
import json
from pathlib import Path
import re
import urllib.request

BASE_COMMIT = "afb75d2ca61acbc9296f4e2520744357fd586204"
HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
REFERENCES = [
    "mcr.microsoft.com/containernetworking/cilium/cilium-distroless-init:v1.19.10-261107",
    "mcr.microsoft.com/containernetworking/cilium/cilium-distroless:v1.19.10-261107",
    "mcr.microsoft.com/containernetworking/v2/azure-cns:v1.8.18-1",
    "mcr.microsoft.com/containernetworking/v2/azure-ipam:v0.4.6-1",
    "mcr.microsoft.com/containernetworking/v2/azure-iptables-monitor:v0.0.10-1",
    "mcr.microsoft.com/containernetworking/v2/cilium-log-collector:v0.0.8-1",
    "mcr.microsoft.com/oss/v2/azure/ip-masq-agent-v2:v0.1.16-26",
]
ACCEPT = ", ".join([
    "application/vnd.oci.image.index.v1+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
    "application/vnd.oci.image.manifest.v1+json",
    "application/vnd.docker.distribution.manifest.v2+json",
])


def excluded_repositories():
    selected = {ref.rsplit(":", 1)[0] for ref in REFERENCES}
    return selected | {repo.replace("/v2/", "/") for repo in selected}


def repository(entry):
    reference = entry.get("downloadURL", entry.get("registry", ""))
    return reference.split("@", 1)[0].rsplit(":", 1)[0]


def filter_components(original, excluded):
    text = original.decode()
    decoder = json.JSONDecoder()
    removed = []
    for category in ("ContainerImages", "GPUContainerImages", "OCIArtifacts"):
        start = re.search(r'"' + category + r'":\s*(\[)', text).start(1)
        entries, length = decoder.raw_decode(text[start:])
        if not any(repository(item) in excluded for item in entries):
            continue
        cursor = start + 1
        keep = []
        for item in entries:
            while text[cursor].isspace() or text[cursor] == ",":
                cursor += 1
            _, size = decoder.raw_decode(text[cursor:])
            if repository(item) in excluded:
                removed.append(dict(category=category, entry=item))
            else:
                keep.append(text[cursor:cursor + size])
            cursor += size
        text = text[:start] + "[\n    " + ",\n    ".join(keep) + "\n  ]" + text[start + length:]
    return text.encode(), removed


def graph(reference):
    repository, tag = reference.removeprefix("mcr.microsoft.com/").rsplit(":", 1)

    def get(kind, identity):
        request = urllib.request.Request(
            f"https://mcr.microsoft.com/v2/{repository}/{kind}/{identity}",
            headers={"Accept": ACCEPT})
        with urllib.request.urlopen(request, timeout=30) as response:
            data = response.read()
        descriptor = dict(digest="sha256:" + hashlib.sha256(data).hexdigest(), size=len(data))
        if identity.startswith("sha256:") and descriptor["digest"] != identity:
            raise ValueError("registry metadata digest mismatch")
        return json.loads(data), descriptor

    index, index_descriptor = get("manifests", tag)
    if "manifests" in index:
        selected = [item for item in index["manifests"]
                    if item.get("platform", {}).get("os") == "linux"
                    and item.get("platform", {}).get("architecture") == "amd64"]
        if len(selected) != 1:
            raise ValueError("ambiguous platform")
        manifest, manifest_descriptor = get("manifests", selected[0]["digest"])
        if manifest_descriptor["size"] != selected[0]["size"]:
            raise ValueError("manifest descriptor size mismatch")
    else:
        manifest, manifest_descriptor = index, index_descriptor
    config, config_descriptor = get("blobs", manifest["config"]["digest"])
    if config_descriptor["size"] != manifest["config"]["size"]:
        raise ValueError("config descriptor size mismatch")
    if config["architecture"] != "amd64" or config["os"] != "linux":
        raise ValueError("wrong image platform")
    if not manifest["layers"] or len(config["rootfs"]["diff_ids"]) != len(manifest["layers"]):
        raise ValueError("incomplete layer metadata")
    chain_ids = []
    for diff_id in config["rootfs"]["diff_ids"]:
        chain_ids.append(diff_id if not chain_ids else "sha256:" + hashlib.sha256(
            (chain_ids[-1] + " " + diff_id).encode()).hexdigest())
    return dict(reference=reference, index=index_descriptor, manifest=manifest_descriptor,
                config=config_descriptor, layers=manifest["layers"],
                diff_ids=config["rootfs"]["diff_ids"], chain_ids=chain_ids)


def recipe(original):
    filtered, removed = filter_components(original, excluded_repositories())
    record = dict(
        schemaVersion=1, purpose="TEST-ONLY selected-image-cold default asynchronous prefetch",
        base_commit=BASE_COMMIT, base_vhd_build=193768187,
        inventory_readback="2026-11-30T16:33:27Z",
        original_components_sha256=hashlib.sha256(original).hexdigest(),
        excluded_repositories=sorted(excluded_repositories()), removed=removed,
        output_components_sha256=hashlib.sha256(filtered).hexdigest())
    return filtered, record


if __name__ == "__main__":
    # Emit metadata only; never pull layers, populate a runtime store, or mutate the recipe.
    print(json.dumps(dict(schemaVersion=1, platform="linux/amd64",
                          images=[graph(ref) for ref in REFERENCES]), indent=2))
