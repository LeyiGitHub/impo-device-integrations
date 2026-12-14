import asyncio
import json
from pathlib import Path
import ssl
import tempfile
import unittest
from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock, patch
import urllib.error
import urllib.request

from impo_devices.cloud_route import GatewayRoute, RelayHTTPSConnection, device_api_transport


class Reply:
    def __init__(self, value): self.value = value
    def getcode(self): return 200
    def read(self): return json.dumps(self.value).encode()
    def __enter__(self): return self
    def __exit__(self, *args): pass


class CloudRouteTests(unittest.TestCase):
    def test_real_sdk_fetch_and_refresh_use_relay_without_changing_protocol(self):
        from impo_devices.sdk import sdk_imports
        sdk_imports()
        from impogadget import impo_api
        original = impo_api.urllib
        route = GatewayRoute(where=lambda: 'CN')
        route.opener = Mock()
        route.opener.open.side_effect = [Reply({'vm_list': [{'vm_id': 'test-vm',
            'vm_ws_url': 'wss://test.invalid', 'vm_auth_token': 'test-token', 'default': True}]}),
            Reply({'access_token': 'test-new-access', 'refresh_token': 'test-new-refresh'})]
        with device_api_transport(route):
            vms, status = impo_api.fetch_vms_with_status('test-access')
            tokens, refreshed = impo_api.refresh_device_token('hatch_refresh:test-refresh', 'test-node')
        self.assertIs(impo_api.urllib, original)
        self.assertEqual((status, refreshed, vms[0]['vm_id']), (200, 200, 'test-vm'))
        self.assertEqual(tokens['access_token'], 'test-new-access')
        calls = route.opener.open.call_args_list
        self.assertEqual(calls[0].args[0].full_url, 'https://gw.itoy.cn/fetch_vms')
        self.assertEqual(calls[0].args[0].get_header('Authorization'), 'Bearer test-access')
        self.assertEqual(calls[1].args[0].full_url, 'https://gw.itoy.cn/device_token/refresh')
        self.assertEqual(calls[1].args[0].get_header('Authorization'), 'Bearer hatch_refresh:test-refresh')
        self.assertEqual(json.loads(calls[1].args[0].data), {'device_id': 'test-node'})

    def test_failed_refresh_post_is_not_replayed_or_silently_sent_direct(self):
        direct = Mock()
        route = GatewayRoute(where=lambda: 'CN', direct_open=direct)
        route.opener = Mock()
        route.opener.open.side_effect = urllib.error.URLError('private exception details')
        with self.assertRaises(urllib.error.URLError):
            route.urlopen(urllib.request.Request('https://gadgets.impo.ai/device_token/refresh',
                          data=b'private body', method='POST'))
        self.assertEqual(route.opener.open.call_count, 1)
        direct.assert_not_called()

    def test_three_failures_change_only_future_connections_for_ten_minutes(self):
        now = [1.0]
        route = GatewayRoute(clock=lambda: now[0], where=lambda: 'CN')
        self.assertTrue(route.use_relay('gadgets.impo.ai'))
        for _ in range(3): route.report(False)
        self.assertFalse(route.use_relay('gadgets.impo.ai'))
        self.assertEqual(route.state()['direct_fallback_remaining_seconds'], 600)
        now[0] += 601
        self.assertTrue(route.use_relay('gadgets.impo.ai'))

    def test_unknown_country_retries_after_five_minutes_and_custom_host_is_preserved(self):
        now = [1.0]
        where = Mock(side_effect=[TimeoutError(), 'CN'])
        route = GatewayRoute(clock=lambda: now[0], where=where)
        self.assertFalse(route.use_relay('gadgets.impo.ai'))
        self.assertFalse(route.use_relay('gadgets.impo.ai'))
        self.assertEqual(where.call_count, 1)
        now[0] += 301
        self.assertTrue(route.use_relay('gadgets.impo.ai'))
        self.assertFalse(route.use_relay('custom.invalid'))
        self.assertEqual(where.call_count, 2)

    def test_tls_verifies_gateway_certificate_but_dials_domestic_endpoint(self):
        context = ssl.create_default_context()
        self.assertTrue(context.check_hostname)
        self.assertEqual(context.verify_mode, ssl.CERT_REQUIRED)
        c = RelayHTTPSConnection('gw.itoy.cn', context=context)
        raw = Mock()
        with patch('impo_devices.cloud_route.socket.create_connection', return_value=raw) as dial, \
                patch.object(context, 'wrap_socket', return_value=Mock()) as tls:
            c.connect()
        self.assertEqual(dial.call_args.args[0], ('gadget.itoy.cn', 9443))
        tls.assert_called_once_with(raw, server_hostname='gw.itoy.cn')

    def test_telemetry_excludes_request_token_url_body_and_arbitrary_exception(self):
        rows = []
        route = GatewayRoute(where=lambda: 'CN', observer=lambda state: rows.append(state))
        route.opener = Mock()
        route.opener.open.side_effect = OSError('private-error-and-token')
        with self.assertRaises(OSError):
            route.urlopen(urllib.request.Request('https://gadgets.impo.ai/test?secret=private-query',
                data=b'private-body', headers={'Authorization': 'Bearer private-auth'}))
        text = json.dumps(rows)
        for value in ['private-error-and-token', 'private-query', 'private-body', 'private-auth']:
            self.assertNotIn(value, text)
        self.assertEqual(rows[-1]['channels']['device_api']['error_type'], 'OSError')

    def test_websocket_uses_domestic_tcp_tls_and_host_with_proxy_disabled(self):
        async def scenario():
            route = GatewayRoute(where=lambda: 'CN')
            with patch('websockets.asyncio.client.connect', new=AsyncMock(return_value=object())) as connect:
                await route.connect('wss://gadgets.impo.ai/v1/noise?vm_id=test', {'Authorization': 'Bearer test'})
            self.assertEqual(connect.call_args.args[0], 'wss://gw.itoy.cn/v1/noise?vm_id=test')
            kw = connect.call_args.kwargs
            self.assertEqual((kw['host'], kw['port'], kw['server_hostname']),
                             ('gadget.itoy.cn', 9443, 'gw.itoy.cn'))
            self.assertIsNone(kw['proxy'])
            self.assertNotIn('ssl', kw)
            self.assertEqual(route.state()['channels']['websocket']['state'], 'connected')
            route.websocket_ended()
            self.assertEqual(route.state()['channels']['websocket']['state'], 'ended')
        asyncio.run(scenario())

    def test_next_route_policy_does_not_relabel_an_existing_websocket(self):
        async def scenario():
            direct = Mock(return_value=object())
            route = GatewayRoute(where=lambda: 'CN', direct_open=direct)
            with patch('websockets.asyncio.client.connect', new=AsyncMock(return_value=object())):
                await route.connect('wss://gadgets.impo.ai/v1/noise', {})
            for _ in range(3): route.report(False)
            route.urlopen('https://gadgets.impo.ai/fetch_vms')
            state = route.state()
            self.assertEqual(state['gateway_route'], 'cloud')
            self.assertEqual(state['channels']['websocket']['route'], 'official_china_relay')
            self.assertEqual(state['channels']['device_api']['route'], 'direct')
        asyncio.run(scenario())

    def test_device_api_transport_restores_sdk_binding_on_exception(self):
        from impogadget import impo_api
        original = impo_api.urllib
        with self.assertRaisesRegex(RuntimeError, 'fixture'):
            with device_api_transport(GatewayRoute(where=lambda: 'CN')):
                raise RuntimeError('fixture')
        self.assertIs(impo_api.urllib, original)

    def test_health_reads_route_metadata_and_corruption_is_not_online(self):
        import reachy_gadget as gadget
        with tempfile.TemporaryDirectory() as temp, patch.object(gadget.bridge, 'STATE', Path(temp)):
            self.assertEqual(gadget.read_route_state()['gateway_route'], 'unknown')
            path = Path(temp) / 'cloud-route.json'
            path.write_text('{bad json')
            self.assertEqual(gadget.read_route_state()['gateway_route'], 'unknown')
            path.write_text(json.dumps({'gateway_route': 'official_china_relay'}))
            self.assertEqual(gadget.read_route_state()['gateway_route'], 'official_china_relay')

    def test_reachy_service_wires_device_api_and_shared_voice_control_session_to_same_route(self):
        import reachy_gadget as gadget
        from impogadget import impo_api
        from impogadget.link_client import Outcome
        original = impo_api.urllib
        seen = {}
        class FakeService:
            def __init__(self, identity, executor):
                self.identity = identity
                self._stop = asyncio.Event()
            def stop(self): self._stop.set()
            async def run(self):
                seen['route'] = impo_api.urllib.request.urlopen.__self__
                await self._session({'vm_id': 'test-vm', 'vm_name': 'test',
                                     'vm_auth_token': 'test-token'}, {})
        async def scenario():
            loop = asyncio.get_running_loop()
            with tempfile.TemporaryDirectory() as temp, \
                    patch.object(gadget.bridge, 'STATE', Path(temp)), \
                    patch('impogadget.service.Service', FakeService), \
                    patch('impogadget.identity.load_or_create', return_value=SimpleNamespace(node_id='test-node')), \
                    patch.object(gadget.watch, 'WatchManager') as watcher, \
                    patch('impo_devices.link.run_link_with_uplink', new=AsyncMock(return_value=Outcome.CLOSED)) as run, \
                    patch.object(loop, 'add_signal_handler'):
                watcher.return_value.run = AsyncMock()
                await gadget.run_service()
                session = run.call_args.args[0]
                self.assertIs(session._connect.__self__, seen['route'])
                self.assertIsInstance(seen['route'], GatewayRoute)
        asyncio.run(scenario())
        self.assertIs(impo_api.urllib, original)


if __name__ == '__main__':
    unittest.main()
