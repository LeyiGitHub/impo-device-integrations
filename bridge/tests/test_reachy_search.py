"""Real local HTTP motion fixture, synthetic photos; not visual accuracy proof."""
import json
import math
import tempfile
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

import reachy_bridge as bridge
import reachy_extras as extras
import reachy_gadget as gadget
import reachy_search as search
import test_reachy_extras as fixture
from test_reachy_extras import idle_voice


class BodySearchTests(unittest.TestCase):
    def setUp(self):
        self.ctx = fixture.ExtrasTests()
        self.ctx.setUp()
        self.addCleanup(self.ctx.doCleanups)

    def run_search(self, **args):
        return search.execute(self.ctx.ctx.robot, {'target': '红色杯子', **args}, self.ctx.capture)

    def test_three_body_turns_capture_exactly_three_then_return_and_require_visual_review(self):
        result = self.run_search()
        posts = self.ctx.ctx.posts()
        self.assertEqual(len(posts), 4)
        self.assertEqual([round(math.degrees(p[2]['body_yaw'])) for p in posts], [45, 0, -45, 0])
        self.assertEqual([round(v['actual_camera_yaw_degrees']) for v in result['views']], [45, 0, -45])
        self.assertEqual(len(self.ctx.frames), 3)
        self.assertTrue(result['completed'])
        self.assertTrue(result['returned_to_original_pose'])
        self.assertEqual(result['recognition']['state'], 'pending_impo_visual_review')
        self.assertIsNone(result['recognition']['found'])
        for view, original in zip(extras.VIEWS, self.ctx.frames):
            cached = gadget.execute('camera.capture', {'scan_id': result['scan_id'], 'view': view})
            self.assertEqual(cached['photo_id'], original['photo_id'])
        self.assertEqual(len(self.ctx.frames), 3)

    def test_nonzero_body_and_relative_head_are_preserved_without_incremental_drift(self):
        self.ctx.ctx.server.robot_state['body_yaw'] = math.radians(20)
        self.ctx.ctx.server.robot_state['head_pose']['yaw'] = math.radians(30)
        result = self.run_search(span_degrees=30)
        self.assertEqual([round(v['actual_body_yaw_degrees']) for v in result['views']], [50, 20, -10])
        self.assertEqual([round(v['actual_camera_yaw_degrees']) for v in result['views']], [60, 30, 0])
        self.assertAlmostEqual(math.degrees(result['motion']['actual_state']['body_yaw']), 20)

    def test_absolute_body_limit_rejected_before_motion_or_capture(self):
        self.ctx.ctx.server.robot_state['body_yaw'] = math.radians(100)
        self.ctx.ctx.server.robot_state['head_pose']['yaw'] = math.radians(100)
        with self.assertRaisesRegex(bridge.BridgeError, 'body yaw'):
            self.run_search()
        self.assertEqual(self.ctx.ctx.posts(), [])
        self.assertEqual(self.ctx.frames, [])
        self.assertEqual(extras.scan_metadata()['phase'], 'failed_or_interrupted')

    def test_mechanical_wake_is_allowed_only_for_this_search_without_starting_voice(self):
        self.ctx.ctx.server.robot_state['head_pose']['z'] = -.044
        self.ctx.ctx.server.robot_state['antennas_position'] = [-3.05, 3.05]
        result = self.run_search(target='人', target_kind='person')
        self.assertEqual(self.ctx.ctx.posts()[0][1], '/api/move/play/wake_up')
        self.assertTrue(result['mechanical_wake_performed'])
        self.assertEqual(len(self.ctx.frames), 3)
        self.assertTrue(all(not c.args for c in self.ctx.gateway.request.call_args_list))

    def test_explicit_no_wake_and_busy_voice_or_local_game_never_move(self):
        self.ctx.ctx.server.robot_state['head_pose']['z'] = -.044
        with self.assertRaisesRegex(bridge.BridgeError, 'asleep'):
            self.run_search(wake_if_needed=False)
        self.ctx.ctx.server.robot_state['head_pose']['z'] = 0
        for state in ({**idle_voice(), 'state': 'conversation'},
                      {**idle_voice(), 'local_game': {'active': True}}):
            self.ctx.gateway.request.side_effect = None
            self.ctx.gateway.request.return_value = state
            with self.assertRaisesRegex(bridge.BridgeError, 'busy'):
                self.run_search()
        self.assertEqual(self.ctx.ctx.posts(), [])

    def test_capture_failure_keeps_partial_evidence_and_never_returns_or_retakes(self):
        def capture(*, scan):
            if self.ctx.frames:
                raise bridge.BridgeError('camera unavailable')
            return self.ctx.capture(scan=scan)
        with self.assertRaisesRegex(bridge.BridgeError, 'camera unavailable'):
            search.execute(self.ctx.ctx.robot, {'target': '人'}, capture)
        meta = extras.scan_metadata()
        self.assertEqual(len(meta['views']), 1)
        self.assertEqual(len(self.ctx.ctx.posts()), 2)
        self.assertFalse(meta['returned_to_original_pose'])
        self.assertIsNone(meta['recognition']['found'])

    def test_return_blocked_after_three_photos_preserves_all_evidence(self):
        def state(body=None):
            value = idle_voice()
            if len(self.ctx.ctx.posts()) == 4:
                value['capabilities']['motion_busy'] = True
            return value
        self.ctx.gateway.request.side_effect = state
        with self.assertRaises(extras.SurveyInterrupted) as caught:
            self.run_search()
        payload = caught.exception.payload
        self.assertEqual(len(payload['views']), 3)
        self.assertTrue(payload['capture_completed'])
        self.assertFalse(payload['completed'])
        self.assertEqual(payload['blockers'], {'motion_busy': True})
        self.assertEqual(len(payload['motion']['steps']), 3)
        self.assertEqual(len(payload['motion']['move_requests']), 4)
        self.assertTrue(payload['motion']['return_attempted'])
        self.assertIn('cached_photos=3/3', str(caught.exception))
        for view in extras.VIEWS:
            photo = gadget.execute('camera.capture', {'scan_id': payload['scan_id'], 'view': view})
            self.assertEqual(photo['view'], view)
        self.assertEqual(len(self.ctx.ctx.posts()), 4)
        self.assertEqual(len(self.ctx.frames), 3)

    def test_guard_after_frame_read_keeps_that_frame_with_unverified_pose(self):
        def capture(*, scan):
            photo = self.ctx.capture(scan=scan)
            value = idle_voice(); value['state'] = 'conversation'
            self.ctx.gateway.request.side_effect = None
            self.ctx.gateway.request.return_value = value
            return photo
        with self.assertRaises(extras.SurveyInterrupted) as caught:
            search.execute(self.ctx.ctx.robot, {'target': '人'}, capture)
        payload = caught.exception.payload
        self.assertEqual(len(payload['views']), 1)
        self.assertFalse(payload['views'][0]['pose_attribution_verified'])
        self.assertEqual(payload['blockers'], {'voice_state': 'conversation'})
        photo = gadget.execute('camera.capture', {'scan_id': payload['scan_id'], 'view': 'left'})
        self.assertEqual(photo['photo_id'], self.ctx.frames[0]['photo_id'])
        self.assertEqual(len(self.ctx.ctx.posts()), 1)
        self.assertEqual(len(self.ctx.frames), 1)

    def test_wake_interrupted_keeps_submitted_wake_without_claiming_no_movement(self):
        self.ctx.ctx.server.robot_state['head_pose']['z'] = -.044
        def state(body=None):
            value = idle_voice()
            if self.ctx.ctx.posts():
                value['state'] = 'conversation'
            return value
        self.ctx.gateway.request.side_effect = state
        with self.assertRaises(extras.SurveyInterrupted) as caught:
            self.run_search()
        payload = caught.exception.payload
        self.assertEqual(payload['stage'], 'mechanical_wake')
        self.assertEqual(payload['wake_motion']['move_requests'][0]['state'], 'submitted')
        self.assertEqual(payload['views'], [])
        self.assertEqual(len(self.ctx.ctx.posts()), 1)

    def test_target_and_parameters_are_data_and_validated_before_motion(self):
        for args in ({'target': ''}, {'target': 'x' * 121}, {'target': []},
                     {'target': '人', 'target_kind': 'face_identity'},
                     {'target': '杯子', 'span_degrees': 46},
                     {'target': '杯子', 'wake_if_needed': 1},
                     {'target': '杯子', 'execute': 'anything'}):
            with self.subTest(args=args), self.assertRaises(bridge.BridgeError):
                search.execute(self.ctx.ctx.robot, args, self.ctx.capture)
        self.assertEqual(self.ctx.ctx.posts(), [])


class SearchJournalTests(unittest.IsolatedAsyncioTestCase):
    async def test_original_invoke_id_durable_duplicate_and_conflict_never_recapture(self):
        with tempfile.TemporaryDirectory() as tmp:
            executor = Mock()
            executor.run.return_value = {'ok': True, 'payload': {'scan_id': 'a' * 32, 'completed': True, 'views': [{}, {}, {}]}}
            ctl = search.SearchController(executor, Path(tmp) / 'ops.sqlite3')
            class Base:
                async def send(self, message): self.sent = message
            session = search.build_search_session(Base, ctl)()
            await session._invoke({'id': 'original-id', 'command': search.COMMAND, 'params': {'target': '杯子'}})
            self.assertEqual(session.sent['payload']['operation']['request_id'], 'original-id')
            second = search.SearchController(executor, Path(tmp) / 'ops.sqlite3').execute('original-id', {'target': '杯子'})
            self.assertTrue(second['payload']['operation']['duplicate'])
            self.assertFalse(ctl.execute('original-id', {'target': '人'})['ok'])
            self.assertEqual(executor.run.call_count, 1)

    async def test_unknown_execution_is_retained_without_replay(self):
        with tempfile.TemporaryDirectory() as tmp:
            executor = Mock(); executor.run.side_effect = TimeoutError()
            ctl = search.SearchController(executor, Path(tmp) / 'ops.sqlite3')
            first = ctl.execute('unknown-id', {'target': '杯子'})
            self.assertEqual(first['payload']['operation']['status'], 'unknown')
            self.assertFalse(ctl.execute('unknown-id', {'target': '杯子'})['ok'])
            self.assertEqual(executor.run.call_count, 1)

    async def test_failed_return_with_three_photos_survives_durable_duplicate(self):
        with tempfile.TemporaryDirectory() as tmp:
            executor = Mock()
            executor.run.return_value = {'ok': False, 'error': 'return blocked', 'payload': {
                'scan_id': 'a' * 32, 'completed': False, 'capture_completed': True,
                'views': [{'view': v} for v in extras.VIEWS], 'blockers': {'motion_busy': True}}}
            ctl = search.SearchController(executor, Path(tmp) / 'ops.sqlite3')
            first = ctl.execute('partial-id', {'target': '人'})
            second = search.SearchController(executor, Path(tmp) / 'ops.sqlite3').execute('partial-id', {'target': '人'})
            for value in (first, second):
                self.assertFalse(value['ok'])
                self.assertTrue(value['payload']['capture_completed'])
                self.assertTrue(value['payload']['operation']['evidence']['capture_completed'])
                self.assertEqual(len(value['payload']['views']), 3)
                self.assertEqual(value['error'], 'return blocked')
            self.assertTrue(second['payload']['operation']['duplicate'])
            self.assertEqual(executor.run.call_count, 1)
