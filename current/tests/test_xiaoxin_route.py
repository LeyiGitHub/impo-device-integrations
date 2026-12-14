import asyncio
from unittest.mock import AsyncMock, Mock, patch

from impo_devices.xiaoxin_route import XiaoxinRoute, device_api_transport


def test_route_status_explains_selection_backoff_and_recovery():
    now = [1.0]
    route = XiaoxinRoute(clock=lambda: now[0], where=lambda: 'CN')
    assert route.state()['fallback_reason'] == 'not_selected_yet'
    assert route.use_relay('gadgets.impo.ai')
    assert route.state()['selected_route'] == 'official_china_relay'
    for _ in range(3):
        route.report(False)
    assert route.state()['fallback_reason'] == 'relay_failure_backoff'
    assert route.state()['fallback_remaining_seconds'] == 600
    now[0] += 601
    assert route.use_relay('gadgets.impo.ai')
    assert route.state()['fallback_reason'] is None


def test_country_failure_is_visible_without_sensitive_error_text():
    def fail():
        raise OSError('private details')
    route = XiaoxinRoute(where=fail)
    assert not route.use_relay('gadgets.impo.ai')
    assert route.state()['country_error'] == 'OSError'
    assert route.state()['fallback_reason'] == 'country_query_failed'
    assert 'private details' not in str(route.state())


def test_socket_peer_observed_and_failed_attempt_clears_old_peer():
    async def run():
        route = XiaoxinRoute(where=lambda: 'CN')
        ws = Mock()
        ws.transport.get_extra_info.return_value = ('39.108.110.91', 9443)
        with patch('websockets.asyncio.client.connect', new=AsyncMock(return_value=ws)):
            await route.connect('wss://gadgets.impo.ai/v1/noise', {})
        assert route.state()['websocket_peer_at_connect'] == ['39.108.110.91', 9443]
        with patch('websockets.asyncio.client.connect', new=AsyncMock(side_effect=OSError())):
            try:
                await route.connect('wss://gadgets.impo.ai/v1/noise', {})
            except OSError:
                pass
        assert route.state()['websocket_peer_at_connect'] is None
    asyncio.run(run())


def test_xiaoxin_real_sdk_api_binding_covers_fetch_and_refresh():
    from impogadget import impo_api
    import json
    route = XiaoxinRoute(where=lambda: 'CN')
    response = Mock()
    response.getcode.return_value = 200
    response.read.side_effect = [json.dumps({'vm_list': []}).encode(),
                                 json.dumps({'access_token': 'new', 'refresh_token': 'new-r'}).encode()]
    response.__enter__ = Mock(return_value=response)
    response.__exit__ = Mock()
    route.opener = Mock()
    route.opener.open.return_value = response
    original = impo_api.urllib
    with device_api_transport(route):
        impo_api.fetch_vms_with_status('test')
        impo_api.refresh_device_token('hatch_refresh:test', 'test-device')
    assert impo_api.urllib is original
    urls = [c.args[0].full_url for c in route.opener.open.call_args_list]
    assert urls == ['https://gw.itoy.cn/fetch_vms', 'https://gw.itoy.cn/device_token/refresh']
