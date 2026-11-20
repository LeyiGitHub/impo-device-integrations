"""Synthetic monitor/clock; never plays sound or connects to a board."""
import io
import os
import struct
import unittest
import wave
from unittest.mock import patch

from test_tool import mic_test_audio as audio
from test_tool import mass_tool_support as support
from test_tool.production_flow import ProductionHardware


class Clock:
    def __init__(self): self.now = 0.0
    def monotonic(self): return self.now
    def sleep(self, seconds): self.now += seconds


class AudioTest(unittest.TestCase):
    @unittest.skipUnless(os.name == 'nt', 'Windows playback API')
    def test_native_player_uses_supported_synchronous_flags(self):
        import winsound
        with patch.object(winsound, 'PlaySound') as play:
            audio.play_test_tone()
        wav, flags = play.call_args.args
        self.assertTrue(wav.startswith(b'RIFF'))
        self.assertEqual(flags & winsound.SND_ASYNC, 0)
        self.assertTrue(flags & winsound.SND_MEMORY)

    def collect(self, selected, ready_at=1.0, error_at=None, playback_error=False, frozen=False):
        clock = Clock()
        played = []
        class Monitor:
            def snapshot(self):
                return {'running': True, 'error': 'ADB disconnected' if error_at is not None and clock.now >= error_at else '',
                        'stale': frozen and clock.now - ready_at > 3,
                        'tdoa': {'peak_mic0': 0, 'host_time': ready_at if frozen else clock.now} if clock.now >= ready_at else None}
        def play():
            if playback_error: raise RuntimeError('电脑测试音播放失败')
            played.append(clock.now)
            clock.sleep(audio.TONE_SECONDS)
        with patch.object(audio.time, 'monotonic', clock.monotonic), patch.object(audio.time, 'sleep', clock.sleep), \
             patch.object(audio, 'play_test_tone', side_effect=play):
            result = audio.collect_test_window(Monitor(), selected, 5, lambda _: None)
        return result, played, clock.now

    def test_waits_for_mic_data_then_plays_inside_full_capture_window(self):
        result, played, elapsed = self.collect(['mic1'], ready_at=2)
        self.assertGreaterEqual(played[0], 2)
        self.assertGreater(len(played), 1)
        self.assertLessEqual(played[-1] + audio.TONE_SECONDS, elapsed)
        self.assertAlmostEqual(elapsed, 7, places=4)
        self.assertEqual(result['mic_test_source'], 'computer-speaker')

    def test_no_microphone_selected_never_plays(self):
        _, played, elapsed = self.collect(['imu'], ready_at=99)
        self.assertEqual(played, [])
        self.assertAlmostEqual(elapsed, 5)

    def test_no_mic_data_times_out_without_playback(self):
        with self.assertRaisesRegex(RuntimeError, 'MIC.*数据'):
            self.collect(['mic2'], ready_at=99)

    def test_disconnect_stops_capture(self):
        with self.assertRaisesRegex(RuntimeError, 'ADB disconnected'):
            self.collect(['mic1'], error_at=2)

    def test_playback_failure_does_not_silently_pass(self):
        with self.assertRaisesRegex(RuntimeError, '播放失败'):
            self.collect(['mic1'], playback_error=True)

    def test_frozen_mic_data_cannot_pass_using_old_peak(self):
        with self.assertRaisesRegex(RuntimeError, 'MIC.*更新'):
            self.collect(['mic1'], frozen=True)

    def test_generated_pcm_is_valid_and_bounded(self):
        with wave.open(io.BytesIO(audio.test_tone_wav()), 'rb') as wav:
            self.assertEqual((wav.getnchannels(), wav.getsampwidth(), wav.getframerate()), (1, 2, 16000))
            self.assertAlmostEqual(wav.getnframes()/wav.getframerate(), audio.TONE_SECONDS)
            samples = struct.unpack('<' + 'h'*wav.getnframes(), wav.readframes(wav.getnframes()))
            self.assertGreater(max(samples), 1000)
            self.assertLessEqual(max(abs(x) for x in samples), 8000)

    def test_production_plays_while_monitor_runs_and_scores_channels_separately(self):
        clock = Clock()
        class Monitor:
            active = False
            signal = False
            def start(self, transport): self.active = True
            def stop(self): self.active = False
            def snapshot(self):
                return {'running': self.active, 'tdoa': {'peak_mic0': 0, 'host_time': clock.now},
                        'mic_peaks': {'mic1': 5000 if self.signal else 0, 'mic2': 0}}
        monitor = Monitor()
        def play():
            self.assertTrue(monitor.active)
            monitor.signal = True
            clock.sleep(audio.TONE_SECONDS)
        device = support.AdbDevice('board', 'device', 1, '')
        hw = ProductionHardware('adb', 'burn', device, None)
        hw.chip = '0011223344556677'
        with patch.object(support, 'read_chip_id_via_adb', return_value=hw.chip), \
             patch.object(support, 'AdbMonitor', return_value=monitor), \
             patch.object(audio.time, 'monotonic', clock.monotonic), patch.object(audio.time, 'sleep', clock.sleep), \
             patch.object(audio, 'play_test_tone', side_effect=play):
            snapshot = hw.test(['mic1', 'mic2'], 5, lambda _: None)
        report = support.evaluate_summary_snapshot(snapshot, ['mic1', 'mic2'], 5)
        self.assertTrue(report['checks']['MIC1'].startswith('通过'))
        self.assertTrue(report['checks']['MIC2'].startswith('失败'))
        self.assertFalse(monitor.active)
