"""PC speaker stimulus for the existing MIC level check; no audio recording."""
from __future__ import annotations

import io
import math
import struct
import time
import wave
from functools import lru_cache

TONE_SECONDS = 0.7
MIC_READY_TIMEOUT = 5.0


@lru_cache(maxsize=1)
def test_tone_wav() -> bytes:
    """Two gently faded tones, fixed moderate PCM amplitude; system volume unchanged."""
    rate = 16000
    pcm = bytearray()
    for index in range(round(rate * TONE_SECONDS)):
        t = index / rate
        phase = t if t < 0.3 else t - 0.35
        if 0 <= phase < 0.25:
            envelope = min(1.0, phase / 0.015, (0.25 - phase) / 0.015)
            value = round(7200 * envelope * math.sin(2 * math.pi * (800 if t < 0.3 else 1200) * phase))
        else:
            value = 0
        pcm.extend(struct.pack('<h', value))
    output = io.BytesIO()
    with wave.open(output, 'wb') as wav:
        wav.setnchannels(1)
        wav.setsampwidth(2)
        wav.setframerate(rate)
        wav.writeframes(pcm)
    return output.getvalue()


def play_test_tone() -> None:
    try:
        import winsound
        # Synchronous on the existing worker: no sound outlives the test or leaks into the next board.
        # Synchronous is the default (no SND_ASYNC); Python 3.12 has no SND_SYNC constant.
        winsound.PlaySound(test_tone_wav(), winsound.SND_MEMORY | winsound.SND_NODEFAULT)
    except (ImportError, RuntimeError, OSError) as exc:
        raise RuntimeError("电脑测试音播放失败，请检查默认扬声器/音频输出后重试") from exc


def collect_test_window(monitor, selected, duration, progress) -> dict:
    """Monitor must be started/stopped by the caller; PCM stays entirely on the PC."""
    use_tone = bool(set(selected or ()) & {'mic1', 'mic2'})
    def snapshot():
        state = monitor.snapshot()
        if state.get('error') or not state.get('running'):
            raise RuntimeError("设备采集失败：" + str(state.get('error') or '监控已停止'))
        return state
    if use_tone:
        ready_deadline = time.monotonic() + MIC_READY_TIMEOUT
        while not snapshot().get('tdoa'):
            if time.monotonic() >= ready_deadline:
                raise RuntimeError("未收到 MIC 电平数据，请检查设备连接和固件后重试")
            time.sleep(0.1)
    capture_start = time.monotonic()
    end = time.monotonic() + duration
    while time.monotonic() < end:
        snapshot()
        remaining = end - time.monotonic()
        progress(max(1, math.ceil(remaining)))
        if use_tone and remaining >= TONE_SECONDS:
            play_test_tone()
        time.sleep(min(0.25, max(0, end - time.monotonic())))
    result = snapshot()
    if use_tone:
        # AdbMonitor stamps each new sequence with this same host monotonic clock.
        # A live shell alone does not prove that the microphone stream is still advancing.
        if result.get('stale') or float((result.get('tdoa') or {}).get('host_time', 0)) <= capture_start:
            raise RuntimeError("MIC 电平数据未持续更新，请检查设备采集状态后重试")
        result['mic_test_source'] = 'computer-speaker'
    return result
