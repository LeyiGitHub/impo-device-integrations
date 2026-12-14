"""Simulated protected voice Gateway only; never connects to a real device."""
from concurrent.futures import ThreadPoolExecutor
from copy import deepcopy
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import asyncio
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import sqlite3
import tempfile
import threading
import time
import unittest
from unittest.mock import patch

from impo_devices.core import Controller, DeviceError, Journal, Registry, utc, validate
from impo_devices.config import identity
from impo_devices.lifelike_network import (LifeLikeNetworkProvider, SPEECH_PROGRESS, VOICE_BODY_FIELDS,
                                         VOICE_PREFIX, AUDIO_EPOCH_SEMANTICS, speech_ids, validate_saved_row)
from impo_devices.runtime import ROOT, SPECS, build_session_class, manifest, providers_for, sdk_imports
from tests.test_lifelike_network import SCOPE


def voice_context(scope=None):
    return {**(scope or SCOPE), "online": True, "session_id": "synthetic-control-session",
            "connection_epoch": 7, "catalog_version": "", "last_seen_at": utc(), "observed_at": utc(),
            "voice_context_version": "a" * 64, "audio_epoch": 3, "media_epoch": 4,
            "session_generation": 5, "coordinator_epoch": 6, "voice_enabled": True,
            "say_supported": True, "busy": False, "max_text_runes": 80, "max_text_bytes": 320,
            "max_deadline_seconds": 20,
            "capabilities": {"pcm_stream_playback": True, "media_websocket": True,
                             "playback_feedback": True, "urgent_playback_stop": True,
                             "playback_feedback_control": False}}


def voice_record(body, scope=None, status="accepted"):
    scope = scope or SCOPE
    speech = {"owner": "impo", "text_sha256": body["text_sha256"],
              **speech_ids(scope, body["action_id"], body["text_sha256"]), "playback_generation": 17,
              **{k: body[k] for k in ("audio_epoch", "media_epoch", "session_generation", "coordinator_epoch")},
              **{k: None for k in SPEECH_PROGRESS}}
    record = {**deepcopy(body), **scope, "requested_at": utc(), "updated_at": utc(), "status": status,
              "dispatch_intent_recorded": True, "not_dispatched": False, "device_received": None,
              "execution_started": None, "execution_completed": None, "speech": speech}
    if status in {"device_started", "completed"}:
        record.update(execution_started=True, device_received=True)
        speech.update(device_started=True, synthesis_completed=True, local_stream_sent=True)
    if status == "completed":
        record.update(execution_completed=True, completion_scope="device_playback_completed")
        speech["device_completed"] = True
    if status == "cancelled":
        speech["device_cancelled"] = True
    return record


def cold_voice_context(scope=None):
    return dict(voice_context(scope), audio_epoch=0, audio_epoch_semantics=AUDIO_EPOCH_SEMANTICS,
                cold_idle_supported=True)


class VoiceGateway(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def send(self, code, value):
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        try:
            self.wfile.write(json.dumps(value, ensure_ascii=False).encode())
        except (BrokenPipeError, ConnectionResetError):
            pass

    def auth(self):
        if self.headers.get("Authorization") != "Bearer SYNTHETIC_VOICE_GRANT":
            self.send(401, {"error": "unauthorized"})
            return False
        return True

    def do_GET(self):
        self.server.calls.append(("GET", self.path))
        if not self.auth():
            return
        if self.path == VOICE_PREFIX + "/context":
            self.server.context_reads += 1
            return self.send(200, self.server.context)
        if self.path.startswith(VOICE_PREFIX + "/operations/"):
            action = self.path.rsplit("/", 1)[-1]
            self.server.lookups.append(action)
            if self.server.lookup_missing or action not in self.server.records:
                return self.send(404, {"error": "operation_not_found", "not_dispatched": True})
            return self.send(200, {"operation": deepcopy(self.server.records[action])})
        self.send(404, {"error": "not_found"})

    def do_POST(self):
        self.server.calls.append(("POST", self.path))
        if not self.auth():
            return
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", 0))))
        if self.path != VOICE_PREFIX + "/operations" or set(body) != set(VOICE_BODY_FIELDS):
            return self.send(400, {"error": "invalid_request"})
        self.server.submissions.append(deepcopy(body))
        if self.server.post_error:
            return self.send(503, {"error": "service_unavailable", "not_dispatched": True,
                                   "dispatch_scope": "this_http_request", "prior_operation_may_have_executed": True})
        record = voice_record(body, status=self.server.result_status)
        record.update(deepcopy(self.server.record_changes))
        record["speech"].update(deepcopy(self.server.speech_changes))
        self.server.records[body["action_id"]] = record
        if self.server.delay:
            time.sleep(self.server.delay)
        self.send(202, {"operation": record})


class LifeLikeSpeechTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = ThreadingHTTPServer(("127.0.0.1", 0), VoiceGateway)
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown(); cls.server.server_close(); cls.thread.join()

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.env = patch.dict(os.environ, {"REPLACE_WITH_PRIVATE_CREDENTIAL": "SYNTHETIC_VOICE_GRANT"})
        self.env.start(); self.addCleanup(self.env.stop)
        self.server.context = voice_context()
        self.server.calls, self.server.submissions, self.server.lookups = [], [], []
        self.server.records, self.server.record_changes, self.server.speech_changes = {}, {}, {}
        self.server.context_reads = 0
        self.server.result_status = "accepted"
        self.server.lookup_missing, self.server.post_error, self.server.delay = False, False, 0
        self.cfg = {**SCOPE, "owner_ref": "synthetic-owner", "provider_state_path": str(self.root / "network.sqlite3"),
                    "base_url": "http://127.0.0.1:" + str(self.server.server_port), "voice_enabled": True,
                    "request_timeout_seconds": .1, "recovery_timeout_seconds": .2}
        self.provider = LifeLikeNetworkProvider(self.cfg, "synthetic-chip")
        self.provider.verify_voice_capability(time.time() + 2)

    def say(self, request="synthetic-impo-invoke", text="连接成功", provider=None, deadline=None):
        return (provider or self.provider).execute("speaker.say", {"text": text}, request_id=request,
                                                  deadline=time.time() + 30 if deadline is None else deadline)

    def test_exact_text_hash_immutable_context_and_admission_is_only_submitted(self):
        before = time.time()
        state, evidence = self.say()
        self.assertEqual(state, "submitted")
        self.assertTrue(evidence["service_accepted"])
        self.assertIsNone(evidence["execution_completed"])
        self.assertEqual(evidence["audible_effect"], "not_observed")
        self.assertEqual(len(self.server.submissions), 1)
        body = self.server.submissions[0]
        self.assertEqual(set(body), set(VOICE_BODY_FIELDS))
        self.assertEqual(body["arguments"], {"text": "连接成功"})
        self.assertEqual(body["text_sha256"], hashlib.sha256("连接成功".encode()).hexdigest())
        self.assertLessEqual(__import__("datetime").datetime.fromisoformat(body["deadline_at"]).timestamp(), before + 20.1)
        self.assertNotIn("连接成功", json.dumps(evidence, ensure_ascii=False))
        with sqlite3.connect(self.provider.path) as db:
            saved = json.loads(db.execute("SELECT parameters_json FROM network_operations").fetchone()[0])
            self.assertEqual(len(db.execute("PRAGMA table_info(network_operations)").fetchall()), 19)
        self.assertEqual(saved["parameters"], {"text": "连接成功"})
        self.assertEqual(saved["text_sha256"], body["text_sha256"])

    def test_voice_is_disabled_and_not_declared_without_live_handshake(self):
        provider = LifeLikeNetworkProvider({**self.cfg, "voice_enabled": False}, "synthetic-chip")
        self.assertNotIn("speaker.say", provider.commands)
        with self.assertRaises(DeviceError): self.say(provider=provider)
        unverified = LifeLikeNetworkProvider(self.cfg, "synthetic-chip")
        self.assertNotIn("speaker.say", unverified.commands)
        with self.assertRaises(DeviceError): manifest({"commands": ["speaker.say"]}, unverified)
        declared = manifest({"commands": ["speaker.say"]}, self.provider)
        self.assertEqual(declared["commands"][0]["parameters"]["properties"]["text"]["maxLength"], 80)
        self.provider.voice_handshake["observed_at"] = utc(time.time() - 6)
        with self.assertRaises(DeviceError): manifest({"commands": ["speaker.say"]}, self.provider)
        self.assertFalse(self.server.submissions)

    def test_cold_idle_zero_requires_explicit_proof_and_preserves_literal_zero(self):
        self.server.context = cold_voice_context()
        self.provider.verify_voice_capability(time.time() + 2)
        self.server.result_status = "completed"
        state, evidence = self.say()
        self.assertEqual(state, "completed")
        self.assertEqual(type(evidence["audio_epoch"]), int)
        self.assertEqual(evidence["audio_epoch"], 0)
        self.assertEqual(evidence["audible_effect"], "not_observed")
        with sqlite3.connect(self.provider.path) as db:
            db.row_factory = sqlite3.Row
            row = dict(db.execute("SELECT * FROM network_operations").fetchone())
            self.assertEqual(len(db.execute("PRAGMA table_info(network_operations)").fetchall()), 19)
        params, body, receipt = validate_saved_row(row)
        envelope = json.loads(row["parameters_json"])
        self.assertEqual(params, {"text": "连接成功"})
        self.assertEqual(envelope["version"], 2)
        self.assertEqual(envelope["context_proof"], {
            "audio_epoch_semantics": AUDIO_EPOCH_SEMANTICS, "cold_idle_supported": True,
            "audio_epoch": 0, "voice_context_version": body["voice_context_version"]})
        self.assertEqual(set(body), set(VOICE_BODY_FIELDS))
        self.assertEqual(body["audio_epoch"], 0)
        self.assertEqual(receipt["speech"]["audio_epoch"], 0)
        self.assertEqual(hashlib.sha256(row["body_json"].encode()).hexdigest(), row["body_sha256"])
        self.assertEqual(self.say()[0], "completed")
        self.assertEqual(len(self.server.submissions), 1)

    def test_zero_or_new_semantics_never_defaults_missing_or_malformed_support(self):
        invalid = []
        for key, value in (("audio_epoch_semantics", "other"), ("cold_idle_supported", False),
                           ("cold_idle_supported", 1), ("cold_idle_supported", "true"),
                           ("audio_epoch", False), ("audio_epoch", -1), ("audio_epoch", "0"),
                           ("media_epoch", 0), ("session_generation", 0), ("coordinator_epoch", 0)):
            invalid.append(dict(cold_voice_context(), **{key: value}))
        for key in ("audio_epoch_semantics", "cold_idle_supported"):
            context = cold_voice_context(); del context[key]; invalid.append(context)
        invalid.extend((dict(voice_context(), cold_idle_supported=True),
                        dict(voice_context(), audio_epoch_semantics=AUDIO_EPOCH_SEMANTICS),
                        dict(voice_context(), audio_epoch_semantics="other", cold_idle_supported=True)))
        for index, context in enumerate(invalid):
            with self.subTest(index=index):
                self.server.context = context
                self.assertIn(self.say(request="bad-cold-" + str(index))[0], {"failed", "unsupported"})
                with self.assertRaises(DeviceError): self.provider.verify_voice_capability(time.time() + 2)
                # The failed handshake intentionally clears declared capability.
                self.server.context = voice_context()
                self.provider.verify_voice_capability(time.time() + 2)
        self.assertFalse(self.server.submissions)
        with sqlite3.connect(self.provider.path) as db:
            self.assertEqual(db.execute("SELECT count(*) FROM network_operations").fetchone()[0], 0)

    def test_positive_epoch_keeps_v1_and_accepts_only_valid_optional_new_semantics(self):
        for index, context in enumerate((voice_context(), dict(voice_context(),
                audio_epoch_semantics=AUDIO_EPOCH_SEMANTICS, cold_idle_supported=True))):
            self.server.context = context
            self.assertEqual(self.say(request="positive-" + str(index))[0], "submitted")
        with sqlite3.connect(self.provider.path) as db:
            envelopes = [json.loads(row[0]) for row in db.execute("SELECT parameters_json FROM network_operations")]
        self.assertTrue(all(envelope["version"] == 1 and "context_proof" not in envelope for envelope in envelopes))

    def test_cold_unknown_restart_and_later_positive_context_only_query_original_zero(self):
        self.server.context = cold_voice_context()
        self.server.post_error = True
        self.assertEqual(self.say()[0], "unknown")
        original = deepcopy(self.server.submissions[0])
        self.assertEqual(original["audio_epoch"], 0)
        self.server.context = dict(voice_context(), audio_epoch=29, session_id="replacement-session")
        disabled = LifeLikeNetworkProvider({**self.cfg, "voice_enabled": False}, "synthetic-chip")
        before = self.server.context_reads
        self.assertEqual(disabled.query_operation("synthetic-impo-invoke", time.time() + 2)[0], "unknown")
        self.assertEqual(self.say(deadline=time.time() - 1)[0], "unknown")
        self.server.records[original["action_id"]] = voice_record(original, status="completed")
        self.assertEqual(disabled.query_operation("synthetic-impo-invoke", time.time() + 2)[0], "completed")
        self.assertEqual(self.say()[0], "completed")
        self.assertEqual(before, self.server.context_reads)
        self.assertEqual(self.server.submissions, [original])
        self.assertEqual(set(self.server.lookups), {original["action_id"]})
        with self.assertRaises(DeviceError): self.say(text="另一句话")

    def test_cold_receipt_rejects_missing_null_boolean_or_changed_epoch_after_reload(self):
        self.server.context = cold_voice_context()
        self.assertEqual(self.say()[0], "submitted")
        body = self.server.submissions[0]
        valid = voice_record(body, status="completed")
        disabled = LifeLikeNetworkProvider({**self.cfg, "voice_enabled": False}, "synthetic-chip")
        for location in ("top", "speech"):
            for value in (None, False, True, 1, "0", "missing"):
                with self.subTest(location=location, value=value):
                    record = deepcopy(valid)
                    target = record if location == "top" else record["speech"]
                    if value == "missing": del target["audio_epoch"]
                    else: target["audio_epoch"] = value
                    self.server.records[body["action_id"]] = record
                    self.assertEqual(disabled.query_operation("synthetic-impo-invoke", time.time() + 2)[0], "unknown")
        self.server.records[body["action_id"]] = valid
        self.assertEqual(disabled.query_operation("synthetic-impo-invoke", time.time() + 2)[0], "completed")
        self.assertEqual(len(self.server.submissions), 1)

    def test_cold_saved_proof_is_strict_and_cannot_be_removed_or_rebound(self):
        self.server.context = cold_voice_context()
        self.say()
        with sqlite3.connect(self.provider.path) as db:
            db.row_factory = sqlite3.Row
            original = dict(db.execute("SELECT * FROM network_operations").fetchone())
        envelope = json.loads(original["parameters_json"])
        bad_envelopes = []
        for key, value in (("audio_epoch", False), ("audio_epoch", 1), ("cold_idle_supported", 1),
                           ("voice_context_version", "b" * 64), ("audio_epoch_semantics", "other")):
            bad = deepcopy(envelope); bad["context_proof"][key] = value; bad_envelopes.append(bad)
        for key in ("context_proof", "text_sha256"):
            bad = deepcopy(envelope); del bad[key]; bad_envelopes.append(bad)
        bad = deepcopy(envelope); bad["context_proof"]["extra"] = True; bad_envelopes.append(bad)
        bad = deepcopy(envelope); bad["version"] = 1; del bad["context_proof"]; bad_envelopes.append(bad)
        for bad in bad_envelopes:
            with self.subTest(envelope=bad):
                with sqlite3.connect(self.provider.path) as db:
                    db.execute("UPDATE network_operations SET parameters_json=?", (json.dumps(bad),))
                with self.assertRaises(DeviceError): self.provider.query_operation("synthetic-impo-invoke", time.time() + 2)
        with sqlite3.connect(self.provider.path) as db:
            db.execute("UPDATE network_operations SET parameters_json=?", (original["parameters_json"],))
        self.assertEqual(self.say()[0], "submitted")
        self.assertEqual(len(self.server.submissions), 1)

    def test_runtime_provider_and_manifest_require_protected_get_handshake(self):
        state = self.root / "runtime-state"
        device = {"id": "arcs-mini", "owner_ref": "synthetic-owner", "physical_device_id": "synthetic-chip",
                  "node_id": SCOPE["source_node_id"], "product_id": "synthetic-impo-product", "enabled": True,
                  "route": "lifelike_network", "commands": ["device.health", "speaker.say"], "service": self.cfg}
        identity(state, device)
        provider = providers_for(Registry([device]), state)["arcs-mini"]
        self.assertIn("speaker.say", provider.commands)
        self.assertEqual({x["name"] for x in manifest(device, provider)["commands"]}, {"device.health", "speaker.say"})
        self.server.context["capabilities"]["urgent_playback_stop"] = False
        with self.assertRaises(DeviceError): providers_for(Registry([device]), state)
        reads = self.server.context_reads
        readonly = providers_for(Registry([device]), state, for_original_result=True)["arcs-mini"]
        self.assertNotIn("speaker.say", readonly.commands)
        self.assertEqual(reads, self.server.context_reads)
        self.assertFalse(self.server.submissions)

    def test_missing_feedback_bargein_scope_epoch_busy_or_stale_proof_blocks_submission(self):
        cases = [("say_supported", False), ("voice_enabled", False), ("busy", True),
                 ("audio_epoch", 0), ("media_epoch", True), ("session_generation", 0),
                 ("coordinator_epoch", 0), ("voice_context_version", "bad"),
                 ("observed_at", utc(time.time() - 10)), ("user_id", "another-user")]
        for index, (key, value) in enumerate(cases):
            with self.subTest(key=key):
                self.server.context = dict(voice_context(), **{key: value})
                self.assertIn(self.say(request="invalid-" + str(index))[0], {"failed", "unsupported"})
        for capability in ("pcm_stream_playback", "media_websocket", "playback_feedback", "urgent_playback_stop"):
            self.server.context = voice_context(); self.server.context["capabilities"][capability] = False
            self.assertEqual(self.say(request=capability)[0], "unsupported")
        self.assertFalse(self.server.submissions)

    def test_transport_ambiguity_queries_original_id_and_restart_never_reposts(self):
        self.server.delay = .2
        state, evidence = self.say()
        self.assertEqual(state, "submitted")
        body = self.server.submissions[0]
        self.assertEqual(self.server.lookups, [body["action_id"]])
        replacement = LifeLikeNetworkProvider(self.cfg, "synthetic-chip")
        replacement.verify_voice_capability(time.time() + 2)
        self.server.context.update(session_id="replacement-session", media_epoch=77)
        self.assertEqual(self.say(provider=replacement)[0], "submitted")
        self.assertEqual(len(self.server.submissions), 1)
        self.assertEqual(self.server.lookups[-1], body["action_id"])
        with self.assertRaises(DeviceError): self.say(provider=replacement, text="另一句话")
        self.assertEqual(len(self.server.submissions), 1)

    def test_unknown_missing_record_never_reposts_even_after_deadline_and_new_session(self):
        self.server.delay, self.server.lookup_missing = .2, True
        self.assertEqual(self.say()[0], "unknown")
        self.server.context.update(session_id="new-session")
        self.assertEqual(self.say(deadline=time.time() - 1)[0], "unknown")
        self.assertEqual(len(self.server.submissions), 1)

    def test_http_rejection_does_not_prove_original_absent(self):
        self.server.post_error = True
        state, evidence = self.say()
        self.assertEqual(state, "unknown")
        self.assertTrue(evidence["current_http_request_not_dispatched"])
        self.assertIsNone(evidence["not_dispatched"])
        self.assertEqual(len(self.server.submissions), 1)

    def test_completed_requires_real_exact_receipt_not_local_synthesis_or_eos(self):
        self.server.result_status = "completed"
        state, evidence = self.say()
        self.assertEqual(state, "completed")
        self.assertTrue(evidence["device_completed"])
        self.assertTrue(evidence["execution_completed"])
        for index, changes in enumerate(({"device_completed": None}, {"delivery_id": "other"},
                                         {"media_epoch": 77}, {"device_cancelled": True})):
            self.server.speech_changes = changes
            self.assertEqual(self.say(request="bad-receipt-" + str(index))[0], "unknown")
        self.server.speech_changes = {"synthesis_completed": True, "local_stream_sent": True}
        self.server.record_changes = {"completion_scope": "local_stream_sent"}
        self.assertEqual(self.say(request="local-eos")[0], "unknown")

    def test_device_started_and_real_cancelled_are_not_completed(self):
        self.server.result_status = "device_started"
        state, evidence = self.say()
        self.assertEqual(state, "started"); self.assertTrue(evidence["execution_started"])
        self.assertIsNone(evidence["execution_completed"])
        self.server.result_status = "cancelled"
        state, evidence = self.say(request="cancelled-original")
        self.assertEqual(state, "failed"); self.assertTrue(evidence["device_cancelled"])
        self.assertIsNone(evidence["execution_completed"])
        self.assertEqual(evidence["reason"], "device_playback_cancelled")

    def test_http202_alone_cannot_invent_device_receipt(self):
        self.server.record_changes = {"device_received": True}
        self.assertEqual(self.say()[0], "unknown")
        self.assertEqual(len(self.server.submissions), 1)

    def test_original_lookup_works_with_voice_admission_off_and_never_fetches_new_context(self):
        self.say()
        original = self.server.submissions[0]
        self.server.records[original["action_id"]] = voice_record(original, status="completed")
        provider = LifeLikeNetworkProvider({**self.cfg, "voice_enabled": False}, "synthetic-chip")
        before = self.server.context_reads
        state, evidence = provider.query_operation("synthetic-impo-invoke", time.time() + 2)
        self.assertEqual(state, "completed"); self.assertTrue(evidence["read_only_result_query"])
        self.assertEqual(self.server.context_reads, before); self.assertEqual(len(self.server.submissions), 1)

    def test_saved_delivery_generation_cannot_change_on_original_lookup(self):
        self.say()
        action = self.server.submissions[0]["action_id"]
        self.server.records[action]["speech"]["playback_generation"] += 1
        state, evidence = self.provider.query_operation("synthetic-impo-invoke", time.time() + 2)
        self.assertEqual(state, "unknown")
        self.assertEqual(evidence["gateway_error"], None)
        self.assertEqual(len(self.server.submissions), 1)

    def test_plain_text_is_never_rewritten_and_invalid_inputs_do_not_dispatch(self):
        for index, text in enumerate(("", " leading", "trailing ", "line\nbreak", "\u202ehidden", "<speak>x</speak>",
                                      "**markup**", "x&y", "x/y", "x|y", "~x", "http://example.invalid", "www.example.invalid", "x" * 81, "\ud800")):
            with self.subTest(index=index):
                with self.assertRaises(DeviceError): self.say(request="bad-text-" + str(index), text=text)
        self.assertFalse(self.server.submissions)
        validate("speaker.say", {"text": "连接成功。"})

    def test_concurrent_same_invoke_and_core_journal_duplicate_submit_once(self):
        device = {"id": "arcs-mini", "owner_ref": "synthetic-owner", "physical_device_id": "synthetic-chip",
                  "enabled": True, "commands": ["speaker.say"]}
        journal = Journal(self.root / "core.sqlite3")
        controller = Controller(Registry([device]), journal, {"arcs-mini": self.provider})
        def invoke(_):
            return controller.execute("arcs-mini", "arcs-mini", "speaker.say", {"text": "连接成功"}, "noise-invoke", time.time() + 5)
        with ThreadPoolExecutor(max_workers=6) as pool:
            results = list(pool.map(invoke, range(12)))
        self.assertEqual(len(self.server.submissions), 1)
        self.assertTrue(any(r["duplicate"] for r in results))
        with sqlite3.connect(journal.path) as db:
            row = db.execute("SELECT parameters_summary,evidence FROM operations").fetchone()
        self.assertNotIn("连接成功", " ".join(row))

    def test_independent_provider_ledger_serializes_racing_prepare_before_single_post(self):
        barrier = threading.Barrier(6)
        def context(_deadline):
            barrier.wait(timeout=2)
            return voice_context()
        with patch.object(self.provider, "_voice_context", side_effect=context), ThreadPoolExecutor(max_workers=6) as pool:
            results = list(pool.map(lambda _: self.say(), range(6)))
        self.assertEqual(len(self.server.submissions), 1)
        self.assertTrue(all(state in {"submitted", "unknown"} for state, _ in results))

    def test_encrypted_simulated_impo_invoke_reaches_voice_http_once_with_original_text(self):
        self.encrypted_impo_speech_case()

    def test_encrypted_simulated_impo_cold_idle_invoke_preserves_zero_and_once_submission(self):
        self.server.context = cold_voice_context()
        self.encrypted_impo_speech_case()
        self.assertEqual(type(self.server.submissions[0]["audio_epoch"]), int)
        self.assertEqual(self.server.submissions[0]["audio_epoch"], 0)

    def encrypted_impo_speech_case(self):
        _, Description, LinkSession, Outcome, _, _ = sdk_imports()
        spec = importlib.util.spec_from_file_location("impo_voice_fake_vm", ROOT / "vendor/impo_gadget_sdk/linux/tests/test_link_client.py")
        fixture = importlib.util.module_from_spec(spec); spec.loader.exec_module(fixture)
        self.provider.verify_voice_capability(time.time() + 2)
        device = {"id": "arcs-mini", "owner_ref": "synthetic-owner", "physical_device_id": "synthetic-chip",
                  "enabled": True, "commands": ["speaker.say"]}
        manifest(device, self.provider)
        controller = Controller(Registry([device]), Journal(self.root / "noise-core.sqlite3"), {"arcs-mini": self.provider})
        self.server.result_status = "completed"  # Simulated exact device receipt, never a physical sound.
        async def scenario():
            a, b = asyncio.Queue(), asyncio.Queue()
            device_ws, vm_ws = fixture.Pipe(a, b), fixture.Pipe(b, a)
            async def connect(_url, _headers): return device_ws
            Session = build_session_class(LinkSession)
            session = Session(noise_host="simulation.invalid", vm_id="synthetic-vm", vm_auth_token="synthetic-token",
                              device=Description(node_id=SCOPE["source_node_id"], display_name="Synthetic LS26", version="0.1.0",
                                                 commands={"speaker.say": SPECS["speaker.say"]}),
                              run_command=None, controller=controller, source="arcs-mini", state_path=self.root / "link.json", connect=connect)
            vm = fixture.FakeVm(vm_ws)
            task = asyncio.create_task(session.run(asyncio.Event()))
            try:
                await vm.handshake(); await vm.accept_control_stream()
                register = await vm.next_message()
                self.assertEqual(set(register["params"]["commands_v2"]), {"speaker.say"})
                await vm.send_message({"id": register["id"], "ok": True})
                invoke = {"method": "link.invoke", "id": "encrypted-impo-say", "command": "speaker.say",
                          "params": {"text": "连接成功"}, "timeout_ms": 3000}
                await vm.send_message(invoke)
                result = await vm.next_message()
                self.assertEqual(result["id"], invoke["id"])
                self.assertEqual(result["payload"]["status"], "completed")
                self.assertTrue(result["payload"]["evidence"]["device_completed"])
                await vm.send_message(invoke)
                self.assertTrue((await vm.next_message())["payload"]["duplicate"])
                self.assertEqual(len(self.server.submissions), 1)
                self.assertEqual(self.server.submissions[0]["invoke_id"], invoke["id"])
                self.assertEqual(self.server.submissions[0]["arguments"], invoke["params"])
                await vm.send_message({"event": "link.unpaired"})
                self.assertEqual(await asyncio.wait_for(task, 2), Outcome.UNPAIRED)
            finally:
                task.cancel(); await asyncio.gather(task, return_exceptions=True)
        asyncio.run(asyncio.wait_for(scenario(), 10))


if __name__ == "__main__":
    unittest.main()
