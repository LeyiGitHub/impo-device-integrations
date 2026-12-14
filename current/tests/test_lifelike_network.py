"""Synthetic protected Gateway protocol; no account or real device is used."""
from copy import deepcopy
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import tempfile
import threading
import time
import unittest
from unittest.mock import patch

from impo_devices.config import identity
from impo_devices.core import DeviceError, Registry, utc
from impo_devices.lifelike_network import BODY_FIELDS, PREFIX, LifeLikeNetworkProvider
from impo_devices.runtime import providers_for


SCOPE = {"user_id": "test-user", "tenant_id": "test-tenant", "product_id": "test-product",
         "device_id": "canonical-cloud-device", "robot_device_id": "verified-firmware-id",
         "source_node_id": "existing-stable-impo-node"}


class Gateway(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def send(self, status, value):
        self.send_response(status)
        self.end_headers()
        try:
            self.wfile.write(json.dumps(value, ensure_ascii=False).encode())
        except (BrokenPipeError, ConnectionResetError):
            pass

    def auth(self):
        if self.headers.get("Authorization") != "Bearer SYNTHETIC_GRANT_TOKEN":
            self.send(401, {"error": "unauthorized", "not_dispatched": True})
            return False
        return True

    def do_GET(self):
        self.server.calls.append(("GET", self.path, None, dict(self.headers)))
        if not self.auth():
            return
        if self.path == PREFIX + "/context":
            self.server.context_reads += 1
            value = deepcopy(self.server.context)
            value.update(self.server.context_changes.get(self.server.context_reads, {}))
            return self.send(self.server.context_status, value)
        if self.path.startswith(PREFIX + "/operations/"):
            action = self.path.rsplit("/", 1)[-1]
            self.server.lookups.append(action)
            record = self.server.records.get(action)
            if record is None or self.server.lookup_missing:
                return self.send(404, {"error": "operation_not_found", "not_dispatched": True})
            record = deepcopy(record)
            record.update(self.server.lookup_changes)
            return self.send(200, {"operation": record})
        self.send(404, {"error": "not_found"})

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", 0))))
        self.server.calls.append(("POST", self.path, body, dict(self.headers)))
        if not self.auth():
            return
        if self.path != PREFIX + "/operations":
            return self.send(404, {"error": "not_found"})
        if self.server.post_error:
            status, code, not_dispatched = self.server.post_error
            return self.send(status, {"error": code, "not_dispatched": not_dispatched,
                                     "dispatch_scope": "this_http_request",
                                     "prior_operation_may_have_executed": self.server.error_prior})
        if set(body) != set(BODY_FIELDS):
            return self.send(400, {"error": "invalid_request", "not_dispatched": True})
        if body["action_id"] in self.server.records:
            original = self.server.records[body["action_id"]]
            if any(original[key] != body[key] for key in BODY_FIELDS):
                return self.send(409, {"error": "action_conflict", "not_dispatched": True})
            return self.send(200, {"operation": original})
        record = {**body, **SCOPE, "requested_at": utc(), "updated_at": utc(),
                  "dispatch_intent_recorded": True, "device_received": True,
                  "execution_started": None, "execution_completed": None, "not_dispatched": False}
        if body["tool_name"] == "ls.set_volume":
            self.server.effects.append(deepcopy(body))
            self.server.volume = int(body["arguments"]["value"])
            record.update(status="device_received", reported_volume=self.server.volume)
            record.update(self.server.setter_changes)
        else:
            self.server.reads.append(deepcopy(body))
            record.update(status="completed", execution_completed=True, completion_scope="device_volume_read",
                          reported_volume=self.server.volume if self.server.readback_volume is None else self.server.readback_volume)
            record.update(self.server.getter_changes)
        self.server.records[body["action_id"]] = deepcopy(record)
        if body["tool_name"] == "ls.set_volume" and self.server.setter_delay:
            time.sleep(self.server.setter_delay)
        self.send(200, {"operation": record})


class LifeLikeNetworkTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = ThreadingHTTPServer(("127.0.0.1", 0), Gateway)
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()
        cls.thread.join()

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.state = Path(temporary.name) / "network-operations.sqlite3"
        self.env = patch.dict(os.environ, {"REPLACE_WITH_PRIVATE_CREDENTIAL": "SYNTHETIC_GRANT_TOKEN"})
        self.env.start()
        self.addCleanup(self.env.stop)
        self.server.context = {**SCOPE, "online": True, "session_id": "live-session",
                               "connection_epoch": 3, "catalog_version": "catalog-1", "last_seen_at": utc(),
                               "observed_at": utc(), "catalog_observed_at": utc(),
                               "tools": [{"name": "ls.set_volume", "input_schema": {}},
                                                               {"name": "ls.get_device_info", "input_schema": {}}]}
        self.server.calls, self.server.effects, self.server.reads, self.server.lookups = [], [], [], []
        self.server.records, self.server.context_changes, self.server.lookup_changes = {}, {}, {}
        self.server.setter_changes, self.server.getter_changes = {}, {}
        self.server.context_status, self.server.context_reads = 200, 0
        self.server.post_error, self.server.lookup_missing = None, False
        self.server.error_prior = None
        self.server.setter_delay, self.server.volume, self.server.readback_volume = 0, 80, None
        self.cfg = {**SCOPE, "owner_ref": "unchanged-local-owner", "provider_state_path": str(self.state),
                    "base_url": "http://127.0.0.1:" + str(self.server.server_port), "writes_enabled": True,
                    "request_timeout_seconds": .05, "recovery_timeout_seconds": .2}
        self.provider = LifeLikeNetworkProvider(self.cfg, "unchanged-chip-identity")

    def execute(self, command="speaker.set_volume", params=None, request_id="original-impo-invoke", deadline=None):
        return self.provider.execute(command, {"volume": 70} if params is None else params, request_id=request_id,
                                     deadline=time.time() + 3 if deadline is None else deadline)

    def test_uses_grant_scoped_exact_network_contract_and_independent_real_getter(self):
        status, evidence = self.execute()
        self.assertEqual(status, "device_received")
        self.assertEqual((evidence["requested_volume"], evidence["stored_volume"]), (70, 70))
        self.assertEqual(evidence["physical_device_id"], "unchanged-chip-identity")
        self.assertEqual(evidence["device_id"], "canonical-cloud-device")
        self.assertTrue(evidence["device_received"])
        self.assertIsNone(evidence["execution_completed"])
        self.assertEqual(evidence["audible_effect"], "not_observed")
        self.assertEqual(evidence["catalog_observed_at"], self.server.context["catalog_observed_at"])
        self.assertEqual(len(self.server.effects), 1)
        self.assertEqual(len(self.server.reads), 1)
        write, read = self.server.effects[0], self.server.reads[0]
        self.assertEqual(write["invoke_id"], "original-impo-invoke")
        self.assertEqual(write["request_id"], read["request_id"])
        self.assertNotEqual(write["action_id"], read["action_id"])
        self.assertEqual(write["arguments"], {"intent": "set", "value": "70", "unit": "百分比"})
        self.assertEqual(read["arguments"], {"fields": ["volume"]})
        for method, path, body, headers in self.server.calls:
            self.assertTrue(path.startswith(PREFIX))
            self.assertNotIn("debug", path)
            self.assertEqual(headers["Authorization"], "Bearer SYNTHETIC_GRANT_TOKEN")
            self.assertNotIn("X-Internal-Token", headers)
            self.assertNotIn("X-Debug-Token", headers)

    def test_read_only_health_returns_actual_reply_never_old_usb_or_requested_volume(self):
        self.server.volume = 43
        status, evidence = self.execute("device.health", {})
        self.assertEqual((status, evidence["volume"]), ("completed", 43))
        self.assertEqual(evidence["volume_source"], "device_mcp_reply")
        self.assertEqual(self.server.effects, [])
        self.assertEqual(len(self.server.reads), 1)

    def test_scope_mismatch_all_fields_fails_before_any_device_tool(self):
        for field in SCOPE:
            with self.subTest(field=field):
                self.server.context_changes = {self.server.context_reads + 1: {field: "other"}}
                status, evidence = self.execute(request_id="test-" + field)
                self.assertEqual((status, evidence["reason"]), ("failed", "scope_mismatch"))
                self.assertTrue(evidence["not_dispatched"])
        self.assertEqual(self.server.effects, [])
        self.assertEqual(self.server.reads, [])

    def test_offline_stale_epoch_and_missing_catalog_are_distinct(self):
        cases = [({"online": False}, "offline", "device_offline"),
                 ({"last_seen_at": utc(time.time()-1000)}, "failed", "stale_last_seen_at"),
                 ({"observed_at": utc(time.time()+100)}, "failed", "stale_observed_at"),
                 ({"catalog_observed_at": utc(time.time()-1000)}, "failed", "stale_catalog_observed_at"),
                 ({"catalog_observed_at": None}, "failed", "stale_catalog_observed_at"),
                 ({"connection_epoch": 0}, "failed", "invalid_connection_epoch"),
                 ({"tools": [{"name": "ls.set_volume"}]}, "unsupported", "unsupported_tool")]
        for index, (changes, expected, reason) in enumerate(cases):
            with self.subTest(reason=reason):
                self.server.context_changes = {self.server.context_reads + 1: changes}
                state, evidence = self.execute(request_id="bad-context-" + str(index))
                self.assertEqual((state, evidence["reason"]), (expected, reason))
                self.assertTrue(evidence["not_dispatched"])
        self.assertFalse(self.server.effects)

    def test_post_rejection_only_proves_this_http_call_and_original_is_queried(self):
        for index, (http_status, reason, expected) in enumerate([(401, "unauthorized", "failed"),
                (403, "grant_target_mismatch", "failed"), (409, "session_changed", "failed"),
                (409, "epoch_changed", "failed"), (409, "catalog_changed", "failed"),
                (408, "deadline_expired", "expired"), (503, "device_offline", "offline")]):
            with self.subTest(reason=reason):
                self.server.post_error = http_status, reason, True
                status, evidence = self.execute(request_id="reject-" + str(index))
                self.assertEqual(status, "unknown")
                self.assertEqual(evidence["gateway_error"], reason)
                self.assertTrue(evidence["current_http_request_not_dispatched"])
                self.assertEqual(evidence["dispatch_scope"], "this_http_request")
                self.assertIsNone(evidence["not_dispatched"])
                self.assertEqual(self.server.lookups[-1], evidence["gateway_action_id"])
        self.assertFalse(self.server.effects)

    def test_http_timeout_only_queries_original_action_id_and_does_not_repost(self):
        self.server.setter_delay = .12
        status, evidence = self.execute()
        self.assertEqual(status, "device_received")
        self.assertEqual(len(self.server.effects), 1)
        self.assertEqual(self.server.lookups, [self.server.effects[0]["action_id"]])
        self.assertEqual(evidence["stored_volume"], 70)

    def test_unknown_missing_lookup_does_not_retry_fallback_or_invent_readback(self):
        self.server.setter_delay, self.server.lookup_missing = .12, True
        status, evidence = self.execute()
        self.assertEqual(status, "unknown")
        self.assertIsNone(evidence["not_dispatched"])
        self.assertFalse(evidence["usb_fallback_used"])
        self.assertNotIn("stored_volume", evidence)
        self.assertEqual((len(self.server.effects), len(self.server.reads)), (1, 0))

    def test_lookup_requires_entire_original_scope_and_body(self):
        self.server.setter_delay = .12
        self.server.lookup_changes = {"connection_epoch": 88}
        state, evidence = self.execute()
        self.assertEqual(state, "unknown")
        self.assertEqual(len(self.server.effects), 1)
        self.assertFalse(self.server.reads)

    def test_restart_migration_recovers_original_deadline_and_context_without_new_post(self):
        self.server.setter_delay, self.server.lookup_missing = .12, True
        self.assertEqual(self.execute()[0], "unknown")
        action = self.server.effects[0]["action_id"]
        original_body = deepcopy(self.server.effects[0])
        self.server.setter_delay, self.server.lookup_missing = 0, False
        self.provider = LifeLikeNetworkProvider(self.cfg, "unchanged-chip-identity")
        self.server.context_changes = {self.server.context_reads + 1: {"session_id": "new-session"}}
        status, evidence = self.execute(deadline=time.time()-1)
        self.assertEqual(status, "device_received")
        self.assertTrue(evidence["recovered_original_operation"])
        self.assertEqual(evidence["independent_readback"], "not_recorded")
        self.assertEqual(evidence["gateway_action_id"], action)
        self.assertEqual(self.server.records[action]["deadline_at"], original_body["deadline_at"])
        self.assertEqual((len(self.server.effects), len(self.server.reads)), (1, 0))

    def test_same_invoke_changed_parameters_or_scope_cannot_create_a_new_action(self):
        self.execute()
        with self.assertRaises(DeviceError) as error:
            self.execute(params={"volume": 65})
        self.assertEqual(error.exception.code, "request_conflict")
        other = LifeLikeNetworkProvider(dict(self.cfg, source_node_id="other-node"), "unchanged-chip-identity")
        with self.assertRaises(DeviceError):
            other.execute("speaker.set_volume", {"volume": 70}, request_id="original-impo-invoke", deadline=time.time()+2)
        self.assertEqual(len(self.server.effects), 1)

    def test_setter_ack_does_not_hide_readback_mismatch_or_reconnect(self):
        self.server.readback_volume = 31
        status, evidence = self.execute()
        self.assertEqual((status, evidence["reason"]), ("unknown", "volume_readback_mismatch"))
        self.assertTrue(evidence["device_received"])
        self.assertEqual(evidence["stored_volume"], 31)
        self.server.context_changes = {self.server.context_reads + 2: {"session_id": "replacement-session"}}
        status, evidence = self.execute(request_id="another-invoke")
        self.assertEqual(status, "unknown")
        self.assertTrue(evidence["device_received"])
        self.assertFalse(evidence["not_dispatched"])
        self.assertIsNone(evidence["execution_completed"])

    def test_disabled_writes_say_stop_and_invalid_volume_never_send_network_actions(self):
        provider = LifeLikeNetworkProvider(dict(self.cfg, writes_enabled=False), "unchanged-chip-identity")
        self.assertEqual(provider.commands, {"device.health"})
        for command, params in [("speaker.set_volume", {"volume": 70}), ("speaker.say", {"text": "连接成功"}),
                                ("speaker.stop", {})]:
            with self.subTest(command=command), self.assertRaises(DeviceError):
                provider.execute(command, params, request_id="disabled", deadline=time.time()+1)
        with self.assertRaises(DeviceError):
            self.execute(params={"volume": 9})
        self.assertFalse(self.server.calls)

    def test_expired_fresh_request_has_no_effect_and_no_network(self):
        status, evidence = self.execute(deadline=time.time()-1)
        self.assertEqual(status, "expired")
        self.assertTrue(evidence["not_dispatched"])
        self.assertEqual(self.server.calls, [])

    def test_remote_http_redirect_credentials_and_unverified_scope_configs_rejected(self):
        for changes in ({"base_url": "http://192.0.2.1"}, {"base_url": "https://user:secret@invalid.test"},
                        {"base_url": "https://gateway.invalid/debug"}, {"base_url": "https://gateway.invalid?key=secret"},
                        {"robot_device_id": ""}, {"device_id": ""}, {"writes_enabled": "true"},
                        {"request_timeout_seconds": float("nan")}, {"debug_token_env": "DEBUG_TOKEN"}):
            with self.subTest(changes=changes), self.assertRaises(DeviceError):
                LifeLikeNetworkProvider(dict(self.cfg, **changes), "unchanged-chip-identity")

    def test_explicit_original_result_query_is_get_only_and_works_with_writes_disabled(self):
        self.execute()
        original_effects, original_reads, original_context = len(self.server.effects), len(self.server.reads), self.server.context_reads
        provider = LifeLikeNetworkProvider(dict(self.cfg, writes_enabled=False), "unchanged-chip-identity")
        status, evidence = provider.query_operation("original-impo-invoke", time.time()+1)
        self.assertEqual((status, evidence["stored_volume"]), ("device_received", 70))
        self.assertTrue(evidence["read_only_result_query"])
        self.assertEqual(len(evidence["operation_body_sha256"]), 64)
        self.assertEqual((len(self.server.effects), len(self.server.reads), self.server.context_reads),
                         (original_effects, original_reads, original_context))

    def test_query_rejects_changed_body_digest_and_unknown_request_without_network(self):
        self.execute()
        before = len(self.server.calls)
        with self.assertRaises(DeviceError) as unknown:
            self.provider.query_operation("unrecorded-invoke", time.time()+1)
        self.assertEqual(unknown.exception.code, "operation_not_found")
        with self.provider._db() as db:
            db.execute("UPDATE network_operations SET body_sha256='tampered' WHERE phase='set_volume'")
        with self.assertRaises(DeviceError) as conflict:
            self.provider.query_operation("original-impo-invoke", time.time()+1)
        self.assertEqual(conflict.exception.code, "operation_record_conflict")
        self.assertEqual(len(self.server.calls), before)

    def test_network_route_uses_migrated_identity_and_private_state_path(self):
        state_root = self.state.parent / "migrated-state"
        device = {"id": "arcs-mini", "owner_ref": "unchanged-local-owner", "physical_device_id": "unchanged-chip-identity",
                  "node_id": SCOPE["source_node_id"], "product_id": "unchanged-impo-product", "enabled": True,
                  "route": "lifelike_network", "commands": ["device.health"], "service": dict(self.cfg, writes_enabled=False,
                  source_node_id="untrusted-config-override", owner_ref="untrusted-owner-override")}
        registry = Registry([device])
        with self.assertRaises(DeviceError) as missing:
            providers_for(registry, state_root)
        self.assertEqual(missing.exception.code, "identity_conflict")
        identity(state_root, device)  # Synthetic migrated identity only.
        provider = providers_for(registry, state_root)["arcs-mini"]
        self.assertEqual(provider.scope["source_node_id"], device["node_id"])
        self.assertEqual(provider.owner_ref, device["owner_ref"])
        self.assertEqual(provider.device_id, device["physical_device_id"])
        self.assertEqual(provider.path, (state_root / "arcs-mini" / "network-operations.sqlite3").resolve())
        self.assertEqual(provider.commands, {"device.health"})

    def test_prior_may_have_executed_error_recovers_original_record_without_false_non_dispatch(self):
        self.execute()
        body = deepcopy(self.server.effects[0])
        row = self.provider._find("original-impo-invoke", "set_volume", "speaker.set_volume", {"volume": 70})
        self.server.post_error, self.server.error_prior = (503, "operation_store_unavailable", True), True
        self.server.lookup_missing = True
        # Exercise one POST failure with an already recorded original ActionID.
        # There is no second physical dispatch, and failed lookup stays unknown.
        from impo_devices.lifelike_network import _NetworkFailure
        with self.assertRaises(_NetworkFailure) as caught:
            self.provider._submit(row, time.time()+1)
        error = caught.exception
        self.assertEqual(error.reason, "dispatch_outcome_unknown")
        self.assertTrue(error.prior_operation_may_have_executed)
        self.assertIsNone(error.not_dispatched)
        self.assertEqual(self.server.lookups[-1], body["action_id"])
        self.assertEqual(len(self.server.effects), 1)
        self.server.lookup_missing = False
        record = self.provider._submit(row, time.time()+1)
        self.assertEqual(record["status"], "device_received")
        self.assertEqual(record["action_id"], body["action_id"])
        self.assertEqual(len(self.server.effects), 1)

    def test_true_catalog_time_must_meet_max_age_even_when_context_query_is_new(self):
        self.provider.max_age = 1
        self.server.context["catalog_observed_at"] = utc(time.time()-2)
        status, evidence = self.execute()
        self.assertEqual((status, evidence["reason"]), ("failed", "stale_catalog_observed_at"))
        self.assertTrue(evidence["not_dispatched"])
        self.assertFalse(self.server.effects)
        self.assertFalse(self.server.reads)


if __name__ == "__main__":
    unittest.main()
