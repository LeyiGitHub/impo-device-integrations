import http.client
import json
import threading
import unittest
from io import BytesIO
from unittest.mock import patch

from server import Console, Gateway, Problem, parse_volume, parse_capture


class FakeGateway:
    def __init__(self):
        self.online = True
        self.session = "physical-session-1"
        self.calls = []
        self.error = None
        self.volume_calls = []
        self.current_volume = 35

        self.text_only = False
        self.input_calls = []
        self.exit_calls = []
        self.interrupt_calls = []
        self.presentation_calls = []
        self.chat_calls = []

    def presentation(self, session):
        self.presentation_calls.append(session)
        return {"session_id": session, "events": [{"at_unix_ms": 1, "stage": "runtime_output",
                                                 "client_turn_id": "turn-test", "intent": "AFFIRM"}]}

    def chat(self, session):
        self.chat_calls.append(session)
        return {"session_id": session, "messages": [{"role": "user", "text": "请点头", "run_id": "run-test"},
                                                  {"role": "assistant", "text": "好的", "run_id": "run-test"}]}

    def exit_dialogue(self, session):
        self.exit_calls.append(session)
        if self.error: raise self.error
        return {"session_id": session, "status": "ended", "device_idle_confirmed": False}

    def state(self):
        return {"online": self.online, "session_id": self.session,
                "device_id": "target-device", "tenant_id": "tenant_dev", "text_only": self.text_only}

    def connection_state(self):
        return self.state()

    def input_mode(self, session, enabled=None):
        if enabled is not None:
            self.input_calls.append((session, enabled))
            if self.error:
                raise self.error
            self.text_only = enabled
        return {"session_id": session, "enabled": self.text_only}

    def submit(self, text, session, interrupt=False):
        if interrupt: self.interrupt_calls.append((text, session))
        self.calls.append((text, session))
        if self.error:
            raise self.error
        return {"status": "accepted", "session_id": session, "client_turn_id": "turn-test"}

    def volume(self, session, value=None):
        self.volume_calls.append((session, value))
        if self.error:
            raise self.error
        if value is not None:
            self.current_volume = value
        return {"session_id": session, "volume": self.current_volume, "muted": self.current_volume == 0}


class ConsoleTest(unittest.TestCase):
    def setUp(self):
        self.gateway = FakeGateway()
        self.server = Console(0, self.gateway)
        self.worker = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.worker.start()

    def tearDown(self):
        self.server.shutdown()
        self.server.server_close()
        self.worker.join()

    def call(self, method="GET", path="/api/state", body=None, headers=None):
        defaults = {"Origin": self.server.origin, "X-Console-Token": self.server.csrf,
                    "Content-Type": "application/json"}
        defaults.update(headers or {})
        conn = http.client.HTTPConnection("127.0.0.1", self.server.server_port, timeout=2)
        conn.request(method, path, body=body, headers=defaults)
        response = conn.getresponse()
        result = (response.status, response.read(), dict(response.getheaders()))
        conn.close()
        return result

    def body(self, **extra):
        body = {"text": "请开心地点头。", "request_id": "12345678-12345678", "session_id": self.gateway.session}
        body.update(extra)
        return json.dumps(body)

    def test_state_and_static_security(self):
        status, raw, headers = self.call()
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(raw)["device_id"], "target-device")
        self.assertTrue(json.loads(raw)["presentation_available"])
        self.assertEqual(headers["Cache-Control"], "no-store")
        for path in ("/", "/app.js", "/style.css"):
            status, raw, headers = self.call(path=path)
            self.assertEqual(status, 200)
            self.assertIn("frame-ancestors 'none'", headers["Content-Security-Policy"])
        self.assertEqual(self.call(path="/../server.py")[0], 404)

    def test_presentation_is_read_only_and_fixed_to_current_session(self):
        status, raw, _ = self.call(path="/api/presentation")
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(raw)["events"][0]["intent"], "AFFIRM")
        self.assertEqual(self.gateway.presentation_calls, [self.gateway.session])
        self.assertEqual(self.call(path="/api/presentation?session_id=other")[0], 404)
        self.gateway.online = False
        self.assertEqual(self.call(path="/api/presentation")[0], 409)
        self.assertEqual(len(self.gateway.presentation_calls), 1)

    def test_presentation_rejects_changed_connection(self):
        def change_session(session):
            self.gateway.session = "replacement"
            return {"session_id": session, "events": []}
        self.gateway.presentation = change_session
        self.assertEqual(self.call(path="/api/presentation")[0], 409)

    def test_chat_is_read_only_and_scoped_to_live_session(self):
        status, raw, _ = self.call(path="/api/chat")
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(raw)["messages"][1]["text"], "好的")
        self.assertEqual(self.gateway.chat_calls, [self.gateway.session])
        self.assertEqual(self.call(path="/api/chat?session_id=other")[0], 404)
        self.gateway.online = False
        self.assertEqual(self.call(path="/api/chat")[0], 409)

    def test_chat_rejects_changed_connection(self):
        def change_session(session):
            self.gateway.session = "replacement"
            return {"session_id": session, "messages": []}
        self.gateway.chat = change_session
        self.assertEqual(self.call(path="/api/chat")[0], 409)

    def test_watch_target_is_separate_and_read_only(self):
        watch = FakeGateway()
        watch.device = "reachy-device"
        watch.session = "reachy-session"
        self.server.watch_gateway = watch
        status, raw, _ = self.call(path="/api/watch/presentation")
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(raw)["device_id"], "reachy-device")
        self.assertEqual(watch.presentation_calls, ["reachy-session"])
        self.assertEqual(self.gateway.presentation_calls, [])
        self.assertEqual(self.call(path="/api/state")[0], 200)
        watch.online = False
        self.assertEqual(self.call(path="/api/watch/presentation")[0], 409)

    def test_watch_chat_remains_separate(self):
        watch = FakeGateway()
        watch.session = "reachy-session"
        self.server.watch_gateway = watch
        status, raw, _ = self.call(path="/api/watch/chat")
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(raw)["session_id"], "reachy-session")
        self.assertEqual(watch.chat_calls, ["reachy-session"])
        self.assertEqual(self.gateway.chat_calls, [])

    def test_gateway_chat_validates_scope_and_shape(self):
        gateway = Gateway("http://127.0.0.1:28080", "test-token", "tenant_dev", "target-device")
        def response(path, payload=None, timeout=4):
            self.assertEqual(path, "/debug/agent/presentation-chat?session_id=physical-session-1")
            return 200, {"session_id": "physical-session-1", "tenant_id": "tenant_dev",
                         "device_id": "target-device", "messages": [{"role": "assistant", "text": "好的", "run_id": "run-1"}]}
        gateway.request = response
        self.assertEqual(gateway.chat("physical-session-1")["messages"][0]["text"], "好的")
        gateway.request = lambda *_args, **_kwargs: (200, {"session_id": "other", "tenant_id": "tenant_dev",
                                                        "device_id": "target-device", "messages": []})
        with self.assertRaises(Problem): gateway.chat("physical-session-1")
        gateway.request = lambda *_args, **_kwargs: (200, {"session_id": "physical-session-1", "tenant_id": "tenant_dev",
                                                        "device_id": "target-device", "messages": [{"role": "tool", "text": "private"}]})
        with self.assertRaises(Problem): gateway.chat("physical-session-1")

    def test_preparation_trace_is_supported_but_scope_and_shape_stay_strict(self):
        gateway = Gateway("http://127.0.0.1:28080", "test-token", "tenant_dev", "target-device")
        body = {"session_id": "physical-session-1", "tenant_id": "tenant_dev",
                "device_id": "target-device", "events": []}
        gateway.request = lambda *_args, **_kwargs: (200, body)
        for stage in ("prepare_sent", "prepare_not_sent"):
            body["events"] = [{"at_unix_ms": 1, "stage": stage, "cue_id": "cue-1",
                               "reason_code": "preparation_control_unavailable", "private": "drop-me"}]
            result = gateway.presentation("physical-session-1")
            self.assertEqual(result["events"][0]["stage"], stage)
            self.assertNotIn("private", result["events"][0])
        for field, value in (("stage", "unrecognized"), ("at_unix_ms", True), ("cue_id", 123)):
            with self.subTest(field=field):
                saved = body["events"][0].copy()
                body["events"][0][field] = value
                with self.assertRaises(Problem): gateway.presentation("physical-session-1")
                body["events"][0] = saved
        body["session_id"] = "another-session"
        with self.assertRaises(Problem): gateway.presentation("physical-session-1")

    def test_failed_trace_does_not_break_chat_endpoint(self):
        self.gateway.presentation = lambda *_: (_ for _ in ()).throw(Problem(502, "invalid_presentation_response"))
        self.assertEqual(self.call(path="/api/presentation")[0], 502)
        status, raw, _ = self.call(path="/api/chat")
        self.assertEqual(status, 200)
        self.assertEqual(len(json.loads(raw)["messages"]), 2)

    def test_gateway_twin_missing_after_restart_is_offline(self):
        gateway = Gateway("http://127.0.0.1:28080", "test-token", "tenant_dev", "target-device")
        gateway.request = lambda *_args, **_kwargs: (_ for _ in ()).throw(Problem(404, "twin_not_found"))
        self.assertFalse(gateway.connection_state()["online"])
        gateway.request = lambda *_args, **_kwargs: (_ for _ in ()).throw(Problem(401, "gateway_auth_failed"))
        with self.assertRaises(Problem): gateway.connection_state()

    def test_exit_strict_target_csrf_and_idempotence(self):
        payload = json.dumps({"session_id": self.gateway.session, "request_id": "exit-123456789012"})
        self.assertEqual(self.call("POST", "/api/exit", payload, {"X-Console-Token": "wrong"})[0], 403)
        self.assertEqual(self.call("POST", "/api/exit", '{}')[0], 400)
        self.assertEqual(self.call("POST", "/api/exit", payload.replace(self.gateway.session, "other"))[0], 409)
        for _ in range(2):
            status, body, _ = self.call("POST", "/api/exit", payload)
            self.assertEqual(status, 200)
            self.assertFalse(json.loads(body)["device_idle_confirmed"])
        self.assertEqual(len(self.gateway.exit_calls), 1)

    def test_exit_uncertain_not_retried(self):
        self.gateway.error = Problem(502, "timeout")
        body = json.dumps({"session_id": self.gateway.session, "request_id": "exit-123456789012"})
        for _ in range(2): self.assertEqual(self.call("POST", "/api/exit", body)[0], 502)
        self.assertEqual(len(self.gateway.exit_calls), 1)

    def test_forward_exact_text_and_fixed_session(self):
        status, raw, _ = self.call("POST", "/api/turn", self.body())
        self.assertEqual(status, 202)
        self.assertEqual(json.loads(raw)["client_turn_id"], "turn-test")
        self.assertEqual(self.gateway.calls, [("请开心地点头。", "physical-session-1")])

    def test_interrupt_security_idempotency_and_separate_intent(self):
        self.assertEqual(self.call("POST", "/api/interrupt", self.body(), {"X-Console-Token": "wrong"})[0], 403)
        self.assertEqual(self.call("POST", "/api/interrupt", self.body(session_id="other"))[0], 409)
        self.assertEqual(self.call("POST", "/api/interrupt", self.body(device_id="other"))[0], 400)
        for _ in range(2):
            self.assertEqual(self.call("POST", "/api/interrupt", self.body())[0], 202)
        self.assertEqual(len(self.gateway.interrupt_calls), 1)
        self.assertEqual(self.call("POST", "/api/turn", self.body())[0], 409)
        self.assertEqual(self.gateway.exit_calls, [])

    def test_interrupt_uncertain_not_retried(self):
        self.gateway.error = Problem(502, "timeout")
        for _ in range(2):
            self.assertEqual(self.call("POST", "/api/interrupt", self.body())[0], 502)
        self.assertEqual(len(self.gateway.interrupt_calls), 1)

    def test_interrupt_shares_send_exit_lock(self):
        with self.server.send_lock:
            self.assertEqual(self.call("POST", "/api/interrupt", self.body())[0], 409)
        self.assertEqual(self.gateway.interrupt_calls, [])

    def test_input_mode_toggle_and_text(self):
        for enabled in (True, False):
            body = json.dumps({"session_id": self.gateway.session, "enabled": enabled})
            status, raw, _ = self.call("POST", "/api/input-mode", body)
            self.assertEqual(status, 200)
            self.assertEqual(json.loads(raw)["enabled"], enabled)
        self.assertEqual(self.gateway.input_calls, [(self.gateway.session, True), (self.gateway.session, False)])
        self.assertEqual(self.call("POST", "/api/turn", self.body())[0], 202)

    def test_input_mode_validates_target_and_boolean(self):
        for body in ({"session_id": self.gateway.session, "enabled": "true"},
                     {"session_id": self.gateway.session, "enabled": 1},
                     {"session_id": self.gateway.session, "enabled": True, "device_id": "other"},
                     {"session_id": "old-session", "enabled": True}):
            self.assertIn(self.call("POST", "/api/input-mode", json.dumps(body))[0], (400, 409))
        self.gateway.online = False
        self.assertEqual(self.call("POST", "/api/input-mode", json.dumps({"session_id": self.gateway.session, "enabled": True}))[0], 409)
        self.assertEqual(self.gateway.input_calls, [])

    def test_input_mode_csrf_and_uncertain_result(self):
        body = json.dumps({"session_id": self.gateway.session, "enabled": True})
        self.assertEqual(self.call("POST", "/api/input-mode", body, {"X-Console-Token": "bad"})[0], 403)
        self.assertEqual(self.call("POST", "/api/input-mode", body, {"Origin": "http://external"})[0], 403)
        self.assertEqual(self.gateway.input_calls, [])
        self.gateway.error = Problem(502, "gateway_unreachable")
        self.assertEqual(self.call("POST", "/api/input-mode", body)[0], 502)
        self.assertEqual(len(self.gateway.input_calls), 1)

    def test_no_browser_target_override(self):
        for extra in ({"device_id": "other"}, {"session_id": "other"}, {"url": "http://external"}):
            self.assertIn(self.call("POST", "/api/turn", self.body(**extra))[0], (400, 409))
        self.assertEqual(self.gateway.calls, [])

    def test_offline_and_reconnect(self):
        body = self.body()
        self.gateway.online = False
        self.assertEqual(self.call("POST", "/api/turn", body)[0], 409)
        self.gateway.online = True
        self.gateway.session = "new-physical-session"
        self.assertEqual(self.call("POST", "/api/turn", body)[0], 409)
        self.assertEqual(self.gateway.calls, [])
        self.assertEqual(self.call("POST", "/api/turn", self.body())[0], 202)

    def test_busy_is_not_retried(self):
        self.gateway.error = Problem(409, "device_busy")
        for _ in range(2):
            status, raw, _ = self.call("POST", "/api/turn", self.body())
            self.assertEqual(status, 409)
            self.assertEqual(json.loads(raw)["error"], "device_busy")
        self.assertEqual(len(self.gateway.calls), 1)

    def test_idempotency_and_payload_conflict(self):
        for _ in range(2):
            self.assertEqual(self.call("POST", "/api/turn", self.body())[0], 202)
        self.assertEqual(len(self.gateway.calls), 1)
        self.assertEqual(self.call("POST", "/api/turn", self.body(text="不同文字"))[0], 409)

    def test_uncertain_delivery_never_auto_retries(self):
        self.gateway.error = Problem(502, "gateway_unreachable")
        for _ in range(2):
            status, raw, _ = self.call("POST", "/api/turn", self.body())
            self.assertEqual(status, 502)
            self.assertEqual(json.loads(raw)["error"], "submission_unknown")
        self.assertEqual(len(self.gateway.calls), 1)

    def test_cross_origin_csrf_dns_rebinding(self):
        for headers in ({"Origin": "https://evil.example"}, {"Origin": ""},
                        {"Host": "evil.example"}, {"X-Console-Token": "wrong"},
                        {"Sec-Fetch-Site": "cross-site"}):
            self.assertEqual(self.call("POST", "/api/turn", self.body(), headers)[0], 403)
        self.assertEqual(self.call(headers={"Host": "evil.example"})[0], 403)
        self.assertEqual(self.gateway.calls, [])

    def test_invalid_input(self):
        for body in ("{", "[]", self.body(text=" "), self.body(text=42),
                     self.body(text="a" * 1501), self.body(request_id="short"),
                     '{"text":"a","text":"b"}'):
            self.assertEqual(self.call("POST", "/api/turn", body)[0], 400)
        self.assertEqual(self.call("POST", "/api/turn", "a" * 8193)[0], 413)
        self.assertEqual(self.call("POST", "/api/turn", self.body(), {"Content-Type": "text/plain"})[0], 400)
        self.assertEqual(self.gateway.calls, [])

    def test_duplicate_content_length_and_transfer_encoding(self):
        conn = http.client.HTTPConnection("127.0.0.1", self.server.server_port, timeout=2)
        conn.putrequest("POST", "/api/turn")
        conn.putheader("Origin", self.server.origin)
        conn.putheader("X-Console-Token", self.server.csrf)
        conn.putheader("Content-Type", "application/json")
        conn.putheader("Content-Length", "2")
        conn.putheader("Content-Length", "2")
        conn.endheaders(b"{}")
        response = conn.getresponse()
        self.assertEqual(response.status, 413)
        response.read(); conn.close()
        self.assertEqual(self.call("POST", "/api/turn", "{}", {"Transfer-Encoding": "chunked"})[0], 400)

    def test_concurrent_submissions_fail_closed(self):
        with self.server.send_lock:
            self.assertEqual(self.call("POST", "/api/turn", self.body())[0], 409)
        self.assertEqual(self.gateway.calls, [])

    def volume_body(self, **extra):
        body = {"session_id": self.gateway.session, "volume": 0, "request_id": "volume-1234567890"}
        body.update(extra)
        return json.dumps(body)

    def test_volume_read_set_mute_restore_and_idempotency(self):
        status, raw, _ = self.call("POST", "/api/volume/read", json.dumps({"session_id": self.gateway.session}))
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(raw)["volume"], 35)
        for _ in range(2):
            status, raw, _ = self.call("POST", "/api/volume", self.volume_body())
            self.assertEqual(status, 200)
            self.assertTrue(json.loads(raw)["muted"])
        self.assertEqual(len(self.gateway.volume_calls), 2)
        self.assertEqual(self.call("POST", "/api/volume", self.volume_body(volume=35))[0], 409)
        self.assertEqual(self.call("POST", "/api/volume", self.volume_body(volume=35, request_id="restore-1234567890"))[0], 200)
        self.assertEqual(self.gateway.current_volume, 35)

    def test_volume_bounds_target_and_csrf(self):
        for value in (-1, 101, True, "0", 2.5, None):
            self.assertEqual(self.call("POST", "/api/volume", self.volume_body(volume=value))[0], 400)
        for extra in ({"tool_name": "other"}, {"device_id": "other"}, {"arguments": {}}):
            self.assertEqual(self.call("POST", "/api/volume", self.volume_body(**extra))[0], 400)
        self.assertEqual(self.call("POST", "/api/volume", self.volume_body(), {"X-Console-Token": "wrong"})[0], 403)
        self.assertEqual(self.call("POST", "/api/volume/read", json.dumps({"session_id": self.gateway.session}), {"Origin": "https://evil.example"})[0], 403)
        self.assertEqual(self.gateway.volume_calls, [])

    def test_volume_offline_reconnect_and_independent_lock(self):
        body = self.volume_body()
        self.gateway.online = False
        self.assertEqual(self.call("POST", "/api/volume", body)[0], 409)
        self.gateway.online = True
        self.gateway.session = "new-session"
        self.assertEqual(self.call("POST", "/api/volume", body)[0], 409)
        with self.server.volume_lock:
            self.assertEqual(self.call("POST", "/api/volume", self.volume_body())[0], 409)
        self.assertEqual(self.gateway.volume_calls, [])
        with self.server.send_lock:
            self.assertEqual(self.call("POST", "/api/volume", self.volume_body())[0], 200)

    def test_volume_uncertain_not_retried_and_clamped_not_muted(self):
        self.gateway.error = Problem(502, "gateway_unreachable")
        for _ in range(2):
            status, raw, _ = self.call("POST", "/api/volume", self.volume_body())
            self.assertEqual(status, 502)
            self.assertEqual(json.loads(raw)["error"], "volume_unknown")
        self.assertEqual(len(self.gateway.volume_calls), 1)
        self.gateway.error = None
        with patch.object(self.gateway, "volume", return_value={"volume": 10, "muted": False, "session_id": self.gateway.session}):
            status, raw, _ = self.call("POST", "/api/volume", self.volume_body(request_id="clamped-1234567890"))
            self.assertEqual(status, 200)
            self.assertFalse(json.loads(raw)["muted"])

    def test_volume_reply_from_old_session_rejected(self):
        def reconnect(session, value):
            self.gateway.session = "new-session"
            return {"volume": 0, "muted": True, "session_id": session}
        with patch.object(self.gateway, "volume", side_effect=reconnect):
            status, raw, _ = self.call("POST", "/api/volume", self.volume_body())
            self.assertEqual(status, 409)
            self.assertEqual(json.loads(raw)["error"], "session_changed")


class GatewayTest(unittest.TestCase):
    def test_interrupt_uses_scoped_endpoint(self):
        gateway = Gateway("http://127.0.0.1:28080", "private", "tenant", "device")
        with patch.object(gateway, "request", return_value=(202, {"status": "accepted", "session_id": "physical", "client_turn_id": "new"})) as request:
            gateway.submit("next", "physical", interrupt=True)
            request.assert_called_once_with("/debug/agent/interrupt", {"text": "next", "session_id": "physical"})

    def test_volume_wire_ack_identity_and_filtering(self):
        gateway = Gateway("http://127.0.0.1:28080", "private", "tenant", "device")
        result = {"device_id": "device", "session_id": "physical", "status": "ack_success",
                  "result": {"mcp": {"content": [{"type": "text", "text": "已设置音量为10%"}], "isError": False}}}
        with patch.object(gateway, "request", return_value=(200, {"result": result})) as request:
            self.assertEqual(gateway.volume("physical", 0), {"session_id": "physical", "volume": 10, "muted": False})
            request.assert_called_with("/debug/mcp/call", {"session_id": "physical", "tool_name": "ls.set_volume",
                "arguments": {"intent": "set", "value": "0", "unit": "百分比"}}, timeout=8)
            gateway.volume("physical")
            self.assertEqual(request.call_args.args[1]["arguments"], {"fields": ["volume"]})
            self.assertEqual(request.call_args.args[1]["tool_name"], "ls.get_device_info")
            for field, bad in (("device_id", "other"), ("session_id", "other"), ("status", "ack_failed")):
                original = result[field]
                result[field] = bad
                with self.assertRaises(Problem):
                    gateway.volume("physical", 0)
                result[field] = original

    def test_volume_parser_rejects_errors_and_arbitrary_digits(self):
        def content(text):
            return {"mcp": {"content": [{"type": "text", "text": text}], "isError": False}}
        self.assertEqual(parse_volume(content('{"volume":0}')), 0)
        self.assertEqual(parse_volume(content("已设置音量为35%")), 35)
        self.assertEqual(parse_volume(content("当前音量为 100")), 100)
        for payload in ({"volume": True}, {"volume": 101}, {"volume": 0, "isError": True},
                        content("错误码 0"), content('{"version":42}'), content("已设置音量为-1%")):
            self.assertIsNone(parse_volume(payload))

    def test_wire_utf8_and_private_auth_header(self):
        gateway = Gateway("http://127.0.0.1:28080", "private-backend-token", "tenant", "device")
        class Response(BytesIO):
            status = 202
        def open_request(request, timeout):
            self.assertEqual(request.full_url, "http://127.0.0.1:28080/debug/agent/turn")
            self.assertEqual(request.get_header("X-debug-token"), "private-backend-token")
            self.assertEqual(timeout, 4)
            self.assertLess(len(request.data), 8192)
            self.assertEqual(json.loads(request.data)["text"], "中" * 1500)
            return Response(b'{"status":"accepted","session_id":"physical","client_turn_id":"id"}')
        with patch.object(gateway.opener, "open", side_effect=open_request):
            result = gateway.submit("中" * 1500, "physical")
        self.assertEqual(result["client_turn_id"], "id")
        self.assertNotIn("private-backend-token", json.dumps(result))

    def test_loopback_and_token_required(self):
        for url in ("http://localhost:28080", "http://example.com:80", "http://127.0.0.1:28080/other",
                    "http://user:pass@127.0.0.1:28080", "https://127.0.0.1:28080"):
            with self.assertRaises(ValueError):
                Gateway(url, "private", "tenant", "device")
        with self.assertRaises(ValueError):
            Gateway("http://127.0.0.1:28080", "", "tenant", "device")

    def test_twin_filtered_and_identity_verified(self):
        gateway = Gateway("http://127.0.0.1:28080", "private", "tenant", "device")
        twin = {"tenant_id": "tenant", "device_id": "device", "connection_status": "online",
                "session_id": "physical", "reported_status": {"secret": "not-for-browser"}}
        with patch.object(gateway, "request", return_value=(200, twin)) as request:
            self.assertEqual(gateway.state()["session_id"], "physical")
            self.assertNotIn("reported_status", gateway.state())
            request.assert_any_call("/debug/twin/tenant/device")
            self.assertIsNone(gateway.state()["text_only"])
            twin["device_id"] = "other"
            with self.assertRaises(Problem):
                gateway.state()

    def test_accepted_requires_matching_session(self):
        gateway = Gateway("http://127.0.0.1:28080", "private", "tenant", "device")
        with patch.object(gateway, "request", return_value=(202, {"status": "accepted", "session_id": "other", "client_turn_id": "id"})):
            with self.assertRaises(Problem):
                gateway.submit("hello", "physical")

    def test_input_mode_requires_real_scope_and_identity(self):
        gateway = Gateway("http://127.0.0.1:28080", "private", "tenant", "device")
        good = {"tenant_id": "tenant", "device_id": "device", "session_id": "physical",
                "enabled": True, "scope": "gateway_ingress", "hardware_microphone_muted": False}
        with patch.object(gateway, "request", return_value=(200, good)) as request:
            self.assertTrue(gateway.gateway_input_mode("physical", True)["enabled"])
            request.assert_called_with("/debug/agent/input-mode", {"session_id": "physical", "enabled": True}, timeout=8)
        for changes in ({"device_id": "other"}, {"session_id": "old"}, {"tenant_id": "other"},
                        {"enabled": "true"}, {"scope": "hardware"}, {"hardware_microphone_muted": True}):
            with patch.object(gateway, "request", return_value=(200, dict(good, **changes))):
                with self.assertRaises(Problem):
                    gateway.gateway_input_mode("physical")

    def test_capture_parser_requires_actual_pause(self):
        good = {"scope": "device_recording", "enabled": True, "capture_paused": True}
        self.assertTrue(parse_capture({"mcp": {"content": [{"type": "text", "text": json.dumps(good)}]}})["enabled"])
        for payload in (dict(good, capture_paused=False), dict(good, enabled="true"),
                        dict(good, isError=True), {"enabled": True}, {"content": "wrong"}):
            self.assertIsNone(parse_capture(payload))

    def test_input_mode_fail_closed_order(self):
        gateway = Gateway("http://127.0.0.1:28080", "private", "tenant", "device")
        order = []
        def ingress(session, enabled=None):
            order.append(("gateway", enabled))
            return {"enabled": enabled if enabled is not None else True}
        def capture(session, enabled=None):
            order.append(("device", enabled))
            return {"enabled": enabled, "capture_paused": enabled}
        with patch.object(gateway, "gateway_input_mode", side_effect=ingress), patch.object(gateway, "device_input_mode", side_effect=capture):
            gateway.input_mode("physical", True)
            self.assertEqual(order, [("gateway", True), ("device", True), ("gateway", None)])
            order.clear()
            gateway.input_mode("physical", False)
            self.assertEqual(order, [("device", False), ("gateway", False)])
        with patch.object(gateway, "gateway_input_mode") as ingress, patch.object(gateway, "device_input_mode", side_effect=Problem(502, "unsupported")):
            with self.assertRaises(Problem): gateway.input_mode("physical", True)
            ingress.assert_called_once_with("physical", True)

    def test_exit_uses_only_fixed_tool_and_validated_identity(self):
        gateway = Gateway("http://127.0.0.1:28080", "private", "tenant", "device")
        reply = {"status": "ended", "device_id": "device", "tenant_id": "tenant", "session_id": "physical"}
        with patch.object(gateway, "device_tool") as tool, patch.object(gateway, "request", return_value=(200, reply)):
            self.assertEqual(gateway.exit_dialogue("physical")["status"], "ended")
            tool.assert_called_once_with("physical", "ls.built_in.exit", {})
            reply["device_id"] = "other"
            with self.assertRaises(Problem): gateway.exit_dialogue("physical")


if __name__ == "__main__":
    unittest.main()
