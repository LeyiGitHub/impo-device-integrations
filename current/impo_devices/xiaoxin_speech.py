"""Two bounded TTS requests for one final answer; never generate agent text."""
import asyncio
import time

from .xiaoxin_audio import encode_reply, pages


def speech_segments(text):
    pages(text)  # Same text/size validation as the existing playback path.
    # Keep the exact final answer. Prefer a sentence boundary; otherwise use a
    # clause boundary. Do not split decimal points, URLs or arbitrary words.
    for boundaries in ("。！？!?；;\n", "，,："):
        for index, char in enumerate(text[:40]):
            if index >= 7 and char in boundaries and len(text) - index > 5:
                if char == "," and text[index - 1].isdigit() and text[index + 1].isdigit():
                    continue
                return [text[:index + 1], text[index + 1:]]
    return [text]


async def play_segmented(peer, generation, text):
    segments = speech_segments(text)
    deadline = asyncio.get_running_loop().time() + 45
    metrics = peer.playback_metrics = {"opus_encode_ms": 0, "tts_segments": len(segments),
        "tts_request_ms": [], "opus_packets": 0, "tts_gap_ms": 0}

    async def prepare(part):
        started = time.monotonic()
        encoded = await peer.backend.synthesize_segment(part, deadline)
        elapsed = round((time.monotonic() - started) * 1000)
        converting = time.monotonic()
        packets = await asyncio.to_thread(encode_reply, encoded)
        if not packets:
            raise ValueError("empty_segment_audio")
        return packets, elapsed, round((time.monotonic() - converting) * 1000)

    # At most two requests. Both belong to this turn and are cancelled/joined
    # on wake, disconnect, timeout or failure. Neither submits an agent task.
    pending = [asyncio.create_task(prepare(part)) for part in segments]
    begun = False
    last_audio_at = None
    try:
        for part, task in zip(segments, pending):
            packets, synthesis_ms, encode_ms = await task
            if generation != peer.generation:
                return None
            metrics["tts_request_ms"].append(synthesis_ms)
            metrics["opus_encode_ms"] += encode_ms
            if last_audio_at is not None:
                metrics["tts_gap_ms"] += max(0, round((time.monotonic() - last_audio_at - .06) * 1000))
            if not begun:
                begun = True
                peer.phase = "speaking"
                await peer.send("tts", state="start")
                await peer.send("llm", emotion="neutral")
            subtitles, shown = pages(part), -1
            next_packet = asyncio.get_running_loop().time()
            for index, packet in enumerate(packets):
                if generation != peer.generation:
                    return None
                if metrics["opus_packets"] >= 1500:
                    raise ValueError("tts_too_long")  # Bound total, not each segment only.
                page = min(len(subtitles) - 1, index * len(subtitles) // len(packets))
                if page != shown:
                    await peer.send("tts", state="sentence_start", text=subtitles[page])
                    shown = page
                async with peer.send_lock:
                    await peer.ws.send(packet)
                now = time.monotonic()
                metrics.setdefault("first_audio_sent_at", now)
                last_audio_at = now
                metrics["opus_packets"] += 1
                next_packet += .06
                if peer.pace:
                    await asyncio.sleep(max(0, next_packet - asyncio.get_running_loop().time()))
        await peer.send("tts", state="stop")
        return metrics["opus_packets"]
    finally:
        for task in pending:
            if not task.done():
                task.cancel()
        await asyncio.gather(*pending, return_exceptions=True)
