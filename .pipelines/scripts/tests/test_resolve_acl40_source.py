import contextlib
import importlib.util
import io
import os
from pathlib import Path
import subprocess
import unittest
from unittest.mock import patch


SPEC = importlib.util.spec_from_file_location(
    "acl40", Path(__file__).parents[1] / "resolve-acl40-source.py"
)
acl40 = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(acl40)
PIN = "4.0.2026120801"


class GalleryTests(unittest.TestCase):
    def test_pin_checks_both_definitions_without_listing(self):
        with patch.object(acl40, "azure", return_value={"name": PIN}) as azure:
            self.assertEqual(acl40.resolve(PIN, "westus3", "sub"), PIN)
        self.assertEqual(azure.call_count, 2)
        for arch, call in zip(("amd64", "arm64"), azure.call_args_list):
            self.assertEqual(call.args[:3], ("sig", "image-version", "show-shared"))
            self.assertIn("acl-4.0-" + arch, call.args)
            self.assertEqual(call.args[call.args.index("--gallery-image-version") + 1], PIN)
            self.assertNotIn("--shared-to", call.args)

    def test_missing_latest_or_malformed_pin_fails_before_azure(self):
        for version in (None, "", "latest", "4.0.123", "3.0.2026120801", "4.0.2026120801\n"):
            with self.subTest(version=version), patch.object(acl40, "azure") as azure:
                with self.assertRaisesRegex(ValueError, "PR-pinned"):
                    acl40.resolve(version, "eastus", "sub")
                azure.assert_not_called()

    def test_visibility_metadata_does_not_change_the_pin(self):
        for metadata in ({}, {"excludeFromLatest": True}, {"excludeFromLatest": False}):
            with self.subTest(metadata=metadata), patch.object(
                acl40, "azure", return_value={"name": PIN, **metadata}
            ):
                self.assertEqual(acl40.resolve(PIN, "eastus", "sub"), PIN)

    def test_missing_or_changed_architecture_fails_without_fallback(self):
        for failure_at in range(2):
            for response in ({}, {"name": "4.0.2026120802"}, [], None):
                with self.subTest(failure_at=failure_at, response=response), patch.object(
                    acl40, "azure", side_effect=[{"name": PIN}] * failure_at + [response]
                ) as azure:
                    with self.assertRaisesRegex(ValueError, "missing or does not match"):
                        acl40.resolve(PIN, "eastus", "sub")
                    self.assertEqual(azure.call_count, failure_at + 1)

    def test_azure_failure_propagates_on_either_architecture(self):
        for failure_at in range(2):
            with self.subTest(failure_at=failure_at), patch.object(
                acl40, "azure", side_effect=[{"name": PIN}] * failure_at
                + [subprocess.CalledProcessError(1, ["az"])]
            ):
                with self.assertRaises(subprocess.CalledProcessError):
                    acl40.resolve(PIN, "eastus", "sub")

    def test_final_regions_match_packer_including_production_override(self):
        for environment, flags, expected in (("tme", "None", "westus3"), ("tme", "cvm", "westeurope"), ("prod", "cvm", "eastus")):
            with patch.dict(os.environ, {"ENVIRONMENT": environment, "FEATURE_FLAGS": flags,
                                        "PACKER_BUILD_LOCATION": "westus3", "CVM_PACKER_BUILD_LOCATION": "westeurope",
                                        "SUBSCRIPTION_ID": "consumer-sub"}, clear=True):
                self.assertEqual(acl40.context(), (expected, "consumer-sub"))

    def test_unknown_region_does_not_query_azure(self):
        with patch.dict(os.environ, {"PACKER_BUILD_LOCATION": "unknown"}, clear=True), patch.object(acl40, "azure") as azure:
            with self.assertRaisesRegex(ValueError, "replica set"):
                acl40.context()
            azure.assert_not_called()


class EntryPointTests(unittest.TestCase):
    def test_resolve_exports_only_the_pr_pin_for_each_architecture(self):
        for arch in ("amd64", "arm64"):
            env = {"HYPERV_GENERATION": "V2", "ACL40_ARCHITECTURE": arch, "ACL40_VERSION": PIN}
            with self.subTest(arch=arch), patch.dict(os.environ, env, clear=True), \
                    patch.object(acl40, "context", return_value=("eastus", "sub")), \
                    patch.object(acl40.sys, "argv", ["resolver", "resolve"]), \
                    patch.object(acl40, "azure", return_value={"name": PIN}), \
                    contextlib.redirect_stdout(io.StringIO()) as stdout:
                self.assertEqual(acl40.main(), 0)
            values = dict(line.split("]", 1) for line in stdout.getvalue().splitlines())
            self.assertEqual(values["##vso[task.setvariable variable=SIG_SOURCE_IMAGE_VERSION"], PIN)
            self.assertEqual(values["##vso[task.setvariable variable=SIG_SOURCE_IMAGE_NAME"], "acl-4.0-" + arch)
            self.assertEqual(values["##vso[task.setvariable variable=ACL40_ARCHITECTURE"], arch)
            self.assertEqual(values["##vso[task.setvariable variable=ACL40_SOURCE_ENABLED"], "true")

    def test_invalid_or_missing_pin_exports_nothing_without_azure(self):
        for version in (None, "", "latest", "1.2.3"):
            env = {} if version is None else {"ACL40_VERSION": version}
            with self.subTest(version=version), patch.dict(os.environ, env, clear=True), \
                    patch.object(acl40.sys, "argv", ["resolver", "resolve"]), \
                    patch.object(acl40, "azure") as azure, \
                    contextlib.redirect_stdout(io.StringIO()) as stdout, \
                    contextlib.redirect_stderr(io.StringIO()) as stderr:
                self.assertEqual(acl40.main(), 1)
            azure.assert_not_called()
            self.assertEqual(stdout.getvalue(), "")
            self.assertIn("PR-pinned", stderr.getvalue())

    def test_unsupported_build_variants_still_fail_without_exporting(self):
        for unsupported in ({"ENABLE_FIPS": "true"}, {"HYPERV_GENERATION": "V1"},
                            {"FEATURE_FLAGS": "cvm"}, {"ACL40_ARCHITECTURE": "unknown"}):
            env = {"HYPERV_GENERATION": "V2", "ACL40_ARCHITECTURE": "amd64", "ACL40_VERSION": PIN, **unsupported}
            with self.subTest(unsupported=unsupported), patch.dict(os.environ, env, clear=True), \
                    patch.object(acl40.sys, "argv", ["resolver", "resolve"]), \
                    patch.object(acl40, "azure") as azure, \
                    contextlib.redirect_stdout(io.StringIO()) as stdout, \
                    contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(acl40.main(), 1)
            azure.assert_not_called()
            self.assertEqual(stdout.getvalue(), "")

    def test_build_revalidation_checks_the_pr_pin_on_both_definitions(self):
        env = {
            "HYPERV_GENERATION": "V2", "ACL40_ARCHITECTURE": "amd64", "ACL40_VERSION": PIN,
            "SIG_SOURCE_GALLERY_UNIQUE_NAME": acl40.GALLERY,
            "SIG_SOURCE_IMAGE_NAME": acl40.DEFINITIONS["amd64"],
            "SIG_SOURCE_IMAGE_VERSION": PIN,
        }
        with patch.dict(os.environ, env, clear=True), patch.object(acl40, "context", return_value=("eastus", "sub")), \
                patch.object(acl40.sys, "argv", ["resolver", "check"]), \
                patch.object(acl40, "azure", return_value={"name": PIN}) as azure, \
                contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(acl40.main(), 0)
        self.assertEqual(azure.call_count, 2)
        for call in azure.call_args_list:
            self.assertEqual(call.args[2], "show-shared")
            self.assertEqual(call.args[call.args.index("--gallery-image-version") + 1], PIN)

    def test_build_check_cannot_substitute_another_version(self):
        for resolved in (None, "", "latest", "4.0.2026120802"):
            env = {
                "HYPERV_GENERATION": "V2", "ACL40_ARCHITECTURE": "amd64", "ACL40_VERSION": PIN,
                "SIG_SOURCE_GALLERY_UNIQUE_NAME": acl40.GALLERY,
                "SIG_SOURCE_IMAGE_NAME": acl40.DEFINITIONS["amd64"],
            }
            if resolved is not None:
                env["SIG_SOURCE_IMAGE_VERSION"] = resolved
            with self.subTest(resolved=resolved), patch.dict(os.environ, env, clear=True), \
                    patch.object(acl40.sys, "argv", ["resolver", "check"]), \
                    patch.object(acl40, "azure") as azure, \
                    contextlib.redirect_stderr(io.StringIO()) as stderr:
                self.assertEqual(acl40.main(), 1)
            azure.assert_not_called()
            self.assertIn("does not match the PR-pinned", stderr.getvalue())

    def test_build_check_rejects_wrong_gallery_or_definition(self):
        for wrong in ({"SIG_SOURCE_GALLERY_UNIQUE_NAME": "wrong"}, {"SIG_SOURCE_IMAGE_NAME": "acl-3.0-amd64"}):
            env = {
                "HYPERV_GENERATION": "V2", "ACL40_ARCHITECTURE": "amd64", "ACL40_VERSION": PIN,
                "SIG_SOURCE_GALLERY_UNIQUE_NAME": acl40.GALLERY,
                "SIG_SOURCE_IMAGE_NAME": acl40.DEFINITIONS["amd64"],
                "SIG_SOURCE_IMAGE_VERSION": PIN, **wrong,
            }
            with self.subTest(wrong=wrong), patch.dict(os.environ, env, clear=True), \
                    patch.object(acl40.sys, "argv", ["resolver", "check"]), \
                    patch.object(acl40, "azure") as azure, contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(acl40.main(), 1)
            azure.assert_not_called()

    def test_azure_error_is_reported_without_success_variables(self):
        env = {"HYPERV_GENERATION": "V2", "ACL40_ARCHITECTURE": "amd64", "ACL40_VERSION": PIN}
        with patch.dict(os.environ, env, clear=True), patch.object(acl40, "context", return_value=("eastus", "sub")), \
                patch.object(acl40.sys, "argv", ["resolver", "resolve"]), \
                patch.object(acl40, "azure", side_effect=subprocess.CalledProcessError(1, ["az"], stderr="access denied")), \
                contextlib.redirect_stdout(io.StringIO()) as stdout, contextlib.redirect_stderr(io.StringIO()) as stderr:
            self.assertEqual(acl40.main(), 1)
        self.assertEqual(stdout.getvalue(), "")
        self.assertIn("access denied", stderr.getvalue())
        self.assertIn("##vso[task.logissue type=error]", stderr.getvalue())


if __name__ == "__main__":
    unittest.main()
