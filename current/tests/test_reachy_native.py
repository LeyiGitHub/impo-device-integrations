"""Owner arbitration and durable playback evidence, without physical output."""
import asyncio
import json
from pathlib import Path
import tempfile
from types import SimpleNamespace as NS
import unittest
from unittest.mock import AsyncMock, patch

import reachy_contract as contract
from reachy_native import NativeCapabilities
from reachy_open import NativeClient, build_native_session


class NativeTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.player = NS(streams={}, paused=False, playing=lambda: False)
        self.player.set_paused = lambda value: setattr(self.player, 'paused', value)
        self.cancelled = []
        async def cancel(predicate=lambda s: True, reason=''):
            self.cancelled.extend(s.stream_id for s in self.player.streams.values() if predicate(s))
        self.player.cancel = cancel
        self.played = []
        self.release = None
        async def play_data(data, stream):
            self.player.streams[stream.stream_id] = stream
            self.played.append(data)
            try:
                if self.release:
                    await self.release.wait()
                stream.terminal = 'completed'
            finally:
                self.player.streams.pop(stream.stream_id, None)
        self.r = NS(settings=NS(state_dir=self.temp.name, mode='duplex', idle_exit_timeout_ms=60000),
            player=self.player, idle=NS(active=False), editor=NS(active=False),
            local_game=NS(active=False, status=lambda: {'active': False}), enrollment=None,
            interaction_revision=0, media=NS(task=None, root=Path(self.temp.name), play_data=play_data),
            capabilities=NS(status={'motion_busy': False}, posture='resting', tracking=NS(status={})),
            mini=NS(imu=None), touch=NS(status={'state': 'inactive'}),
            sound_reaction=NS(status={'detector': {'rms': 1}, 'direction_reader': {}},
                              direction=NS(latest_estimate=lambda: None)))
        self.c = NativeCapabilities(self.r)
        self.c._data = AsyncMock(return_value=b'audio')
        self.c._play_data = play_data
        self.c._new_stream = lambda: NS(stream_id='impo-stream', terminal='')
        self.addAsyncCleanup(self.c.close)

    async def call(self, operation='a', command='speaker.play_url', params=None):
        return await self.c.execute(operation, command, params if params is not None else {'url': 'https://example.com/a.wav'})

    async def test_duplicate_and_conflicting_invocations_do_not_replay(self):
        first = await self.call()
        self.assertEqual(first['payload']['state'], 'queued')
        await self.c.task
        again = await self.call()
        self.assertEqual(again['payload']['state'], 'completed')
        self.assertTrue(again['payload']['physical_playback_verified'])
        self.assertEqual(self.played, [b'audio'])
        conflict = await self.call(params={'url': 'https://example.com/b.wav'})
        self.assertFalse(conflict['ok'])
        self.assertEqual(conflict['error'], 'operation_id_conflict')

    async def test_restart_returns_original_terminal_result_without_output(self):
        first = await self.call()
        await self.c.task
        other = NativeCapabilities(self.r)
        try:
            result = await other.execute('a', 'speaker.play_url', {'url': 'https://example.com/a.wav'})
            self.assertTrue(result['duplicate'])
            self.assertEqual(result['payload']['playback_id'], first['payload']['playback_id'])
            self.assertEqual(len(self.played), 1)
        finally:
            await other.close()

    async def test_explicit_replay_after_completion_gets_new_playback_id(self):
        first = await self.call()
        await self.c.task
        again = await self.call('replay', 'speaker.replay', {'playback_id': first['payload']['playback_id']})
        self.assertTrue(again['ok'])
        self.assertNotEqual(first['payload']['playback_id'], again['payload']['playback_id'])
        await self.c.task
        self.assertEqual(len(self.played), 2)

    async def test_restart_marks_unfinished_playback_unknown(self):
        self.c.db.execute('INSERT INTO playbacks VALUES (?,?)', ('old', json.dumps({'playback_id': 'old', 'state': 'playing'})))
        self.c.db.commit()
        other = NativeCapabilities(self.r)
        try:
            self.assertEqual(other.playback('old')['state'], 'unknown')
            self.assertEqual(self.played, [])
        finally:
            await other.close()

    async def test_new_conversation_during_download_prevents_output(self):
        release = asyncio.Event()
        async def download(item):
            await release.wait()
            return b'audio'
        self.c._data = download
        await self.call()
        await asyncio.sleep(0)
        self.r.idle.active = True
        self.r.interaction_revision += 1
        release.set()
        await self.c.task
        self.assertEqual(self.c.playback()['state'], 'interrupted')
        self.assertEqual(self.played, [])

    async def test_busy_rejected_and_native_tts_is_never_cancelled(self):
        self.r.idle.active = True
        self.assertFalse((await self.call())['ok'])
        self.assertEqual(self.played, [])
        self.r.idle.active = False
        self.release = asyncio.Event()
        first = await self.call('b')
        await asyncio.sleep(0)
        foreign = NS(stream_id='cloud-tts', terminal='')
        self.player.streams['foreign'] = foreign
        key = first['payload']['playback_id']
        paused = await self.call('pause', 'speaker.pause', {'playback_id': key})
        self.assertFalse(paused['ok'])
        stopped = await self.call('stop', 'speaker.stop', {'playback_id': key})
        self.assertEqual(stopped['payload']['state'], 'interrupted')
        self.assertNotIn('cloud-tts', self.cancelled)

    async def test_pause_resume_and_stop_require_owned_id(self):
        self.release = asyncio.Event()
        result = await self.call()
        await asyncio.sleep(0)
        key = result['payload']['playback_id']
        self.assertFalse((await self.call('wrong', 'speaker.stop', {'playback_id': 'other'}))['ok'])
        self.assertEqual((await self.call('pause', 'speaker.pause', {'playback_id': key}))['payload']['state'], 'paused')
        self.assertTrue(self.player.paused)
        self.assertEqual((await self.call('resume', 'speaker.resume', {'playback_id': key}))['payload']['state'], 'playing')
        await self.call('pause2', 'speaker.pause', {'playback_id': key})
        await self.call('stop', 'speaker.stop', {'playback_id': key})
        self.assertFalse(self.player.paused)
        self.assertFalse(self.c.playback()['physical_playback_verified'])

    async def test_interrupted_stream_cannot_be_reported_completed(self):
        async def interrupted(data, stream):
            stream.terminal = 'interrupted'
        self.c._play_data = interrupted
        await self.call()
        await self.c.task
        self.assertEqual(self.c.playback()['state'], 'interrupted')
        self.assertFalse(self.c.playback()['physical_playback_verified'])

    async def test_read_queries_have_no_effects_or_new_sensor_capture(self):
        for cmd, params in [('reachy.sensors', {}), ('speaker.catalogue', {}), ('speaker.playback_status', {}),
                            ('reachy.behavior', {'action': 'status'}), ('reachy.interaction', {'action': 'get'}),
                            ('reachy.game', {'action': 'status'})]:
            self.assertTrue((await self.call(cmd, cmd, params))['ok'])
        self.assertEqual(self.played, [])
        self.assertEqual(self.c.db.execute('SELECT count(*) FROM operations').fetchone()[0], 0)

    async def test_unknown_errors_remain_deduplicated(self):
        self.c._dispatch = AsyncMock(side_effect=OSError('sensitive URL'))
        self.assertEqual((await self.call())['error'], 'OSError')
        self.assertTrue((await self.call())['duplicate'])
        self.assertEqual(self.c._dispatch.await_count, 1)

    async def test_human_conversation_interrupts_playing_output(self):
        self.release = asyncio.Event()
        await self.call()
        await asyncio.sleep(.01)
        self.r.idle.active = True
        self.r.interaction_revision += 1
        await asyncio.wait_for(self.c.task, 1)
        self.assertEqual(self.c.playback()['state'], 'interrupted')
        self.assertEqual(self.c.playback()['reason'], 'native_owner_changed')

    async def test_browser_brightness_uses_native_level_contract(self):
        self.r.tools = NS(invoke=AsyncMock())
        self.r.display = {'brightness': 50}
        self.r.last_viewer = 0
        result = await self.call('display', 'reachy.display', {'action': 'brightness', 'percent': 20})
        self.assertTrue(result['ok'])
        self.assertEqual(result['payload']['surface'], 'paired_browser')
        self.assertFalse(result['payload']['physical_screen'])
        self.r.tools.invoke.assert_awaited_once_with('ls.display_set_brightness', {'intent': 'set', 'unit': '百分比', 'value': 20})

    async def test_alarm_dismiss_cannot_cancel_a_different_alarm(self):
        self.r.alarms = NS(ringing='current', command=AsyncMock())
        result = await self.call('dismiss', 'reachy.alarm', {'action': 'DISMISS', 'id': 'old'})
        self.assertFalse(result['ok'])
        self.r.alarms.command.assert_not_awaited()

    async def test_loopback_route_requires_header_and_rejects_browser_origin(self):
        from aiohttp import web
        from aiohttp.test_utils import TestClient, TestServer
        app = web.Application()
        app.add_routes(self.c.routes())
        body = {'operation_id': 'read', 'command': 'speaker.catalogue', 'params': {}}
        async with TestClient(TestServer(app)) as client:
            self.assertEqual((await client.post('/api/impo/capabilities', json=body)).status, 403)
            self.assertEqual((await client.post('/api/impo/capabilities', json=body,
                headers={'X-Reachy-Local': '1', 'Origin': 'https://example.com'})).status, 403)
            response = await client.post('/api/impo/capabilities', json=body, headers={'X-Reachy-Local': '1'})
            self.assertEqual(response.status, 200)
            self.assertTrue((await response.json())['ok'])


class ContractTests(unittest.TestCase):
    def test_rejects_paths_credentials_unbounded_lists_and_action_overrides(self):
        cases = [('speaker.play_url', {'url': 'file:///etc/passwd'}),
                 ('speaker.play_url', {'url': 'https://user:pw@example.com/a'}),
                 ('speaker.play_playlist', {'items': [{'url': 'https://example.com/a'}] * 21}),
                 ('speaker.play_local', {'name': '../identity.json'}),
                 ('reachy.game', {'action': 'start', 'confirm': True, 'trial': True}),
                 ('reachy.game', {'action': 'start', 'confirm': True, 'mode': 'solo'}),
                 ('reachy.interaction', {'action': 'set', 'mode': 'duplex'}),
                 ('reachy.behavior', {'action': 'status', 'breathing': True}),
                 ('reachy.display', {'action': 'image'}),
                 ('reachy.alarm', {'action': 'DELETE'})]
        for cmd, params in cases:
            with self.subTest(command=cmd, params=params), self.assertRaises(ValueError):
                contract.validate(cmd, params)

    def test_native_client_needs_original_invocation_id(self):
        with patch('urllib.request.build_opener') as request:
            self.assertFalse(NativeClient().execute('', 'speaker.catalogue', {})['ok'])
            request.assert_not_called()


class SessionTests(unittest.IsolatedAsyncioTestCase):
    async def test_authenticated_id_is_not_replaced_and_queries_do_not_use_shell(self):
        results = []
        class Base:
            async def _invoke(self, message):
                raise AssertionError('Native command reached generic executor')
            async def send(self, message):
                results.append(message)
        with patch.object(NativeClient, 'execute', return_value={'ok': True, 'payload': {}}) as run:
            await build_native_session(Base)()._invoke({'id': 'real-impo-id', 'command': 'speaker.catalogue', 'params': {}})
        run.assert_called_once_with('real-impo-id', 'speaker.catalogue', {})
        self.assertEqual(results[0]['id'], 'real-impo-id')
