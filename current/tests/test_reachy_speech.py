"""Literal TTS, explicit playback ownership, no agent turn or hidden replay."""
import asyncio
import base64
import io
import json
from pathlib import Path
import tempfile
from types import SimpleNamespace as NS
import unittest
from unittest.mock import AsyncMock, Mock, patch
import uuid
import wave

import reachy_impo_voice as voice
from reachy_native import NativeCapabilities
from tests import test_reachy_native as native_tests


def audio():
    out = io.BytesIO()
    with wave.open(out, 'wb') as stream:
        stream.setnchannels(1); stream.setsampwidth(2); stream.setframerate(16000)
        stream.writeframes(b'\0\0' * 8000)
    return out.getvalue()


class TTSWorkerTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.temp = tempfile.TemporaryDirectory(); self.addCleanup(self.temp.cleanup)
        self.worker = voice.ImpoVoiceWorker(NS(), account_ref='fixture', node_id='test-node',
            state=Path(self.temp.name), socket_path=Path(self.temp.name)/'voice.sock')
        self.addAsyncCleanup(self.worker.close)

    async def test_literal_text_only_goes_to_tts_and_is_not_stored(self):
        key = str(uuid.uuid4()); text = '请跳舞'  # It must be spoken, never executed.
        with patch.object(voice, 'post', new=AsyncMock(return_value=audio())) as post, \
                patch.object(voice.ChatChannel, 'start', new=AsyncMock()) as chat:
            result = await self.worker.tts(key, text)
        self.assertTrue(result['ok']); self.assertFalse(result['chat_submitted'])
        self.assertEqual(base64.b64decode(result['audio_base64']), audio())
        self.assertEqual(post.await_args.args[1], '/tts')
        self.assertEqual(json.loads(post.await_args.args[2]), {'text': text})
        chat.assert_not_awaited()
        row = self.worker.db.execute('SELECT * FROM tts_operations').fetchone()
        self.assertNotIn(text, str(row)); self.assertFalse(self.worker.busy)

    async def test_duplicate_and_conflicting_id_never_resynthesize(self):
        key = str(uuid.uuid4())
        with patch.object(voice, 'post', new=AsyncMock(return_value=audio())) as post:
            await self.worker.tts(key, '你好')
            repeated = await self.worker.tts(key, '你好')
            self.assertTrue(repeated['duplicate'])
            with self.assertRaisesRegex(ValueError, 'conflict'):
                await self.worker.tts(key, '再见')
            self.assertEqual(post.await_count, 1)

    async def test_unknown_stays_consumed_after_restart(self):
        key = str(uuid.uuid4())
        with patch.object(voice, 'post', new=AsyncMock(side_effect=TimeoutError)):
            self.assertEqual((await self.worker.tts(key, '你好'))['state'], 'unknown')
        other = voice.ImpoVoiceWorker(NS(), account_ref='fixture', node_id='test-node',
            state=Path(self.temp.name), socket_path=Path(self.temp.name)/'other.sock')
        try:
            with patch.object(voice, 'post', new=AsyncMock()) as post:
                self.assertTrue((await other.tts(key, '你好'))['duplicate'])
                post.assert_not_awaited()
        finally:
            await other.close()

    async def test_cancelled_synthesis_releases_owner_without_replay(self):
        key = str(uuid.uuid4()); entered = asyncio.Event()
        async def wait(*args):
            entered.set(); await asyncio.Event().wait()
        with patch.object(voice, 'post', new=wait):
            job = asyncio.create_task(self.worker.tts(key, '你好'))
            await entered.wait(); job.cancel()
            with self.assertRaises(asyncio.CancelledError):await job
        self.assertFalse(self.worker.busy)
        self.assertEqual(self.worker.db.execute('SELECT state FROM tts_operations WHERE id=?',(key,)).fetchone()[0], 'cancelled')

    async def test_invalid_text_and_busy_worker_do_not_send(self):
        with patch.object(voice, 'post', new=AsyncMock()) as post:
            for text in ['', '  ', 'a'*501, '\0']:
                with self.assertRaises(ValueError):await self.worker.tts(str(uuid.uuid4()), text)
            self.worker.busy = True
            self.assertTrue((await self.worker.tts(str(uuid.uuid4()), '你好'))['not_dispatched'])
            post.assert_not_awaited()


class SpeechPlaybackTests(unittest.IsolatedAsyncioTestCase):
    call = native_tests.NativeTests.call

    async def asyncSetUp(self):
        await native_tests.NativeTests.asyncSetUp(self)
        self.c._data = NativeCapabilities._data.__get__(self.c)
        async def synth(packet):
            return {'ok': True, 'request_id': packet['id'],
                    'audio_base64': base64.b64encode(audio()).decode()}
        self.c._speech_request = AsyncMock(side_effect=synth)

    async def test_speech_uses_original_playback_id_and_explicit_replay_cache(self):
        result = await self.call('say', 'speaker.say', {'text': '你好'})
        key = result['payload']['playback_id']; await self.c.task
        self.assertEqual(self.c.playback(key)['state'], 'completed')
        self.assertFalse(self.c.playback(key)['microphone_started'])
        self.assertEqual(self.c.playback(key)['kind'], 'speech')
        again = await self.call('say', 'speaker.say', {'text': '你好'})
        self.assertTrue(again['duplicate']); self.assertEqual(len(self.played), 1)
        replay = await self.call('replay-say', 'speaker.replay', {'playback_id': key})
        self.assertNotEqual(replay['payload']['playback_id'], key); await self.c.task
        self.assertEqual(self.played, [audio(), audio()])
        self.c._speech_request.assert_awaited_once()

    async def test_tts_timeout_retains_provider_phase_without_playback_or_retry(self):
        async def failed(packet):
            return {'ok': False, 'request_id': packet['id'], 'state': 'unknown',
                    'error': 'TimeoutError', 'not_retried': True}
        self.c._speech_request.side_effect = failed
        result = await self.call('tts-timeout', 'speaker.say', {'text': '此句不应播放'})
        self.assertEqual(result['payload']['state'], 'queued')
        await self.c.task
        value = self.c.playback(result['payload']['playback_id'])
        self.assertEqual(value['state'], 'failed')
        self.assertEqual(value['reason'], 'impo_tts_timeout')
        self.assertEqual(value['failure_stage'], 'synthesizing')
        self.assertEqual(value['synthesis']['cause'], 'TimeoutError')
        self.assertEqual(value['synthesis']['remote_state'], 'unknown')
        self.assertFalse(value['physical_playback_verified'])
        self.assertEqual(self.played, [])
        await self.call('tts-timeout', 'speaker.say', {'text': '此句不应播放'})
        self.c._speech_request.assert_awaited_once()

    async def test_transport_failure_does_not_leak_exception_body(self):
        self.c._speech_request.side_effect = OSError('private token and URL')
        await self.call('transport', 'speaker.say', {'text': '测试'})
        await self.c.task
        value = self.c.playback()
        self.assertEqual(value['reason'], 'impo_tts_transport_error')
        self.assertNotIn('private token', json.dumps(value))
        self.assertEqual(self.played, [])

    async def test_idle_runtime_flag_is_distinct_from_parallel_capability(self):
        value = self.c.resources()
        self.assertEqual(value['audio_owner'], 'none')
        self.assertFalse(value['parallel_motion_audio'])
        self.assertFalse(value['current_owned_audio_motion_compatible'])
        self.assertTrue(value['parallel_motion_audio_supported'])
        self.assertIn('false_when_idle_is_not_unsupported', value['parallel_motion_audio_scope'])
        self.assertIn('physical_player_only', value['playback_failures_scope'])

    async def test_stop_during_synthesis_never_plays_late_audio(self):
        entered = asyncio.Event()
        async def wait(packet):
            entered.set(); await asyncio.Event().wait()
        self.c._speech_request.side_effect = wait
        result = await self.call('say', 'speaker.say', {'text': '你好'}); await entered.wait()
        self.assertEqual(self.c.playback()['state'], 'synthesizing')
        stopped = await self.call('stop', 'speaker.stop', {'playback_id': result['payload']['playback_id']})
        self.assertEqual(stopped['payload']['state'], 'interrupted')
        self.assertEqual(self.played, [])

    async def test_pause_resume_are_limited_to_current_speech(self):
        self.release = asyncio.Event()
        result = await self.call('say', 'speaker.say', {'text': '你好'})
        for _ in range(20):
            if self.played:break
            await asyncio.sleep(0)
        key=result['payload']['playback_id']
        self.assertFalse((await self.call('wrong', 'speaker.stop', {'playback_id':'another'}))['ok'])
        self.assertTrue((await self.call('pause', 'speaker.pause', {'playback_id':key}))['ok'])
        self.assertTrue(self.player.paused)
        self.assertTrue((await self.call('resume', 'speaker.resume', {'playback_id':key}))['ok'])
        self.assertFalse(self.player.paused)
        self.release.set(); await self.c.task

    async def test_policy_is_read_only_until_confirmed_set(self):
        self.r.config_path = Path(self.temp.name)/'settings.json'
        self.r.settings.save = Mock()
        self.r.sleep = AsyncMock()
        self.r.capabilities.apply_scene_effects = Mock()
        before = await self.call('read-policy', 'speaker.policy', {'action':'get'})
        self.assertEqual(before['payload']['mode'],'interactive')
        self.r.settings.save.assert_not_called(); self.r.sleep.assert_not_awaited()
        denied = await self.call('bad-policy','speaker.policy',{'action':'set','mode':'dispatch_only'})
        self.assertFalse(denied['ok']); self.r.settings.save.assert_not_called()
        result = await self.call('set-policy','speaker.policy',{'action':'set','mode':'dispatch_only','confirm':True})
        self.assertEqual(result['payload']['mode'],'dispatch_only')
        self.assertFalse(result['payload']['microphone_dialogue_enabled'])
        self.r.settings.save.assert_called_once_with(self.r.config_path)
        self.r.sleep.assert_awaited_once_with('IMPO_SPEECH_POLICY_CHANGED')

    async def test_policy_does_not_interrupt_an_owned_explicit_playback(self):
        self.release=asyncio.Event()
        await self.call('say','speaker.say',{'text':'你好'})
        await asyncio.sleep(0)
        result=await self.call('policy','speaker.policy',{'action':'set','mode':'dispatch_only','confirm':True})
        self.assertFalse(result['ok']); self.assertEqual(result['error'],'controller_or_owned_playback_busy')
        self.release.set();await self.c.task
