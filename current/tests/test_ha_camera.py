import base64
import io
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch
from urllib.error import HTTPError

from impo_devices.ha_events import Bridge

from impo_devices.ha_camera import CameraSource, CameraError, MAX_BYTES, RTSP, jpeg_dimensions


def jpeg_header(width=960, height=540):
    # Header fixture only; encoder execution and actual camera decoding require
    # real-device verification, independently of these protocol/unit checks.
    return b'\xff\xd8\xff\xc0\x00\x08\x08' + height.to_bytes(2, 'big') + width.to_bytes(2, 'big') + b'\x00\xff\xd9'


class SnapshotTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.path = Path(self.tmp.name)
        self.calls = []
        self.result = subprocess.CompletedProcess([], 0, stdout=jpeg_header(), stderr=b'')
        self.ffmpeg = patch('impo_devices.ha_camera.shutil.which', return_value='/usr/bin/ffmpeg')
        self.ffmpeg.start()
        self.addCleanup(self.ffmpeg.stop)

        def runner(args, **kwargs):
            self.calls.append((args, kwargs))
            return self.result

        self.source = CameraSource(self.path, runner=runner, reader=lambda: {'ha_living_room': {}})

    def test_capture_returns_one_bounded_image_without_saving_frame(self):
        value = self.source.capture()
        self.assertEqual(base64.b64decode(value['data_base64']), jpeg_header())
        self.assertEqual((value['width'], value['height']), (960, 540))
        self.assertFalse(value['reused'])
        self.assertIn('shutter time is unavailable', value['time_basis'])
        args = self.calls[0][0]
        self.assertEqual(args[args.index('-i') + 1], RTSP)
        self.assertEqual(args[args.index('-frames:v') + 1], '1')
        self.assertNotIn('shell', self.calls[0][1])
        saved = json.loads((self.path/'last-photo-meta.json').read_text())
        self.assertNotIn('data_base64', saved)
        self.assertEqual((self.path/'last-photo-meta.json').stat().st_mode & 0o777, 0o600)

    def test_move_dispatches_one_bounded_request(self):
        bridge = object.__new__(Bridge)
        bridge.camera = self.source
        with patch('impo_devices.ha_camera.urllib.request.build_opener') as build, patch('impo_devices.ha_camera.time.sleep'):
            opener = build.return_value
            opener.open.return_value = io.BytesIO(b'{"src":"ha_living_room","direction":"left","duration":80}')
            result = bridge.command('camera.move', {'direction': 'left'}, 35000)
            request = opener.open.call_args.args[0]
            self.assertEqual(request.method, 'POST')
            self.assertEqual(request.full_url, 'http://172.30.32.1:1986/api/xiaomi/ptz?src=ha_living_room&direction=left&duration=80')
            self.assertTrue(result['ok'])
            self.assertFalse(result['payload']['view_change_verified'])
            opener.open.assert_called_once()

    def test_move_rejects_bad_parameters_and_busy_camera(self):
        bridge = object.__new__(Bridge)
        bridge.camera = self.source
        with patch('impo_devices.ha_camera.urllib.request.build_opener') as build:
            for params in ({}, {'direction': 'left', 'src': 'other'}, {'direction': 'zoom'}):
                self.assertFalse(bridge.command('camera.move', params)['ok'])
            self.source.lock.acquire()
            try:
                with self.assertRaisesRegex(CameraError, 'busy'):
                    self.source.move('up')
            finally:
                self.source.lock.release()
            with self.assertRaisesRegex(CameraError, 'deadline'):
                self.source.move('right', 0)
            build.assert_not_called()

    def test_unavailable_and_uncertain_moves_never_retry(self):
        with patch('impo_devices.ha_camera.urllib.request.build_opener') as build:
            opener = build.return_value
            for failure, error in ((HTTPError('', 404, '', {}, None), 'backend_unavailable'),
                                   (TimeoutError(), 'outcome_unknown')):
                opener.open.side_effect = failure
                with self.assertRaisesRegex(CameraError, error):
                    self.source.move('down')
                opener.open.assert_called_once()
                opener.open.reset_mock()
            opener.open.side_effect = None
            opener.open.return_value = io.BytesIO(b'{}')
            with self.assertRaisesRegex(CameraError, 'outcome_unknown'):
                self.source.move('down')
            opener.open.assert_called_once()

    def test_unconfigured_stream_does_not_open_camera(self):
        self.source.reader = lambda: {}
        with self.assertRaisesRegex(CameraError, 'not_configured'):
            self.source.capture()
        self.assertEqual(self.calls, [])

    def test_failed_capture_never_uses_old_metadata_or_retries(self):
        (self.path/'last-photo-meta.json').write_text('{"old":true}')
        self.result = subprocess.CompletedProcess([], 1, stdout=b'', stderr=b'private source diagnostic')
        with self.assertRaisesRegex(CameraError, 'decode_failed_no_retry') as caught:
            self.source.capture()
        self.assertNotIn('private', str(caught.exception))
        self.assertEqual(len(self.calls), 1)

    def test_timeout_is_not_retried(self):
        def timed_out(*args, **kwargs):
            self.calls.append(args)
            raise subprocess.TimeoutExpired('ffmpeg', 1)
        self.source.runner = timed_out
        with self.assertRaisesRegex(CameraError, 'timeout_no_retry'):
            self.source.capture()
        self.assertEqual(len(self.calls), 1)

    def test_busy_capture_is_rejected(self):
        self.source.lock.acquire()
        try:
            with self.assertRaisesRegex(CameraError, 'camera_busy'):
                self.source.capture()
        finally:
            self.source.lock.release()
        self.assertEqual(self.calls, [])

    def test_invalid_jpeg_and_dimensions_are_rejected(self):
        for data in (b'not jpeg', jpeg_header(0), jpeg_header(961), b'\xff\xd8' + b'x' * MAX_BYTES + b'\xff\xd9'):
            with self.subTest(size=len(data)), self.assertRaises(CameraError):
                jpeg_dimensions(data)

    def test_invalid_deadline_does_not_open_camera(self):
        for timeout in (True, '30000', float('nan'), 500):
            with self.subTest(timeout=timeout), self.assertRaises(CameraError):
                self.source.capture(timeout)
        self.assertEqual(self.calls, [])


if __name__ == '__main__':
    unittest.main()
