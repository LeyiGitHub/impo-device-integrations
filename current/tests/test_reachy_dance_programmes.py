"""Finite programme scheduling, stop/fault boundaries and smooth phrase joins."""
import asyncio
from contextlib import asynccontextmanager
import importlib.util
import math
import os
from pathlib import Path
import sys
from types import ModuleType, SimpleNamespace as NS
import unittest
from unittest.mock import AsyncMock, Mock, patch

import numpy as np

import reachy_dance_catalogue as recipes

ROOT = Path(__file__).resolve().parents[1]
package = ModuleType('reachy_stage_fixture')
package.__path__ = [str(ROOT), str(ROOT / 'deploy/reachy-long-dance')]
sys.modules[package.__name__] = package
spec = importlib.util.spec_from_file_location(package.__name__ + '.dance',
    ROOT / 'deploy/reachy-long-dance/dance.py')
dance = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = dance
spec.loader.exec_module(dance)
from reachy_stage_fixture.dynamics import StageDynamicsError, validate as dynamics_check


class Clip:
    def __init__(self, name):
        self.name = name
        self.default_bpm = 114

    @property
    def duration(self):
        return (6 if self.name == 'polyrhythm_combo' else 4) * 60 / self.default_bpm

    def evaluate(self, t):
        pose = np.eye(4)
        pose[0, 3] = .01 * math.sin(t)
        return pose, np.array([-.2, .2]) * math.cos(t), 0.


class PhraseTests(unittest.TestCase):
    def test_complete_phrases_have_smooth_joins_and_neutral_endpoints(self):
        for name in recipes.PHRASES:
            clip = dance.DanceRoutine(name, factory=Clip)
            self.assertAlmostEqual(clip.duration, 15.)
            for t in [0., clip.duration]:
                pose, antennas, body = clip.evaluate(t)
                np.testing.assert_allclose(pose, np.eye(4), atol=1e-10)
                np.testing.assert_allclose(antennas, np.deg2rad([-10., 10.]), atol=1e-10)
                self.assertEqual(body, 0.)
            for start, _, _ in clip.segments[1:]:
                left = clip.evaluate(start - 1e-8)
                right = clip.evaluate(start + 1e-8)
                for a, b in zip(left, right):
                    np.testing.assert_allclose(a, b, atol=1e-7)
            for t in np.linspace(0, clip.duration, 751):
                self.assertTrue(all(np.isfinite(a).all() for a in clip.evaluate(t)))

    def test_old_routines_keep_original_sixty_bpm_timing(self):
        for name in dance.ROUTINES:
            self.assertEqual(dance.DanceRoutine(name, factory=Clip).duration, 21.)

    def test_programmes_are_finite_without_relaxing_recording_limit(self):
        for show in recipes.SHOWS.values():
            self.assertEqual(len(show['phrases']) * recipes.PHRASE_SECONDS, show['seconds'])
            self.assertLessEqual(show['seconds'], 120)
            self.assertTrue(all(p in recipes.PHRASES for p in show['phrases']))
        self.assertLessEqual(recipes.PHRASE_SECONDS, 30)


class DynamicsTests(unittest.TestCase):
    def samples(self):
        return np.repeat(np.eye(4)[None], 20, axis=0), np.zeros((20, 2)), np.zeros(20)

    def test_smooth_finite_stage_samples_are_accepted(self):
        h, a, b = self.samples()
        h[:, 0, 3] = np.sin(np.linspace(0, .2, 20)) * .02
        dynamics_check(NS(preparation_spec='stage_pulse'), h, a, b, 50)

    def test_source_jumps_are_rejected_before_playback(self):
        from scipy.spatial.transform import Rotation
        for channel in ['rotation', 'translation', 'antenna', 'body']:
            h, a, b = self.samples()
            if channel == 'rotation':h[10:, :3, :3] = Rotation.from_euler('x', 15, degrees=True).as_matrix()
            if channel == 'translation':h[10:, 0, 3] = .015
            if channel == 'antenna':a[10:, 0] = math.radians(10)
            if channel == 'body':b[10:] = math.radians(10)
            with self.subTest(channel=channel), self.assertRaises(StageDynamicsError):
                dynamics_check(NS(preparation_spec='stage_pulse'), h, a, b, 50)

    def test_rejection_is_not_caught_by_original_ik_cache_fallback(self):
        self.assertFalse(issubclass(StageDynamicsError, (ValueError, OSError)))

    def test_legacy_recordings_are_not_changed_by_stage_policy(self):
        h, a, b = self.samples();h[10:, 0, 3] = .015
        dynamics_check(NS(preparation_spec='routine'), h, a, b, 50)


@unittest.skipUnless(os.environ.get('REACHY_NATIVE_MOTION'),
                     'Set REACHY_NATIVE_MOTION to the prepared native motion source')
class EndpointTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        spec = importlib.util.spec_from_file_location('stage_endpoint_motion',
                                                      os.environ['REACHY_NATIVE_MOTION'])
        self.module = importlib.util.module_from_spec(spec)
        sys.modules[spec.name] = self.module
        spec.loader.exec_module(self.module)
        self.now = 0.
        self.reads = 0
        self.controller = self.module.MotionController(None)
        async def sleep(delay):self.now += delay
        self.p = patch.object(self.module, 'asyncio', NS(
            get_running_loop=lambda: NS(time=lambda: self.now), sleep=sleep))
        self.p.start(); self.addCleanup(self.p.stop)
        self.controller._check = lambda job: None
        async def call(fn):return fn()
        self.controller._native_call = call

    async def wait(self, channel):
        def sample():
            self.reads += 1
            odd = self.reads % 2
            pose = np.eye(4)
            antennas = [-10.4 + odd * .7, 10.]
            if channel == 'head':
                from scipy.spatial.transform import Rotation
                pose[:3, :3] = Rotation.from_euler('x', odd * .7, degrees=True).as_matrix()
            if channel == 'translation':pose[0, 3] = odd * .0007
            if channel == 'moving_antenna':antennas = [-10. + odd * 2., 10.]
            if channel == 'far_antenna':antennas = [5., 10.]
            return {'pose': pose, 'antennas': antennas, 'body_yaw': 0.}
        self.controller._snapshot = sample
        return await self.controller._wait_near(NS(), head=np.eye(4),
            antennas=np.deg2rad([-10., 10.]), body_yaw=0.)

    async def test_observed_stationary_antenna_quantization_can_settle(self):
        await self.wait('stationary')
        self.assertGreaterEqual(self.reads, 6)

    async def test_head_and_translation_stillness_are_not_relaxed(self):
        for channel in ['head', 'translation']:
            with self.subTest(channel=channel), self.assertRaises(self.module.MotionError):
                await self.wait(channel)

    async def test_real_antenna_motion_still_blocks_completion(self):
        with self.assertRaises(self.module.MotionError):await self.wait('moving_antenna')

    async def test_seven_degree_antenna_target_limit_remains(self):
        with self.assertRaises(self.module.MotionError):await self.wait('far_antenna')


class ProgrammeTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        @asynccontextmanager
        async def pause():
            yield
        self.caps = NS(posture='awake', _closed=False, pause_tracking=pause,
            motion=NS(play_recorded=AsyncMock()), tracking=NS(reset_target=Mock()))
        self.service = dance.DanceService(self.caps)
        self.addAsyncCleanup(self.service.stop)
        self.patch = patch.object(dance, 'DanceRoutine', side_effect=lambda name: NS(name=name, duration=15.))
        self.patch.start()
        self.addCleanup(self.patch.stop)

    async def test_completed_requires_every_segment_and_keeps_one_id(self):
        async def play(clip, **args):
            self.assertFalse(args['sound'])
            args['on_started']()
            await asyncio.sleep(0)
            return {'status': 'completed'}
        self.caps.motion.play_recorded.side_effect = play
        accepted = self.service.start({'move': 'showtime_120'})
        await self.service.task
        self.assertEqual(self.service.status['state'], 'completed')
        self.assertEqual(self.service.status['segments_completed'], 8)
        self.assertEqual(self.service.status['dance_id'], accepted['dance_id'])
        self.assertEqual(self.caps.motion.play_recorded.await_count, 8)

    async def test_stop_cancels_original_owner_without_starting_later_segments(self):
        entered = asyncio.Event()
        cancelled = []
        async def play(clip, **args):
            args['on_started'](); entered.set()
            try:
                await asyncio.Event().wait()
            finally:
                cancelled.append(clip.name)
        self.caps.motion.play_recorded.side_effect = play
        accepted = await self.service.start_confirmed({'move': 'disco_90'}, timeout=1)
        self.assertEqual(accepted['status'], 'started')
        self.assertFalse(accepted['execution_complete'])
        result = await self.service.stop()
        self.assertEqual(result['dance']['state'], 'cancelled')
        self.assertEqual(self.service.status['segments_completed'], 0)
        self.assertEqual(len(cancelled), 1)
        self.assertEqual(self.caps.motion.play_recorded.await_count, 1)

    async def test_fault_stops_all_following_segments_and_preserves_partial_progress(self):
        self.caps.motion.play_recorded.side_effect = [
            {'status': 'completed'}, {'status': 'error', 'error': 'IK rejected'}]
        self.service.start({'move': 'energy_60'})
        await self.service.task
        self.assertEqual(self.service.status['state'], 'error')
        self.assertEqual(self.service.status['segments_completed'], 1)
        self.assertEqual(self.service.status['result']['error'], 'IK rejected')
        self.assertEqual(self.caps.motion.play_recorded.await_count, 2)

    async def test_long_repeat_rejected_before_any_motion_or_job(self):
        result = self.service.start({'move': 'energy_60', 'repeat': 2})
        self.assertEqual(result['status'], 'error')
        self.assertIsNone(self.service.task)
        self.caps.motion.play_recorded.assert_not_awaited()

    async def test_original_repeat_remains_available(self):
        self.caps.motion.play_recorded.return_value = {'status': 'completed'}
        self.service.start({'move': 'routine_gentle', 'repeat': 2})
        await self.service.task
        self.assertEqual(self.caps.motion.play_recorded.await_count, 2)

    async def test_new_start_cannot_replace_an_active_programme(self):
        self.caps.motion.play_recorded.side_effect = lambda *a, **kw: None
        accepted = self.service.start({'move': 'energy_60'})
        again = self.service.start({'move': 'disco_90'})
        self.assertEqual(again['status'], 'error')
        self.assertEqual(self.service.status['dance_id'], accepted['dance_id'])

    async def test_closed_owner_prevents_every_segment(self):
        self.caps._closed = True
        self.service.start({'move': 'energy_60'})
        await self.service.task
        self.assertEqual(self.service.status['state'], 'cancelled')
        self.caps.motion.play_recorded.assert_not_awaited()
