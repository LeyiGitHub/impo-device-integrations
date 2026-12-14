"""Real capture/sleep integration for a local keyword, without cloud or motors."""
import asyncio
import json
from pathlib import Path
import tempfile
from types import MethodType, SimpleNamespace as NS
import unittest
from unittest.mock import AsyncMock, Mock

import reachy_dispatch_mode as policy
from reachy_voice_routes import VoiceRoutes
from tests import test_reachy_dual_voice as previous


class LocalStandbyTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.events = []
        self.r = r = NS(config_path=Path(self.temp.name) / 'settings.json',
            settings=NS(impo_dispatch_only=False), mini=None,
            editor=NS(active=False), local_game=NS(active=False, stop=AsyncMock()),
            enrollment=None, enrollment_samples=[], capture_frames=0, interaction_revision=0,
            idle=NS(active=True, observe=Mock()),
            capabilities=NS(status={'motion_busy': False}, posture='awake',
                            set_awake=AsyncMock(), stop=AsyncMock()),
            player=NS(playing=lambda: False, cancel=AsyncMock(), streams={}),
            media=NS(stop=AsyncMock()), feedback=NS(clear=Mock()),
            impo_capabilities=NS(task=None), event=self.events.append,
            gateway=NS(set_active=Mock(), put_audio=Mock()),
            sound_reaction=NS(direction=NS(observe_reading=Mock()), observe=Mock(), cancel=AsyncMock()),
            wake_detector=NS(reset=Mock(), accept=Mock(side_effect=[policy.STANDBY_PHRASE, '瑞奇'])),
            wake=AsyncMock(), _non_interruptible_playback=False)
        def save(path):path.write_text(json.dumps({'impo_dispatch_only': r.settings.impo_dispatch_only}))
        r.settings.save = Mock(side_effect=save)
        r.idle.sleep = lambda: setattr(r.idle, 'active', False)
        r.voice_routes = VoiceRoutes(r, request=AsyncMock())
        r.voice_routes.route, r.voice_routes.phase = 'impo', 'listening'
        r.sleep = MethodType(previous.RuntimeIsolationTests.method(self, 'sleep'), r)
        self.addAsyncCleanup(r.voice_routes.sleep)

    async def test_local_keyword_ends_real_capture_in_both_routes(self):
        for route in ['impo', 'lifelike']:
            self.r.settings.impo_dispatch_only = False
            self.r.idle.active = True
            self.r.voice_routes.route = route
            self.r.wake_detector.accept.reset_mock(side_effect=True)
            self.r.wake_detector.accept.side_effect = [policy.STANDBY_PHRASE, '瑞奇']
            await previous.RuntimeIsolationTests.method(self, 'capture')(self.r)
            self.assertTrue(self.r.settings.impo_dispatch_only)
            self.assertFalse(self.r.idle.active)
            self.assertEqual(json.loads(self.r.config_path.read_text()), {'impo_dispatch_only': True})
            self.r.gateway.put_audio.assert_not_called()
            self.r.voice_routes.request.assert_not_awaited()
            self.r.wake.assert_not_awaited()
            self.r.wake_detector.accept.assert_called_once()
            self.assertEqual(self.r._local_standby_result['state'], 'entered')
            self.r.capabilities.stop.assert_awaited_with(hold=True)

    async def test_pending_cloud_wait_and_local_note_are_cancelled_without_resubmit(self):
        entered = asyncio.Event()
        async def waiting():entered.set();await asyncio.Event().wait()
        self.r.voice_routes.job = asyncio.create_task(waiting())
        await entered.wait()
        task = self.r.voice_routes.job
        self.r.voice_routes.parts = [b'audio']
        self.r.voice_routes.size = 5
        await policy.handle_keyword(self.r, policy.STANDBY_PHRASE)
        self.assertTrue(task.cancelled())
        self.assertEqual(self.r.voice_routes.parts, [])
        self.assertEqual(self.r.voice_routes.phase, 'standby')
        self.r.voice_routes.request.assert_not_awaited()

    async def test_keyword_does_not_need_a_cloud_conversation_to_be_active(self):
        self.r.idle.active = False
        await policy.handle_keyword(self.r, policy.STANDBY_PHRASE)
        self.assertTrue(self.r.settings.impo_dispatch_only)
        self.r.wake.assert_not_awaited()
        self.r.gateway.put_audio.assert_not_called()

    async def test_unrelated_wake_words_are_not_consumed(self):
        self.assertFalse(await policy.handle_keyword(self.r, '瑞奇'))
        self.assertFalse(await policy.handle_keyword(self.r, '悟空悟空'))
        self.r.settings.save.assert_not_called()

    async def test_foreground_motion_game_and_editor_are_not_interrupted(self):
        for blocker in ['motion', 'game', 'editor', 'enrollment']:
            self.r.capabilities.status['motion_busy'] = blocker == 'motion'
            self.r.local_game.active = blocker == 'game'
            self.r.editor.active = blocker == 'editor'
            self.r.enrollment = NS() if blocker == 'enrollment' else None
            self.assertTrue(await policy.handle_keyword(self.r, policy.STANDBY_PHRASE))
            self.assertEqual(self.r._local_standby_result['state'], 'blocked')
        self.r.settings.save.assert_not_called()
        self.r.capabilities.stop.assert_not_awaited()

    async def test_owned_media_wait_is_not_cancelled(self):
        self.r.impo_capabilities.task = Mock(done=lambda: False)
        await policy.handle_keyword(self.r, policy.STANDBY_PHRASE)
        self.assertEqual(self.r._local_standby_result['state'], 'blocked')
        self.r.settings.save.assert_not_called()

    async def test_playback_is_not_interrupted_by_speaker_echo(self):
        self.r.player.playing = lambda: True
        await policy.handle_keyword(self.r, policy.STANDBY_PHRASE)
        self.r.settings.save.assert_not_called()
        self.r.player.cancel.assert_not_awaited()

    async def test_storage_failure_still_ends_dialogue_without_claiming_persistence(self):
        self.r.settings.save.side_effect = OSError('fixture disk failure')
        await policy.handle_keyword(self.r, policy.STANDBY_PHRASE)
        self.assertTrue(self.r.settings.impo_dispatch_only)
        self.assertFalse(self.r.idle.active)
        self.r.gateway.set_active.assert_called_once_with(False)
        self.assertEqual(self.r._local_standby_result['state'], 'failed')
        self.assertEqual(self.r._local_standby_result['reason'], 'OSError')

    async def test_quiet_mode_remains_quiet_without_reopening_keyword_detection(self):
        self.r.settings.impo_dispatch_only = True
        await previous.RuntimeIsolationTests.method(self, 'capture')(self.r)
        self.r.wake_detector.accept.assert_not_called()
        self.r.gateway.put_audio.assert_not_called()
        self.r.voice_routes.request.assert_not_awaited()
