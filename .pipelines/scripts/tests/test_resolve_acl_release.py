import contextlib
import copy
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch
from urllib.error import HTTPError

SPEC = importlib.util.spec_from_file_location(
    "resolve_acl_release", Path(__file__).resolve().parents[1] / "resolve-acl-release.py"
)
resolver = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(resolver)


def encoded(value):
    return json.dumps(value).encode()


def record(number=10):
    return {
        "schemaVersion": 1,
        "releaseId": f"{number:020d}",
        "galleryName": "acl",
        "images": {
            "amd64": {"imageDefinition": "acl-3.0-amd64", "version": f"20261130.{number}.0"},
            "arm64": {"imageDefinition": "acl-3.0-arm64", "version": f"20261201.{number}.1"},
        },
    }


def manifest(body):
    return {
        "schemaVersion": 2,
        "mediaType": resolver.MANIFEST_TYPE,
        "artifactType": resolver.RELEASE_TYPE,
        "config": resolver.EMPTY_CONFIG.copy(),
        "layers": [{
            "mediaType": resolver.RELEASE_TYPE,
            "digest": "sha256:" + hashlib.sha256(body).hexdigest(),
            "size": len(body),
            "annotations": {"org.opencontainers.image.title": "release.json"},
        }],
    }


class RegistryTests(unittest.TestCase):
    def test_paginates_and_orders_only_release_ids(self):
        pages = [
            (encoded({"name": "azurelinux/3.0/azure-container-linux/release",
                      "tags": ["latest", "release-10", f"release-{9:020d}"]}),
             {"Link": f'</v2/{resolver.REPOSITORY}/tags/list?n=100&last=page1>; rel="next"'}),
            (encoded({"name": "azurelinux/3.0/azure-container-linux/release",
                      "tags": [f"release-{10:020d}"]}), {}),
        ]
        with patch.object(resolver, "get", side_effect=pages) as get:
            self.assertEqual(resolver.release_tags(), [f"release-{10:020d}", f"release-{9:020d}"])
        self.assertIn("last=page1", get.call_args_list[1].args[0])

    def test_rejects_duplicate_release_ids_across_pages(self):
        page = encoded({"name": resolver.REPOSITORY, "tags": [f"release-{10:020d}"]})
        with patch.object(resolver, "get", side_effect=[
            (page, {"Link": f'</v2/{resolver.REPOSITORY}/tags/list?last=next>; rel="next"'}),
            (page, {}),
        ]):
            with self.assertRaisesRegex(ValueError, "Duplicate ACL release"):
                resolver.release_tags()

    def test_rejects_bad_pagination_without_following_it(self):
        for link in [
            '<https://other.invalid/tags/list>; rel="next"',
            '</v2/other/tags/list>; rel="next"',
            "not-a-link",
        ]:
            with self.subTest(link=link), patch.object(resolver, "get", return_value=(
                encoded({"name": resolver.REPOSITORY, "tags": []}), {"Link": link}
            )) as get:
                with self.assertRaisesRegex(ValueError, "pagination"):
                    resolver.release_tags()
                self.assertEqual(get.call_count, 1)

    def test_rejects_pagination_cycles(self):
        with patch.object(resolver, "get", return_value=(
            encoded({"name": resolver.REPOSITORY, "tags": []}),
            {"Link": f'<{resolver.API}/tags/list?n=100>; rel="next"'},
        )):
            with self.assertRaisesRegex(ValueError, "loop"):
                resolver.release_tags()

    def test_bounds_http_reads_and_sets_timeout(self):
        response = io.BytesIO(b"x" * (resolver.MAX_SIZE + 1))
        response.headers = {}
        with patch.object(resolver, "urlopen", return_value=response) as open_url:
            with self.assertRaisesRegex(ValueError, "exceeds"):
                resolver.get(resolver.API, resolver.RELEASE_TYPE)
        self.assertEqual(open_url.call_args.kwargs["timeout"], 60)

    def test_validates_record_and_fetches_layer_by_digest(self):
        body = encoded(record())
        metadata = manifest(body)
        with patch.object(resolver, "get", side_effect=[(encoded(metadata), {}), (body, {})]) as get:
            self.assertEqual(resolver.release_record(f"release-{10:020d}"), record())
        self.assertEqual(get.call_args.args[0], f"{resolver.API}/blobs/{metadata['layers'][0]['digest']}")

    def test_rejects_wrong_manifest_or_layer_contract(self):
        body = encoded(record())
        good = manifest(body)
        mutations = [
            lambda value: value.update(artifactType="wrong"),
            lambda value: value.update(mediaType="wrong"),
            lambda value: value.update(schemaVersion=True),
            lambda value: value["config"].update(mediaType="wrong"),
            lambda value: value.update(layers=[]),
            lambda value: value["layers"].append(copy.deepcopy(value["layers"][0])),
            lambda value: value["layers"][0].update(mediaType="application/json"),
            lambda value: value["layers"][0].update(size=resolver.MAX_SIZE + 1),
            lambda value: value["layers"][0].update(size=True),
            lambda value: value["layers"][0].update(digest="sha256:invalid"),
            lambda value: value["layers"][0].update(annotations=None),
            lambda value: value["layers"][0]["annotations"].update({"org.opencontainers.image.title": "other.json"}),
        ]
        for mutate in mutations:
            value = copy.deepcopy(good)
            mutate(value)
            with self.subTest(manifest=value), patch.object(resolver, "get", return_value=(encoded(value), {})) as get:
                with self.assertRaises(ValueError):
                    resolver.release_record(f"release-{10:020d}")
                self.assertEqual(get.call_count, 1)

    def test_rejects_bad_manifest_digest(self):
        with patch.object(resolver, "get", return_value=(
            encoded(manifest(encoded(record()))), {"Docker-Content-Digest": "sha256:" + "0" * 64}
        )):
            with self.assertRaisesRegex(ValueError, "manifest digest"):
                resolver.release_record(f"release-{10:020d}")

    def test_rejects_modified_or_truncated_layer(self):
        body = encoded(record())
        for bad in [body[:-1], body.replace(b"acl", b"bad")]:
            with self.subTest(body=bad), patch.object(resolver, "get", side_effect=[
                (encoded(manifest(body)), {}), (bad, {})
            ]):
                with self.assertRaisesRegex(ValueError, "size or digest"):
                    resolver.release_record(f"release-{10:020d}")

    def test_rejects_wrong_record_schema_or_pair(self):
        mutations = [
            lambda value: value.update(schemaVersion=True),
            lambda value: value.update(schemaVersion=2),
            lambda value: value.update(releaseId=f"{11:020d}"),
            lambda value: value.update(galleryName="acldevel"),
            lambda value: value["images"].pop("arm64"),
            lambda value: value["images"]["amd64"].update(imageDefinition="acl-cvm-amd64"),
            lambda value: value["images"]["arm64"].update(version="latest"),
            lambda value: value["images"]["arm64"].update(version="1.2"),
        ]
        for mutate in mutations:
            value = record()
            mutate(value)
            body = encoded(value)
            with self.subTest(record=value), patch.object(resolver, "get", side_effect=[
                (encoded(manifest(body)), {}), (body, {})
            ]):
                with self.assertRaises(ValueError):
                    resolver.release_record(f"release-{10:020d}")

    def test_rejects_duplicate_json_fields(self):
        with self.assertRaisesRegex(ValueError, "Duplicate JSON"):
            resolver.json_document(b'{"releaseId":"one","releaseId":"two"}')


class ResolutionTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.metadata = Path(self.temp.name) / "recorded.json"
        self.environment = patch.dict(os.environ, {
            "ACL_REQUESTED_AMD64_VERSION": "latest",
            "ACL_REQUESTED_ARM64_VERSION": "latest",
            "PACKER_BUILD_LOCATION": "westus3",
            "SYSTEM_PIPELINESTARTTIME": "2026-12-03 00:00:00+00:00",
            "PUBLISHER_BASE_IMAGE_VERSION_JSON": str(self.metadata),
        }, clear=True)
        self.environment.start()
        self.addCleanup(self.environment.stop)

    def run_main(self, versions, records):
        def gallery(arch, _location):
            return versions[arch]

        with patch.object(resolver, "visible_versions", side_effect=gallery), \
             patch.object(resolver, "release_tags", return_value=[f"release-{n:020d}" for n in records]), \
             patch.object(resolver, "release_record", side_effect=lambda tag: records[int(tag[8:])]), \
             contextlib.redirect_stdout(io.StringIO()) as output:
            status = resolver.main()
        return status, output.getvalue()

    def test_freezes_newest_common_pair_not_highest_image_versions(self):
        older = record(9)
        older["images"]["amd64"]["version"] = "20261231.999.0"
        versions = {
            "amd64": {"20261231.999.0", "20261130.10.0"},
            "arm64": {"20261201.9.1", "20261201.10.1"},
        }
        status, output = self.run_main(versions, {10: record(10), 9: older})
        self.assertEqual(status, 0)
        self.assertIn(f"variable=ID;isOutput=true]{10:020d}", output)
        self.assertIn("variable=AMD64_VERSION;isOutput=true]20261130.10.0", output)
        self.assertIn("variable=ARM64_VERSION;isOutput=true]20261201.10.1", output)
        self.assertNotIn("20261231.999.0", output)

    def test_hidden_or_missing_member_rolls_both_architectures_back(self):
        for arch in ("amd64", "arm64"):
            versions = {
                "amd64": {"20261130.9.0", "20261130.10.0"},
                "arm64": {"20261201.9.1", "20261201.10.1"},
            }
            versions[arch].remove(record(10)["images"][arch]["version"])
            with self.subTest(arch=arch):
                status, output = self.run_main(versions, {10: record(10), 9: record(9)})
                self.assertEqual(status, 0)
                self.assertIn(f"variable=ID;isOutput=true]{9:020d}", output)
                self.assertIn("variable=AMD64_VERSION;isOutput=true]20261130.9.0", output)
                self.assertIn("variable=ARM64_VERSION;isOutput=true]20261201.9.1", output)

    def test_fails_without_fallback_when_no_record_has_a_complete_pair(self):
        status, output = self.run_main({"amd64": {"20261130.10.0"}, "arm64": set()}, {10: record()})
        self.assertEqual(status, 1)
        self.assertIn("No published ACL release", output)
        self.assertNotIn("task.setvariable", output)

    def test_does_not_take_visible_but_unrecorded_images(self):
        status, output = self.run_main({"amd64": {"20261130.10.0"}, "arm64": {"20261201.10.1"}}, {})
        self.assertEqual(status, 1)
        self.assertNotIn("task.setvariable", output)

    def test_requires_explicit_boolean_false_visibility(self):
        versions = [
            {"name": "1.1.0", "excludeFromLatest": False, "publishedDate": "2026-12-02T00:00:00Z"},
            {"name": "1.2.0", "excludeFromLatest": True},
            {"name": "1.3.0"},
            {"name": "1.4.0", "excludeFromLatest": None},
            {"name": "1.5.0", "excludeFromLatest": 0},
        ]
        with patch.object(resolver.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, json.dumps(versions))) as run:
            self.assertEqual(resolver.visible_versions("arm64", "eastus"), {"1.1.0"})
        self.assertIn("acl-3.0-arm64", run.call_args.args[0])
        self.assertIn("tenant", run.call_args.args[0])

    def test_only_images_published_before_pipeline_start_are_visible(self):
        os.environ["SYSTEM_PIPELINESTARTTIME"] = "2026-12-03 01:00:00.1234567+01:00"
        versions = [
            {"name": "20261203.10.0", "excludeFromLatest": False,
             "publishedDate": "2026-12-03T00:00:00.1234566Z"},
            {"name": "20261203.11.0", "excludeFromLatest": False,
             "publishedDate": "2026-12-03T00:00:00.1234567+00:00"},
            {"name": "20261203.12.0", "excludeFromLatest": False,
             "publishedDate": "2026-12-03T00:00:00.1234568Z"},
        ]
        with patch.object(resolver.subprocess, "run", return_value=subprocess.CompletedProcess(
            [], 0, json.dumps(versions)
        )):
            self.assertEqual(resolver.visible_versions("amd64", "westus3"), {"20261203.10.0"})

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
             patch.object(resolver, "release_tags", return_value=[]), \
             contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(resolver.main(), 1)
        self.assertEqual(visible.call_args_list[0].args, ("amd64", "eastus"))
        self.assertEqual(visible.call_args_list[1].args, ("arm64", "eastus"))

    def test_registry_and_gallery_failures_stop_without_outputs(self):
        errors = [
            HTTPError(resolver.API, 404, "Not Found", {}, None),
            subprocess.CalledProcessError(3, ["az"], stderr="gallery read failed"),
            ValueError("Malformed release record"),
        ]
        for error in errors:
            with self.subTest(error=error), patch.object(resolver, "visible_versions", side_effect=error), \
                 contextlib.redirect_stdout(io.StringIO()) as output, contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(resolver.main(), 1)
                self.assertIn("task.logissue type=error", output.getvalue())
                self.assertNotIn("task.setvariable", output.getvalue())

    def test_pins_and_disabled_sources_skip_all_external_reads(self):
        for amd64, arm64 in [("", ""), ("20261130.10.0", "20261201.10.1")]:
            os.environ.update(ACL_REQUESTED_AMD64_VERSION=amd64, ACL_REQUESTED_ARM64_VERSION=arm64)
            with self.subTest(amd64=amd64), patch.object(resolver, "visible_versions") as visible:
                self.assertEqual(resolver.main(), 0)
                visible.assert_not_called()

    def test_cvm_latest_still_requests_a_pair(self):
        os.environ.update(ACL_REQUESTED_AMD64_VERSION="20261130.10.0", ACL_REQUESTED_ARM64_VERSION="",
                          ACL_REQUESTED_CVM_VERSION="latest")
        self.assertTrue(resolver.needs_release())

    def test_official_records_skip_lookup_for_both_architectures(self):
        self.metadata.write_text(json.dumps({
            "acl-3.0-amd64": "20261116.1258825.0", "acl-3.0-arm64": "20261116.1258753.0"
        }))
        with patch.object(resolver, "visible_versions") as visible:
            self.assertEqual(resolver.main(), 0)
            visible.assert_not_called()

    def test_malformed_official_metadata_fails_before_lookup(self):
        for data in ("{", "", "null", '{"acl-3.0-amd64":null}', '{"acl-3.0-amd64":false}',
                     '{"acl-3.0-amd64":42}', '{"acl-3.0-amd64":""}'):
            self.metadata.write_text(data)
            with self.subTest(data=data), patch.object(
                resolver, "visible_versions"
            ) as visible, contextlib.redirect_stdout(io.StringIO()) as output:
                self.assertEqual(resolver.main(), 1)
            visible.assert_not_called()
            self.assertNotIn("task.setvariable", output.getvalue())


if __name__ == "__main__":
    unittest.main()
