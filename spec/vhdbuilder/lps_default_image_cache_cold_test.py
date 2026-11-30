"""Focused offline regressions for the isolated selected-image-cold recipe."""
import copy
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[2]
EXPERIMENT = ROOT / "vhdbuilder/experiments/lps-default-image-cache-cold"
ARTIFACTS = ROOT / "parts/linux/cloud-init/artifacts"


def load(name):
    spec = importlib.util.spec_from_file_location(name, EXPERIMENT / (name + ".py"))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class ColdImageTests(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory(dir=os.environ["COLD_TEST_WORKDIR"])
        self.addCleanup(self.directory.cleanup)
        self.base = Path(self.directory.name)
        self.inventory = json.loads((EXPERIMENT / "expected-inventory.json").read_text())

    def test_recipe_removes_only_selected_repositories_and_native_aliases(self):
        prepare = load("prepare")
        original = subprocess.check_output(
            ["git", "show", prepare.BASE_COMMIT + ":parts/common/components.json"], cwd=ROOT)
        filtered, record = prepare.recipe(original)
        self.assertEqual(filtered, (ROOT / "parts/common/components.json").read_bytes())
        self.assertEqual(record, json.loads((EXPERIMENT / "cache-input-record.json").read_text()))
        before, after = json.loads(original), json.loads(filtered)
        for category in before:
            expected = [entry for entry in before[category]
                        if prepare.repository(entry) not in prepare.excluded_repositories()]
            self.assertEqual(after[category], expected, category)
        self.assertEqual([image["reference"] for image in self.inventory["images"]], prepare.REFERENCES)
        # All original non-selected prefetch/import inputs, including pause, remain unchanged.
        self.assertTrue(any("pause:" in entry["downloadURL"] for entry in after["ContainerImages"]))
        self.assertFalse(any(prepare.repository(entry) in prepare.excluded_repositories()
                             for category in ("ContainerImages", "GPUContainerImages", "OCIArtifacts")
                             for entry in after[category]))

    def test_selected_import_artifacts_and_gpu_aliases_are_also_excluded(self):
        prepare = load("prepare")
        selected = prepare.REFERENCES[2].rsplit(":", 1)[0]
        inputs = dict(ContainerImages=[], GPUContainerImages=[
            dict(downloadURL=selected.replace("/v2/", "/") + ":*")],
            OCIArtifacts=[dict(registry=selected + "@sha256:" + "a" * 64),
                          dict(registry="mcr.microsoft.com/unrelated/system:${version}")])
        filtered, removed = prepare.filter_components(json.dumps(inputs).encode(), prepare.excluded_repositories())
        self.assertEqual(len(removed), 2)
        self.assertEqual(json.loads(filtered), dict(
            ContainerImages=[], GPUContainerImages=[],
            OCIArtifacts=[dict(registry="mcr.microsoft.com/unrelated/system:${version}")]))

    def result(self):
        return dict(content=[], namespaces=[dict(name="k8s.io", snapshots=[])])

    def test_shared_layer_bytes_are_preserved_and_counted_once(self):
        observer = load("observe")
        result = self.result()
        layer = self.inventory["images"][0]["layers"][0]
        result["content"] = [dict(digest=layer["digest"], size=layer["size"])]
        actual = observer.qualify(self.inventory, result)
        self.assertTrue(actual["selected_cold"])
        self.assertEqual(actual["shared_layer_bytes"], layer["size"])
        self.assertEqual(actual["shared_layer_count"], 1)

    def test_complete_native_graph_is_not_cold_even_without_image_record_or_index(self):
        image = self.inventory["images"][0]
        result = self.result()
        result["content"] = [dict(digest=item["digest"], size=item["size"])
                             for item in [image["manifest"], image["config"], *image["layers"]]]
        actual = load("observe").qualify(self.inventory, result)
        self.assertFalse(actual["selected_cold"])
        self.assertTrue(actual["selected_images"][0]["native_graph_all_blobs_present"])
        self.assertFalse(actual["selected_images"][0]["final_committed_unpack_chain_present"])

    def test_final_committed_chain_in_any_namespace_rejects_cold_baseline(self):
        result = self.result()
        image = self.inventory["images"][0]
        result["namespaces"].append(dict(name="other", snapshots=[
            dict(Name=image["chain_ids"][-1], Kind="Committed")]))
        self.assertFalse(load("observe").qualify(self.inventory, result)["selected_cold"])
        result["namespaces"][-1]["snapshots"][0]["Name"] = image["chain_ids"][0]
        self.assertTrue(load("observe").qualify(self.inventory, result)["selected_cold"])

    def test_partial_or_mismatched_metadata_never_qualifies(self):
        observer = load("observe")
        for mutation in ("empty", "wrong-chain", "wrong-size"):
            inventory, result = copy.deepcopy(self.inventory), self.result()
            if mutation == "empty":
                inventory["images"] = []
            elif mutation == "wrong-chain":
                inventory["images"][0]["chain_ids"] = ["sha256:" + "f" * 64]
            else:
                layer = inventory["images"][0]["layers"][0]
                result["content"] = [dict(digest=layer["digest"], size=layer["size"] + 1)]
            with self.subTest(mutation=mutation), self.assertRaises(ValueError):
                observer.qualify(inventory, result)

    def observer_fixture(self):
        observer = load("observe")
        observer.BASE = self.base
        observer.ROOT = self.base / "containerd"
        observer.CONFIG = self.base / "config.toml"
        observer.CONFIG.write_text('version = 3\nimports = ["conf.d/*.toml"]\n')
        (self.base / "expected-inventory.json").write_text(json.dumps(self.inventory))
        blobs = observer.ROOT / "io.containerd.content.v1.content/blobs/sha256"
        blobs.mkdir(parents=True)
        (blobs / ("a" * 64)).write_bytes(b"not read")
        (observer.ROOT / "io.containerd.snapshotter.v1.overlayfs/snapshots/42").mkdir(parents=True)
        calls = []

        def metadata(argv, **kwargs):
            calls.append(argv)
            if argv[0] == "containerd":
                return (f'root = "{observer.ROOT}"\n[grpc]\naddress = "{observer.SOCKET}"\n'
                        '[plugins."io.containerd.cri.v1.images"]\n'
                        'snapshotter = "overlayfs"\n').encode()
            if "namespaces" in argv:
                return "k8s.io\n"
            if "info" in argv:
                return '{"Name":"unrelated","Parent":"","Kind":"Committed"}'
            if "snapshots" in argv:
                return "KEY PARENT KIND\nunrelated Committed\n"
            return "REF TYPE DIGEST SIZE\n"

        return observer, metadata, calls

    def test_effective_runtime_platform_override_and_legacy_snapshotters(self):
        observer = load("observe")
        for plugins in (
            {"io.containerd.cri.v1.images": {
                "snapshotter": "overlayfs", "runtime_platforms": {"runc": {"snapshotter": "native"}}},
             "io.containerd.cri.v1.runtime": {"containerd": {"default_runtime_name": "runc"}}},
            {"io.containerd.grpc.v1.cri": {"containerd": {
                "snapshotter": "overlayfs", "default_runtime_name": "runc",
                "runtimes": {"runc": {"snapshotter": "native"}}}}},
        ):
            self.assertEqual(observer.snapshotter_from_config({"plugins": plugins}), "native")
        self.assertIsNone(observer.snapshotter_from_config({}))

    def test_imported_socket_drift_rejects_v4_dump_without_grpc(self):
        observer = load("observe")
        imported = self.base / "import.toml"
        imported.write_text('[grpc]\naddress = "/other/containerd.sock"\n')
        with self.assertRaises(ValueError):
            observer.validate_socket({}, dict(imports=[str(imported)]))

    def test_capture_is_read_only_and_uses_effective_runtime_config(self):
        observer, metadata, calls = self.observer_fixture()
        original_read = Path.read_bytes

        def read_bytes(path):
            if "io.containerd.content" in str(path):
                self.fail("observer read content bytes")
            return original_read(path)

        with patch.object(observer.subprocess, "check_output", side_effect=metadata), \
                patch.object(Path, "read_bytes", read_bytes):
            result = observer.capture()
        self.assertTrue(result["valid"], result)
        self.assertTrue(result["selected_cold"])
        self.assertEqual(result["content"], [dict(digest="sha256:" + "a" * 64, size=8)])
        self.assertEqual(result["physical_snapshot_ids"], ["42"])
        self.assertTrue(any(cmd[0] == "containerd" and cmd[-2:] == ["config", "dump"] for cmd in calls))
        self.assertTrue(all(not {"pull", "fetch", "get", "mount", "unpack", "import", "remove", "delete"}
                            & set(cmd) for cmd in calls))

    def test_capture_errors_and_effective_import_drift_fail_closed(self):
        observer, metadata, _ = self.observer_fixture()

        def changed_runtime(argv, **kwargs):
            value = metadata(argv, **kwargs)
            return value.replace(b'overlayfs', b'native') if argv[0] == "containerd" else value

        for failure in (RuntimeError("query failed"), changed_runtime):
            with patch.object(observer.subprocess, "check_output", side_effect=failure):
                result = observer.capture()
            self.assertFalse(result["valid"])
            self.assertFalse(result["selected_cold"])

    def test_observations_never_overwrite_and_later_warmth_is_diagnostic(self):
        observer = load("observe")
        observer.BASE = self.base
        for phase, cold in (("before-prefetch", True), ("before-kubelet", False)):
            with patch("sys.argv", ["observe.py", phase]), \
                    patch.object(observer, "capture", return_value=dict(valid=True, selected_cold=cold)):
                self.assertEqual(observer.main(), 0)
                target = self.base / (phase + ".json")
                previous = target.read_bytes()
                self.assertEqual(target.stat().st_mode & 0o777, 0o600)
                with self.assertRaises(FileExistsError):
                    observer.main()
                self.assertEqual(target.read_bytes(), previous)
        self.assertTrue(json.loads((self.base / "before-prefetch.json").read_text())["selected_cold"])
        self.assertFalse(json.loads((self.base / "before-kubelet.json").read_text())["selected_cold"])

    def test_baseline_finishes_before_unchanged_async_dispatch_for_json_and_nbc(self):
        source = (ARTIFACTS / "cse_helpers.sh").read_text()
        body = source[source.index("prepullImages() ("):source.index("\n)\n", source.index("prepullImages() (")) + 3]
        body = body.replace("/opt/azure/containers/lps-default-image-cache-cold", str(self.base))
        main = (ARTIFACTS / "cse_main.sh").read_text()
        launch_end = main.index("\n", main.index('logs_to_events "AKS.CSE.prepullImages.launch"'))
        launch = main[main.index("checkServiceHealth containerd"):launch_end]
        launch = launch.replace("/opt/azure/containers/lps-default-image-cache-cold", str(self.base))
        (self.base / "hooks.sh").write_text('lpsColdObserve() { echo "capture:$1"; }\n')
        for mode in ("json", "nbc", "unsupported"):
            script = body + """
timeout() { shift 3; "$@"; }
systemd-run() { printf 'dispatch:%s\\n' "$*"; }
checkServiceHealth() { return 0; }
logs_to_events() { printf 'event:%s\\n' "$1"; shift; "$@"; }
""" + launch
            result = subprocess.run(
                ["bash", "-c", script], capture_output=True, text=True, check=False,
                env={**os.environ, "ANC_IMAGE_CACHE_MODE": mode,
                     "ANC_IMAGE_CACHE_INPUT": "/private bootstrap file", "ANC_SELECTED_BIN_PATH": "/selected/anc",
                     "ENABLE_NETWORKING_IMAGE_CACHE": "false"})
            self.assertEqual(result.returncode, 0, result.stderr)
            if mode == "unsupported":
                self.assertNotIn("capture:", result.stdout)
                self.assertNotIn("dispatch:", result.stdout)
                continue
            self.assertLess(result.stdout.index("capture:before-prefetch"),
                            result.stdout.index("event:AKS.CSE.prepullImages.launch"))
            self.assertLess(result.stdout.index("capture:before-prefetch"), result.stdout.index("dispatch:"))
            self.assertIn("--unit=aks-image-prefetch", result.stdout)
            self.assertIn("--property=RuntimeMaxSec=330", result.stdout)
            self.assertIn("/selected/anc prepull-images --source image-cache", result.stdout)
            self.assertNotIn("--wait", result.stdout)
            self.assertNotIn("Before=", result.stdout)

    def test_kubelet_observation_retains_original_boundary_without_a_wait(self):
        source = (ARTIFACTS / "cse_config_kubelet.sh").read_text()
        self.assertLess(source.index("image import"), source.index("lpsColdObserve before-kubelet"))
        self.assertLess(source.index("lpsColdObserve before-kubelet"),
                        source.index("systemctlEnableAndStartNoBlock kubelet"))
        main = (ARTIFACTS / "cse_main.sh").read_text()
        self.assertLess(main.index("checkServiceHealth containerd"),
                        main.index('logs_to_events "AKS.CSE.prepullImages.launch"'))
        self.assertLess(main.index('logs_to_events "AKS.CSE.prepullImages.launch"'),
                        main.index('logs_to_events "AKS.CSE.ensureKubelet"'))

    def test_observer_timeout_is_bounded_and_fail_open(self):
        hooks = (EXPERIMENT / "hooks.sh").read_text()
        result = subprocess.run(["bash", "-c", hooks + """
timeout() { printf '%s\\n' "$*"; return 124; }
lpsColdObserve before-prefetch
"""], capture_output=True, text=True, check=False)
        self.assertEqual(result.returncode, 0)
        self.assertIn("--signal=TERM --kill-after=2s 20s bash -c", result.stdout)
        self.assertIn("evidence invalid, provisioning continues", result.stdout)

    def test_observer_waits_for_active_runtime_and_rejects_failed_runtime(self):
        hooks = (EXPERIMENT / "hooks.sh").read_text()
        for state in ("delayed", "failed"):
            with self.subTest(state=state):
                ready = self.base / ("ready-" + state)
                scripts = {
                    "systemctl": """
if [ "$1" = is-active ]; then
    [ -f "$COLD_TEST_READY" ] && exit 0
    [ "$COLD_TEST_RUNTIME" = delayed ] && touch "$COLD_TEST_READY"
    exit 1
fi
[ "$1" = is-failed ] && [ "$COLD_TEST_RUNTIME" = failed ]
""",
                    "sleep": "exit 0\n",
                    "python3": """
[ -f "$COLD_TEST_READY" ] || exit 9
printf 'observer:%s\\n' "$*"
""",
                }
                for name, script in scripts.items():
                    target = self.base / name
                    target.write_text("#!/bin/bash\n" + script)
                    target.chmod(0o700)
                result = subprocess.run(
                    ["bash", "-c", hooks + "\nlpsColdObserve before-prefetch\n"],
                    env={**os.environ, "PATH": str(self.base) + ":" + os.environ["PATH"],
                         "COLD_TEST_READY": str(ready), "COLD_TEST_RUNTIME": state},
                    capture_output=True, text=True, timeout=25, check=False)
                self.assertEqual(result.returncode, 0, result.stderr)
                if state == "delayed":
                    self.assertIn("observer:", result.stdout)
                    self.assertNotIn("evidence invalid", result.stdout)
                else:
                    self.assertNotIn("observer:", result.stdout)
                    self.assertIn("evidence invalid", result.stdout)

    def test_provenance_export_and_worker_algorithm_are_preserved(self):
        prepare = load("prepare")
        baseline = json.loads(subprocess.check_output(
            ["git", "show", prepare.BASE_COMMIT + ":vhdbuilder/packer/vhd-image-builder-base.json"], cwd=ROOT))
        current = json.loads((ROOT / "vhdbuilder/packer/vhd-image-builder-base.json").read_text())
        current["provisioners"] = [item for item in current["provisioners"]
                                  if not item.get("source", "").startswith(
                                      "vhdbuilder/experiments/lps-default-image-cache-cold/")]
        self.assertEqual(current, baseline)
        for path in ("go.mod", "go.sum", "aks-node-controller/imagecache.go",
                     "image-fetcher/pull.go", "image-fetcher/registry.go"):
            self.assertEqual(subprocess.check_output(["git", "diff", prepare.BASE_COMMIT, "--", path], cwd=ROOT), b"")
        for artifact in ("observe.py", "hooks.sh", "expected-inventory.json", "cache-input-record.json"):
            packer = (ROOT / "vhdbuilder/packer/vhd-image-builder-base.json").read_text()
            self.assertIn(f'"destination": "/home/packer/lps-cold-{artifact}"', packer)


if __name__ == "__main__":
    unittest.main()
