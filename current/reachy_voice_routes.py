"""Two wake words, one hardware owner; IMPO uses finite voice-note turns."""
import asyncio
import base64
from collections import deque
import io
import json
import time
import uuid
import wave

SOCKET = '/home/pollen/.local/share/impo-reachy/gadget/.bridge/voice.sock'
WORDS = {'悟空悟空': 'lifelike', '瑞奇': 'impo'}


async def ipc(packet, *, path=SOCKET, timeout=100):
    reader, writer = await asyncio.wait_for(asyncio.open_unix_connection(path, limit=12 * 1024 * 1024), 3)
    try:
        writer.write(json.dumps(packet).encode() + b'\n')
        await writer.drain()
        raw = await asyncio.wait_for(reader.readline(), timeout)
        if not raw or len(raw) > 12 * 1024 * 1024:
            raise ValueError('impo_voice_invalid_response_size')
        value = json.loads(raw)
        if not isinstance(value, dict) or type(value.get('ok')) is not bool:
            raise ValueError('impo_voice_invalid_response')
        return value
    finally:
        writer.close()
        try:
            await writer.wait_closed()
        except OSError:
            pass


class VoiceRoutes:
    def __init__(self, runtime, *, clock=time.monotonic, request=ipc):
        self.r, self.clock, self.request = runtime, clock, request
        self.route = None
        self.phase = 'standby'
        self.epoch = 0
        self.job = None
        self.busy = False
        self.stream = None
        self.last = None
        self.error = ''
        self.wake_word = None
        self.tail_until = 0
        self.dropping = False
        self.drop_last_speech = 0
        self._clear_audio()

    def _clear_audio(self):
        self.preroll = deque(maxlen=16)  # 320 ms at the native 20 ms capture cadence.
        self.parts = []
        self.size = 0
        self.speech_bytes = 0
        self.last_speech = None

    def status(self):
        return {'enabled': True, 'active_route': self.route or 'standby',
                'wake_words': WORDS, 'last_wake_word': self.wake_word,
                'phase': self.phase, 'busy': self.busy, 'last_error': self.error,
                'last_turn': self.last, 'input_mode': 'one_utterance_then_reply',
                'silence_endpoint_ms': 1200, 'max_utterance_seconds': 20,
                'mid_conversation_route_switch': False,
                'remote_tool_cancellation_guaranteed': False}

    async def wake(self, keyword=None, source='keyword'):
        r = self.r
        target = WORDS.get(keyword) if keyword else 'lifelike'
        if target is None or r.editor.active or r.enrollment is not None:
            return
        if r.idle.active and target != self.route:
            self.error = 'end_current_conversation_before_selecting_other_route'
            r.event('VOICE_ROUTE_SWITCH_DEFERRED')
            return
        if target == 'lifelike':
            self.route, self.phase, self.wake_word = 'lifelike', 'listening', keyword or '悟空悟空'
            self.error = ''
            return await r._wake_lifelike(source)
        if r.idle.active:
            r.idle.last_activity = self.clock()
            r.event('WAKE_REACQUIRED_IMPO')
            return
        try:
            ready = await self.request({'method': 'status'}, timeout=3)
            if not ready.get('ok') or not ready.get('ready') or ready.get('busy'):
                raise ValueError('impo_voice_not_ready')
        except (OSError, ValueError, asyncio.TimeoutError):
            self.error = 'impo_voice_unavailable_no_fallback'
            r.event('IMPO_VOICE_UNAVAILABLE')
            await r.tone('route-unavailable-' + uuid.uuid4().hex)
            return
        if r.local_game.active:
            await r.local_game.stop()
        self.route, self.phase, self.wake_word, self.error = 'impo', 'listening', '瑞奇', ''
        self.epoch += 1
        self._clear_audio()
        r.interaction_revision += 1
        r.quiet_gate = False
        r.feedback.clear()
        r.idle.wake()
        r.wake_count += 1
        # This is the critical isolation boundary: no LifeLike capture is active.
        r.gateway.set_active(False)
        if r.capabilities:
            r.capabilities.set_awake(True)
        r.event('WAKE_DETECTED_IMPO')
        clip = r.wake_replies.choose()
        if clip:
            _, rate, pcm = clip
            r.play_local_pcm('wake-impo-' + uuid.uuid4().hex, pcm, rate, cached=True)

    def observe(self, pcm, speech):
        if self.route != 'impo' or not self.r.idle.active:
            return
        now = self.clock()
        if self.dropping:
            if speech:
                self.drop_last_speech = now
            elif now - self.drop_last_speech >= 1.2:
                self.dropping = False
                self._clear_audio()
            return
        if any(not s.terminal for s in self.r.player.streams.values()):
            self.tail_until = now + .25
            self._clear_audio()
            return
        if self.busy or now < self.tail_until:
            self._clear_audio()
            return
        if not isinstance(pcm, bytes) or not pcm or len(pcm) % 2:
            raise ValueError('invalid_native_voice_pcm')
        if speech:
            if not self.parts:
                self.parts.extend(self.preroll)
                self.size = sum(map(len, self.parts))
            self.parts.append(pcm)
            self.size += len(pcm)
            self.speech_bytes += len(pcm)
            self.last_speech = now
        elif self.parts:
            self.parts.append(pcm)
            self.size += len(pcm)
        else:
            self.preroll.append(pcm)
        if self.size > 640000:
            self._clear_audio()
            self.dropping, self.drop_last_speech = True, now
            self.error = 'utterance_exceeded_20_seconds_not_submitted'
            self.r.event('IMPO_VOICE_INPUT_LIMIT')
            return
        if self.parts and self.last_speech is not None and now - self.last_speech >= 1.2:
            if self.speech_bytes >= 6400 and self.size >= 12800:
                audio = b''.join(self.parts)
                self.busy, self.phase = True, 'thinking'
                self.job = self.r.spawn(self._reply(audio, self.epoch))
            self._clear_audio()

    async def _play(self, audio, key):
        from .audio import Stream
        self.stream = Stream('voice-impo-' + key, '', 0, 0, '', 16000, 1, local=True)
        await self.r.media.play_data(audio, self.stream)
        if self.stream.terminal != 'completed':
            raise RuntimeError('impo_voice_output_not_completed')

    async def _reply(self, pcm, epoch):
        key = str(uuid.uuid4())
        self.error = ''
        self.last = {'request_id': key, 'state': 'submitting', 'input_bytes': len(pcm)}
        try:
            out = io.BytesIO()
            with wave.open(out, 'wb') as wav:
                wav.setnchannels(1); wav.setsampwidth(2); wav.setframerate(16000); wav.writeframes(pcm)
            value = await self.request({'method': 'reply', 'id': key,
                                       'audio_base64': base64.b64encode(out.getvalue()).decode()})
            if epoch != self.epoch or self.route != 'impo' or not self.r.idle.active:
                return
            if not value.get('ok'):
                self.last.update(failed_stage=value.get('failed_stage'), error_details=value.get('details', {}))
                raise RuntimeError('impo_voice_' + str(value.get('error', 'failed'))[:100])
            if value.get('request_id') != key or not isinstance(value.get('audio_base64'), str):
                raise ValueError('impo_voice_reply_id_or_audio_invalid')
            audio = base64.b64decode(value['audio_base64'], validate=True)
            if not 0 < len(audio) <= 8 * 1024 * 1024:
                raise ValueError('impo_voice_audio_limit')
            self.phase = 'speaking'
            self.last.update(state='speaking', reply_chars=len(value.get('text', '')),
                             reply_message_id=(value.get('metadata') or {}).get('reply_message_id'))
            self.r.event('IMPO_VOICE_REPLY_STARTED')
            await self._play(audio, key)
            self.error = ''
            self.last.update(state='completed', physical_playback_verified=True)
            self.r.event('IMPO_VOICE_REPLY_COMPLETED')
        except asyncio.CancelledError:
            self.last.update(state='cancelled', physical_playback_verified=False)
            raise
        except Exception as error:
            self.error = type(error).__name__ + ': ' + str(error)[:140]
            self.last.update(state='failed_or_unknown', physical_playback_verified=False)
            self.r.event('IMPO_VOICE_TURN_FAILED_NO_RETRY')
            if epoch == self.epoch and self.r.idle.active:
                await self.r.tone('voice-error-' + key)
        finally:
            self.stream = None
            if epoch == self.epoch:
                self.busy, self.phase = False, 'listening'
                self.tail_until = self.clock() + .25
                self.r.idle.last_activity = self.clock()
                self._clear_audio()

    async def sleep(self):
        self.epoch += 1
        if self.job and not self.job.done():
            self.job.cancel()
            await asyncio.gather(self.job, return_exceptions=True)
        self.job = None
        self.busy = False
        self.route, self.phase = None, 'standby'
        self.dropping = False
        self._clear_audio()
        if self.r.player:
            await self.r.player.cancel(lambda s: s.stream_id.startswith('voice-impo-'), 'IMPO_VOICE_ENDED')
