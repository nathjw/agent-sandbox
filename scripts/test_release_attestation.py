import base64
import io
import json
import os
import unittest
from unittest.mock import call, patch
from urllib.error import HTTPError

import wait_for_release_attestation as lookup


TAG = "v1.2.3"
SHA = "a" * 40
BASE = "https://api.github.com/repos/owner/repo/"
REF = f"git/ref/tags/{TAG}"
ENDPOINT = f"attestations/sha1:{SHA}?predicate_type=release&per_page=100"


def ref():
    return io.BytesIO(json.dumps({"object": {"sha": SHA}}).encode())


def page(*tags):
    entries = []
    for tag in tags:
        statement = json.dumps({"predicate": {"tag": tag}}).encode()
        payload = base64.b64encode(statement).decode()
        entries.append({"initiator": "github", "bundle": {"dsseEnvelope": {"payload": payload}}})
    return io.BytesIO(json.dumps({"attestations": entries}).encode())


@patch.object(lookup.time, "sleep")
@patch.object(lookup, "urlopen")
@patch.dict(os.environ, GITHUB_REPOSITORY="owner/repo", GH_TOKEN="test")
class ReleaseAttestationTests(unittest.TestCase):
    def error(self, path, code):
        error = HTTPError(BASE + path, code, "Request failed", {}, None)
        self.addCleanup(error.close)
        return error

    def assert_requests(self, get, *paths):
        requests = [item.args[0] for item in get.call_args_list]
        self.assertEqual([req.full_url for req in requests], [BASE + path for path in paths])
        self.assertTrue(all(req.get_method() == "GET" for req in requests))

    def test_denied_lookup_after_reading_tag_fails_immediately(self, get, sleep):
        get.side_effect = [ref(), self.error(ENDPOINT, 403)]
        with self.assertRaisesRegex(HTTPError, "403"):
            lookup.wait(TAG)
        self.assert_requests(get, REF, ENDPOINT)
        sleep.assert_not_called()

    def test_only_requested_tag_on_shared_sha_ends_wait(self, get, sleep):
        get.side_effect = [ref(), page("v1.2.2"), page("v1.2.2", TAG)]
        lookup.wait(TAG)
        self.assert_requests(get, REF, ENDPOINT, ENDPOINT)
        sleep.assert_called_once_with(5)

    def test_absent_digest_then_ready(self, get, sleep):
        get.side_effect = [ref(), self.error(ENDPOINT, 404), page(TAG)]
        lookup.wait(TAG)
        sleep.assert_called_once_with(5)

    def test_missing_tag_is_fatal(self, get, sleep):
        get.side_effect = self.error(REF, 404)
        with self.assertRaisesRegex(HTTPError, "404"):
            lookup.wait(TAG)
        sleep.assert_not_called()

    def test_persistent_absence_fails_after_six_lookups(self, get, sleep):
        get.side_effect = [ref()] + [page() for _ in range(6)]
        with self.assertRaisesRegex(SystemExit, "still unavailable"):
            lookup.wait(TAG)
        self.assertEqual(sleep.call_args_list, [call(n) for n in (5, 10, 20, 30, 60)])
