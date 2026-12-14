"""Concurrent resource ownership and bounded real HTTP preparation, no hardware."""
import asyncio
import io
import json
from pathlib import Path
import sqlite3
import tempfile
from types import SimpleNamespace as NS
import unittest
from unittest.mock import AsyncMock, patch
import wave

from aiohttp import web
from aiohttp.test_utils import TestServer
import reachy_media as media
from reachy_native import NativeCapabilities
from reachy_extras import IdleGuard, ControllerBlocked
from tests import test_reachy_native as native_fixture


def audio():
    out = io.BytesIO()
    with wave.open(out, 'wb') as w:
        w.setnchannels(1); w.setsampwidth(2); w.setframerate(16000)
        w.writeframes(b'\0\0' * 1600)
    return out.getvalue()


class ParallelTests(unittest.IsolatedAsyncioTestCase):
    asyncSetUp = native_fixture.NativeTests.asyncSetUp
    call = native_fixture.NativeTests.call

    async def test_start_audio_during_dance_and_pause_resume_without_stopping_motion(self):
        self.r.capabilities.status.update(motion_busy=True, dance={'state': 'running'})
        self.release = asyncio.Event()
        first = await self.call()
        self.assertTrue(first['ok'])
        for _ in range(4): await asyncio.sleep(0)
        self.assertEqual(self.c.playback()['state'], 'playing')
        self.assertTrue(self.c.resources()['parallel_motion_audio'])
        key = first['payload']['playback_id']
        for action in ['pause', 'resume']:
            self.assertTrue((await self.call(action, 'speaker.' + action, {'playback_id': key}))['ok'])
        self.assertFalse((await self.call('second-audio'))['ok'])
        await self.call('stop-audio', 'speaker.stop', {'playback_id': key})
        self.assertTrue(self.r.capabilities.status['motion_busy'])
        self.assertEqual(self.r.capabilities.status['dance']['state'], 'running')

    async def test_motion_start_during_audio_does_not_interrupt_it(self):
        self.release = asyncio.Event()
        await self.call()
        for _ in range(4): await asyncio.sleep(0)
        self.r.capabilities.status.update(motion_busy=True, dance={'state': 'running'})
        await asyncio.sleep(.15)
        self.assertEqual(self.c.playback()['state'], 'playing')
        self.release.set(); await self.c.task
        self.assertEqual(self.c.playback()['state'], 'completed')
        self.assertTrue(self.c.playback()['physical_playback_verified'])

    async def test_foreign_audio_remains_exclusive_even_during_dance(self):
        self.r.capabilities.status.update(motion_busy=True)
        self.player.streams['foreign'] = NS(stream_id='native-story', terminal='')
        self.assertFalse((await self.call())['ok'])
        self.assertFalse(self.c.resources()['parallel_motion_audio'])

    async def test_prepare_command_deduplicates_and_prepared_play_does_not_fetch_again(self):
        url = 'https://example.com/private.wav'
        with patch.object(media, 'download', new=AsyncMock(return_value=audio())) as fetch:
            result = await self.call('prepare', 'speaker.prepare_url', {'action': 'start', 'url': url})
            self.assertTrue(result['ok']); key = result['payload']['preparation_id']
            await self.c.preparations.task
            same = await self.call('prepare', 'speaker.prepare_url', {'action': 'start', 'url': url})
            self.assertTrue(same['duplicate']); self.assertEqual(same['payload']['state'], 'ready')
            self.assertEqual(fetch.await_count, 1)
        self.c._data = NativeCapabilities._data.__get__(self.c)
        with patch('reachy_native.download', new=AsyncMock(side_effect=AssertionError('network forbidden'))):
            playback = await self.call('play-cache', 'speaker.play_url', {'url': url, 'preparation_id': key})
            self.assertTrue(playback['ok']); await self.c.task
            self.assertEqual(self.c.playback()['state'], 'completed')
            self.assertEqual(self.c.playback()['source'], 'prepared_cache')

    async def test_download_failure_keeps_stage_separate_from_command_acceptance(self):
        self.c._data = NativeCapabilities._data.__get__(self.c)
        failure = media.DownloadFailure('audio_download_read_timeout', {'stage': 'reading', 'elapsed_ms': 15000})
        with patch('reachy_native.download', new=AsyncMock(side_effect=failure)):
            result = await self.call()
            self.assertTrue(result['ok']); self.assertEqual(result['payload']['state'], 'queued')
            await self.c.task
        final = self.c.playback()
        self.assertEqual(final['reason'], 'audio_download_read_timeout')
        self.assertEqual(final['failure_stage'], 'download')
        self.assertEqual(final['download']['elapsed_ms'], 15000)
        self.assertFalse(final['physical_playback_verified'])
        self.assertEqual(self.played, [])

    async def test_guard_allows_only_verified_owned_audio_and_keeps_motion_exclusion(self):
        state = {'state': 'standby', 'speaker_playing': True,
                 'media_playback': {'playing': True}, 'impo_playback': {'state': 'playing'},
                 'impo_resources': {'parallel_motion_audio': True},
                 'capabilities': {'posture': 'awake'}}
        guard = IdleGuard(None)
        guard.check(state)
        for field, value in [('capture_started', True), ('state', 'conversation')]:
            with self.subTest(field=field), self.assertRaises(ControllerBlocked):
                guard.check({**state, field: value})
        for patch_value in [{'motion_busy': True}, {'dance': {'state': 'running'}}]:
            with self.assertRaises(ControllerBlocked):
                guard.check({**state, 'capabilities': {**state['capabilities'], **patch_value}})
        with self.assertRaises(ControllerBlocked):
            guard.check({**state, 'impo_resources': {'parallel_motion_audio': False}})
        with self.assertRaises(ControllerBlocked):
            guard.check({k: v for k, v in state.items() if k != 'impo_resources'})


class FetchTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.tmp = tempfile.TemporaryDirectory(); self.addCleanup(self.tmp.cleanup)
        self.db = sqlite3.connect(Path(self.tmp.name) / 'jobs.sqlite3')
        self.addCleanup(self.db.close)
        self.prep = media.Preparations(self.tmp.name, self.db)
        self.addAsyncCleanup(self.prep.close)
        self.hits = 0
        async def wav(request):
            self.hits += 1
            return web.Response(body=audio())
        async def fail(request):
            return web.Response(status=503, text='PRIVATE SECRET BODY')
        async def redirect(request):
            raise web.HTTPFound('/wav')
        async def stall(request):
            response = web.StreamResponse(); await response.prepare(request)
            await asyncio.sleep(.2)
            return response
        async def trickle(request):
            response = web.StreamResponse(); await response.prepare(request)
            try:
                for _ in range(30):
                    await response.write(b'x'); await asyncio.sleep(.02)
            except ConnectionResetError: pass
            return response
        app = web.Application()
        for route, fn in [('wav', wav), ('fail', fail), ('redirect', redirect), ('stall', stall), ('trickle', trickle)]:
            app.router.add_get('/' + route, fn)
        self.server = TestServer(app); await self.server.start_server()
        self.addAsyncCleanup(self.server.close)

    def url(self, path): return str(self.server.make_url('/' + path))

    async def test_preparation_returns_before_network_and_cached_play_needs_no_network(self):
        url = self.url('redirect')
        job = await self.prep.start(url)
        self.assertEqual(job['state'], 'preparing'); self.assertEqual(self.hits, 0)
        await self.prep.task
        value = self.prep.status(job['preparation_id'])
        self.assertEqual(value['state'], 'ready'); self.assertFalse(value['playback_started'])
        self.assertAlmostEqual(value['duration_seconds'], .1)
        self.assertNotIn(self.url('redirect'), json.dumps(value))
        self.assertEqual((self.prep.root / job['preparation_id']).stat().st_mode & 0o777, 0o600)
        await self.server.close()
        self.assertEqual(await self.prep.data(job['preparation_id'], url), audio())
        self.assertEqual(self.hits, 1)

    async def test_http_failure_is_structured_without_sensitive_body_or_url(self):
        with self.assertRaises(media.DownloadFailure) as caught:
            await media.download(self.url('fail') + '?token=SECRET')
        self.assertEqual(caught.exception.code, 'audio_download_http_error')
        self.assertEqual(caught.exception.details['http_status'], 503)
        self.assertNotIn('SECRET', str(caught.exception) + json.dumps(caught.exception.details))

    async def test_read_idle_timeout_is_distinct_from_total_deadline(self):
        with patch.object(media, 'READ_SECONDS', .03):
            with self.assertRaises(media.DownloadFailure) as caught:
                await media.download(self.url('stall'))
        self.assertEqual(caught.exception.code, 'audio_download_read_timeout')
        with patch.object(media, 'DOWNLOAD_SECONDS', .07), patch.object(media, 'READ_SECONDS', .1):
            with self.assertRaises(media.DownloadFailure) as caught:
                await media.download(self.url('trickle'))
        self.assertEqual(caught.exception.code, 'audio_download_total_timeout')
        self.assertGreater(caught.exception.details['received_bytes'], 0)

    async def test_size_limit_before_decode(self):
        with patch.object(media, 'MAX_BYTES', 100):
            with self.assertRaises(media.DownloadFailure) as caught:
                await media.download(self.url('wav'))
        self.assertEqual(caught.exception.code, 'audio_download_size_limit')

    async def test_cancel_before_worker_started_and_restart_never_download_again(self):
        job = await self.prep.start(self.url('wav'))
        value = await self.prep.cancel(job['preparation_id'])
        self.assertEqual(value['state'], 'cancelled'); self.assertEqual(self.hits, 0)
        self.prep.save({'preparation_id': 'pending', 'state': 'preparing'})
        other = media.Preparations(self.tmp.name, self.db)
        self.assertEqual(other.status('pending')['state'], 'unknown')
        self.assertEqual(self.hits, 0)

    async def test_expiry_mismatch_and_corruption_never_fall_back_to_download(self):
        job = await self.prep.start(self.url('wav')); await self.prep.task
        key = job['preparation_id']
        with self.assertRaisesRegex(ValueError, 'mismatch'):
            await self.prep.data(key, self.url('fail'))
        path = self.prep.root / key; data = path.read_bytes()
        path.write_bytes(b'x' + data[1:])
        with self.assertRaisesRegex(ValueError, 'changed'):
            await self.prep.data(key, self.url('wav'))
        value = self.prep.status(key); value['expires_unix_ms'] = 0; self.prep.save(value)
        with self.assertRaisesRegex(ValueError, 'not_ready'):
            await self.prep.data(key, self.url('wav'))
        self.assertEqual(self.hits, 1)
        self.assertFalse(path.exists())

    async def test_cache_keeps_at_most_two_blobs_and_one_download(self):
        for _ in range(4):
            job = await self.prep.start(self.url('wav')); await self.prep.task
        self.assertEqual(len(list(self.prep.root.iterdir())), 2)
        await self.prep.start(self.url('stall'))
        with self.assertRaisesRegex(ValueError, 'busy'):
            await self.prep.start(self.url('wav'))
