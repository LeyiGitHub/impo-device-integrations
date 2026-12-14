"""Native Xiaozhi transport preserving raw audio and all native UI messages."""
import asyncio
import json
from urllib.parse import urlsplit


def native_url(value, *, allowed_hosts=("databerrypi.com",)):
    parsed = urlsplit(value)
    try:
        parsed.port
    except ValueError:
        raise ValueError("invalid_native_url") from None
    if (parsed.scheme not in {"ws", "wss"} or parsed.hostname not in allowed_hosts
            or parsed.username or parsed.password or parsed.fragment or not parsed.path
            or any(ord(c) <= 32 for c in value)):
        raise ValueError("invalid_native_url")
    return value


def native_headers(device_id, authenticated_internal_headers):
    # Ignore the internal Authorization: it belongs exclusively to our gateway.
    result = {"Device-Id": device_id}
    for key in ("Client-Id", "Protocol-Version", "Authorization"):
        value = authenticated_internal_headers.get("X-Xiaoxin-Original-" + key)
        if value is not None:
            result[key] = value
    return result


class NativeSession:
    def __init__(self, url, headers, *, allowed_hosts=("databerrypi.com",)):
        self.url = native_url(url, allowed_hosts=allowed_hosts)
        self.headers = dict(headers)
        self.ws = None
        self.session_id = None
        self.generation = 0

    async def connect(self, hello):
        from websockets.asyncio.client import connect
        if self.ws is not None:
            raise ValueError("native_session_already_open")
        if hello.get("type") != "hello":
            raise ValueError("native_hello_required")
        self.generation += 1
        self.ws = await connect(self.url, additional_headers=self.headers,
                                proxy=None, max_size=65536, ping_interval=20,
                                ping_timeout=30, open_timeout=15)
        try:
            await self.ws.send(json.dumps(hello))
            async with asyncio.timeout(15):
                first = await self.ws.recv()
            response = json.loads(first)
            if response.get("type") != "hello" or not isinstance(response.get("session_id"), str):
                raise ValueError("invalid_native_hello")
            self.session_id = response["session_id"]
            return response
        except BaseException:
            await self.close()
            raise

    async def send(self, frame):
        if self.ws is None:
            raise ConnectionError("native_not_connected")
        if isinstance(frame, bytes):
            await self.ws.send(frame)
        else:
            value = dict(frame)
            if "session_id" in value or value.get("type") in {"listen", "abort"}:
                value["session_id"] = self.session_id
            await self.ws.send(json.dumps(value, ensure_ascii=False))

    async def frames(self):
        if self.ws is None:
            raise ConnectionError("native_not_connected")
        ws, generation = self.ws, self.generation
        async for frame in ws:
            if ws is not self.ws or generation != self.generation:
                return
            yield frame  # Original Opus, MCP, subtitles, emoji, images unchanged.

    async def close(self):
        self.generation += 1
        ws, self.ws = self.ws, None
        self.session_id = None
        if ws is not None:
            await ws.close()
