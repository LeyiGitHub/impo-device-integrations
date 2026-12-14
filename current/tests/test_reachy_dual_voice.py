import ast
import asyncio
import base64
import io
import json
import os
from pathlib import Path
import tempfile
from types import SimpleNamespace as NS
import unittest
from unittest.mock import AsyncMock, patch
import uuid
import wave

from reachy_voice_routes import VoiceRoutes
import reachy_impo_voice as bridge
import reachy_dispatch_mode as dispatch_mode


def wav(seconds=.5, rate=16000):
    out = io.BytesIO()
    with wave.open(out, 'wb') as w:
        w.setnchannels(1); w.setsampwidth(2); w.setframerate(rate)
        w.writeframes(b'\0\0' * int(seconds * rate))
    return out.getvalue()


class RoutesTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.now = 0
        self.jobs = []
        self.events = []
        idle = NS(active=False, last_activity=0)
        idle.wake = lambda: setattr(idle, 'active', True)
        self.r = NS(editor=NS(active=False), enrollment=None, idle=idle,
            gateway=NS(set_active=lambda active: self.cloud_active.append(active)),
            local_game=NS(active=False, stop=AsyncMock()), feedback=NS(clear=lambda: None),
            player=NS(streams={}, cancel=AsyncMock()), capabilities=NS(set_awake=lambda value: None),
            wake_replies=NS(choose=lambda: None), interaction_revision=0, quiet_gate=False,
            wake_count=0, event=self.events.append, tone=AsyncMock())
        self.cloud_active = []
        async def lifelike(source):
            idle.wake(); self.r.gateway.set_active(True)
        self.r._wake_lifelike = AsyncMock(side_effect=lifelike)
        def spawn(coro):
            task = asyncio.create_task(coro); self.jobs.append(task); return task
        self.r.spawn = spawn
        async def request(body, **kwargs):
            if body['method'] == 'status':
                return {'ok': True, 'ready': True, 'busy': False}
            return {'ok': True, 'request_id': body['id'], 'text': '收到',
                    'audio_base64': base64.b64encode(b'fake_audio').decode()}
        self.request = AsyncMock(side_effect=request)
        self.c = VoiceRoutes(self.r, clock=lambda: self.now, request=self.request)
        self.c._play = AsyncMock()
        self.addAsyncCleanup(self.c.sleep)

    def feed(self, count, speech):
        for _ in range(count):
            self.now += .02
            self.c.observe(b'\1\0' * 320, speech)

    async def test_wukong_preserves_original_lifelike_owner(self):
        await self.c.wake('悟空悟空')
        self.assertEqual(self.c.route, 'lifelike')
        self.assertEqual(self.cloud_active, [True])
        self.r._wake_lifelike.assert_awaited_once()
        self.request.assert_not_awaited()

    async def test_ruiqi_sends_one_complete_note_and_uses_native_player(self):
        await self.c.wake('瑞奇')
        self.assertEqual(self.cloud_active, [False])
        self.r._wake_lifelike.assert_not_awaited()
        self.feed(15, True); self.feed(62, False)
        await asyncio.gather(*self.jobs)
        replies = [c.args[0] for c in self.request.await_args_list if c.args[0]['method'] == 'reply']
        self.assertEqual(len(replies), 1)
        bridge.check_wave(base64.b64decode(replies[0]['audio_base64']))
        self.c._play.assert_awaited_once()
        self.assertEqual(self.c.last['state'], 'completed')

    async def test_unavailable_impo_never_falls_back_to_lifelike(self):
        self.request.side_effect = OSError('offline')
        await self.c.wake('瑞奇')
        self.assertIsNone(self.c.route)
        self.r._wake_lifelike.assert_not_awaited()
        self.assertFalse(self.r.idle.active)
        self.r.tone.assert_awaited_once()

    async def test_route_is_locked_until_return_to_standby(self):
        await self.c.wake('瑞奇')
        await self.c.wake('悟空悟空')
        self.assertEqual(self.c.route, 'impo')
        self.r._wake_lifelike.assert_not_awaited()
        self.assertIn('end_current', self.c.error)
        await self.c.sleep(); self.r.idle.active = False
        await self.c.wake('悟空悟空')
        self.assertEqual(self.c.route, 'lifelike')

    async def test_output_echo_does_not_become_a_new_user_turn(self):
        await self.c.wake('瑞奇')
        self.r.player.streams = {'wake': NS(terminal='')}
        self.feed(100, True); self.feed(70, False)
        self.assertEqual(self.jobs, [])

    async def test_output_tail_is_suppressed_after_wake_reply(self):
        await self.c.wake('瑞奇')
        self.r.player.streams = {'wake': NS(terminal='')}
        self.feed(10, True)
        self.r.player.streams = {}
        self.feed(8, True); self.feed(62, False)
        self.assertEqual(self.jobs, [])

    async def test_overlong_utterance_drops_whole_clip_including_tail(self):
        await self.c.wake('瑞奇')
        self.feed(1100, True); self.feed(62, False)
        self.assertEqual(self.jobs, [])
        self.feed(15, True); self.feed(62, False)
        await asyncio.gather(*self.jobs)
        self.assertEqual(len(self.jobs), 1)

    async def test_late_reply_after_end_is_not_played(self):
        wait = asyncio.Event()
        async def late(body, **kwargs):
            if body['method'] == 'status':return {'ok': True, 'ready': True}
            try:await wait.wait()
            except asyncio.CancelledError:pass
            return {'ok': True, 'request_id': body['id'], 'audio_base64': base64.b64encode(b'x').decode()}
        self.request.side_effect = late
        await self.c.wake('瑞奇'); self.feed(15, True); self.feed(62, False)
        await asyncio.sleep(0)
        await self.c.sleep()
        self.c._play.assert_not_awaited()
        self.assertEqual(self.c.phase, 'standby')

    async def test_unknown_turn_not_retried_and_never_sent_to_other_provider(self):
        async def unavailable(body, **kwargs):
            if body['method'] == 'status':return {'ok': True, 'ready': True}
            return {'ok': False, 'error': 'unknown'}
        self.request.side_effect = unavailable
        await self.c.wake('瑞奇'); self.feed(15, True); self.feed(62, False)
        await asyncio.gather(*self.jobs)
        self.assertEqual(self.request.await_count, 2)  # readiness + exactly one voice note
        self.assertEqual(self.c.last['state'], 'failed_or_unknown')
        self.r._wake_lifelike.assert_not_awaited()


class BridgeTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.tmp = tempfile.TemporaryDirectory(); self.addCleanup(self.tmp.cleanup)
        self.c = bridge.ImpoVoiceWorker(NS(), account_ref='vm-test', node_id='homelink-test',
            state=Path(self.tmp.name), socket_path=Path(self.tmp.name)/'voice.sock')
        self.addAsyncCleanup(self.c.close)

    async def test_original_id_survives_restart_without_network_replay(self):
        key = str(uuid.uuid4()); clip = wav()
        import hashlib
        self.c.db.execute('INSERT INTO operations VALUES (?,?,?,?)',
            (key, hashlib.sha256(clip).hexdigest(), 'dispatching', '{}')); self.c.db.commit()
        with patch.object(bridge, 'ChatChannel') as channel:
            result = await self.c.reply(key, clip)
        self.assertTrue(result['duplicate']); channel.assert_not_called()
        other = bridge.ImpoVoiceWorker(NS(), account_ref='vm-test', node_id='homelink-test',
            state=Path(self.tmp.name), socket_path=Path(self.tmp.name)/'other.sock')
        try:
            result = await other.reply(key, clip)
            self.assertEqual(result['state'], 'unknown')
        finally:await other.close()

    async def test_conflicting_id_and_bad_audio_never_reach_cloud(self):
        key = str(uuid.uuid4())
        self.c.db.execute('INSERT INTO operations VALUES (?,?,?,?)',(key, 'other', 'unknown', '{}')); self.c.db.commit()
        with patch.object(bridge, 'ChatChannel') as channel:
            with self.assertRaisesRegex(ValueError,'conflict'):await self.c.reply(key,wav())
            with self.assertRaises(ValueError):await self.c.reply(str(uuid.uuid4()),wav(rate=8000))
            channel.assert_not_called()

    async def test_optional_riff_chunks_are_removed_before_voice_upload(self):
        clean = wav()
        padded = clean[:36] + b'FLLR' + (8).to_bytes(4, 'little') + b'\0' * 8 + clean[36:]
        padded = padded[:4] + (len(padded) - 8).to_bytes(4, 'little') + padded[8:]
        self.assertEqual(bridge.check_wave(padded), clean)

    async def test_finite_request_has_complete_body_and_consumes_response_once(self):
        body = b'x' * 100000  # A voice JSON request exceeds a Noise frame.
        from unittest.mock import Mock
        transport = Mock()
        transport.encrypt_http_request.return_value = NS(stream_id=7, frames=[b'fragment1', b'fragment2'])
        session = NS(_transport=transport, _requests={})
        async def send(frames):
            self.assertEqual(frames, [b'fragment1', b'fragment2'])
            session._requests[7].on_frame(NS(kind='response', value=NS(status=200,body=b'answer',end_body=True)))
        session._send_frames = send
        result = await bridge.post(session, '/chat/stream', body, [], 100)
        self.assertEqual(result, b'answer')
        transport.encrypt_http_request.assert_called_once_with('POST', '/chat/stream', body, headers=[])
        transport.start_stream_request.assert_not_called()
        self.assertEqual(session._requests, {})


class RuntimeIsolationTests(unittest.IsolatedAsyncioTestCase):
    def method(self, name):
        source = os.environ.get('REACHY_NATIVE_RUNTIME')
        if not source:
            self.skipTest('Set REACHY_NATIVE_RUNTIME to a prepared native runtime for integration checks')
        path=Path(source)
        tree=ast.parse(path.read_text()); cls=next(n for n in tree.body if isinstance(n,ast.ClassDef) and n.name=='Runtime')
        node=next(n for n in cls.body if isinstance(n,ast.AsyncFunctionDef) and n.name==name)
        class Frame:
            def __mul__(self,x):return self
            def astype(self,x):return self
            def tobytes(self):return b'\0\0'*320
        class Capture:
            def __init__(self,*a,**kw):pass
            async def frames(self):
                yield Frame(),True
                yield Frame(),True
        env={'Capture':Capture,'np':NS(clip=lambda frame,*a:frame), 'dispatch_mode': dispatch_mode}
        exec(compile(ast.Module(body=[node],type_ignores=[]),str(path),'exec'),env)
        return env[name]

    async def test_real_capture_method_routes_pcm_to_only_one_provider(self):
        for route in ('impo','lifelike'):
            sent=[];received=[]
            r=NS(settings=NS(impo_dispatch_only=False),mini=None,sound_reaction=NS(direction=NS(observe_reading=lambda:None),observe=lambda x:None),
                capture_frames=0, editor=NS(active=False),idle=NS(active=True,observe=lambda **kw:None),
                player=NS(playing=lambda:False),wake_detector=NS(accept=lambda frame:None),
                enrollment=None,enrollment_samples=[],_non_interruptible_playback=False,
                voice_routes=NS(route=route,observe=lambda *args:received.append(args)),
                gateway=NS(put_audio=sent.append))
            await self.method('capture')(r)
            self.assertEqual((len(sent),len(received)),(0,2) if route=='impo' else (2,0))

    async def test_lifelike_state_callback_cannot_end_impo_conversation(self):
        r=NS(settings=NS(impo_dispatch_only=False),voice_routes=NS(route='impo'))
        await self.method('on_state')(r,{'phase':'SESSION_ENDED'},True)

    async def test_dispatch_only_capture_never_uploads_or_spots_keywords(self):
        sent=[];observed=[]
        r=NS(settings=NS(impo_dispatch_only=True),mini=None,
             sound_reaction=NS(direction=NS(observe_reading=lambda:None),observe=observed.append),
             capture_frames=0, gateway=NS(put_audio=sent.append))
        await self.method('capture')(r)
        self.assertEqual(r.capture_frames,2)
        self.assertEqual(sent,[]);self.assertEqual(observed,[])
