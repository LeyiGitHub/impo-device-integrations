"""HA-only route diagnostics over the existing official transport adapter."""
from .motutu_link import GatewayRoute as OfficialGatewayRoute, device_api_transport


class GatewayRoute(OfficialGatewayRoute):
    def state(self):
        with self._lock:
            now = self.clock()
            remaining = max(0, self._off_until - now)
            relay = self._relay and not remaining
            return {
                'gateway_route': 'official_china_relay' if relay else 'cloud',
                'gateway_route_basis': 'transport_selection_not_socket_peer',
                'gateway_tcp_target': 'gadget.itoy.cn:9443' if relay else 'configured_origin:443',
                'gateway_tls_policy': 'certificate_and_hostname_required',
                'gateway_tls_name': 'gw.itoy.cn' if relay else 'configured_origin',
                'direct_fallback_remaining_seconds': round(remaining, 1),
                'route_cache_remaining_seconds': round(max(0, self._expires-now), 1),
                'relay_consecutive_failures': self._failures,
                'route_reason': ('three_relay_failures' if remaining else
                                 'country_CN' if self._relay else 'country_not_CN_or_query_unavailable'),
            }
