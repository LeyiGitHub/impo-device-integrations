"""Loopback IMPO adapter inside the native app's sole audio/motion owner."""
import asyncio
import base64
from dataclasses import asdict
import hashlib
import json
import re
from pathlib import Path
import sqlite3
import time
import uuid

try:
    from .reachy_contract import validate
    from .reachy_media import Preparations, DownloadFailure, download
except ImportError:  # Importable with a simulated runtime in host tests.
    from reachy_contract import validate
    from reachy_media import Preparations, DownloadFailure, download


TERMINAL = {'completed', 'interrupted', 'failed', 'unknown'}


class SpeechSynthesisFailure(ValueError):
    def __init__(self, reason, details):
        super().__init__(reason)
        self.reason, self.details = reason, details


class NativeCapabilities:
    def __init__(self, runtime):
        self.r = runtime
        self.lock = asyncio.Lock()
        self.job = None
        self.task = None
        self.stream = None
        self.paused_by_us = False
        root = Path(runtime.settings.state_dir).expanduser()
        root.mkdir(parents=True, exist_ok=True, mode=0o700)
        self.db = sqlite3.connect(root / 'impo-native-operations.sqlite3')
        self.db.execute('CREATE TABLE IF NOT EXISTS operations (id TEXT PRIMARY KEY, fingerprint TEXT, result TEXT)')
        self.db.execute('CREATE TABLE IF NOT EXISTS playbacks (id TEXT PRIMARY KEY, result TEXT)')
        # A previous process's unfinished output cannot be resumed or repeated.
        for key, raw in self.db.execute('SELECT id,result FROM playbacks').fetchall():
            old = json.loads(raw)
            if old['state'] not in TERMINAL:
                old.update(state='unknown', reason='native_process_restarted')
                self.db.execute('UPDATE playbacks SET result=? WHERE id=?', (json.dumps(old), key))
        self.db.commit()
        self.preparations = Preparations(root, self.db)

    def _busy(self, *, audio_only=False):
        r = self.r
        caps = r.capabilities.status if r.capabilities else {}
        return bool(r.idle.active or r.editor.active or r.local_game.active or
                    getattr(r, 'enrollment', None) is not None or
                    (not audio_only and (caps.get('motion_busy') or
                     (caps.get('dance') or {}).get('state') in {'starting', 'running'})) or
                    any(not s.terminal and s is not self.stream for s in r.player.streams.values()) or
                    (r.media.task and not r.media.task.done()))

    def resources(self):
        """Current ownership, independent of any historical playback receipt."""
        active = bool(self.task and not self.task.done())
        return {'audio_owner': 'impo' if active else 'none',
                'parallel_motion_audio_supported': True,
                'current_owned_audio_motion_compatible': active and not self._busy(audio_only=True),
                'parallel_motion_audio': active and not self._busy(audio_only=True),
                'parallel_motion_audio_scope': 'current_owned_audio_compatibility; false_when_idle_is_not_unsupported',
                'playback_failures_scope': 'physical_player_only_excludes_synthesis_and_download',
                'policy': 'one_motion_writer_and_one_owned_audio_stream',
                'foreign_audio_or_conversation_blocks': True}

    def _save_job(self):
        self.job['updated_unix_ms'] = round(time.time() * 1000)
        self.db.execute('INSERT OR REPLACE INTO playbacks VALUES (?,?)',
                        (self.job['playback_id'], json.dumps(self.job)))
        self.db.commit()

    def playback(self, key=None):
        if key is None and self.job:
            return dict(self.job)
        if key:
            row = self.db.execute('SELECT result FROM playbacks WHERE id=?', (key,)).fetchone()
            if not row:
                raise ValueError('playback_not_found')
            return json.loads(row[0])
        return {'state': 'idle', 'playback_id': None, 'physical_playback_verified': False}

    def catalogue(self):
        return {'files': sorted(p.name for p in self.r.media.root.iterdir()
                               if p.is_file() and not p.is_symlink() and
                               p.suffix.lower() in {'.wav', '.mp3', '.flac', '.ogg'})[:100],
                'effects': ['count', 'dance1', 'confused1', 'impatient1'],
                'formats': ['wav', 'mp3', 'flac', 'ogg'], 'max_items': 20,
                'max_item_bytes': 32 * 1024 * 1024, 'max_item_seconds': 1800,
                'text_to_speech': True, 'tts_provider': 'impo', 'max_speech_characters': 500,
                'parallel_motion_audio': True, 'silent_url_preparation': True,
                'download_total_seconds': 90, 'download_connect_seconds': 8, 'download_read_idle_seconds': 15,
                'microphone_started': False}

    async def _speech_request(self, packet):
        try:
            from .reachy_voice_routes import ipc
        except ImportError:
            from reachy_voice_routes import ipc
        return await ipc(packet)

    async def _data(self, item):
        if 'tts' in item:
            if '_speech_audio' in item:
                return item['_speech_audio']
            started = time.monotonic()
            details = {'provider': 'impo', 'request_id': item['request_id'], 'not_retried': True}
            try:
                result = await self._speech_request({'method': 'tts', 'id': item['request_id'], 'text': item['tts']})
            except (OSError, TimeoutError) as error:
                details.update(cause=type(error).__name__, remote_state='unknown',
                               elapsed_ms=round((time.monotonic() - started) * 1000))
                raise SpeechSynthesisFailure('impo_tts_timeout' if isinstance(error, TimeoutError)
                                             else 'impo_tts_transport_error', details) from None
            details['elapsed_ms'] = round((time.monotonic() - started) * 1000)
            if not isinstance(result, dict):
                raise SpeechSynthesisFailure('impo_tts_invalid_response', details)
            if not result.get('ok') or result.get('request_id') != item['request_id']:
                cause = result.get('error', 'invalid_or_mismatched_tts_response')
                # Never copy arbitrary server errors, text or URLs into receipts.
                details.update(cause=cause if isinstance(cause, str) and re.fullmatch(r'[A-Za-z0-9_.:-]{1,100}', cause)
                               else 'tts_request_failed', remote_state='unknown')
                raise SpeechSynthesisFailure('impo_tts_timeout' if cause == 'TimeoutError' else 'impo_tts_failed', details)
            self.job['synthesis'] = {**details, 'remote_state': 'synthesized'}
            data = base64.b64decode(result.get('audio_base64', ''), validate=True)
            if not 0 < len(data) <= 8 * 1024 * 1024:
                raise ValueError('tts_audio_size_limit')
            import io
            import soundfile as sf
            info = sf.info(io.BytesIO(data))
            if info.duration > 180 or info.channels not in (1, 2):
                raise ValueError('tts_audio_duration_or_channels_limit')
            # Retain only this explicitly requested clip in RAM for a later
            # explicit replay; never synthesize a consumed request ID again.
            item['_speech_audio'] = data
            return data
        if 'effect' in item:
            from .local_red_light import sdk_cue_pcm
            import io
            import wave
            pcm = await asyncio.to_thread(sdk_cue_pcm, item['effect'])
            out = io.BytesIO()
            with wave.open(out, 'wb') as wav:
                wav.setnchannels(1); wav.setsampwidth(2); wav.setframerate(16000); wav.writeframes(pcm)
            return out.getvalue()
        if 'preparation_id' in item:
            self.job['source'] = 'prepared_cache'
            return await self.preparations.data(item['preparation_id'], item['url'])
        if 'url' in item:
            last = 0.
            def progress(value):
                nonlocal last
                self.job['download'] = value
                if time.monotonic() - last >= .5:
                    self._save_job(); last = time.monotonic()
            self.job['source'] = 'url_download'
            return await download(item['url'], progress)
        return await self.r.media._data(item)

    def _new_stream(self):
        from .audio import Stream
        return Stream('impo-' + uuid.uuid4().hex, '', 0, 0, '', 16000, 1, local=True)

    async def _play_data(self, data, stream):
        # Same native Player/Stream and physical receipts. Respect long pauses
        # without the stock media feeder's five-second full-queue timeout.
        import io
        import numpy as np
        import soundfile as sf
        with sf.SoundFile(io.BytesIO(data)) as source:
            if source.channels not in (1, 2) or not 8000 <= source.samplerate <= 96000 or len(source) / source.samplerate > 1800:
                raise ValueError('unsupported_audio_format_or_duration')
            stream.rate, stream.channels = source.samplerate, source.channels
            self.r.player.new_stream(stream)
            async def feed(part):
                while not stream.terminal:
                    while self.paused_by_us and not stream.terminal:
                        await asyncio.sleep(.05)
                    try:
                        await self.r.player.feed(stream, part)
                        return
                    except asyncio.TimeoutError:
                        if not self.paused_by_us:
                            raise
            try:
                while not stream.terminal:
                    part = await asyncio.to_thread(source.read, min(4096, source.samplerate // 10), dtype='int16', always_2d=True)
                    if not len(part):
                        break
                    await feed(np.asarray(part, dtype='<i2').tobytes())
                await feed(None)
                await stream.done.wait()
            except BaseException:
                await self.r.player.cancel(lambda s: s is stream, 'IMPO_OUTPUT_CANCELLED')
                raise

    async def _run(self, items, start, revision):
        try:
            for index in range(start, len(items)):
                self.job.update(index=index, state='synthesizing' if 'tts' in items[index] and '_speech_audio' not in items[index] else 'downloading')
                self.job['stage_started_unix_ms'] = round(time.time() * 1000)
                self._save_job()
                data = await self._data(items[index])
                # Downloading can overlap a new human conversation. Give it priority.
                if self._busy(audio_only=True) or self.r.interaction_revision != revision:
                    self.job.update(state='interrupted', reason='native_owner_changed')
                    return
                self.stream = self._new_stream()
                self.job.update(state='playing')
                self.job['output_submitted_unix_ms'] = round(time.time() * 1000)
                self._save_job()
                play = asyncio.create_task(self._play_data(data, self.stream))
                try:
                    while not play.done():
                        if self._busy(audio_only=True) or self.r.interaction_revision != revision:
                            play.cancel()
                            await asyncio.gather(play, return_exceptions=True)
                            self.job.update(state='interrupted', reason='native_owner_changed')
                            return
                        await asyncio.wait({play}, timeout=.1)
                    await play
                finally:
                    if not play.done():
                        play.cancel()
                        await asyncio.gather(play, return_exceptions=True)
                terminal = self.stream.terminal
                self.job.setdefault('items_completed', 0)
                if terminal != 'completed':
                    self.job.update(state='interrupted' if terminal in {'interrupted', 'cancelled'} else 'failed',
                                    reason='native_stream_' + (terminal or 'unknown'))
                    return
                self.job['items_completed'] += 1
                self.stream = None
            self.job.update(state='completed', physical_playback_verified=True)
        except asyncio.CancelledError:
            if self.job['state'] not in TERMINAL:
                self.job.update(state='interrupted', reason='explicit_stop_or_shutdown')
            raise
        except DownloadFailure as error:
            self.job.update(state='failed', reason=error.code, download=error.details,
                            failure_stage='download', not_retried=True)
        except SpeechSynthesisFailure as error:
            self.job.update(state='failed', reason=error.reason, synthesis=error.details,
                            failure_stage='synthesizing', not_retried=True)
        except Exception as error:
            # Do not return signed URLs, response bodies or local paths in errors.
            self.job.update(state='failed', reason=type(error).__name__,
                            failure_stage=self.job['state'], not_retried=True)
        finally:
            if self.paused_by_us:
                self.r.player.set_paused(False)
                self.paused_by_us = False
            self.stream = None
            if self.job['state'] in TERMINAL:
                self.job['ended_unix_ms'] = round(time.time() * 1000)
            self._save_job()

    async def start(self, items, index=0):
        if self._busy(audio_only=True) or self.task and not self.task.done():
            raise ValueError('native_audio_or_controller_busy')
        self.items = items
        self.job = {'playback_id': uuid.uuid4().hex, 'state': 'queued', 'index': index,
                    'kind': 'speech' if any('tts' in item for item in items) else 'audio',
                    'count': len(items), 'items_completed': 0,
                    'physical_playback_verified': False, 'microphone_started': False,
                    'created_unix_ms': round(time.time() * 1000)}
        self._save_job()
        self.task = asyncio.create_task(self._run(items, index, self.r.interaction_revision))
        return self.playback()

    async def control(self, action, key):
        if not self.job or key != self.job['playback_id']:
            raise ValueError('playback_id_is_not_current_owned_output')
        if self.job['state'] in TERMINAL:
            if action == 'stop':
                return self.playback()
            if self.job['state'] != 'completed' or action not in {'replay', 'next', 'previous'}:
                raise ValueError('playback_already_terminal')
        if action in {'pause', 'resume'}:
            if not self.stream or self.stream.terminal or self._busy(audio_only=True):
                raise ValueError('owned_stream_not_ready_or_native_busy')
            self.r.player.set_paused(action == 'pause')
            self.paused_by_us = action == 'pause'
            self.job['state'] = 'paused' if action == 'pause' else 'playing'
            self._save_job()
            return self.playback()
        items, index = self.items, self.job['index']
        if action in {'next', 'previous'}:
            index += 1 if action == 'next' else -1
            if not 0 <= index < len(items):
                raise ValueError('playlist_boundary_no_automatic_wrap')
        await self._stop()
        if action == 'stop':
            return self.playback()
        return await self.start(items, index)

    async def _stop(self):
        paused = self.job and self.job['state'] == 'paused'
        if self.task and not self.task.done():
            self.task.cancel()
            await asyncio.gather(self.task, return_exceptions=True)
        # Cancel only the stream created by this adapter, never global TTS.
        await self.r.player.cancel(lambda s: s.stream_id.startswith('impo-'), 'IMPO_STOPPED')
        if self.job and self.job['state'] not in TERMINAL:
            self.job.update(state='interrupted', reason='explicit_stop')
            self._save_job()
        if paused:
            self.r.player.set_paused(False)

    async def sensors(self, kind):
        r = self.r
        result = {'observed_unix_ms': round(time.time() * 1000),
                  'presence_detection': False, 'identity_recognition': False}
        if kind in {'all', 'imu'}:
            try:
                value = await asyncio.to_thread(lambda: r.mini.imu)
                result['imu'] = {'available': bool(value), 'data': value,
                                 'scope': 'robot_motion_not_room_presence'}
            except Exception:
                result['imu'] = {'available': False, 'reason': 'sdk_or_sensor_data_unavailable'}
        if kind in {'all', 'sound'}:
            s = r.sound_reaction.status
            estimate = r.sound_reaction.direction.latest_estimate()
            result['sound'] = {k: s.get(k) for k in ('detector', 'direction_reader', 'current_blockers', 'phase')}
            result['sound']['direction'] = asdict(estimate) if estimate else None
            result['sound']['scope'] = 'recent_sound_angle_not_person_distance_or_occupancy'
        if kind in {'all', 'touch'}:
            result['touch'] = dict(r.touch.status)
            result['touch']['scope'] = 'imu_and_antenna_inference_not_dedicated_touch_sensor'
        if kind in {'all', 'vision'}:
            result['vision'] = dict(r.capabilities.tracking.status) if r.capabilities else {'available': False}
            result['vision']['scope'] = 'current_tracking_state_no_new_capture_no_identity'
        return result

    async def _game(self, args):
        if args['action'] == 'status':
            return self.r.local_game.status()
        if args['action'] in {'start', 'resume'} and self._busy():
            # Existing active game is valid only for resume.
            if args['action'] != 'resume' or not self.r.local_game.active or self.r.idle.active or self.r.player.playing():
                raise ValueError('native_controller_busy')
        import aiohttp
        data = {k: v for k, v in args.items() if k != 'confirm'}
        if data['action'] == 'start':
            data.setdefault('rounds', 3)
        async with aiohttp.ClientSession(timeout=aiohttp.ClientTimeout(total=10), trust_env=False) as client:
            async with client.post('http://127.0.0.1:8042/api/local-game', json=data,
                                   headers={'X-Reachy-Local': '1'}, allow_redirects=False) as response:
                if response.status != 200:
                    reason = (await response.text())[:240]
                    raise ValueError('native_game_rejected: ' + reason)
                return await response.json()

    async def _dispatch(self, command, params):
        r = self.r
        if command == 'speaker.policy':
            try:
                from . import reachy_dispatch_mode as policy
            except ImportError:
                import reachy_dispatch_mode as policy
            if params['action'] == 'set':
                caps = r.capabilities.status if r.capabilities else {}
                if (caps.get('motion_busy') or r.editor.active or r.local_game.active or
                        self.task and not self.task.done()):
                    raise ValueError('controller_or_owned_playback_busy')
                return await policy.change(r, params['mode'])
            return policy.status(r)
        if command == 'speaker.catalogue':
            return self.catalogue()
        if command == 'speaker.playback_status':
            return self.playback(params.get('playback_id'))
        if command == 'speaker.prepare_url':
            if params['action'] == 'start':
                return await self.preparations.start(params['url'])
            if params['action'] == 'cancel':
                return await self.preparations.cancel(params['preparation_id'])
            return self.preparations.status(params['preparation_id'])
        if command == 'speaker.say':
            return await self.start([{'tts': params['text'], 'request_id': str(uuid.uuid4())}])
        if command == 'speaker.play_url':
            item = {'url': params['url']}
            if 'preparation_id' in params:
                item['preparation_id'] = params['preparation_id']
            return await self.start([item])
        if command == 'speaker.play_playlist':
            return await self.start([{'url': x['url']} for x in params['items']])
        if command == 'speaker.play_local':
            if params['name'] not in self.catalogue()['files']:
                raise ValueError('local_audio_not_in_catalogue')
            return await self.start([{'file_path': params['name']}])
        if command == 'speaker.play_effect':
            return await self.start([{'effect': params['name']}])
        if command.startswith('speaker.'):
            return await self.control(command.split('.')[1], params['playback_id'])
        if command == 'reachy.sensors':
            return await self.sensors(params.get('kind', 'all'))
        if command == 'reachy.game':
            return await self._game(params)
        if command == 'reachy.behavior':
            if not r.capabilities:
                raise ValueError('native_motion_unavailable')
            if params['action'] == 'set':
                if self._busy() or r.capabilities.posture != 'awake':
                    raise ValueError('requires_idle_awake_native_controller')
                t = r.capabilities.tracking
                if 'speech_wobble' in params:
                    await r.capabilities.invoke('self.reachy.speech_wobble', {'enabled': params['speech_wobble']})
                if 'breathing' in params:
                    t.breathing_enabled = params['breathing']
                    t.reset_target()
                    if t.face_tracking or t.speech_enabled or t.breathing_enabled:
                        r.capabilities.motion.resume_background()
                    else:
                        r.capabilities.motion.suspend_background()
            return r.capabilities.status
        if command == 'reachy.interaction':
            if params['action'] == 'set':
                if self._busy() or self.task and not self.task.done():
                    raise ValueError('native_controller_busy')
                if 'idle_exit_timeout_ms' in params:
                    await r.tools.invoke('ls.built_in.set_interaction_config', {'idle_exit_timeout_ms': params['idle_exit_timeout_ms']})
                if 'mode' in params:
                    await r.tools.invoke('ls.built_in.switch_full_duplex_v2', {'mode': params['mode']})
            return {'mode': r.settings.mode, 'idle_exit_timeout_ms': r.settings.idle_exit_timeout_ms}
        if command == 'reachy.alarm':
            if params['action'] in {'DISMISS', 'SNOOZE'} and params['id'] != r.alarms.ringing:
                raise ValueError('alarm_id_is_not_current_ringing_alarm')
            return await r.alarms.command(params)
        if command == 'reachy.display':
            action = params['action']
            mapping = {'text': 'ls.built_in.set_status_text', 'image': 'ls.built_in.show_image',
                       'qrcode': 'ls.built_in.show_qrcode', 'led': 'ls.led_blink',
                       'emotion': 'ls.built_in.set_emotion', 'loading': 'ls.built_in.show_loading',
                       'brightness': 'ls.display_set_brightness', 'clear': 'ls.built_in.set_status_text'}
            if action != 'status':
                args = {k: v for k, v in params.items() if k != 'action'}
                if action == 'clear':
                    args = {'text': ''}
                if action == 'brightness':
                    args = {'intent': 'set', 'unit': '百分比', 'value': params['percent']}
                if action == 'led':
                    if params['led'] in {'on', 'off'}:
                        mapping['led'] = 'ls.led_switch'
                        args = {'value': params['led'] == 'on'}
                    else:
                        args = {'mode': params['led']}
                await r.tools.invoke(mapping[action], args)
            return {'surface': 'paired_browser', 'physical_screen': False,
                    'viewer_connected': time.monotonic() - r.last_viewer < 5,
                    'display': dict(r.display)}
        raise ValueError('unsupported_native_command')

    async def execute(self, operation, command, params):
        try:
            validate(command, params)
            if not isinstance(operation, str) or not 1 <= len(operation) <= 128:
                raise ValueError('invalid_operation_id')
        except (ValueError, TypeError) as error:
            return {'ok': False, 'error': str(error), 'not_dispatched': True}
        reads = command in {'speaker.catalogue', 'speaker.playback_status', 'reachy.sensors'} or params.get('action') in {'status', 'get', 'QUERY'}
        async with self.lock:
            fingerprint = hashlib.sha256(json.dumps([command, params], sort_keys=True).encode()).hexdigest()
            if not reads:
                row = self.db.execute('SELECT fingerprint,result FROM operations WHERE id=?', (operation,)).fetchone()
                if row:
                    if row[0] != fingerprint:
                        return {'ok': False, 'error': 'operation_id_conflict', 'not_dispatched': True}
                    result = json.loads(row[1])
                    result['duplicate'] = True
                    key = (result.get('payload') or {}).get('playback_id')
                    if key:
                        result['payload'] = self.playback(key)
                    prepared = (result.get('payload') or {}).get('preparation_id')
                    if prepared:
                        result['payload'] = self.preparations.status(prepared)
                    return result
                self.db.execute('INSERT INTO operations VALUES (?,?,?)', (operation, fingerprint,
                    json.dumps({'ok': False, 'error': 'previous_dispatch_outcome_unknown', 'not_retried': True})))
                self.db.commit()
            try:
                result = {'ok': True, 'payload': await self._dispatch(command, params)}
            except ValueError as error:
                result = {'ok': False, 'error': str(error), 'not_retried': True}
            except Exception as error:
                result = {'ok': False, 'error': type(error).__name__, 'not_retried': True}
            if not reads:
                self.db.execute('UPDATE operations SET result=? WHERE id=?', (json.dumps(result), operation))
                self.db.commit()
            return result

    def routes(self):
        from aiohttp import web

        async def invoke(request):
            if request.remote not in ('127.0.0.1', '::1') or request.headers.get('X-Reachy-Local') != '1' or request.headers.get('Origin'):
                raise web.HTTPForbidden()
            body = await request.json()
            if not isinstance(body, dict) or set(body) != {'operation_id', 'command', 'params'}:
                raise web.HTTPBadRequest()
            return web.json_response(await self.execute(body['operation_id'], body['command'], body['params']))
        return [web.post('/api/impo/capabilities', invoke)]

    async def close(self, app=None):
        await self.preparations.close()
        await self._stop()
        self.db.close()
