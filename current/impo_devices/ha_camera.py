"""One explicit JPEG request from the allowlisted local go2rtc stream.

No camera credentials, caller-selected URLs, saved-frame fallback or polling.
"""
from __future__ import annotations

import base64
from datetime import datetime, timezone
import hashlib
import json
import math
import os
from pathlib import Path
import shutil
import subprocess
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid

STREAM = 'ha_living_room'
API = 'http://172.30.32.1:1986/api/streams'
RTSP = 'rtsp://172.30.32.1:8556/' + STREAM
MAX_BYTES = 512 * 1024
PTZ_API = 'http://172.30.32.1:1986/api/xiaomi/ptz'
DIRECTIONS = ('left', 'right', 'up', 'down')
PULSE_MS = 80
SPECS = {
    'camera.move': {
        'description': 'Request one short pan or tilt of the living-room camera. After moving, inspect a fresh camera.capture before choosing the next direction. On an uncertain outcome, stop the search.',
        'required': {'direction': {'type': 'string', 'enum': list(DIRECTIONS)}},
        'optional': {}, 'timeout_ms': 35000},
    'camera.status': {
        'description': 'Read readiness of the living-room Xiaomi snapshot source. Does not start a camera stream or take a picture.',
        'required': {}, 'optional': {}, 'timeout_ms': 5000},
    'camera.capture': {
        'description': 'For a requested photo or object search, get ONE current JPEG from the living-room Xiaomi camera. No motion, cached-photo fallback, recording or automatic retry. Open the returned observation image; copy it to an output attachment when the user asks to see it. Timestamp is gateway receipt time, not verified shutter time.',
        'required': {}, 'optional': {}, 'timeout_ms': 40000},
}


class CameraError(RuntimeError):
    pass


def jpeg_dimensions(data):
    """Read bounded JPEG SOF dimensions; FFmpeg is the actual image encoder."""
    if not 4 <= len(data) <= MAX_BYTES or not data.startswith(b'\xff\xd8') or not data.endswith(b'\xff\xd9'):
        raise CameraError('invalid_or_oversized_jpeg')
    offset = 2
    while offset + 4 <= len(data):
        if data[offset] != 0xff:
            break
        while offset < len(data) and data[offset] == 0xff:
            offset += 1
        if offset >= len(data):
            break
        marker = data[offset]
        offset += 1
        if marker in (0xd8, 0x01) or 0xd0 <= marker <= 0xd7:
            continue
        if marker in (0xd9, 0xda):
            break
        length = int.from_bytes(data[offset:offset+2], 'big')
        if length < 2 or offset + length > len(data):
            break
        if marker in (0xc0, 0xc1, 0xc2) and length >= 8:
            height = int.from_bytes(data[offset+3:offset+5], 'big')
            width = int.from_bytes(data[offset+5:offset+7], 'big')
            if 0 < width <= 960 and 0 < height <= 960:
                return width, height
            raise CameraError('invalid_jpeg_dimensions')
        offset += length
    raise CameraError('jpeg_dimensions_unavailable')


class CameraSource:
    def __init__(self, directory, *, runner=subprocess.run, reader=None):
        self.directory = Path(directory)
        self.runner, self.reader = runner, reader or self._read_streams
        self.lock = threading.Lock()

    @staticmethod
    def _read_streams():
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        with opener.open(API, timeout=2) as response:
            data = response.read(1024*1024 + 1)
        if len(data) > 1024*1024:
            raise CameraError('stream_metadata_oversized')
        return json.loads(data)

    def status(self):
        try:
            streams = self.reader()
            online, configured = True, isinstance(streams, dict) and STREAM in streams
        except Exception:
            online, configured = False, False
        return {'backend_online': online, 'stream_configured': configured,
                'ffmpeg_available': bool(shutil.which('ffmpeg')), 'stream': STREAM,
                'camera_model': 'chuangmi.camera.039c01', 'room': '客厅',
                'mode': 'explicit_request_only', 'saved_frame_fallback': False}

    def move(self, direction, timeout_ms=None):
        if direction not in DIRECTIONS:
            raise CameraError('invalid_camera_direction')
        if timeout_ms is not None and (type(timeout_ms) not in (int, float)
                                       or not math.isfinite(timeout_ms) or timeout_ms < 3000):
            raise CameraError('invalid_move_deadline')
        if not self.lock.acquire(blocking=False):
            raise CameraError('camera_busy_no_retry')
        try:
            query = urllib.parse.urlencode({'src': STREAM, 'direction': direction, 'duration': PULSE_MS})
            request = urllib.request.Request(PTZ_API + '?' + query, data=b'', method='POST')
            opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
            budget = min(28, timeout_ms / 1000 - 1.5) if timeout_ms is not None else 28
            try:
                with opener.open(request, timeout=budget) as response:
                    receipt = json.loads(response.read(2048))
            except urllib.error.HTTPError as exc:
                if exc.code == 404:
                    raise CameraError('ptz_backend_unavailable') from None
                raise CameraError('move_outcome_unknown_no_retry') from None
            except (OSError, ValueError):
                raise CameraError('move_outcome_unknown_no_retry') from None
            if receipt != {'src': STREAM, 'direction': direction, 'duration': PULSE_MS}:
                raise CameraError('move_outcome_unknown_no_retry')
            time.sleep(1)
            return {'direction': direction, 'duration_ms': PULSE_MS,
                    'result': 'command_sent', 'view_change_verified': False}
        finally:
            self.lock.release()

    def capture(self, timeout_ms=None):
        if not self.lock.acquire(blocking=False):
            raise CameraError('camera_busy_no_retry')
        try:
            started = time.monotonic()
            if timeout_ms is not None and (isinstance(timeout_ms, bool) or not isinstance(timeout_ms, (int, float)) or not math.isfinite(timeout_ms)):
                raise CameraError('invalid_capture_deadline')
            budget = min(30, timeout_ms / 1000 - 0.5) if timeout_ms else 30
            if budget < 3:
                raise CameraError('capture_deadline_too_short')
            ready = self.status()
            if not ready['backend_online'] or not ready['stream_configured']:
                raise CameraError('camera_not_configured_open_IMPO_camera_stream_app')
            if not ready['ffmpeg_available']:
                raise CameraError('snapshot_encoder_unavailable')
            capture_started = datetime.now(timezone.utc).isoformat()
            args = ['ffmpeg', '-nostdin', '-hide_banner', '-loglevel', 'error',
                    '-timeout', '15000000', '-rtsp_transport', 'tcp', '-i', RTSP,
                    '-frames:v', '1', '-an', '-vf',
                    'scale=960:960:force_original_aspect_ratio=decrease:force_divisible_by=2',
                    '-c:v', 'mjpeg', '-q:v', '5', '-fs', str(MAX_BYTES),
                    '-f', 'image2pipe', 'pipe:1']
            try:
                result = self.runner(args, stdin=subprocess.DEVNULL, capture_output=True,
                                     timeout=max(0.1, budget - (time.monotonic() - started)))
            except subprocess.TimeoutExpired:
                raise CameraError('camera_capture_timeout_no_retry') from None
            if result.returncode:
                raise CameraError('camera_stream_or_decode_failed_no_retry')
            data = result.stdout
            width, height = jpeg_dimensions(data)
            received = datetime.now(timezone.utc).isoformat()
            meta = {'photo_id': uuid.uuid4().hex, 'source': 'ha_xiaomi_living_room',
                    'camera_model': 'chuangmi.camera.039c01', 'room': '客厅',
                    'width': width, 'height': height, 'sha256': hashlib.sha256(data).hexdigest(),
                    'capture_started_at': capture_started, 'captured_at': received,
                    'frame_received_at': received, 'reused': False,
                    'time_basis': 'gateway frame receipt time; camera shutter time is unavailable'}
            # Keep metadata only; the returned JPEG is carried in the command result.
            target = self.directory/'last-photo-meta.json'
            temporary = target.with_suffix('.tmp')
            fd = os.open(temporary, os.O_CREAT | os.O_TRUNC | os.O_WRONLY, 0o600)
            with os.fdopen(fd, 'w') as stream:
                json.dump(meta, stream, ensure_ascii=False)
            temporary.replace(target)
            return dict(meta, format='jpeg-base64', data_base64=base64.b64encode(data).decode('ascii'))
        finally:
            self.lock.release()
