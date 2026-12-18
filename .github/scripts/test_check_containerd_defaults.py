import copy
import hashlib
import importlib.util
import io
import json
import os
import pathlib
import subprocess
import tarfile
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from unittest.mock import patch


SCRIPT = pathlib.Path(__file__).with_name("check_containerd_defaults.py")
SPEC = importlib.util.spec_from_file_location("check_containerd_defaults", SCRIPT)
gate = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(gate)


def components(version="2.3.7"):
    return {
        "Packages": [{
            "name": "containerd",
            "downloadURIs": {
                distro: {release: {"versionsV2": [{"latestVersion": version}]}}
                for distro, release in (
                    ("ubuntu", "r2404"), ("azurelinux", "v3.0"), ("windows", "ws2022"),
                )
            },
        }],
    }


class ChangeDetectionTests(unittest.TestCase):
    def test_groups_identical_linux_updates_and_ignores_windows(self):
        changes = gate.pin_changes(components(), components("2.3.8"))
        self.assertEqual({
            (("2.3.7",), ("2.3.8",)): [
                "azurelinux/v3.0/latestVersion", "ubuntu/r2404/latestVersion",
            ],
        }, changes)

    def test_unrelated_windows_and_metadata_changes_do_not_trigger(self):
        before = components()
        after = copy.deepcopy(before)
        variants = after["Packages"][0]["downloadURIs"]
        variants["windows"]["ws2022"]["versionsV2"][0]["latestVersion"] = "2.3.8"
        variants["ubuntu"]["r2404"]["versionsV2"][0]["renovateTag"] = "changed metadata"
        after["Packages"].insert(0, {"name": "runc"})
        self.assertEqual({}, gate.pin_changes(before, after))

    def test_version_array_reordering_does_not_trigger(self):
        before = components()
        entries = before["Packages"][0]["downloadURIs"]["ubuntu"]["r2404"]["versionsV2"]
        entries.append({"latestVersion": "2.0.0"})
        after = copy.deepcopy(before)
        after["Packages"][0]["downloadURIs"]["ubuntu"]["r2404"]["versionsV2"].reverse()
        self.assertEqual({}, gate.pin_changes(before, after))

    def test_added_removed_and_previous_pins_are_visible(self):
        before = components()
        before["Packages"][0]["downloadURIs"]["ubuntu"]["r2404"]["versionsV2"][0]["previousLatestVersion"] = "2.3.6"
        after = copy.deepcopy(before)
        variants = after["Packages"][0]["downloadURIs"]
        del variants["azurelinux"]
        variants["ubuntu"]["r2604"] = {"versionsV2": [{"latestVersion": "2.3.8"}]}
        variants["ubuntu"]["r2404"]["versionsV2"][0]["previousLatestVersion"] = "2.3.7"
        changes = gate.pin_changes(before, after)
        self.assertIn((("2.3.7",), ()), changes)
        self.assertIn(((), ("2.3.8",)), changes)
        self.assertIn((("2.3.6",), ("2.3.7",)), changes)

    def test_skip_is_not_guessed_as_an_image_inherited_version(self):
        self.assertEqual({}, gate.pin_changes(components("<SKIP>"), components("<SKIP>")))

    def test_revisions_use_stable_upstream_and_unknown_formats_fail(self):
        for pin in ("2.3.7", "v2.3.7", "2.3.7-6", "2.3.7-1.azl3", "2.3.7-1.cm2",
                    "2.3.7-ubuntu24.04u6"):
            self.assertEqual("2.3.7", gate.upstream_version(pin))
        for pin in ("latest", "2.3.7-rc.1", "2.3.7/../../bad", "",
                    "2.3.7-ubuntu24.04u6-rc.1", "2.3.7-1~beta", "2.3.7-1rc1"):
            with self.assertRaises(ValueError):
                gate.pin_changes(components(), components(pin))

    def test_missing_containerd_component_fails(self):
        with self.assertRaises(ValueError):
            gate.pin_changes(components(), {"Packages": []})


class GateTests(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        cwd = os.getcwd()
        os.chdir(self.directory.name)
        self.addCleanup(os.chdir, cwd)
        pathlib.Path("parts/common").mkdir(parents=True)
        pathlib.Path(".github").mkdir()
        self.write_pins("2.3.7")
        for args in (
            ["init", "--quiet"],
            ["add", "."],
            ["-c", "user.name=Test", "-c", "user.email=test@example.invalid",
             "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "base"],
        ):
            subprocess.run(["git"] + args, check=True, capture_output=True)
        self.base = subprocess.run(
            ["git", "rev-parse", "HEAD"], check=True, capture_output=True, text=True,
        ).stdout.strip()

    def write_pins(self, version):
        pathlib.Path(gate.COMPONENTS).write_text(json.dumps(components(version)), encoding="utf-8")

    def run_gate(self, *args, defaults=None):
        with (
            patch.object(gate, "capture_default", side_effect=lambda version, *_: (
                defaults if defaults is not None else f'version = 3\n# containerd {version}\n'
            )) as capture,
            redirect_stdout(io.StringIO()),
            redirect_stderr(io.StringIO()),
        ):
            result = gate.main(["--base", self.base, "--output", "evidence", *args])
        return result, capture

    def test_no_bump_uses_no_network_or_engine(self):
        result, capture = self.run_gate()
        self.assertEqual(0, result)
        capture.assert_not_called()
        self.assertFalse(pathlib.Path(gate.REVIEW).exists())

    def test_bump_requires_exact_current_checked_in_diff(self):
        self.write_pins("2.3.8")
        result, capture = self.run_gate()
        self.assertEqual(1, result)
        self.assertEqual(2, capture.call_count)  # Deduplicated across distros.
        generated = pathlib.Path("evidence/review.md").read_text(encoding="utf-8")
        self.assertIn("-# containerd 2.3.7", generated)
        self.assertIn("+# containerd 2.3.8", generated)
        self.assertIn(self.base, generated)
        self.assertTrue(pathlib.Path("evidence/containerd-2.3.8-linux-amd64.toml").exists())
        self.assertEqual(0, self.run_gate("--update")[0])
        self.assertEqual(generated, pathlib.Path(gate.REVIEW).read_text(encoding="utf-8"))
        self.assertEqual(0, self.run_gate()[0])
        self.write_pins("2.3.9")
        self.assertEqual(1, self.run_gate()[0])

    def test_identical_defaults_still_require_a_version_review(self):
        self.write_pins("2.3.7-2")
        self.assertEqual(1, self.run_gate(defaults="version = 3\n")[0])
        report = pathlib.Path("evidence/review.md").read_text(encoding="utf-8")
        self.assertIn("No generated-default changes.", report)
        self.assertIn("`2.3.7-2`", report)
        self.assertEqual(0, self.run_gate("--update", defaults="version = 3\n")[0])
        self.assertEqual(0, self.run_gate(defaults="version = 3\n")[0])

    def test_capture_failure_is_not_treated_as_no_diff(self):
        self.write_pins("2.3.8")
        with patch.object(gate, "capture_default", side_effect=RuntimeError("download failed")):
            with self.assertRaisesRegex(RuntimeError, "download failed"):
                gate.main(["--base", self.base, "--output", "evidence"])
        self.assertFalse(pathlib.Path(gate.REVIEW).exists())

    def test_ubuntu_rebuild_requires_report_even_when_upstream_is_unchanged(self):
        self.write_pins("2.3.7-ubuntu24.04u6")
        result, capture = self.run_gate()
        self.assertEqual(1, result)
        capture.assert_called_once()
        report = pathlib.Path("evidence/review.md").read_text(encoding="utf-8")
        self.assertIn("`2.3.7-ubuntu24.04u6`", report)
        self.assertIn("No generated-default changes.", report)
        self.assertEqual(0, self.run_gate("--update")[0])
        self.assertEqual(0, self.run_gate()[0])


class RenovateTests(unittest.TestCase):
    def test_containerd_cannot_automerge_after_later_rule_overrides(self):
        config = json.loads(SCRIPT.parents[1].joinpath("renovate.json").read_text())
        for package in ("moby-containerd", "containerd2"):
            for update in ("patch", "minor"):
                for datasource in ("custom.deb2404", "rpm"):
                    with self.subTest(package=package, update=update, datasource=datasource):
                        automerge = None
                        for rule in config["packageRules"]:
                            if package not in rule.get("matchPackageNames", [package]):
                                continue
                            if update not in rule.get("matchUpdateTypes", [update]):
                                continue
                            if datasource not in rule.get("matchDatasources", [datasource]):
                                continue
                            automerge = rule.get("automerge", automerge)
                        self.assertIs(False, automerge)


class CaptureTests(unittest.TestCase):
    def run_capture(self, checksum_valid=True, symlink=False, run_failure=False,
                    run_timeout=False, output="version = 4\n", version="2.3.7"):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        binary = b"test binary"
        archive = io.BytesIO()
        with tarfile.open(fileobj=archive, mode="w:gz") as target:
            member = tarfile.TarInfo("bin/containerd")
            if symlink:
                member.type = tarfile.SYMTYPE
                member.linkname = "/outside"
                target.addfile(member)
            else:
                member.size = len(binary)
                target.addfile(member, io.BytesIO(binary))
        data = archive.getvalue()
        prefix = "containerd" if version.startswith("1.6.") else "containerd-static"
        filename = f"{prefix}-{version}-linux-amd64.tar.gz"

        def fake_download(url, path):
            self.assertEqual(
                f"https://github.com/containerd/containerd/releases/download/v{version}/"
                f"{filename}" + (".sha256sum" if url.endswith(".sha256sum") else ""),
                url,
            )
            if url.endswith(".sha256sum"):
                digest = hashlib.sha256(data).hexdigest() if checksum_valid else "0" * 64
                path.write_text(f"{digest}  {filename}\n")
            else:
                path.write_bytes(data)

        def fake_run(command, **kwargs):
            if command[1] == "build":
                self.dockerfile = pathlib.Path(command[-1], "Dockerfile").read_text()
            if command[1] == "run" and run_failure:
                raise subprocess.CalledProcessError(1, command, stderr="config failed")
            if command[1] == "run" and run_timeout:
                raise subprocess.TimeoutExpired(command, 60)
            return subprocess.CompletedProcess(command, 0, stdout=output)

        with (
            patch.object(gate, "download", side_effect=fake_download),
            patch.object(gate.subprocess, "run", side_effect=fake_run) as execute,
        ):
            self.execute = execute
            value = gate.capture_default(version, "docker", pathlib.Path(directory.name) / "build")
        return value, execute

    def test_verified_binary_runs_isolated_and_image_is_cleaned(self):
        value, execute = self.run_capture()
        self.assertEqual("version = 4\n", value)
        command = execute.call_args_list[1].args[0]
        for flag in ("--network=none", "--read-only", "--cap-drop=ALL",
                     "--security-opt=no-new-privileges", "--platform=linux/amd64", "--pull=never"):
            self.assertIn(flag, command)
        self.assertEqual(["config", "default"], command[-2:])
        self.assertIn("FROM scratch\n", self.dockerfile)
        self.assertIn("USER 65534:65534\n", self.dockerfile)
        self.assertEqual("image", execute.call_args_list[-1].args[0][1])

    def test_existing_mariner_pin_uses_published_archive_and_pinned_libc(self):
        value, execute = self.run_capture(version="1.6.26", output="version = 2\n")
        self.assertEqual("version = 2\n", value)
        self.assertIn(f"FROM {gate.LEGACY_BASE}\n", self.dockerfile)
        self.assertRegex(gate.LEGACY_BASE, r"^docker.io/library/ubuntu@sha256:[0-9a-f]{64}$")
        self.assertIn("USER 65534:65534\n", self.dockerfile)
        command = execute.call_args_list[1].args[0]
        for flag in ("--network=none", "--read-only", "--cap-drop=ALL",
                     "--security-opt=no-new-privileges", "--platform=linux/amd64", "--pull=never"):
            self.assertIn(flag, command)
        self.assertEqual(["config", "default"], command[-2:])

    def test_checksum_mismatch_or_symlink_never_executes(self):
        for kwargs in ({"version": version, **failure}
                       for version in ("1.6.26", "2.3.7")
                       for failure in ({"checksum_valid": False}, {"symlink": True})):
            with self.subTest(**kwargs):
                with self.assertRaises(ValueError):
                    self.run_capture(**kwargs)
                self.execute.assert_not_called()

    def test_config_error_is_propagated_after_image_cleanup(self):
        with self.assertRaises(subprocess.CalledProcessError):
            self.run_capture(run_failure=True)
        self.assertEqual(["docker", "image", "rm"], self.execute.call_args_list[-1].args[0][:3])

    def test_timeout_removes_the_named_container_and_image(self):
        with self.assertRaises(subprocess.TimeoutExpired):
            self.run_capture(run_timeout=True)
        command = self.execute.call_args_list[1].args[0]
        container = command[command.index("--name") + 1]
        self.assertEqual(
            ["docker", "container", "rm", "--force", container],
            self.execute.call_args_list[2].args[0],
        )
        self.assertEqual(["docker", "image", "rm"], self.execute.call_args_list[-1].args[0][:3])

    def test_empty_output_is_not_accepted_as_unchanged_defaults(self):
        with self.assertRaisesRegex(ValueError, "did not emit a config version"):
            self.run_capture(output="")


if __name__ == "__main__":
    unittest.main()
