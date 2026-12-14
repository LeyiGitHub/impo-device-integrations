import asyncio
import unittest
from unittest.mock import Mock, patch
import x6_gadget as x6

def run_async(coro):
    loop = asyncio.new_event_loop()
    try:
        return loop.run_until_complete(coro)
    finally:
        loop.close()

class GatewayRouteTest(unittest.TestCase):
    def test_api_tls_identity_and_refresh_host(self):
        raw = Mock()
        ctx = Mock()
        with patch.object(x6.socket, "create_connection", return_value=raw) as dial:
            conn = x6.RelayHTTPSConnection(timeout=15, context=ctx)
            conn.connect()
            dial.assert_called_once_with(("gadget.itoy.cn", 9443), 15, None)
            ctx.wrap_socket.assert_called_once_with(raw, server_hostname="gw.itoy.cn")
            self.assertEqual(conn.host, "gw.itoy.cn")

    def test_tls_failure_closes_socket(self):
        raw = Mock()
        ctx = Mock()
        ctx.wrap_socket.side_effect = OSError("TLS failed")
        with patch.object(x6.socket, "create_connection", return_value=raw):
            with self.assertRaises(OSError):
                x6.RelayHTTPSConnection(context=ctx).connect()
        raw.close.assert_called_once()

    def test_websocket_tcp_sni_host_and_no_redirect(self):
        captured = {}
        class FakeConnect:
            def __init__(self, url, **kwargs):
                captured.update(url=url, **kwargs)
            def __await__(self):
                async def result(): return self
                return result().__await__()
        with patch("websockets.asyncio.client.connect", FakeConnect):
            result = run_async(x6.secure_connect("wss://gadgets.impo.ai/v1/noise?vm_id=synthetic", {"Authorization":"Bearer synthetic"}))
        self.assertEqual(captured["url"], "wss://gw.itoy.cn/v1/noise?vm_id=synthetic")
        self.assertEqual((captured["host"],captured["port"],captured["server_hostname"]), ("gadget.itoy.cn",9443,"gw.itoy.cn"))
        error = Exception("redirect")
        self.assertIs(result.process_redirect(error), error)

    def test_websocket_rejects_other_origins(self):
        for url in ("wss://other.example/v1/noise", "ws://gadgets.impo.ai/v1/noise"):
            with self.assertRaises(ValueError): run_async(x6.secure_connect(url, {}))
