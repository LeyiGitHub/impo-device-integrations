import asyncio
import json
import importlib.util
from pathlib import Path
import ssl
import tempfile
import unittest
from unittest.mock import AsyncMock, Mock, patch
import urllib.error
import urllib.request

from impo_devices.motutu_link import (GatewayRoute, RelayHTTPSConnection,
                                     MotutuLinkSession, device_api_transport)


class Response:
    def __init__(self, value):self.value=value
    def getcode(self):return 200
    def read(self):return json.dumps(self.value).encode()
    def __enter__(self):return self
    def __exit__(self,*args):pass


class RouteTests(unittest.TestCase):
    def test_real_noise_identity_probe_does_not_dispatch_device_command(self):
        from impo_devices.runtime import ROOT, build_session_class, SPECS
        from impo_devices.core import Controller, Registry, Journal
        from impogadget.link_client import DeviceDescription
        from impogadget.noise import ServiceFrame, ApplicationResponse
        spec=importlib.util.spec_from_file_location('motutu_fake_vm',ROOT/'vendor/impo_gadget_sdk/linux/tests/test_link_client.py')
        fixture=importlib.util.module_from_spec(spec);spec.loader.exec_module(fixture)
        async def scenario(directory):
            a,b=asyncio.Queue(),asyncio.Queue();device_ws,vm_ws=fixture.Pipe(a,b),fixture.Pipe(b,a)
            async def connect(url,headers):return device_ws
            device={'id':'motutu','owner_ref':'test','physical_device_id':'test-chip','enabled':True,'commands':['device.health']}
            provider=Mock();provider.commands={'device.health'}
            controller=Controller(Registry([device]),Journal(Path(directory)/'ops.db'),{'motutu':provider})
            cls=build_session_class(MotutuLinkSession,monitored=True)
            s=cls(noise_host='test.invalid',vm_id='test-vm',vm_auth_token='test-token',
                  device=DeviceDescription(node_id='test-node',display_name='test',version='0.1.0',commands={'device.health':SPECS['device.health']}),
                  run_command=None,controller=controller,source='motutu',state_path=Path(directory)/'link-state.json',connect=connect)
            vm=fixture.FakeVm(vm_ws);stop=asyncio.Event();task=asyncio.create_task(s.run(stop))
            probe=None
            try:
                await vm.handshake();await vm.accept_control_stream();register=await vm.next_message()
                await vm.send_message({'id':register['id'],'ok':True})
                while s.registered_at is None:await asyncio.sleep(.001)
                probe=asyncio.create_task(s._identity_check());request=await vm.next_frame()
                self.assertEqual(request.value.path,'/identity');self.assertEqual(request.value.verb,'GET')
                await vm.send_frame(ServiceFrame.response(request.stream_id,ApplicationResponse(status=200,end_body=True)))
                await probe;provider.execute.assert_not_called()
                saved=json.loads((Path(directory)/'link-state.json').read_text())
                self.assertEqual(saved['state'],'registered');self.assertIn('last_registration_at',saved)
            finally:
                if probe and not probe.done():probe.cancel()
                stop.set();task.cancel();await asyncio.gather(task,return_exceptions=True)
                if s._monitor:s._monitor.cancel();await asyncio.gather(s._monitor,return_exceptions=True)
        with tempfile.TemporaryDirectory() as directory:asyncio.run(asyncio.wait_for(scenario(directory),3))

    def test_real_sdk_fetch_and_refresh_keep_protocol_and_credentials(self):
        from impogadget import impo_api
        original=impo_api.urllib
        route=GatewayRoute(where=lambda:'CN')
        route.opener=Mock()
        route.opener.open.side_effect=[Response({'vm_list':[{'vm_id':'one','vm_ws_url':'wss://dummy','vm_auth_token':'dummy-vm-token','default':True}]}),Response({'access_token':'new-test-access','refresh_token':'new-test-refresh'})]
        with device_api_transport(route):
            vms,status=impo_api.fetch_vms_with_status('test-access')
            tokens,status2=impo_api.refresh_device_token('hatch_refresh:test-refresh','test-device')
        self.assertIs(impo_api.urllib,original)
        self.assertEqual(status,200);self.assertEqual(vms[0]['vm_id'],'one');self.assertEqual(status2,200)
        self.assertEqual(tokens['access_token'],'new-test-access')
        first=route.opener.open.call_args_list[0].args[0]
        second=route.opener.open.call_args_list[1].args[0]
        self.assertEqual(first.full_url,'https://gw.itoy.cn/fetch_vms')
        self.assertEqual(first.get_header('Authorization'),'Bearer test-access')
        self.assertEqual(second.full_url,'https://gw.itoy.cn/device_token/refresh')
        self.assertEqual(second.get_header('Authorization'),'Bearer hatch_refresh:test-refresh')
        self.assertEqual(json.loads(second.data),{'device_id':'test-device'})

    def test_refresh_transport_failure_is_not_replayed(self):
        from impogadget import impo_api
        route=GatewayRoute(where=lambda:'CN');route.opener=Mock()
        route.opener.open.side_effect=urllib.error.URLError('test transport failure')
        with device_api_transport(route):
            tokens,status=impo_api.refresh_device_token('test-refresh','test-device')
        self.assertIsNone(tokens);self.assertIsNone(status);self.assertEqual(route.opener.open.call_count,1)

    def test_custom_gateway_stays_at_its_configured_origin(self):
        direct=Mock(return_value='original-result')
        route=GatewayRoute(where=lambda:'CN',direct_open=direct)
        req=urllib.request.Request('https://custom.invalid/fetch_vms')
        self.assertEqual(route.urlopen(req,timeout=5),'original-result')
        self.assertIs(direct.call_args.args[0],req)

    def test_three_failed_connections_fall_back_for_ten_minutes(self):
        now=[1.0];route=GatewayRoute(clock=lambda:now[0],where=lambda:'CN')
        self.assertTrue(route.use_relay('gadgets.impo.ai'))
        for _ in range(3):route.report(False)
        self.assertFalse(route.use_relay('gadgets.impo.ai'))
        now[0]+=601;self.assertTrue(route.use_relay('gadgets.impo.ai'))

    def test_relay_tls_checks_gateway_hostname(self):
        context=ssl.create_default_context();self.assertTrue(context.check_hostname)
        self.assertEqual(context.verify_mode,ssl.CERT_REQUIRED)
        c=RelayHTTPSConnection('gw.itoy.cn',context=context)
        raw=Mock();wrapped=Mock()
        with patch('impo_devices.motutu_link.socket.create_connection',return_value=raw) as dial,patch.object(context,'wrap_socket',return_value=wrapped) as tls:
            c.connect()
        self.assertEqual(dial.call_args.args[0],('gadget.itoy.cn',9443))
        tls.assert_called_once_with(raw,server_hostname='gw.itoy.cn')

    def test_websocket_uses_same_tls_host_and_official_tcp_endpoint(self):
        async def scenario():
            route=GatewayRoute(where=lambda:'CN');connected=object()
            with patch('websockets.asyncio.client.connect',new=AsyncMock(return_value=connected)) as connect:
                result=await route.connect('wss://gadgets.impo.ai/v1/noise?vm_id=test',{'Authorization':'Bearer dummy'})
                self.assertIs(result,connected)
                self.assertEqual(connect.call_args.args[0],'wss://gw.itoy.cn/v1/noise?vm_id=test')
                kw=connect.call_args.kwargs
                self.assertEqual((kw['host'],kw['port'],kw['server_hostname']),('gadget.itoy.cn',9443,'gw.itoy.cn'))
                self.assertIsNone(kw['proxy']);self.assertNotIn('ssl',kw)
        asyncio.run(scenario())

    def test_failed_encrypted_health_checks_close_without_invoking_hardware(self):
        async def scenario():
            s=object.__new__(MotutuLinkSession)
            s._ready=asyncio.Event();s._ready.set();s.registered_at=1
            s._tasks=set();s._last_control_received=0
            s._identity_check=AsyncMock(side_effect=TimeoutError())
            s._ws=Mock(close=AsyncMock());s._recorder=None;s._state={}
            s.CHECK_INTERVAL=.001;s.CHECK_FAILURE_LIMIT=2
            await asyncio.wait_for(s._check_connection(),1)
            self.assertEqual(s._identity_check.await_count,2)
            s._ws.close.assert_awaited_once();self.assertEqual(s._state['state'],'degraded')
        asyncio.run(scenario())


if __name__=='__main__':unittest.main()
