"""X6 foreground Impo Gadget. Java owns the display and Android's BLE peripheral."""

from __future__ import annotations

import asyncio
import base64
import http.client
import json
import re
import ssl
import socket
import threading
import time
import uuid
from pathlib import Path
from urllib.parse import urlsplit

from impogadget import config, impo_api
from impogadget.ble_setup import ProvisionFailed, SetupController
from impogadget.identity import load_or_create
from impogadget.link_client import DeviceDescription, LinkSession, Outcome
from impogadget.pairing import PairingSession

HOST = "gadgets.impo.ai"
RELAY_HOST = "gadget.itoy.cn"
RELAY_PORT = 9443
TLS_NAME = "gw.itoy.cn"
VERSION = "0.2.1"
COMMAND = "display.show_text"
LOCK = threading.RLock()  # Guards credentials across Activity recreation.
ROTATE = threading.Lock()
TOKEN_AGE = 3 * 3600
MAX_JSON = 1024 * 1024


def api_origin(url, noise_host):
    """Both BLE and file inputs must name the standard production Impo gateway."""
    parsed = urlsplit(url or impo_api.API_BASE)
    if (parsed.scheme != "https" or parsed.netloc.lower() not in {HOST, HOST + ":443"}
            or parsed.query or parsed.fragment or
            not re.fullmatch(r"(?:/[A-Za-z0-9_-]+)*/?", parsed.path)
            or (noise_host or HOST).lower() not in {HOST, HOST + ":443"}):
        raise ValueError("unrecognized gateway")
    return parsed.path.rstrip("/")


def valid_bearer(value):
    return (isinstance(value, str) and 0 < len(value) < 8192 and value.isascii()
            and all(32 < ord(c) < 127 for c in value)
            and not value.startswith(("impo_dev_", "mgst_")))


def tls_context():
    try:
        import certifi
        return ssl.create_default_context(cafile=certifi.where())
    except ImportError:
        return ssl.create_default_context()


class RelayHTTPSConnection(http.client.HTTPSConnection):
    """Gateway only: verified business TLS over the domestic TCP relay."""
    def __init__(self, **kwargs):
        super().__init__(TLS_NAME, **kwargs)

    def connect(self):
        raw = socket.create_connection((RELAY_HOST, RELAY_PORT), self.timeout,
                                       self.source_address)
        try:
            self.sock = self._context.wrap_socket(raw, server_hostname=TLS_NAME)
        except BaseException:
            raw.close()
            raise


def request_json(prefix, path, token, body=None):
    # http.client never follows a redirect. Access, refresh and VM tokens may
    # only be presented to the gateway chosen above, even for a redirected URL.
    headers = {"Authorization": "Bearer " + token, "User-Agent": impo_api.user_agent(),
               "X-API-Version": "1.0.0", "Content-Type": "application/json"}
    conn = RelayHTTPSConnection(timeout=15, context=tls_context())
    try:
        conn.request("POST" if body is not None else "GET", prefix + path,
                     body=json.dumps(body).encode() if body is not None else None,
                     headers=headers)
        response = conn.getresponse()
        if response.status != 200:
            return None, response.status
        raw = response.read(MAX_JSON + 1)
        if len(raw) > MAX_JSON:
            return None, 200
        value = json.loads(raw)
        return value if isinstance(value, dict) else None, 200
    except (OSError, ValueError, http.client.HTTPException, RecursionError):
        return None, None
    finally:
        conn.close()


def fetch_vm(record):
    prefix = api_origin(record["api_url_v2"], record["noise_host"])
    data, status = request_json(prefix, impo_api.FETCH_PATH, record["access_token"])
    if not data or not isinstance(data.get("vm_list"), list):
        return None, status
    choices = []
    for vm in data["vm_list"]:
        if not isinstance(vm, dict):
            continue
        vm_id = vm.get("vm_id") or vm.get("vm_name")
        if (isinstance(vm_id, str) and vm_id and len(vm_id) <= 512
                and valid_bearer(vm.get("vm_auth_token"))
                and (vm.get("vm_ws_url") or vm.get("vm_url"))):
            choices.append((vm_id, vm["vm_auth_token"]))
            if vm.get("default"):
                return choices[-1], status
    return choices[0] if choices else None, status


def refresh(record):
    prefix = api_origin(record["api_url_v2"], record["noise_host"])
    token = "hatch_refresh:" + record["refresh_token"].rsplit(":", 1)[-1]
    data, status = request_json(prefix, impo_api.REFRESH_PATH, token,
                                {"device_id": record["node_id"]})
    if isinstance(data, dict) and isinstance(data.get("payload"), dict):
        data = data["payload"]
    if data and all(valid_bearer(data.get(k)) for k in ("access_token", "refresh_token")):
        return {**record, "access_token": data["access_token"],
                "refresh_token": data["refresh_token"], "access_token_saved_at": time.time()}, status
    return None, status


async def run_blocking(function, *args):
    # Python 3.8 is the last Chaquopy runtime supporting this API 19 box.
    return await asyncio.get_running_loop().run_in_executor(None, function, *args)


async def secure_connect(url, headers):
    from websockets.asyncio.client import connect

    class NoRedirect(connect):
        def process_redirect(self, exc):
            return exc

    parsed = urlsplit(url)
    if (parsed.scheme != "wss" or parsed.netloc not in {HOST, HOST + ":443"}
            or parsed.path != "/v1/noise" or parsed.fragment):
        raise ValueError("unrecognized gateway WebSocket")
    routed = parsed._replace(netloc=TLS_NAME).geturl()
    return await NoRedirect(routed, host=RELAY_HOST, port=RELAY_PORT,
                            server_hostname=TLS_NAME,
                            additional_headers=headers, ssl=tls_context(),
                            open_timeout=20, ping_interval=20, ping_timeout=20,
                            max_size=MAX_JSON, user_agent_header=impo_api.user_agent())


class ScreenDevice(DeviceDescription):
    def __init__(self, record):
        commands = {COMMAND: {
            "description": "Show a message on the X6 TV screen and confirm when it is drawn.",
            "required": {"text": {"type": "string", "description": "A message of 1 to 200 characters."}},
            "optional": {},
        }}
        super().__init__(record["node_id"], record["display_name"], VERSION, commands)
        object.__setattr__(self, "product_id", record.get("product_id", ""))

    def register_params(self):
        params = super().register_params()
        command = {"name": COMMAND, "description": "Display 1 to 200 characters on the TV. "
                   "Success confirms the foreground screen rendered the message.",
                   "parameters": {"type": "object", "properties": {
                       "text": {"type": "string", "minLength": 1, "maxLength": 200}},
                       "required": ["text"]}, "result": {"type": "object", "properties": {}}}
        params.update(platform="android", model_id="x6-display",
                      capabilities={"screen": {"color": True, "touch": False, "round": False}},
                      description={"platform": {"about": "Android TV display application.",
                                                "commands": [], "events": []},
                                   "device": {"about": "A TV box with an external screen. "
                                              "Its foreground app shows text, including Chinese.",
                                              "commands": [command], "events": []}})
        if self.product_id:
            params["product_id"] = self.product_id
        return params


class ScreenLink(LinkSession):
    def __init__(self, on_registered, **kwargs):
        super().__init__(**kwargs)
        self.on_registered = on_registered
        self.ready = asyncio.Event()

    def _handle(self, message):
        is_ack = (self._register_id and message.get("id") == self._register_id
                  and message.get("method") is None)
        if is_ack and (message.get("error") or message.get("ok") is False):
            return Outcome.FORBIDDEN
        # Ignore invokes until the VM acknowledges this screen's registration.
        if message.get("method") == "link.invoke" and not self.ready.is_set():
            return None
        outcome = super()._handle(message)
        if is_ack and self.registered_at is not None and not self.ready.is_set():
            self.ready.set()
            self.on_registered()
        return outcome

    async def serve(self, stop):
        running = asyncio.create_task(self.run(stop))
        registered = asyncio.create_task(self.ready.wait())
        try:
            done, _ = await asyncio.wait((running, registered), timeout=48,
                                         return_when=asyncio.FIRST_COMPLETED)
            if not done:
                return Outcome.CLOSED
            return await running
        finally:
            for task in (running, registered):
                if not task.done():
                    task.cancel()
            await asyncio.gather(running, registered, return_exceptions=True)


class BlePort:
    def __init__(self, gadget):
        self.gadget = gadget

    def mtu(self):
        return int(self.gadget.bridge.getBleMtu())

    def send_packets(self, packets):
        for packet in packets:
            if self.gadget._port is not self:
                return
            self.gadget.bridge.sendBlePacket(base64.b64encode(packet).decode("ascii"))

    def disconnect(self, delay):
        if self.gadget._port is self:
            self.gadget.bridge.disconnectBle(round(1000 * delay))

    def is_online(self):
        return bool(self.gadget.bridge.isNetworkOnline())

    def current_connection_entry(self):
        return {"ssid": "Use current connection", "rssi": -40, "secure": False}


def stop_event_loop(loop, event):
    try:
        loop.call_soon_threadsafe(event.set)
    except RuntimeError:
        # The network worker can finish between taking the callback and using it.
        if not loop.is_closed():
            raise


class Gadget:
    def __init__(self, private_dir, bridge, pairing_only=False):
        self.directory = Path(str(private_dir)) / "x6-impo"
        with LOCK:
            self.identity = load_or_create(self.directory)
        self.bridge = bridge
        self._pairing_only = bool(pairing_only)
        self._foreground = False
        self._worker = None
        self._stop_link = None
        self._port = None
        self._setup = None

    def _state(self, state, detail):
        self.bridge.onState(state, detail)

    def get_ble_name(self):
        return self.identity.ble_name

    def _record(self):
        with LOCK:
            return config.load_json(config.PAIRING_FILE, self.directory)

    def is_paired(self):
        return self._record() is not None

    def start(self):
        with LOCK:
            if self._foreground:
                return
            self._foreground = True
        if self.is_paired():
            self._launch()
        else:
            self._state("unpaired", "尚未配对")

    def stop(self):
        with LOCK:
            self._foreground = False
            self._worker = None
            stop_link = self._stop_link
            self._stop_link = None
        if stop_link:
            stop_link()
        self.end_pairing()

    def _launch(self):
        if self._pairing_only:
            return
        with LOCK:
            if not self._foreground or self._worker is not None:
                return
            worker = threading.Thread(target=self._worker_run, name="x6-impo", daemon=True)
            self._worker = worker
            worker.start()

    def begin_pairing(self):
        with LOCK:
            if not self._foreground or self.is_paired():
                return ""
            if self._setup is None:
                port = BlePort(self)
                identity = self.identity
                pairing = PairingSession(node_id=identity.node_id, device_id=identity.device_id,
                                         mac=identity.mac, firmware_version=VERSION)
                setup = SetupController(pairing=pairing, identity=identity, version=VERSION,
                                        transport=port, network=port,
                                        provision=lambda cred, commit: self._provision(port, cred, commit),
                                        on_complete=self._paired)
                self._port, self._setup = port, setup
                setup.start()
        self._state("pairing", "请在 Impo 的添加设备界面完成配对")
        return self.get_ble_name()

    def end_pairing(self):
        with LOCK:
            setup, self._setup, self._port = self._setup, None, None
        if setup:
            setup.on_disconnect()
            setup.stop()
            if self._foreground and not self.is_paired():
                self._state("unpaired", "配对窗口已关闭")

    def on_disconnect(self):
        # One peer per manually opened window. Discard pending messages along
        # with its session so queued plaintext cannot affect a future peer.
        self.end_pairing()

    def on_write_b64(self, encoded):
        value = str(encoded)
        if len(value) > 700:
            return
        try:
            packet = base64.b64decode(value, validate=True)
        except ValueError:
            return
        with LOCK:
            if self._setup is not None:
                self._setup.on_write(packet)

    def _save_new(self, record, port=None):
        with LOCK:
            if (not self._foreground or self.is_paired()
                    or (port is not None and self._port is not port)):
                return False
            config.save_json(config.PAIRING_FILE, record, self.directory)
            return True

    def _paired(self):
        if self._foreground:
            self._state("paired", "设备凭据已核验，正在连接 Impo")
            self._launch()

    def _provision(self, port, credentials, commit):
        values = vars(credentials)
        try:
            record = self._prepare(values, self.identity.node_id, "X6 TV")
            vm, _ = fetch_vm(record)
            if not vm:
                raise ValueError("verification failed")
        except (OSError, ValueError, TypeError):
            self._state("error", "未能核验手机提供的设备凭据")
            raise ProvisionFailed("auth_failed") from None
        try:
            if not commit(lambda: self._save_new(record, port)):
                raise ProvisionFailed("error_storage")
        except OSError:
            raise ProvisionFailed("error_storage") from None

    def _prepare(self, values, node_id, display_name):
        access, refresh_token = values.get("access_token"), values.get("refresh_token")
        if not (valid_bearer(access) and valid_bearer(refresh_token)):
            raise ValueError("invalid device token")
        raw_api, raw_noise = values.get("api_url_v2", ""), values.get("noise_host", "")
        if not isinstance(raw_api, str) or not isinstance(raw_noise, str):
            raise ValueError("invalid gateway")
        prefix = api_origin(raw_api, raw_noise)
        return {"node_id": node_id, "display_name": display_name,
                "api_url_v2": impo_api.API_BASE + prefix, "noise_host": HOST,
                "access_token": access, "refresh_token": refresh_token,
                "access_token_saved_at": time.time()}

    def import_pairing(self, contents, product_id=""):
        """Import one independent device file from the official developer CLI."""
        if not self._foreground or self.is_paired():
            return False
        try:
            raw = str(contents)
            if len(raw.encode("utf-8")) > 65536:
                raise ValueError("oversized")
            values = json.loads(raw)
            if not isinstance(values, dict):
                raise ValueError("invalid file")
            node = values.get("node_id")
            if (not isinstance(node, str) or not re.fullmatch(r"impo-[0-9a-f-]{36}", node)
                    or str(uuid.UUID(node[5:])) != node[5:] or uuid.UUID(node[5:]).version != 5):
                raise ValueError("not a CLI device")
            name = values.get("display_name")
            if not isinstance(name, str) or not name.strip() or len(name) > 120:
                raise ValueError("invalid name")
            record = self._prepare(values, node, name)
            product = str(product_id).strip()
            if product:
                record["product_id"] = str(uuid.UUID(product))
            self._state("connecting", "正在向 Impo 核验此设备的凭据")
            vm, status = fetch_vm(record)
            if status == 401:
                record, _ = refresh(record)
                vm = fetch_vm(record)[0] if record else None
            if not vm:
                self._state("error", "设备凭据未核验，请检查网络、设备配对文件和 Impo 账户")
                return False
            if not self._save_new(record):
                return False
        except (ValueError, OSError, TypeError, RecursionError):
            self._state("error", "无法导入，请选择官方 CLI 为此 X6 单独生成的配对文件")
            return False
        self.end_pairing()
        self._paired()
        return True

    def _current(self, worker):
        return self._foreground and self._worker is worker

    def _display(self, worker, command, params, timeout_ms):
        if command != COMMAND:
            return {"ok": False, "error": "Unsupported command."}
        text = params.get("text") if isinstance(params, dict) else None
        if (not isinstance(text, str) or not 1 <= len(text) <= 200 or set(params) != {"text"}
                or any(0xD800 <= ord(c) <= 0xDFFF for c in text)):
            return {"ok": False, "error": "Expected text of 1 to 200 Unicode characters."}
        if not self._current(worker):
            return {"ok": False, "error": "The display is not in the foreground."}
        try:
            shown = bool(self.bridge.showText(text))
        except Exception:
            shown = False
        if not shown or not self._current(worker):
            return {"ok": False, "error": "The foreground display could not confirm rendering."}
        return {"ok": True, "payload": {}}

    def _worker_run(self):
        worker = threading.current_thread()
        try:
            asyncio.run(self._serve(worker))
        except Exception:
            if self._current(worker):
                self._state("error", "连接服务未能运行，请退出并重新打开应用")
        finally:
            with LOCK:
                if self._worker is worker:
                    self._worker = self._stop_link = None

    def _replace(self, old, new):
        with LOCK:
            if self._record() != old:
                return False
            if new is None:
                config.delete_json(config.PAIRING_FILE, self.directory)
            else:
                config.save_json(config.PAIRING_FILE, new, self.directory)
            return True

    def _rotate(self, old):
        # An old activity may still be finishing its network request when a
        # new one starts. Rotate each persisted refresh token only once.
        with ROTATE:
            if self._record() != old:
                return self._record(), None
            new, status = refresh(old)
            if new or status in (401, 403):
                self._replace(old, new)
            return new, status

    async def _serve(self, worker):
        loop = asyncio.get_running_loop()
        stop = asyncio.Event()
        with LOCK:
            if not self._current(worker):
                return
            self._stop_link = lambda: stop_event_loop(loop, stop)
        delay = 2
        next_timed_rotation = 0
        while self._current(worker) and not stop.is_set():
            record = self._record()
            if not record:
                self._state("unpaired", "请重新配对此设备")
                return
            detail = "等待网络连接"
            if self.bridge.isNetworkOnline():
                try:
                    self._state("connecting", "正在连接 Impo 并注册电视屏幕")
                    if (time.time() - record.get("access_token_saved_at", 0) >= TOKEN_AGE
                            and time.monotonic() >= next_timed_rotation):
                        next_timed_rotation = time.monotonic() + 300
                        rotated, status = await run_blocking(self._rotate, record)
                        if status in (401, 403):
                            continue
                        if rotated:
                            record = rotated
                    vm, status = await run_blocking(fetch_vm, record)
                    if status == 401:
                        rotated, status = await run_blocking(self._rotate, record)
                        if rotated or status in (401, 403):
                            continue
                        detail = "凭据暂时无法更新，稍后重试"
                        delay = max(15, delay)
                    elif vm and self._current(worker):
                        link = ScreenLink(
                            on_registered=lambda: self._state("online", "已在 Impo 注册，等待显示指令")
                            if self._current(worker) else None,
                            noise_host=HOST, vm_id=vm[0], vm_auth_token=vm[1],
                            device=ScreenDevice(record), connect=secure_connect,
                            run_command=lambda c, p, t: self._display(worker, c, p, t))
                        outcome = await link.serve(stop)
                        if outcome is Outcome.STOPPED or not self._current(worker):
                            return
                        if outcome is Outcome.UNPAIRED:
                            self._replace(record, None)
                            continue
                        if outcome is Outcome.FORBIDDEN:
                            detail = "Impo 未接受此次注册，请核对账户设备状态"
                            delay = max(15, delay)
                        else:
                            detail = "与 Impo 的连接已中断"
                        if link.registered_at and time.monotonic() - link.registered_at > 30:
                            delay = 2
                    else:
                        detail = "未取得可用的 Impo 设备连接"
                except Exception:
                    # HTTP/WebSocket exceptions can include a body or headers.
                    # The UI and logs should never receive their raw text.
                    detail = "暂未连通 Impo 网关"
            if not self._current(worker) or stop.is_set():
                return
            self._state("offline", detail + "，稍后重试")
            try:
                await asyncio.wait_for(stop.wait(), timeout=delay)
            except asyncio.TimeoutError:
                pass
            delay = min(delay * 2, 60)
