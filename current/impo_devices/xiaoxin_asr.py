"""ACK-local Chinese transcription. No agent invocation and no Mac service."""
import asyncio
import io
from pathlib import Path
import re
import time
import wave

from reachy_impo_voice import check_wave


class CloudASR:
    def __init__(self, directory):
        self.directory = Path(directory)
        self.model = None
        self.lock = asyncio.Lock()
        self.load_ms = None
        self.inference_tasks = set()

    async def prepare(self):
        import sherpa_onnx
        started = time.monotonic()
        self.model = await asyncio.to_thread(
            sherpa_onnx.OfflineRecognizer.from_sense_voice,
            model=str(self.directory / "model.int8.onnx"),
            tokens=str(self.directory / "tokens.txt"),
            num_threads=1, use_itn=True, language="auto", provider="cpu")
        self.load_ms = round((time.monotonic() - started) * 1000)

    def _decode(self, audio):
        import numpy as np
        with wave.open(io.BytesIO(audio)) as source:
            samples = np.frombuffer(source.readframes(source.getnframes()), dtype="<i2").astype(np.float32)
        stream = self.model.create_stream()
        stream.accept_waveform(16000, samples / 32768.0)
        self.model.decode_stream(stream)
        text = re.sub(r"<\|[^|]*\|>", "", stream.result.text).strip()
        return text if any(c.isalnum() for c in text) else ""

    async def transcribe(self, audio):
        audio = check_wave(audio)
        if self.model is None:
            raise RuntimeError("cloud_ASR_not_ready")
        async def run():
            async with self.lock:
                return await asyncio.to_thread(self._decode, audio)
        task = asyncio.create_task(run())
        self.inference_tasks.add(task)
        def finished(done):
            self.inference_tasks.discard(done)
            if not done.cancelled():
                done.exception()
        task.add_done_callback(finished)
        # A cancelled turn releases the caller immediately; the owned job
        # continues holding the model lock until the native thread finishes.
        return await asyncio.shield(task)
