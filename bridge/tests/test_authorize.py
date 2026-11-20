"""Enrollment tests use synthetic credentials and no account or network access."""
from datetime import datetime, timezone
import fcntl
import json
from pathlib import Path
import stat
import tempfile
import unittest

from impo_devices.authorize import AuthorizationError, authorize, validate_url


class Clock:
    def __init__(self):
        self.value = 1700000000.0
        self.delays = []

    def now(self):
        return self.value

    def sleep(self, delay):
        self.delays.append(delay)
        self.value += delay


class AuthorizeTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.state = Path(self.temporary.name) / "independent-node"
        self.clock = Clock()
        self.output = []
        self.calls = []
        self.key = "impo_dev_SYNTHETIC_TEST_ONLY"
        self.device_code = "impo_dc_SYNTHETIC_TEST_ONLY"
        self.access = "access_SYNTHETIC_TEST_ONLY"
        self.refresh = "refresh_SYNTHETIC_TEST_ONLY"

    def authorization(self, seconds=600):
        return {"deviceCode": self.device_code, "userCode": "TEST-CODE",
                "verificationURI": "https://impo.ai/developers/connect/TEST-CODE",
                "expiresAt": datetime.fromtimestamp(self.clock.now() + seconds, timezone.utc).isoformat(),
                "interval": 10}

    def paired(self):
        return {"status": "paired", "connectionId": "synthetic-connection", "pairing": {
            "access_token": self.access, "refresh_token": self.refresh,
            "token_type": "device", "api_url_v2": "https://gadgets.impo.ai",
            "noise_host": "noise.impo.ai", "access_token_saved_at": self.clock.now(),
        }}

    def run_authorization(self, responses, **overrides):
        def call(api, path, token, body):
            self.calls.append((api, path, token, dict(body)))
            if not responses:
                raise AssertionError("Unexpected API call")
            response = responses.pop(0)
            if isinstance(response, BaseException):
                raise response
            return response
        options = {"product_key": self.key, "name": "Office Arcs Mini", "node_id": "impo-device-independent",
                   "state_dir": self.state, "call": call, "now": self.clock.now,
                   "sleep": self.clock.sleep, "display": self.output.append}
        options.update(overrides)
        return authorize(**options)

    def test_pending_slow_down_success_preserves_stable_node_and_private_files(self):
        pairing = self.run_authorization([
            (201, self.authorization(), 10), (202, {}, 10),
            (429, {"error": {"code": "slow_down"}}, 25), (200, self.paired(), 10),
        ])
        self.assertEqual(pairing["node_id"], "impo-device-independent")
        self.assertEqual(self.clock.delays, [10, 10, 25])
        self.assertEqual([c[1] for c in self.calls], ["/device-authorizations"] + ["/device-token"] * 3)
        self.assertEqual(self.calls[1][2], self.device_code)
        self.assertEqual(self.calls[1][3], {})
        for name in ("pairing.json", "enrollment.json"):
            self.assertEqual(stat.S_IMODE((self.state / name).stat().st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(self.state.stat().st_mode), 0o700)
        enrollment_text = (self.state / "enrollment.json").read_text()
        for secret in (self.key, self.device_code, self.access, self.refresh):
            self.assertNotIn(secret, "\n".join(self.output))
            self.assertNotIn(secret, enrollment_text)
        self.assertEqual(json.loads(enrollment_text)["status"], "paired")

    def test_uncertain_start_reuses_persisted_request_uuid_after_restart(self):
        with self.assertRaises(KeyboardInterrupt):
            self.run_authorization([KeyboardInterrupt()])
        first_id = self.calls[0][3]["requestId"]
        self.run_authorization([(201, self.authorization(), 10), (200, self.paired(), 10)])
        self.assertEqual(self.calls[1][3]["requestId"], first_id)

    def test_pending_restart_resumes_device_code_instead_of_creating_pairing(self):
        with self.assertRaises(KeyboardInterrupt):
            self.run_authorization([(201, self.authorization(), 10), KeyboardInterrupt()])
        self.calls.clear()
        self.run_authorization([(200, self.paired(), 10)])
        self.assertEqual([call[1] for call in self.calls], ["/device-token"])

    def test_transient_start_uses_identical_request_then_poll_retries(self):
        self.run_authorization([(503, {}, 10), (201, self.authorization(), 10),
                                (503, {}, 10), (200, self.paired(), 10)])
        self.assertEqual(self.calls[0][3], self.calls[1][3])
        self.assertEqual(self.clock.delays, [10, 10, 10])

    def test_denied_is_terminal_does_not_retry_or_preserve_temporary_credential(self):
        with self.assertRaises(AuthorizationError) as caught:
            self.run_authorization([(201, self.authorization(), 10),
                                    (403, {"error": {"code": "slow_down", "message": self.access}}, 10)])
        self.assertEqual(caught.exception.code, "denied")
        self.assertNotIn(self.access, str(caught.exception))
        self.assertNotIn(self.device_code, (self.state / "enrollment.json").read_text())
        with self.assertRaises(AuthorizationError) as resumed:
            self.run_authorization([])
        self.assertEqual(resumed.exception.code, "terminal_state")

    def test_expiry_is_bounded_and_terminal_restart_gets_new_uuid(self):
        with self.assertRaises(AuthorizationError) as caught:
            self.run_authorization([(201, self.authorization(seconds=15), 10), (202, {}, 10)])
        self.assertEqual(caught.exception.code, "expired")
        self.assertEqual(self.clock.delays, [10, 5])
        previous = json.loads((self.state / "enrollment.json").read_text())["requestId"]
        self.run_authorization([(201, self.authorization(), 10), (200, self.paired(), 10)], restart=True)
        self.assertNotEqual(previous, self.calls[-2][3]["requestId"])

    def test_existing_pairing_never_overwritten_even_with_restart(self):
        self.state.mkdir()
        pairing = self.state / "pairing.json"
        pairing.write_text("preserve-existing-independent-pairing")
        with self.assertRaises(AuthorizationError) as caught:
            self.run_authorization([], restart=True)
        self.assertEqual(caught.exception.code, "already_paired")
        self.assertEqual(pairing.read_text(), "preserve-existing-independent-pairing")
        self.assertEqual(self.calls, [])

    def test_different_node_or_key_cannot_reuse_enrollment(self):
        with self.assertRaises(KeyboardInterrupt):
            self.run_authorization([KeyboardInterrupt()])
        for change in ({"node_id": "another-node"}, {"product_key": "impo_dev_ANOTHER_SYNTHETIC_KEY"}):
            with self.subTest(change=change), self.assertRaises(AuthorizationError) as caught:
                self.run_authorization([], **change)
            self.assertEqual(caught.exception.code, "state_conflict")

    def test_pairing_validation_rejects_non_device_tokens_without_writing_pairing(self):
        response = self.paired()
        response["pairing"]["token_type"] = "account"
        with self.assertRaises(AuthorizationError):
            self.run_authorization([(201, self.authorization(), 10), (200, response, 10)])
        self.assertFalse((self.state / "pairing.json").exists())

    def test_consent_url_cannot_leak_private_codes_or_go_to_another_origin(self):
        for url in ("https://another.invalid/approve", "https://impo.ai/connect?code=" + self.device_code):
            with self.subTest(url=url):
                details = self.authorization()
                details["verificationURI"] = url
                with self.assertRaises(AuthorizationError):
                    self.run_authorization([(201, details, 10)])
        self.assertEqual(self.output, [])

    def test_api_urls_reject_insecure_remote_credentials_queries_and_redirect_style_urls(self):
        for url in ("http://impo.ai", "https://user:password@impo.ai", "https://impo.ai?token=test",
                    "https://impo.ai/#token", "https://impo.ai:invalid"):
            with self.subTest(url=url), self.assertRaises(AuthorizationError):
                validate_url(url)
        self.assertEqual(validate_url("http://127.0.0.1:8080/"), "http://127.0.0.1:8080")

    def test_concurrent_setup_cannot_create_a_second_authorization(self):
        self.state.mkdir()
        with (self.state / "enrollment.lock").open("w") as lock:
            fcntl.flock(lock.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
            with self.assertRaises(AuthorizationError) as caught:
                self.run_authorization([])
            self.assertEqual(caught.exception.code, "setup_busy")
        self.assertEqual(self.calls, [])


if __name__ == "__main__":
    unittest.main()
