import asyncio
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import AsyncMock, Mock, patch

from impo_devices.ha_events import Bridge
from impo_devices.ha_route import GatewayRoute
from impo_devices.sdk import sdk_imports


class HARouteTests(unittest.TestCase):
    def test_fallback_diagnostics_do_not_claim_socket_observation(self):
        now = [1.0]
        route = GatewayRoute(clock=lambda: now[0], where=lambda: 'CN')
        self.assertTrue(route.use_relay('gadgets.impo.ai'))
        self.assertEqual(route.state()['gateway_tcp_target'], 'gadget.itoy.cn:9443')
        for _ in range(3):
            route.report(False)
        state = route.state()
        self.assertEqual(state['direct_fallback_remaining_seconds'], 600)
        self.assertEqual(state['route_reason'], 'three_relay_failures')
        self.assertEqual(state['gateway_route_basis'], 'transport_selection_not_socket_peer')
        now[0] += 601
        self.assertTrue(route.use_relay('gadgets.impo.ai'))

    def test_bridge_installs_same_route_for_noise_and_real_sdk_api(self):
        sdk_imports()
        from impogadget import impo_api
        from impogadget.service import Service
        from impogadget.link_client import Outcome
        route = GatewayRoute(where=lambda: 'CN')
        original = impo_api.urllib
        calls = []
        with tempfile.TemporaryDirectory() as directory:
            bridge = Bridge.__new__(Bridge)
            bridge.directory = Path(directory)
            bridge.settings = {'node_id': 'test-node', 'product_id': 'test-product'}
            bridge.health = {}
            bridge.store = Mock(recent=Mock(return_value=[]))
            bridge.current = None
            bridge.events_forwarding_enabled = False
            bridge.stop = asyncio.Event()
            # Use a cancellable coroutine without invoking delivery or HA.
            async def deliver():
                await bridge.stop.wait()
            bridge.deliver = deliver
            bridge.watch_ha = AsyncMock()
            session = Mock(registered_at=None)
            async def run_session(stop):
                self.assertEqual(impo_api.urllib.request.urlopen, route.urlopen)
                self.assertIsNot(impo_api.urllib, original)
                bridge.report()
                bridge.stop.set()
                return Outcome.CLOSED
            session.run = run_session
            async def service_run(service):
                calls.append(await service._session({'vm_id': 'test-vm', 'vm_auth_token': 'test'}, {}))
            with patch('impo_devices.ha_route.GatewayRoute', return_value=route), \
                 patch('impo_devices.link.MonitoredLinkSession', return_value=session) as cls, \
                 patch.object(Service, 'run', service_run), \
                 patch('asyncio.unix_events._UnixSelectorEventLoop.add_signal_handler'):
                asyncio.run(bridge.run())
            self.assertEqual(cls.call_args.kwargs['connect'], route.connect)
            self.assertIs(impo_api.urllib, original)
            self.assertEqual(len(calls), 1)
            bridge.watch_ha.assert_not_called()
            status = json.loads((Path(directory)/'status.json').read_text())
            self.assertIn('impo_transport', status)
