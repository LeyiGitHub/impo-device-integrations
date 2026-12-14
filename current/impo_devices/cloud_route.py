"""Official China TLS passthrough route for Linux gadget services.

Route contract: pinned SDK esp32/components/impo_cloud_route. Device API,
token refresh, Noise and commands remain implemented by the pinned SDK.
Only this process's device API transport is adapted; no global urllib patch.
"""
from __future__ import annotations

import asyncio
from contextlib import contextmanager
import http.client
import json
import logging
import socket
import ssl
import threading
import time
from types import SimpleNamespace
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime, timezone


CLOUD = 'gadgets.impo.ai'
RELAY = 'gadget.itoy.cn'
PORT = 9443
TLS_NAME = 'gw.itoy.cn'


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class RelayHTTPSConnection(http.client.HTTPSConnection):
    def connect(self):
        # Host and certificate name remain gw.itoy.cn; only the TCP endpoint
        # changes. Never disable certificate or hostname verification.
        if self._tunnel_host:
            raise OSError('Relay transport does not accept an HTTP tunnel')
        raw = socket.create_connection((RELAY, PORT), self.timeout, self.source_address)
        try:
            self.sock = self._context.wrap_socket(raw, server_hostname=TLS_NAME)
        except BaseException:
            raw.close()
            raise


class RelayHTTPSHandler(urllib.request.HTTPSHandler):
    def https_open(self, request):
        return self.do_open(RelayHTTPSConnection, request, context=self._context)


class GatewayRoute:
    def __init__(self, *, clock=time.monotonic, where=None, direct_open=None, observer=None):
        self.clock = clock
        self._where_override = where
        self.direct_open = direct_open or urllib.request.urlopen
        self.opener = urllib.request.build_opener(
            urllib.request.ProxyHandler({}), NoRedirect(),
            RelayHTTPSHandler(context=ssl.create_default_context()))
        self._lock = threading.RLock()
        self._relay = False
        self._expires = 0.0
        self._off_until = 0.0
        self._failures = 0
        self._observer = observer
        self._country = None
        self._channels = {}

    def _emit(self):
        if self._observer is not None:
            try:
                self._observer(self.state())
            except (OSError, ValueError):
                logging.getLogger(__name__).warning('Could not save gateway route metadata')

    def _record(self, channel, host, relay, state, error=None):
        with self._lock:
            value = {'route': 'official_china_relay' if relay else 'direct',
                     'tcp_endpoint': f'{RELAY}:{PORT}' if relay else host + ':443',
                     'tls_name': TLS_NAME if relay else host,
                     'state': state,
                     'updated_at': datetime.now(timezone.utc).isoformat()}
            if error is not None:
                # Never include URL, token, request body or arbitrary exception text.
                value['error_type'] = type(error).__name__
            self._channels[channel] = value
            self._emit()

    def websocket_ended(self):
        with self._lock:
            if 'websocket' in self._channels:
                self._channels['websocket'] = {**self._channels['websocket'], 'state': 'ended',
                    'updated_at': datetime.now(timezone.utc).isoformat()}
                self._emit()

    def _where(self):
        if self._where_override:
            return self._where_override()
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
        url = f'https://{RELAY}:{PORT}/where?name={TLS_NAME}'
        with opener.open(url, timeout=5) as response:
            raw = response.read(1025)
        if len(raw) > 1024:
            raise ValueError('Oversized country response')
        return json.loads(raw).get('country')

    def use_relay(self, host):
        if host != CLOUD:
            return False
        with self._lock:
            now = self.clock()
            if now >= self._expires:
                try:
                    country = self._where()
                except Exception:
                    country = None
                self._country = country if country in ('CN', 'other') else 'unknown'
                self._relay = country == 'CN'
                self._expires = now + (12*3600 if country in ('CN', 'other') else 300)
                self._failures = 0
                self._off_until = 0
                self._emit()
            return self._relay and now >= self._off_until

    def report(self, ok):
        with self._lock:
            if ok:
                self._failures = 0
            else:
                self._failures += 1
                if self._failures >= 3:
                    self._failures = 0
                    self._off_until = self.clock() + 600
            self._emit()

    def urlopen(self, request, *args, **kwargs):
        url = request.full_url if isinstance(request, urllib.request.Request) else request
        parsed = urllib.parse.urlsplit(url)
        if parsed.scheme != 'https' or parsed.port not in (None, 443) or not self.use_relay(parsed.hostname):
            self._record('device_api', parsed.hostname or 'unknown', False, 'connecting')
            try:
                result = self.direct_open(request, *args, **kwargs)
            except urllib.error.HTTPError:
                self._record('device_api', parsed.hostname or 'unknown', False, 'http_response')
                raise
            except Exception as error:
                self._record('device_api', parsed.hostname or 'unknown', False, 'failed', error)
                raise
            self._record('device_api', parsed.hostname or 'unknown', False, 'http_response')
            return result
        if parsed.username or parsed.password:
            raise ValueError('Unexpected gateway URL credentials')
        target = urllib.parse.urlunsplit(('https', TLS_NAME, parsed.path, parsed.query, ''))
        original = request if isinstance(request, urllib.request.Request) else urllib.request.Request(request)
        headers = {k:v for k,v in original.header_items() if k.lower() != 'host'}
        routed = urllib.request.Request(target, data=original.data, headers=headers,
                                        method=original.get_method())
        self._record('device_api', parsed.hostname, True, 'connecting')
        try:
            response = self.opener.open(routed, *args, **kwargs)
        except urllib.error.HTTPError:
            self.report(True)  # an HTTP answer proves TLS passthrough worked
            self._record('device_api', parsed.hostname, True, 'http_response')
            raise
        except Exception as error:
            self.report(False)
            self._record('device_api', parsed.hostname, True, 'failed', error)
            raise  # never transparently replay a POST or an uncertain request
        self.report(True)
        self._record('device_api', parsed.hostname, True, 'http_response')
        return response

    async def connect(self, url, headers):
        from websockets.asyncio.client import connect
        from websockets.exceptions import InvalidStatus
        from impogadget.impo_api import user_agent
        from impogadget.link_client import _UpgradeRejected
        parsed = urllib.parse.urlsplit(url)
        relay = parsed.scheme == 'wss' and parsed.port in (None,443) and await asyncio.to_thread(self.use_relay, parsed.hostname)
        options = dict(additional_headers=headers, user_agent_header=user_agent(),
                       open_timeout=40, ping_interval=20, ping_timeout=60,
                       close_timeout=5, max_size=None)
        if relay:
            target = urllib.parse.urlunsplit(('wss', TLS_NAME, parsed.path, parsed.query, ''))
            options.update(host=RELAY, port=PORT, server_hostname=TLS_NAME, proxy=None)
        else:
            target = url
        self._record('websocket', parsed.hostname or 'unknown', relay, 'connecting')
        try:
            ws = await connect(target, **options)
        except InvalidStatus as error:
            if relay:
                self.report(True)
            self._record('websocket', parsed.hostname or 'unknown', relay, 'upgrade_rejected', error)
            if error.response.status_code in (401,403):
                raise _UpgradeRejected(error.response.status_code) from None
            raise
        except Exception as error:
            if relay:
                self.report(False)
            self._record('websocket', parsed.hostname or 'unknown', relay, 'failed', error)
            raise
        if relay:
            self.report(True)
        self._record('websocket', parsed.hostname or 'unknown', relay, 'connected')
        return ws

    def state(self):
        with self._lock:
            return {'gateway_route': 'official_china_relay' if self._relay and self.clock() >= self._off_until else 'cloud',
                    'gateway_route_scope': 'next_connection_policy; actual_transport_in_channels',
                    'gateway_tls_policy': 'certificate_and_hostname_required',
                    'country': self._country, 'relay_failures': self._failures,
                    'direct_fallback_remaining_seconds': max(0, round(self._off_until-self.clock())),
                    'channels': {k: dict(v) for k, v in self._channels.items()},
                    'updated_at': datetime.now(timezone.utc).isoformat()}


@contextmanager
def device_api_transport(route):
    from impogadget import impo_api
    original = impo_api.urllib
    # Preserve the real SDK's JSON parsing, headers, refresh-token handling and
    # error semantics. This binding is private to impo_api, not urllib itself.
    impo_api.urllib = SimpleNamespace(
        request=SimpleNamespace(Request=urllib.request.Request, urlopen=route.urlopen),
        error=urllib.error)
    try:
        yield
    finally:
        impo_api.urllib = original
