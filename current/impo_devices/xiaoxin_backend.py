"""Side-effect-free transcription on Xiaoxin's own paired IMPO link.

The diagnostic synthesizes a fixed test phrase but never plays it or submits
it to an agent. A private once-only request is required for that diagnostic.
"""
import asyncio
import base64
import json
from pathlib import Path
import time
import uuid

from reachy_impo_voice import ImpoVoiceWorker, check_wave, post
from .chat import ChatChannel
from .authorize import save_private
from .xiaoxin_audio import OpusInput, encode_reply


class XiaoxinVoiceWorker(ImpoVoiceWorker):
    async def reply_text(self, key, data, *, transcript=None):
        # Obtain a correlated final answer exactly once. The gateway then owns
        # the bounded speech pipeline, including interruption and cancellation.
        return await super().reply(key, data, transcript=transcript, synthesize=False)

    async def synthesize_segment(self, text, deadline):
        return await self.synthesize_reply(text, ChatChannel._headers(request_id=str(uuid.uuid4())), deadline)

    async def synthesize_reply(self, text, headers, deadline):
        # The documented Noise /tts endpoint supports MP3 negotiation. Keep
        # the same voice and text; avoid transferring the larger default WAV.
        from .sdk import sdk_imports
        sdk_imports()
        from impogadget.noise import Header
        compact_headers = [h for h in headers if h.key.lower() != "accept"]
        compact_headers.append(Header("accept", "audio/mpeg"))
        return await super().synthesize_reply(text, compact_headers, deadline)

    async def transcribe(self, audio):
        audio = check_wave(audio)
        if getattr(self, "transcriber", None) is not None:
            return await self.transcriber.transcribe(audio)
        request_id = str(uuid.uuid4())
        body = json.dumps({"audio": base64.b64encode(audio).decode(), "mimeType": "audio/wav"}).encode()
        raw = await post(self.session, "/voice/transcriptions", body,
                         ChatChannel._headers(request_id=request_id), 65536)
        value = json.loads(raw)
        text = value.get("text")
        if not isinstance(text, str) or not text.strip() or len(text) > 4000:
            raise ValueError("invalid_or_empty_transcription")
        return text.strip()


async def diagnostic(worker, directory):
    from .xiaoxin_service import private_json
    directory = Path(directory)
    request_path = directory / "transcription-probe-request.json"
    if not request_path.exists():
        return
    request = private_json(request_path)
    key = str(uuid.UUID(request["id"]))
    if request.get("kind") != "transcription_contract":
        raise ValueError("invalid_transcription_diagnostic")
    receipt = directory / "transcription-probe-result.json"
    if receipt.exists() and private_json(receipt).get("id") == key:
        return  # Even a lost result never silently repeats the probe.
    state = {"id": key, "state": "started", "agent_task_submitted": False, "audio_played": False}
    save_private(receipt, state)
    try:
        reuse = request.get("reuse_audio_from")
        if reuse is not None:
            source = directory / ("transcription-probe-" + str(uuid.UUID(reuse)) + ".wav")
            if source.is_symlink():
                raise ValueError("invalid_synthetic_probe_audio")
            audio = check_wave(source.read_bytes())
        else:
            headers = ChatChannel._headers(request_id=key)
            encoded = await worker.synthesize_reply("你去应诺看看哪些设备在线", headers,
                                                    asyncio.get_running_loop().time() + 45)
            packets = await asyncio.to_thread(encode_reply, encoded)
            decoder = OpusInput()
            for packet in packets:
                decoder.feed(packet)
            audio = decoder.wav()
            target = directory / ("transcription-probe-" + key + ".wav")
            with target.open("xb") as handle:
                target.chmod(0o600)
                handle.write(audio)
        started = time.monotonic()
        text = await worker.transcribe(audio)
        state.update(state="passed", transcript=text, audio_bytes=len(audio),
                     transcribe_ms=round((time.monotonic() - started) * 1000),
                     engine="ACK-local" if getattr(worker, "transcriber", None) else "IMPO-endpoint")
    except asyncio.CancelledError:
        state.update(state="unknown", error_type="CancelledError")
        raise
    except Exception as error:
        state.update(state="failed", error_type=type(error).__name__,
                     http_status=getattr(error, "details", {}).get("http_status"))
    finally:
        save_private(receipt, state)


async def device_diagnostic(gateway, directory):
    """Read native MCP discovery/status once. Never send a mutating tool."""
    from .xiaoxin_service import private_json
    directory = Path(directory)
    request = directory / "mcp-probe-request.json"
    if not request.exists():
        return
    options = private_json(request)
    key = str(uuid.UUID(options["id"]))
    sample_seconds = options.get("sample_seconds", 0)
    if type(sample_seconds) is not int or not 0 <= sample_seconds <= 60:
        raise ValueError("bounded_device_sample_duration_required")
    receipt = directory / "mcp-probe-result.json"
    if receipt.exists() and private_json(receipt).get("id") == key:
        return
    state = {"id": key, "state": "started", "hardware_modified": False}
    save_private(receipt, state)
    try:
        async with asyncio.timeout(75):
            while gateway.peer is None or not gateway.peer.ready:
                await asyncio.sleep(.25)
            peer = gateway.peer
            while getattr(peer, "phase", "ready") in {"thinking", "speaking"}:
                await asyncio.sleep(.25)
            state["tools"] = await peer.read_mcp("tools/list", {"cursor": "cursor.defult"})
            state["tool_pages"] = [state["tools"]]
            cursor, seen = state["tools"].get("nextCursor"), set()
            while cursor:
                if not isinstance(cursor, str) or cursor in seen or len(seen) >= 7:
                    raise ValueError("invalid_device_tool_pagination")
                seen.add(cursor)
                page = await peer.read_mcp("tools/list", {"cursor": cursor})
                state["tool_pages"].append(page)
                cursor = page.get("nextCursor")
            state["status"] = await peer.read_mcp("tools/call", {"name": "self.get_device_status", "arguments": {}})
            if sample_seconds:
                state["samples"] = []
                expires = time.monotonic() + sample_seconds
                for _ in range(sample_seconds):
                    if time.monotonic() >= expires:
                        break
                    while (getattr(peer, "phase", "ready") in {"thinking", "speaking"}
                           and time.monotonic() < expires):
                        await asyncio.sleep(.25)
                    if time.monotonic() >= expires:
                        break
                    if peer is not gateway.peer:
                        raise ValueError("device_connection_changed")
                    status = await peer.read_mcp("tools/call", {"name": "self.get_device_status", "arguments": {}})
                    state["samples"].append({"received_at": time.time(), "status": status})
                    save_private(receipt, state)
                    await asyncio.sleep(min(1, max(0, expires - time.monotonic())))
            if peer is not gateway.peer:
                raise ValueError("device_connection_changed")
        state["state"] = "passed"
    except asyncio.CancelledError:
        state.update(state="unknown", error_type="CancelledError")
        raise
    except Exception as error:
        state.update(state="failed", error_type=type(error).__name__)
    finally:
        save_private(receipt, state)
