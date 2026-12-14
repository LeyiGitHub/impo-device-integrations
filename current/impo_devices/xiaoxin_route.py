"""Xiaoxin-only route observation; transport stays in the established adapter.

The process-scoped SDK API binding covers fetch and credential refresh. Noise
carries chat/TTS. Native backend, ASR and arbitrary media URLs are untouched.
"""
from .motutu_link import GatewayRoute, device_api_transport, RELAY, PORT, TLS_NAME


class XiaoxinRoute(GatewayRoute):
    def __init__(self, **kwargs):
        super().__init__(**kwargs)
        self.country = None
        self.country_error = None
        self.websocket_peer = None

    def _where(self):
        try:
            self.country = super()._where()
            self.country_error = None
            return self.country
        except Exception as error:
            self.country = None
            self.country_error = type(error).__name__
            raise

    async def connect(self, url, headers):
        self.websocket_peer = None
        ws = await super().connect(url, headers)
        transport = getattr(ws, 'transport', None)
        peer = transport.get_extra_info('peername') if transport else None
        self.websocket_peer = list(peer[:2]) if peer else None
        return ws

    def state(self):
        with self._lock:
            now = self.clock()
            fallback = max(0, self._off_until - now)
            selected = self._relay and not fallback
            reason = ('relay_failure_backoff' if fallback else
                      'country_query_failed' if self.country_error else
                      'country_not_CN' if self.country not in (None, 'CN') else
                      'not_selected_yet' if self.country is None else None)
            return {
                'selected_route': 'official_china_relay' if selected else 'cloud',
                'relay_endpoint': f'{RELAY}:{PORT}', 'business_tls_name': TLS_NAME,
                'tls_verification': 'certificate_and_hostname_required',
                'country': self.country, 'country_error': self.country_error,
                'fallback_reason': reason, 'fallback_remaining_seconds': round(fallback, 1),
                'relay_consecutive_failures': self._failures,
                'websocket_peer_at_connect': self.websocket_peer,
                'device_api_transport': 'same_route_in_this_process',
                'uncertain_requests_replayed': False,
            }
