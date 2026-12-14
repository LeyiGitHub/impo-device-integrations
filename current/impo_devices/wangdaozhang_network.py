"""Device-initiated HTTPS mailbox for the Wangdaozhang native extension.

TLS terminates at the existing ACK ALB. A per-device bearer secret gates the
only inbound device endpoint. No local ADB, LAN target discovery or retries.
"""
from __future__ import annotations

import audioop
import hmac
import http.client
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import io
import json
import logging
from pathlib import Path
import re
import secrets
import threading
import time
import uuid
import wave

from .core import DeviceError, identifier, utc
from .authorize import save_private
from .speech_text import text_facts

VERSION = "0.3.6"
SUPPORTED_EXTENSIONS = frozenset("wangdaozhang-native/"+v for v in ("0.2.4", "0.2.5", "0.3.0", "0.3.1", "0.3.2", "0.3.3", "0.3.4", "0.3.5", VERSION))
PREFIX = "/impo-wangdaozhang"
MAX_BODY = 4096


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("Duplicate JSON field")
        result[key] = value
    return result


class NetworkTransport:
    def __init__(self, config, chip, directory):
        self.chip, self.directory = chip, Path(directory)
        token_file = Path(config["network_token_file"])
        if token_file.stat().st_mode & 0o077:
            raise DeviceError("invalid_config", "Network token must have private file permissions")
        self.token = token_file.read_text().strip()
        if not re.fullmatch("[0-9a-f]{64}", self.token):
            raise DeviceError("invalid_config", "A separately provisioned device token is required")
        self.origin = config["media_origin"]
        if not re.fullmatch(r"https://[a-z0-9.-]+"+PREFIX+r"/media", self.origin):
            raise DeviceError("invalid_config", "An inspected HTTPS media origin is required")
        self.host, self.port = config.get("listen_host", "0.0.0.0"), config.get("listen_port", 8771)
        self.condition = threading.Condition()
        self.lock = threading.RLock()
        self.hello = None
        self.last_seen = 0
        self.pending = None
        self.server = None
        self.closed = False
        self.assets = {}
        self.last_status_saved = 0

    def validate(self, value):
        if (not isinstance(value, dict) or value.get("chip") != self.chip
                or type(value.get("protocol")) is not int or value["protocol"] != 1
                or not isinstance(value.get("extension"), str)
                or value.get("extension") not in SUPPORTED_EXTENSIONS
                or not isinstance(value.get("boot"), str)
                or not re.fullmatch("[0-9a-f]{32}", value["boot"])):
            raise DeviceError("identity_conflict", "Network device identity or firmware mismatch")

    def exchange(self, value):
        hello, response, tick = value.get("hello"), value.get("response"), value.get("tick")
        self.validate(hello)
        if hello.get("ok") is not True or type(tick) is not int or not 0 <= tick <= 0xffffffff:
            raise ValueError("Invalid heartbeat")
        if hello.get("transport") != "https_outbound" or hello.get("media_origin") != self.origin:
            raise ValueError("Device network configuration mismatch")
        with self.condition:
            if self.closed:
                raise ValueError("Service closed")
            previous_boot = self.hello.get("boot") if self.hello else None
            self.hello, self.last_seen = hello, time.monotonic()
            if previous_boot != hello["boot"] or self.last_seen-self.last_status_saved >= 15:
                # Private metadata only; do not persist tokens, speech or peer IP.
                try:
                    save_private(self.directory/"network-device-status.json", {
                        "state": "authenticated_heartbeat", "observed_at": time.time(),
                        **{k: hello.get(k) for k in ("chip", "boot", "protocol", "extension",
                                                   "transport", "firmware", "cloud_state", "native_busy", "volume", "result_speech_state")}})
                except OSError:
                    logging.warning("network_device_status_write_failed")
                self.last_status_saved = self.last_seen
            result = {}
            if response is not None:
                self.validate(response)
                if response["boot"] != hello["boot"] or not isinstance(response.get("id"), str):
                    raise ValueError("Invalid response scope")
                result["ack_id"] = response["id"]
                if self.pending and response["id"] == self.pending["request"]["id"]:
                    if response["boot"] != self.pending["request"]["boot"]:
                        self.pending["error"] = DeviceError("boot_changed", "Device restarted; result unknown")
                    else:
                        self.pending["response"] = response
            if previous_boot and previous_boot != hello["boot"] and self.pending:
                self.pending["error"] = DeviceError("boot_changed", "Device restarted; result unknown")
            p = self.pending
            if (p and not p["sent"] and not p.get("error") and not p.get("response")
                    and time.time() < p["deadline"]):
                # Consume before sending; never requeue on a connection error.
                p["sent"] = True
                result.update(command=p["request"], issued_tick=tick,
                              ttl_ms=max(1, min(8000, int((p["deadline"]-time.time())*1000))))
            self.condition.notify_all()
            return result

    def request(self, op, *, deadline, request_id=None, expected_boot=None, **fields):
        identifier(request_id or "read", "native request id")
        if request_id is not None and len(request_id) > 96:
            raise DeviceError("invalid_parameters", "Native request ID too long")
        with self.lock, self.condition:
            if deadline <= time.time():
                raise DeviceError("expired", "Request expired before dispatch")
            if self.closed or self.hello is None or time.monotonic()-self.last_seen > 4:
                raise DeviceError("network_device_offline", "No recent authenticated device heartbeat")
            if expected_boot is not None and self.hello["boot"] != expected_boot:
                raise DeviceError("boot_changed", "Saved operation belongs to a different boot")
            if op == "hello":
                return dict(self.hello)
            q = {"id": request_id or uuid.uuid4().hex, "op": op, "boot": self.hello["boot"], **fields}
            limit = 20000 if op == "reply" and self.hello.get("extension") in {"wangdaozhang-native/0.3.0", "wangdaozhang-native/0.3.1", "wangdaozhang-native/0.3.2", "wangdaozhang-native/0.3.3", "wangdaozhang-native/0.3.4", "wangdaozhang-native/0.3.5", "wangdaozhang-native/0.3.6"} else 1800
            if len(json.dumps(q, ensure_ascii=False).encode()) > limit:
                raise DeviceError("invalid_parameters", "Native network request exceeds bound")
            p = self.pending = {"request": q, "deadline": deadline, "sent": False}
            try:
                while "response" not in p and "error" not in p and not self.closed:
                    remaining = deadline-time.time()
                    if remaining <= 0:
                        raise DeviceError("network_result_unknown" if p["sent"] else "network_not_dispatched",
                                          "Network operation expired; do not replay")
                    self.condition.wait(min(remaining, 0.5))
                if "error" in p:
                    raise p["error"]
                if self.closed:
                    raise DeviceError("network_result_unknown", "Service closed; do not replay")
                return p["response"]
            finally:
                self.pending = None

    def execute_control(self, command, params, *, request_id, deadline):
        effect = command == "speaker.set_volume"
        r = self.request("set_volume" if effect else "health", deadline=deadline, request_id=request_id,
                         **({"volume": params["volume"]} if effect else {}))
        e = {"source": "listenai_native_https", "physical_device_id": self.chip, "request_id": request_id,
             "queried_at": utc(), "firmware": r.get("firmware"), "volume": r.get("volume"),
             "persistent_volume": r.get("persistent_volume"), "boot": r["boot"],
             "cloud_state": r.get("cloud_state"), "transport": "https_outbound",
             "device_received": True, "not_retried": True, "not_dispatched": not effect,
             "execution_completed": r.get("ok") is True}
        if r.get("ok") is not True:
            return ("unknown" if effect else "failed"), dict(e, reason=r.get("error", "invalid_response"))
        return "completed", e

    def start(self):
        if self.server:
            return
        save_private(self.directory/"network-device-status.json", {
            "state": "waiting_for_authenticated_heartbeat", "observed_at": time.time(),
            "chip": self.chip, "extension": None, "boot": None})
        owner = self
        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"
            def setup(self):
                super().setup()
                self.connection.settimeout(10)
            def send_bytes(self, code, data, content_type="application/json", extra=None, head=False):
                self.send_response(code)
                self.send_header("Content-Length", str(len(data)))
                self.send_header("Content-Type", content_type)
                self.send_header("Cache-Control", "no-store")
                for k,v in (extra or {}).items(): self.send_header(k,v)
                self.end_headers()
                if not head: self.wfile.write(data)
            def do_POST(self):
                try:
                    if self.path != PREFIX+"/exchange":
                        raise ValueError("path")
                    auth = self.headers.get("Authorization", "")
                    if not hmac.compare_digest(auth, "Bearer "+owner.token):
                        self.close_connection = True
                        self.send_bytes(403, b'{}'); return
                    length = int(self.headers.get("Content-Length", "0"))
                    if not 0 < length <= MAX_BODY or self.headers.get("Transfer-Encoding"):
                        raise ValueError("length")
                    data = self.rfile.read(length)
                    value = json.loads(data, object_pairs_hook=unique_object)
                    if not isinstance(value,dict): raise ValueError("object")
                    answer = owner.exchange(value)
                    self.send_bytes(200,json.dumps(answer,ensure_ascii=False,separators=(",", ":")).encode())
                except (ValueError, DeviceError, TypeError, KeyError, UnicodeError):
                    self.close_connection = True
                    self.send_bytes(400, b'{}')
            def do_GET(self): self.read_asset(False)
            def do_HEAD(self): self.read_asset(True)
            def read_asset(self, head):
                if self.path == PREFIX+"/healthz":
                    self.send_bytes(200,b'{"status":"ok"}',head=head);return
                if not re.fullmatch(PREFIX+r"/media/[0-9a-f]{64}\.wav", self.path):
                    self.send_bytes(404,b'{}',head=head);return
                with owner.condition:
                    asset = owner.assets.get(self.path)
                    if not asset or asset["expires"] <= time.time():
                        self.send_bytes(404,b'{}',head=head);return
                    data=asset["bytes"]
                start,end,code=0,len(data)-1,200
                extra={"Accept-Ranges":"bytes"}
                requested=self.headers.get("Range")
                if requested:
                    match=re.fullmatch(r"bytes=([0-9]{1,12})-([0-9]{0,12})",requested)
                    if not match:
                        self.send_bytes(416,b'{}',head=head);return
                    start=int(match[1]);end=min(end,int(match[2])) if match[2] else end
                    if not 0 <= start <= end:
                        self.send_bytes(416,b'{}',head=head);return
                    code=206;extra["Content-Range"]=f"bytes {start}-{end}/{len(data)}"
                self.send_bytes(code,data[start:end+1],"audio/wav",extra,head)
            def log_message(self,*_args): pass
        class BoundedServer(ThreadingHTTPServer):
            slots=threading.BoundedSemaphore(16)
            def process_request(self,request,address):
                if not self.slots.acquire(blocking=False):
                    self.shutdown_request(request);return
                try:super().process_request(request,address)
                except BaseException:
                    self.slots.release();raise
            def process_request_thread(self,request,address):
                try:super().process_request_thread(request,address)
                finally:self.slots.release()
        self.server=BoundedServer((self.host,self.port),Handler)
        self.server.daemon_threads=True
        threading.Thread(target=self.server.serve_forever,daemon=True).start()

    def add(self, data):
        if not 44 < len(data) <= 2_000_000:
            raise DeviceError("invalid_result", "Bounded PCM WAV required")
        path=PREFIX+"/media/"+secrets.token_hex(32)+".wav"
        with self.condition:
            self.assets={k:v for k,v in self.assets.items() if v["expires"]>time.time()}
            if len(self.assets)>=8: raise DeviceError("playback_busy","Media leases full")
            self.assets[path]={"bytes":data,"expires":time.time()+90}
        return self.origin+path[len(PREFIX+"/media"):]

    def close(self):
        with self.condition:
            self.closed=True
            self.condition.notify_all()
        if self.server:
            self.server.shutdown();self.server.server_close();self.server=None


def cloud_synthesize(text, directory, deadline):
    """Use the existing test-cluster TTS; no provider credentials leave it."""
    text_facts(text)
    remaining=min(18,deadline-time.time())
    if remaining <= 0: raise DeviceError("expired", "Speech deadline expired")
    body=json.dumps({"text":text,"request_id":"wd-"+uuid.uuid4().hex,"audio_format":"pcm"},ensure_ascii=False).encode()
    c=http.client.HTTPConnection("speech-synthesis.test.svc.cluster.local",80,timeout=remaining)
    try:
        c.request("POST","/v1/synthesize",body,{"Content-Type":"application/json"})
        r=c.getresponse()
        if r.status!=200 or not r.getheader("Content-Type","").startswith("audio/L16"):
            raise DeviceError("synthesis_failed","Cloud TTS did not return PCM")
        pcm=r.read(2_880_001)
        if not pcm or len(pcm)>2_880_000 or len(pcm)%2:
            raise DeviceError("synthesis_failed","Invalid or overlong PCM")
    finally:
        c.close()
    pcm,_=audioop.ratecv(pcm,2,1,24000,16000,None)
    output=io.BytesIO()
    with wave.open(output,"wb") as wav:
        wav.setparams((1,2,16000,0,"NONE","not compressed"));wav.writeframes(pcm)
    return output.getvalue()
