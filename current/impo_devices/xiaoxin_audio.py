"""Bounded raw Opus <-> PCM WAV, matching the EC800M 16 kHz/60 ms profile."""
import io
import struct
import wave
from fractions import Fraction

RATE = 16000
SAMPLES = 960
MAX_RECORD_SAMPLES = RATE * 20
MAX_REPLY_SAMPLES = RATE * 90


def pages(text, limit=120):
    if not isinstance(text, str) or not text.strip() or len(text) > 4000:
        raise ValueError("invalid_reply_text")
    result, page = [], ""
    for char in text:
        if len((page + char).encode("utf-8")) > limit:
            result.append(page)
            page = ""
        page += char
    if page:
        result.append(page)
    return result


class OpusInput:
    def __init__(self):
        import av
        self.codec = av.CodecContext.create("opus", "r")
        self.codec.extradata = b"OpusHead" + struct.pack("<BBHIhB", 1, 1, 0, RATE, 0, 0)
        self.resample = av.AudioResampler(format="s16", layout="mono", rate=RATE)
        self.pcm = bytearray()

    def feed(self, packet):
        import av
        if not isinstance(packet, bytes) or not 1 <= len(packet) <= 1536:
            raise ValueError("invalid_opus_packet")
        chunk = bytearray()
        for frame in self.codec.decode(av.Packet(packet)):
            for out in self.resample.resample(frame):
                chunk.extend(bytes(out.planes[0])[:out.samples * 2])
        # Accept exactly the advertised 60 ms profile, not arbitrary durations.
        if len(chunk) > SAMPLES * 2:
            raise ValueError("unexpected_opus_duration")
        if len(self.pcm) + len(chunk) > MAX_RECORD_SAMPLES * 2:
            raise ValueError("utterance_too_long")
        self.pcm.extend(chunk)
        return bytes(chunk)

    def wav(self):
        if not RATE * 2 // 5 <= len(self.pcm) <= MAX_RECORD_SAMPLES * 2:
            raise ValueError("voice_requires_0.2_to_20_seconds")
        buf = io.BytesIO()
        with wave.open(buf, "wb") as out:
            out.setparams((1, 2, RATE, 0, "NONE", ""))
            out.writeframes(self.pcm)
        return buf.getvalue()


def encode_reply(encoded):
    """Decode bounded IMPO TTS, return 60 ms raw Opus packets (not Ogg)."""
    import av
    if not isinstance(encoded, bytes) or not 1 <= len(encoded) <= 8 * 1024 * 1024:
        raise ValueError("invalid_tts_size")
    pcm = bytearray()
    resampler = av.AudioResampler(format="s16", layout="mono", rate=RATE)
    with av.open(io.BytesIO(encoded)) as source:
        for frame in source.decode(audio=0):
            for out in resampler.resample(frame):
                pcm.extend(bytes(out.planes[0])[:out.samples * 2])
            if len(pcm) > MAX_REPLY_SAMPLES * 2:
                raise ValueError("tts_too_long")
        for out in resampler.resample(None):
            pcm.extend(bytes(out.planes[0])[:out.samples * 2])
    if not pcm or len(pcm) > MAX_REPLY_SAMPLES * 2:
        raise ValueError("invalid_tts_duration")
    codec = av.CodecContext.create("libopus", "w")
    codec.sample_rate, codec.layout, codec.format = RATE, "mono", "s16"
    codec.bit_rate, codec.time_base = 24000, Fraction(1, RATE)
    codec.options = {"frame_duration": "60", "application": "voip"}
    packets = []
    for offset in range(0, len(pcm), SAMPLES * 2):
        chunk = bytes(pcm[offset:offset + SAMPLES * 2]).ljust(SAMPLES * 2, b"\0")
        frame = av.AudioFrame(format="s16", layout="mono", samples=SAMPLES)
        frame.sample_rate, frame.time_base, frame.pts = RATE, Fraction(1, RATE), offset // 2
        frame.planes[0].update(chunk)
        packets.extend(bytes(packet) for packet in codec.encode(frame))
    packets.extend(bytes(packet) for packet in codec.encode(None))
    if not packets or any(len(packet) > 1536 for packet in packets):
        raise ValueError("invalid_encoded_opus")
    return packets
