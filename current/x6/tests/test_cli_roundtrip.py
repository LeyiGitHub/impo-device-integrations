"""Verify that an actual CLI-generated device file imports into the X6 runtime."""
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import threading
import unittest
import uuid
from http.server import BaseHTTPRequestHandler, HTTPServer
from unittest.mock import Mock, patch

from x6_gadget import Gadget, ScreenDevice


class LocalIssuer(BaseHTTPRequestHandler):
    def do_POST(self):
        expected_auth = "Bearer " + self.server.developer_key
        if self.path != "/pairings" or self.headers.get("Authorization") != expected_auth:
            self.send_error(400)
            return
        fields = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        self.server.node_id = "impo-" + str(uuid.uuid5(uuid.NAMESPACE_URL, fields["requestId"]))
        payload = json.dumps({"pairing": {
            "access_token": "access-fixture", "refresh_token": "refresh-fixture",
            "api_url_v2": "https://gadgets.impo.ai", "noise_host": "gadgets.impo.ai",
        }}).encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def log_message(self, *args):
        pass


class CliRoundtripTest(unittest.TestCase):
    def test_import_preserves_cli_identity_and_display_schema(self):
        cli = Path(__file__).resolve().parents[1] / "tools" / "impo.py"
        with tempfile.TemporaryDirectory() as tmp, HTTPServer(("127.0.0.1", 0), LocalIssuer) as server:
            server.developer_key = "impo_dev_offline_fixture"
            worker = threading.Thread(target=server.handle_request, daemon=True)
            worker.start()
            pairing = Path(tmp) / "setup.json"
            subprocess.run([
                sys.executable, str(cli), "--api", "http://127.0.0.1:" + str(server.server_port),
                "pair", "X6", "-o", str(pairing),
            ], env={**os.environ, "IMPO_API_KEY": server.developer_key},
                check=True, capture_output=True, timeout=5)
            worker.join(2)
            self.assertEqual(stat.S_IMODE(pairing.stat().st_mode), 0o600)
            bridge = Mock()
            bridge.isNetworkOnline.return_value = False
            device = Gadget(tmp, bridge)
            device.start()
            try:
                with patch("x6_gadget.fetch_vm", return_value=(("fixture-vm", "fixture-token"), 200)):
                    self.assertTrue(device.import_pairing(pairing.read_text()))
                self.assertTrue(device.is_paired())
                params = ScreenDevice(device._record()).register_params()
                self.assertEqual((params["node_id"], params["display_name"]), (server.node_id, "X6"))
                command = params["commands_v2"]["display.show_text"]
                self.assertEqual(command["required"]["text"]["type"], "string")
                self.assertFalse(device.import_pairing(pairing.read_text()))
            finally:
                device.stop()
