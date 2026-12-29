import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

SPEC = importlib.util.spec_from_file_location(
    "resolve_acl_release", Path(__file__).resolve().parents[1] / "resolve-acl-release.py"
)
resolver = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(resolver)


class ResolutionTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.metadata = Path(self.temp.name) / "recorded.json"
        environment = patch.dict(os.environ, {
            "ACL_REQUESTED_AMD64_VERSION": "latest",
            "ACL_REQUESTED_ARM64_VERSION": "latest",
            "PACKER_BUILD_LOCATION": "westus3",
            "SYSTEM_PIPELINESTARTTIME": "2026-12-03 00:00:00+00:00",
            "PUBLISHER_BASE_IMAGE_VERSION_JSON": str(self.metadata),
        }, clear=True)
        environment.start()
        self.addCleanup(environment.stop)

    def run_main(self, versions):
        def gallery(command, **_kwargs):
            arch = command[command.index("--gallery-image-definition") + 1].removeprefix("acl-3.0-")
            return subprocess.CompletedProcess(command, 0, json.dumps([
                {"publishedDate": "2026-12-02T00:00:00Z", **version} for version in versions[arch]
            ]))

        with patch.object(resolver.subprocess, "run", side_effect=gallery), \
             contextlib.redirect_stdout(io.StringIO()) as output:
            status = resolver.main()
        return status, output.getvalue()

    def test_freezes_newest_common_numeric_id_not_highest_date(self):
        status, output = self.run_main({
            "amd64": [
                {"name": "20261231.9.99", "excludeFromLatest": False},
                {"name": "20261130.10.0", "excludeFromLatest": False},
                {"name": "20261202.11.0", "excludeFromLatest": False},
            ],
            "arm64": [
                {"name": "20261231.9.99", "excludeFromLatest": False},
                {"name": "20261201.10.1", "excludeFromLatest": False},
            ],
        })
        self.assertEqual(status, 0)
        self.assertIn("variable=ID;isOutput=true]10", output)
        self.assertIn("variable=AMD64_VERSION;isOutput=true]20261130.10.0", output)
        self.assertIn("variable=ARM64_VERSION;isOutput=true]20261201.10.1", output)
        self.assertNotIn("20261231", output)

    def test_selects_each_architectures_highest_unhidden_counter(self):
        status, output = self.run_main({
            "amd64": [
                {"name": "20261203.10.2", "excludeFromLatest": False},
                {"name": "20261201.10.10", "excludeFromLatest": False},
                {"name": "20261204.10.11", "excludeFromLatest": True},
            ],
            "arm64": [
                {"name": "20261202.10.1", "excludeFromLatest": False},
                {"name": "20261201.10.3", "excludeFromLatest": False},
            ],
        })
        self.assertEqual(status, 0)
        self.assertIn("variable=AMD64_VERSION;isOutput=true]20261201.10.10", output)
        self.assertIn("variable=ARM64_VERSION;isOutput=true]20261201.10.3", output)

    def test_hidden_or_missing_member_rolls_both_architectures_back(self):
        for arch in ("amd64", "arm64"):
            for unavailable in ([], [{"name": "20261202.10.0", "excludeFromLatest": True}]):
                versions = {
                    "amd64": [{"name": "20261130.9.0", "excludeFromLatest": False},
                              {"name": "20261201.10.1", "excludeFromLatest": False}],
                    "arm64": [{"name": "20261201.9.2", "excludeFromLatest": False},
                              {"name": "20261202.10.3", "excludeFromLatest": False}],
                }
                versions[arch] = versions[arch][:1] + unavailable
                with self.subTest(arch=arch, unavailable=unavailable):
                    status, output = self.run_main(versions)
                    self.assertEqual(status, 0)
                    self.assertIn("variable=ID;isOutput=true]9", output)
                    self.assertIn("variable=AMD64_VERSION;isOutput=true]20261130.9.0", output)
                    self.assertIn("variable=ARM64_VERSION;isOutput=true]20261201.9.2", output)

    def test_legacy_unpaired_ids_and_empty_gallery_fail_without_outputs(self):
        for versions in [
            {"amd64": [{"name": "20261116.1258825.0", "excludeFromLatest": False}],
             "arm64": [{"name": "20261116.1258830.0", "excludeFromLatest": False}]},
            {"amd64": [], "arm64": []},
        ]:
            with self.subTest(versions=versions):
                status, output = self.run_main(versions)
                self.assertEqual(status, 1)
                self.assertIn("No published ACL release", output)
                self.assertNotIn("task.setvariable", output)

    def test_requires_explicit_boolean_false_visibility(self):
        for visibility in [True, None, 0, "false"]:
            with self.subTest(visibility=visibility):
                status, output = self.run_main({
                    "amd64": [{"name": "20261201.10.0", "excludeFromLatest": False}],
                    "arm64": [{"name": "20261202.10.1", "excludeFromLatest": visibility}],
                })
                self.assertEqual(status, 1)
                self.assertNotIn("task.setvariable", output)
        with patch.object(resolver.subprocess, "run", return_value=subprocess.CompletedProcess(
            [], 0, '[{"name":"20261202.10.1"}]'
        )):
            self.assertEqual(resolver.visible_versions("arm64", "eastus"), set())

    def test_reads_both_stock_definitions_with_tenant_visibility(self):
        with patch.object(resolver.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, "[]")) as run, \
             contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(resolver.main(), 1)
        self.assertEqual(run.call_count, 2)
        for call, arch in zip(run.call_args_list, ("amd64", "arm64")):
            self.assertIn(f"acl-3.0-{arch}", call.args[0])
            self.assertIn("tenant", call.args[0])
            self.assertIn("westus3", call.args[0])
            self.assertTrue(call.kwargs["check"])

    def test_freezes_latest_pair_published_before_pipeline_start(self):
        os.environ["SYSTEM_PIPELINESTARTTIME"] = "2026-12-03 01:00:00.1234567+01:00"
        versions = [
            {"name": "20261203.10.0", "excludeFromLatest": False,
             "publishedDate": "2026-12-03T00:00:00.1234566Z"},
            {"name": "20261203.11.0", "excludeFromLatest": False,
             "publishedDate": "2026-12-03T00:00:00.1234567+00:00"},
            {"name": "20261203.12.0", "excludeFromLatest": False,
             "publishedDate": "2026-12-03T00:00:00.1234568Z"},
        ]
        status, output = self.run_main({"amd64": versions, "arm64": versions})
        self.assertEqual(status, 0)
        self.assertIn("variable=ID;isOutput=true]10", output)
        self.assertIn("variable=AMD64_VERSION;isOutput=true]20261203.10.0", output)
        self.assertIn("variable=ARM64_VERSION;isOutput=true]20261203.10.0", output)

    def test_missing_or_invalid_publication_date_fails(self):
        for date in (None, "not-a-date"):
            versions = [{"name": "20261203.10.0", "excludeFromLatest": False, "publishedDate": date}]
            with self.subTest(date=date), patch.object(
                resolver.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, json.dumps(versions))
            ):
                with self.assertRaises(ValueError):
                    resolver.visible_versions("amd64", "westus3")

    def test_applies_production_region_override(self):
        os.environ["ENVIRONMENT"] = "PrOd"
        with patch.object(resolver, "visible_versions", return_value=set()) as visible, \
             contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(resolver.main(), 1)
        self.assertEqual(visible.call_args_list[0].args, ("amd64", "eastus"))
        self.assertEqual(visible.call_args_list[1].args, ("arm64", "eastus"))

    def test_gallery_failures_and_malformed_responses_stop_without_outputs(self):
        for response in ("{", "{}", "[null]",
                         '[{"name":"latest","excludeFromLatest":false,"publishedDate":"2026-12-02T00:00:00Z"}]',
                         '[{"name":"1.2.3","excludeFromLatest":false,"excludeFromLatest":true}]'):
            with self.subTest(response=response), patch.object(
                resolver.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, response)
            ), contextlib.redirect_stdout(io.StringIO()) as output:
                self.assertEqual(resolver.main(), 1)
                self.assertIn("task.logissue type=error", output.getvalue())
                self.assertNotIn("task.setvariable", output.getvalue())
        with patch.object(resolver.subprocess, "run", side_effect=subprocess.CalledProcessError(
            3, ["az"], stderr="gallery read failed"
        )), contextlib.redirect_stdout(io.StringIO()) as output, \
             contextlib.redirect_stderr(io.StringIO()) as error:
            self.assertEqual(resolver.main(), 1)
        self.assertIn("gallery read failed", error.getvalue())
        self.assertNotIn("task.setvariable", output.getvalue())

    def test_pins_and_disabled_sources_skip_all_external_reads(self):
        for amd64, arm64 in [("", ""), ("20261130.10.0", "20261201.10.1")]:
            os.environ.update(ACL_REQUESTED_AMD64_VERSION=amd64, ACL_REQUESTED_ARM64_VERSION=arm64)
            with self.subTest(amd64=amd64), patch.object(resolver.subprocess, "run") as run:
                self.assertEqual(resolver.main(), 0)
                run.assert_not_called()

    def test_cvm_latest_still_requests_a_pair(self):
        os.environ.update(ACL_REQUESTED_AMD64_VERSION="20261130.10.0", ACL_REQUESTED_ARM64_VERSION="",
                          ACL_REQUESTED_CVM_VERSION="latest")
        self.assertTrue(resolver.needs_release())

    def test_official_records_skip_lookup_for_both_architectures(self):
        self.metadata.write_text(json.dumps({
            "acl-3.0-amd64": "20261116.1258825.0", "acl-3.0-arm64": "20261116.1258753.0"
        }))
        with patch.object(resolver.subprocess, "run") as run:
            self.assertEqual(resolver.main(), 0)
            run.assert_not_called()

    def test_malformed_official_metadata_fails_before_lookup(self):
        for data in ("{", "", "null", '{"acl-3.0-amd64":null}', '{"acl-3.0-amd64":false}',
                     '{"acl-3.0-amd64":42}', '{"acl-3.0-amd64":""}'):
            self.metadata.write_text(data)
            with self.subTest(data=data), patch.object(
                resolver.subprocess, "run"
            ) as run, contextlib.redirect_stdout(io.StringIO()) as output:
                self.assertEqual(resolver.main(), 1)
            run.assert_not_called()
            self.assertNotIn("task.setvariable", output.getvalue())


if __name__ == "__main__":
    unittest.main()
