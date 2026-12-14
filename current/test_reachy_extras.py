"""Exercise new capability boundaries and survey over the HTTP daemon fixture.

Camera frames and voice status are simulated; these tests are not physical
motion, vision accuracy, microphone, speaker or mobile UI acceptance.
"""
import base64
import hashlib
import json
import math
from pathlib import Path
import subprocess
import time
import unittest
from unittest.mock import Mock, patch

import reachy_bridge as bridge
import reachy_extras as extras
import reachy_gadget as gadget
import test_reachy_motion as motion_fixture


def idle_voice():
    return {'state': 'standby', 'control_connected': True, 'media_connected': True,
            'capabilities': {'posture': 'resting', 'motion_busy': False,
                             'dance': {'state': 'idle'}}}


class ExtrasTests(unittest.TestCase):
    def setUp(self):
        self.ctx = motion_fixture.MotionTests()
        self.ctx.setUp()
        self.addCleanup(self.ctx.doCleanups)
        self.addCleanup(self.ctx.tearDown)
        self.gateway = Mock()
        self.gateway.request.side_effect = lambda body=None: idle_voice()
        self.gp = patch.object(extras, 'Gateway', return_value=self.gateway)
        self.gp.start()
        self.addCleanup(self.gp.stop)
        self.frames = []

    def capture(self, *, scan):
        self.assertTrue(scan)
        raw = b'\xff\xd8frame-' + str(len(self.frames)).encode() + b'\xff\xd9'
        photo = {'format': 'jpeg-base64', 'data_base64': base64.b64encode(raw).decode(),
                 'sha256': hashlib.sha256(raw).hexdigest(), 'width': 960, 'height': 540,
                 'photo_id': str(len(self.frames)), 'captured_at': 'test-read-completion'}
        self.frames.append(photo)
        return photo

    def execute(self, command, params):
        return extras.execute(command, params, self.ctx.robot, capture_photo=self.capture,
                              read_photo=gadget.read_saved_photo, all_commands=gadget.COMMAND_SPECS)

    def test_catalogue_is_read_only_and_includes_all_commands(self):
        result = self.execute('reachy.capabilities', {})
        self.assertEqual(len(result['commands']), 51)
        self.assertIn('reachy.scan.photo', result['commands'])
        self.assertEqual(self.ctx.server.requests, [])
        self.gateway.request.assert_not_called()

    def test_complete_survey_has_three_distinct_cached_images_and_return(self):
        result = self.execute('reachy.scan', {})
        self.assertTrue(result['completed'])
        self.assertTrue(result['returned_to_original_pose'])
        self.assertEqual(len(self.ctx.posts()), 4)
        self.assertEqual([v['view'] for v in result['views']], list(extras.VIEWS))
        self.assertEqual(len(self.frames), 3)
        for view, original in zip(extras.VIEWS, self.frames):
            photo = self.execute('reachy.scan.photo', {'scan_id': result['scan_id'], 'view': view})
            self.assertEqual(photo['data_base64'], original['data_base64'])
            self.assertEqual(photo['view'], view)
            self.assertTrue(photo['reused'])
            self.assertFalse(photo['exposure_timestamp_verified'])
        self.assertEqual(len(self.ctx.posts()), 4)
        self.assertEqual(len(self.frames), 3)

    def test_survey_read_missing_expired_corrupt_never_moves_or_retakes(self):
        with self.assertRaisesRegex(bridge.BridgeError, 'missing/expired'):
            self.execute('reachy.scan.photo', {'scan_id': 'a' * 32, 'view': 'left'})
        self.assertEqual(self.ctx.posts(), [])
        result = self.execute('reachy.scan', {})
        p = bridge.STATE / 'scan-cache/left.json'
        corrupt = json.loads(p.read_text())
        corrupt['sha256'] = '0' * 64
        bridge.atomic_json(p, corrupt)
        with self.assertRaisesRegex(bridge.BridgeError, 'validation'):
            self.execute('reachy.scan.photo', {'scan_id': result['scan_id'], 'view': 'left'})
        meta = extras.scan_metadata()
        meta['created_at_unix'] = time.time() - extras.SCAN_TTL - 1
        bridge.atomic_json(bridge.STATE / 'last-scan.json', meta)
        with self.assertRaisesRegex(bridge.BridgeError, 'expired'):
            self.execute('reachy.scan.photo', {'scan_id': result['scan_id'], 'view': 'right'})
        self.assertEqual(len(self.frames), 3)
        self.assertEqual(len(self.ctx.posts()), 4)

    def test_standard_camera_image_command_can_read_each_survey_view_without_retaking(self):
        result = self.execute('reachy.scan', {})
        with patch.object(bridge, 'Robot') as robot, patch.object(subprocess, 'run') as helper:
            for view, original in zip(extras.VIEWS, self.frames):
                photo = gadget.execute('camera.capture', {'scan_id': result['scan_id'], 'view': view})
                self.assertEqual(photo['format'], 'jpeg-base64')
                self.assertEqual(photo['data_base64'], original['data_base64'])
                self.assertTrue(photo['reused'])
            with self.assertRaisesRegex(bridge.BridgeError, 'requires only'):
                gadget.execute('camera.capture', {'view': 'left'})
            with self.assertRaisesRegex(bridge.BridgeError, 'requires only'):
                gadget.execute('camera.capture', {'scan_id': result['scan_id'], 'view': 'left', 'reuse_last': True})
            robot.assert_not_called()
            helper.assert_not_called()

    def test_capture_failure_stops_survey_without_return_retry_or_replacement(self):
        first = self.capture
        def capture(*, scan):
            if self.frames:
                raise bridge.BridgeError('Camera unavailable')
            return first(scan=scan)
        with self.assertRaisesRegex(bridge.BridgeError, 'Camera unavailable'):
            extras.survey(self.ctx.robot, {}, capture)
        self.assertEqual(len(self.ctx.posts()), 2)
        meta = extras.scan_metadata()
        self.assertFalse(meta['completed'])
        self.assertEqual(meta['phase'], 'failed_or_interrupted')
        self.assertEqual(len(meta['views']), 1)
        cached = self.execute('reachy.scan.photo', {'scan_id': meta['scan_id'], 'view': 'left'})
        self.assertEqual(cached['photo_id'], '0')
        with self.assertRaisesRegex(bridge.BridgeError, 'not captured'):
            self.execute('reachy.scan.photo', {'scan_id': meta['scan_id'], 'view': 'right'})

    def test_cancellation_during_frame_read_prevents_later_moves(self):
        def capture(*, scan):
            active = json.loads((bridge.STATE / 'active.json').read_text())
            (bridge.STATE / (active['run_id'] + '.cancel')).touch()
            return self.capture(scan=scan)
        with self.assertRaisesRegex(bridge.BridgeError, 'cancelled'):
            extras.survey(self.ctx.robot, {}, capture)
        self.assertEqual(len(self.ctx.posts()), 1)
        self.assertEqual(len(self.frames), 1)

    def test_voice_active_blocks_independent_survey_before_any_move(self):
        value = idle_voice()
        value['state'] = 'conversation'
        self.gateway.request.side_effect = None
        self.gateway.request.return_value = value
        with self.assertRaisesRegex(bridge.BridgeError, 'busy'):
            self.execute('reachy.scan', {})
        self.assertEqual(self.ctx.server.requests, [])
        self.assertEqual(self.frames, [])

    def test_standby_raw_vad_is_not_voice_controller_ownership(self):
        value = idle_voice(); value['speech_active'] = True
        self.gateway.request.side_effect = None
        self.gateway.request.return_value = value
        result = self.execute('reachy.scan', {})
        self.assertTrue(result['completed'])
        self.assertEqual(len(self.frames), 3)

    def test_voice_upload_or_playback_still_blocks_even_when_standby(self):
        for flag in ('capture_started', 'speaker_playing'):
            value = idle_voice(); value[flag] = True
            self.gateway.request.side_effect = None
            self.gateway.request.return_value = value
            with self.subTest(flag=flag), self.assertRaises(extras.ControllerBlocked) as caught:
                extras.IdleGuard(self.gateway)()
            self.assertEqual(caught.exception.blockers, {flag: True})
        self.assertEqual(self.ctx.posts(), [])

    def test_voice_waking_mid_move_stops_next_steps(self):
        count = 0
        def state(body=None):
            nonlocal count
            count += 1
            value = idle_voice()
            if count >= 3:
                value['state'] = 'conversation'
            return value
        self.gateway.request.side_effect = state
        with self.assertRaisesRegex(bridge.BridgeError, 'busy'):
            self.execute('reachy.scan', {})
        self.assertEqual(len(self.ctx.posts()), 1)
        self.assertEqual(self.frames, [])

    def test_gross_pose_error_stops_before_photo(self):
        self.ctx.server.yaw_error = 16
        with self.assertRaisesRegex(bridge.BridgeError, 'Gross tracking deviation'):
            self.execute('reachy.scan', {})
        self.assertEqual(len(self.ctx.posts()), 1)
        self.assertEqual(self.frames, [])

    def test_pose_drift_while_reading_frame_is_reported_as_unverified(self):
        def capture(*, scan):
            self.ctx.server.robot_state['head_pose']['yaw'] -= math.radians(7)
            return self.capture(scan=scan)
        result = extras.survey(self.ctx.robot, {}, capture)
        self.assertTrue(result['completed'])
        self.assertTrue(all(not v['pose_accuracy_verified'] for v in result['views']))

    def test_native_dance_uses_original_owner_and_started_is_not_complete(self):
        value = idle_voice()
        value['capabilities']['posture'] = 'awake'
        def reply(body=None):
            if body is not None:
                self.assertEqual(body, {'action': 'dance', 'move': 'routine_gentle', 'repeat': 1})
                value['capabilities']['dance'] = {'state': 'running'}
            return value
        self.gateway.request.side_effect = reply
        result = self.execute('reachy.dance', {'action': 'start'})
        self.assertFalse(result['completed'])
        self.assertEqual(result['owner'], 'reachy-gateway')
        self.assertEqual(result['physical_observation'], 'not_observed')
        self.assertEqual(self.ctx.posts(), [])

    def test_sleeping_robot_dance_rejected_without_auto_wake(self):
        self.ctx.server.robot_state['head_pose']['z'] = -.044
        with self.assertRaisesRegex(bridge.BridgeError, 'asleep'):
            self.execute('reachy.dance', {'action': 'start'})
        self.gateway.request.assert_not_called()
        self.assertEqual(self.ctx.posts(), [])

    def test_long_dance_uses_native_owner_with_finite_progress(self):
        value = idle_voice()
        value['capabilities']['posture'] = 'awake'
        def reply(body=None):
            if body is not None:
                self.assertEqual(body, {'action': 'dance', 'move': 'energy_60', 'repeat': 1})
                value['capabilities']['dance'] = {'state': 'running', 'dance_id': 'one-job',
                    'segments_completed': 0, 'segments_total': 4}
            return value
        self.gateway.request.side_effect = reply
        result = self.execute('reachy.dance', {'action': 'start', 'move': 'energy_60'})
        self.assertEqual(result['dance']['dance_id'], 'one-job')
        self.assertFalse(result['completed'])
        self.assertEqual(self.ctx.posts(), [])

    def test_long_dance_repeat_is_rejected_before_dispatch(self):
        with self.assertRaisesRegex(bridge.BridgeError, 'run once'):
            self.execute('reachy.dance', {'action': 'start', 'move': 'energy_60', 'repeat': 2})
        self.gateway.request.assert_not_called()

    def test_dance_stop_calls_only_original_dance_stop(self):
        value = idle_voice()
        value['capabilities']['dance'] = {'state': 'cancelled'}
        self.gateway.request.side_effect = None
        self.gateway.request.return_value = value
        result = self.execute('reachy.dance', {'action': 'stop'})
        self.gateway.request.assert_called_once_with({'action': 'stop_dance'})
        self.assertFalse(result['completed'])
        self.assertEqual(self.ctx.posts(), [])

    def test_voice_status_filters_connection_ids_and_never_uploads_audio(self):
        value = {**idle_voice(), 'control_session_id': 'private-fixture', 'wake_phrase': '悟空悟空'}
        self.gateway.request.side_effect = None
        self.gateway.request.return_value = value
        result = self.execute('reachy.voice', {'action': 'status'})
        self.assertNotIn('control_session_id', result)
        self.gateway.request.assert_called_once_with()
        self.assertEqual(self.ctx.server.requests, [])

    def test_explicit_voice_session_routes_to_gateway_not_mechanical_wake(self):
        self.execute('reachy.voice', {'action': 'start', 'confirm': True})
        self.gateway.request.assert_called_once_with({'action': 'wake'})
        self.assertEqual(self.ctx.posts(), [])

    def test_tracking_off_is_specific_and_enabled_does_not_claim_following(self):
        value = idle_voice()
        value['capabilities']['head_tracking'] = {'enabled': False, 'following_face': False}
        self.gateway.request.side_effect = None
        self.gateway.request.return_value = value
        result = self.execute('reachy.tracking', {'action': 'stop'})
        self.gateway.request.assert_called_once_with({'action': 'tracking_off'})
        self.assertFalse(result['tracking']['following_face'])
        self.assertFalse(result['identity_recognition'])
        self.assertEqual(self.ctx.posts(), [])

    def test_volume_readback_is_truth_even_if_requested_value_was_not_applied(self):
        robot = Mock()
        robot.get.return_value = {'volume': 25}
        result = extras.execute('reachy.volume', {'action': 'set', 'percent': 30}, robot,
            capture_photo=self.capture, read_photo=gadget.read_saved_photo, all_commands=gadget.COMMAND_SPECS)
        self.assertFalse(result['verified'])
        self.assertEqual(result['percent'], 25)
        robot.post.assert_called_once_with('/api/volume/set', {'volume': 30})
        robot.get.assert_called_once_with('/api/volume/current')

    def test_parameter_rejection_precedes_any_subprocess_or_gateway_request(self):
        cases = [('reachy.scan', {'span_degrees': n}) for n in (True, 14, 46, float('nan'))]
        cases += [('reachy.dance', {'action': 'start', 'repeat': n}) for n in (True, 0, 3, 1.0)]
        cases += [('reachy.voice', {'action': 'start'}), ('reachy.voice', {'action': 'stop', 'confirm': 1}),
                  ('reachy.voice', {'action': 'status', 'confirm': True}),
                  ('reachy.scan.photo', {'scan_id': '../outside', 'view': 'left'}),
                  ('reachy.volume', {'action': 'set', 'percent': True}),
                  ('reachy.volume', {'action': 'get', 'percent': 0}),
                  ('reachy.dance', {'action': 'stop', 'move': 'routine'}),
                  ('reachy.tracking', {'action': 'start'}),
                  ('reachy.emote', {'emotion': 'arbitrary-script'})]
        with patch.object(subprocess, 'run') as child:
            for command, params in cases:
                with self.subTest(command=command, params=params):
                    self.assertFalse(gadget.ReachyExecutor().run(command, params)['ok'])
            child.assert_not_called()
        self.gateway.request.assert_not_called()

    def test_survey_capture_keeps_single_front_photo_cache_unchanged(self):
        original = {'sentinel': 'front-photo'}
        bridge.atomic_json(bridge.STATE / 'last-photo.json', original)
        photo = self.capture(scan=True)
        helper = {**photo, 'ok': True}
        completed = subprocess.CompletedProcess([], 0, json.dumps(helper).encode(), b'')
        with patch.object(subprocess, 'run', return_value=completed) as child:
            gadget.capture_photo(scan=True)
            self.assertEqual(child.call_args.args[0][-1], '--gadget-scan')
        self.assertEqual(json.loads((bridge.STATE / 'last-photo.json').read_text()), original)


if __name__ == '__main__':
    unittest.main()
