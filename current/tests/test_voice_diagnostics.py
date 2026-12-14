"""Pure local diagnostics tests; transport is mocked, with no socket or device."""
import asyncio
from copy import deepcopy
import io
import json
import os
from pathlib import Path
import sqlite3
import tempfile
import time
import unittest
import urllib.error
from unittest.mock import Mock, patch

from impo_devices.core import Controller, DeviceError, Journal, Registry, utc
from impo_devices.lifelike_network import AUDIO_EPOCH_SEMANTICS, LifeLikeNetworkProvider
from impo_devices.runtime import _operation_error, build_session_class


SCOPE = {key: 'synthetic-' + key for key in
         ('source_node_id', 'user_id', 'tenant_id', 'product_id', 'device_id', 'robot_device_id')}


def context():
    return {**SCOPE, 'online': True, 'session_id': 'synthetic-session',
            'connection_epoch': 7, 'catalog_version': '', 'last_seen_at': utc(), 'observed_at': utc(),
            'voice_context_version': 'a' * 64, 'audio_epoch': 1, 'media_epoch': 3,
            'session_generation': 2, 'coordinator_epoch': 4, 'voice_enabled': True,
            'say_supported': True, 'busy': False, 'max_text_runes': 80, 'max_text_bytes': 320,
            'max_deadline_seconds': 20, 'audio_epoch_semantics': AUDIO_EPOCH_SEMANTICS,
            'cold_idle_supported': True,
            'capabilities': {key: True for key in ('pcm_stream_playback', 'media_websocket',
                'playback_feedback', 'urgent_playback_stop', 'playback_feedback_control')},
            'readiness': {'canonical_audio_epoch': 0, 'retired_audio_epoch': 1,
                'capture_active': False, 'audio_awaiting': False, 'audio_started': False,
                'standalone_admissible': False, 'external_standalone': False, 'debug_voice_blocked': False,
                'quiet_voice_blocked': False,
                'external_input_fence': 3, 'session_state': 'ENDED', 'control_state': 'UP',
                'control_epoch': 7, 'media_state': 'UP', 'media_epoch': 3}}


class VoiceDiagnosticsTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.provider = LifeLikeNetworkProvider({**SCOPE, 'owner_ref': 'synthetic-owner',
            'provider_state_path': str(self.root / 'network.sqlite3'),
            'base_url': 'https://synthetic.invalid', 'voice_enabled': True}, 'synthetic-chip')
        self.current = context()
        self.provider._http = Mock(side_effect=self.read_context)
        self.provider.verify_voice_capability(time.time() + 2)
        self.provider._http.reset_mock()
        self.provider._prepare = Mock(side_effect=AssertionError('preflight must not prepare or dispatch'))

    def read_context(self, method, suffix, deadline, body=None, *, voice=False):
        self.assertEqual((method, suffix, body, voice), ('GET', '/context', None, True))
        return deepcopy(self.current)

    def say(self, request='synthetic-new-invoke'):
        return self.provider.execute('speaker.say', {'text': '合成测试'}, request_id=request,
                                     deadline=time.time() + 10)

    def assert_no_action(self):
        self.provider._prepare.assert_not_called()
        with sqlite3.connect(self.provider.path) as db:
            self.assertEqual(db.execute('SELECT count(*) FROM network_operations').fetchone()[0], 0)

    def test_refusal_preserves_fresh_readiness_and_epochs_without_preparing_action(self):
        self.current.update(say_supported=False, say_unavailable_reason='session_not_active',
                            token='SYNTHETIC_SECRET_TOKEN', transcript='PRIVATE_TRANSCRIPT')
        self.current['readiness'].update(token='SYNTHETIC_SECRET_TOKEN', user_id='PRIVATE_USER_SCOPE')
        device = {'id': 'arcs-mini', 'owner_ref': 'synthetic-owner', 'physical_device_id': 'synthetic-chip',
                  'enabled': True, 'commands': ['speaker.say']}
        controller = Controller(Registry([device]), Journal(self.root / 'core.sqlite3'), {'arcs-mini': self.provider})
        result = controller.execute('arcs-mini', 'arcs-mini', 'speaker.say', {'text': '合成测试'},
                                    'synthetic-new-invoke', time.time() + 10)
        self.assertEqual(result['status'], 'unsupported')
        self.assertTrue(result['evidence']['not_dispatched'])
        self.assertEqual(result['evidence']['reason'], 'unsupported_voice_contract')
        diagnostic = result['evidence']['voice_context_diagnostic']
        self.assertEqual(diagnostic['say_unavailable_reason'], 'session_not_active')
        self.assertEqual(diagnostic['session_id'], 'synthetic-session')
        self.assertEqual([diagnostic[k] for k in ('audio_epoch', 'media_epoch', 'connection_epoch')], [1, 3, 7])
        self.assertEqual(diagnostic['readiness'], context()['readiness'])
        encoded = json.dumps(diagnostic)
        for private in ('SYNTHETIC_SECRET_TOKEN', 'PRIVATE_TRANSCRIPT', 'PRIVATE_USER_SCOPE', '合成测试', *SCOPE):
            self.assertNotIn(private, encoded)
        for key in ('gateway_action_id', 'project_request_id', 'delivery_id'):
            self.assertNotIn(key, result['evidence'])
        self.current['readiness']['session_state'] = 'ACTIVE'
        duplicate = controller.execute('arcs-mini', 'arcs-mini', 'speaker.say', {'text': '合成测试'},
                                       'synthetic-new-invoke', time.time() + 10)
        self.assertTrue(duplicate['duplicate'])
        self.assertEqual(duplicate['evidence']['voice_context_diagnostic'], diagnostic)
        self.assertEqual(self.provider._http.call_count, 1)
        self.assert_no_action()

    def test_diagnostic_projection_rejects_unknown_fields_reasons_and_malformed_values(self):
        self.current.update(say_supported=False, say_unavailable_reason='PRIVATE_SECRET',
                            session_id='secret\nheader', audio_epoch=True, token='PRIVATE_SECRET')
        self.current['readiness'].update(canonical_audio_epoch=True, retired_audio_epoch='secret',
            capture_active=1, session_state='PRIVATE_SECRET', control_epoch=-1, media_epoch=2**65,
            external_input_fence={'token': 'PRIVATE_SECRET'}, quiet_voice_blocked='PRIVATE_SECRET', unknown='PRIVATE_SECRET')
        self.current['capabilities'].update(unknown='PRIVATE_SECRET', media_websocket=1)
        state, evidence = self.say()
        self.assertEqual(state, 'failed')
        diagnostic = evidence['voice_context_diagnostic']
        for key in ('say_unavailable_reason', 'session_id', 'audio_epoch', 'token'):
            self.assertNotIn(key, diagnostic)
        for key in ('canonical_audio_epoch', 'retired_audio_epoch', 'capture_active', 'session_state',
                    'control_epoch', 'media_epoch', 'external_input_fence', 'quiet_voice_blocked', 'unknown'):
            self.assertNotIn(key, diagnostic['readiness'])
        self.assertNotIn('media_websocket', diagnostic['capabilities'])
        self.assertNotIn('PRIVATE_SECRET', json.dumps(diagnostic))
        self.assert_no_action()

    def test_scope_or_freshness_failure_does_not_copy_session_diagnostics(self):
        variants = ({'user_id': 'other-private-scope'}, {'observed_at': utc(time.time() - 30)},
                    {'last_seen_at': utc(time.time() - 3600)})
        for index, change in enumerate(variants):
            with self.subTest(index=index):
                self.current = dict(context(), say_supported=False, **change)
                state, evidence = self.say('synthetic-refused-' + str(index))
                self.assertEqual(state, 'failed')
                self.assertTrue(evidence['not_dispatched'])
                self.assertNotIn('voice_context_diagnostic', evidence)
        self.assert_no_action()

    def test_existing_strict_busy_disabled_and_capability_conditions_still_reject(self):
        variants = (({'busy': True}, 'failed', 'voice_busy'),
                    ({'voice_enabled': False}, 'unsupported', 'unsupported_voice_contract'),
                    ({'say_supported': False}, 'unsupported', 'unsupported_voice_contract'))
        for index, (change, expected, reason) in enumerate(variants):
            with self.subTest(index=index):
                self.current = dict(context(), **change)
                state, evidence = self.say('synthetic-strict-' + str(index))
                self.assertEqual((state, evidence['reason']), (expected, reason))
                self.assertTrue(evidence['not_dispatched'])
        self.assertEqual(self.provider._http.call_count, len(variants))
        self.assert_no_action()

    def test_formal_standalone_readiness_debug_and_quiet_reasons_remain_diagnostic_only(self):
        for reason in ('debug_voice_blocked', 'quiet_voice_blocked'):
            self.current.update(say_supported=False, say_unavailable_reason=reason)
            self.current['readiness'].update(standalone_admissible=True, external_standalone=False,
                                            debug_voice_blocked=False, quiet_voice_blocked=False)
            self.current['readiness'][reason] = True
            state, evidence = self.say('synthetic-' + reason)
            self.assertEqual(state, 'unsupported')
            diagnostic = evidence['voice_context_diagnostic']
            self.assertEqual(diagnostic['say_unavailable_reason'], reason)
            for key, expected in (('standalone_admissible', True), ('external_standalone', False), (reason, True)):
                self.assertIs(diagnostic['readiness'][key], expected)
        self.assert_no_action()

    def test_actual_protected_get_503_error_reason_reaches_visible_failure_without_dispatch(self):
        # Exercise the production HTTPError decoder with a fake opener, rather
        # than bypassing its reason/current-request flag mapping with _http.
        self.provider._http = LifeLikeNetworkProvider._http.__get__(self.provider)
        body = json.dumps({'error': 'capability_unavailable', 'not_dispatched': True}).encode()
        error = urllib.error.HTTPError('https://synthetic.invalid/context', 503, 'synthetic', {}, io.BytesIO(body))
        self.provider.opener.open = Mock(side_effect=error)
        with patch.dict(os.environ, {'REPLACE_WITH_PRIVATE_CREDENTIAL': 'SYNTHETIC_LOCAL_TOKEN'}):
            state, evidence = self.say()
        self.assertEqual((state, evidence['reason'], evidence['gateway_error']), ('failed', 'capability_unavailable', None))
        self.assertEqual(evidence['http_status'], 503)
        self.assertTrue(evidence['current_http_request_not_dispatched'])
        self.assertTrue(evidence['not_dispatched'])
        self.assertNotIn('voice_context_diagnostic', evidence)
        request = self.provider.opener.open.call_args.args[0]
        self.assertEqual(request.get_method(), 'GET')
        self.assertEqual(self.provider.opener.open.call_count, 1)
        visible = _operation_error(state, evidence, 'synthetic-new-invoke')
        self.assertIn('reason=capability_unavailable', visible)
        self.assertIn('invoke_id=synthetic-new-invoke', visible)
        self.assertIn('not_dispatched=true', visible)
        self.assertNotIn('gateway_action_id', visible)
        self.assertNotIn('SYNTHETIC_LOCAL_TOKEN', visible)
        self.assert_no_action()


class RestrictedErrorTests(unittest.TestCase):
    def result(self, payload=None, error=None, invoke='synthetic-current-invoke'):
        class Base:
            def __init__(self, **kwargs):
                self._invokes = asyncio.Semaphore(1)
                self.sent = []
            async def send(self, message):
                self.sent.append(message)
        Session = build_session_class(Base)
        controller = Mock()
        controller.execute = Mock(side_effect=error, return_value=payload)
        async def scenario():
            session = Session(controller=controller, source='arcs-mini', state_path=Path('unused-local-state'))
            await session._invoke({'id': invoke, 'command': 'speaker.say', 'params': {'text': 'PRIVATE_PHRASE'}})
            return session.sent
        sent = asyncio.run(scenario())
        self.assertEqual(controller.execute.call_count, 1)
        self.assertEqual(len(sent), 1)
        return sent[0]

    def test_fresh_preflight_error_contains_current_invoke_and_not_dispatched_no_action_id(self):
        payload = {'status': 'unsupported', 'request_id': 'synthetic-current-invoke', 'evidence': {
            'reason': 'unsupported_voice_contract', 'not_dispatched': True,
            'voice_context_diagnostic': {'say_unavailable_reason': 'session_not_active'},
            'token': 'PRIVATE_TOKEN', 'user_id': 'PRIVATE_SCOPE', 'text': 'PRIVATE_PHRASE'}}
        result = self.result(payload)
        self.assertFalse(result['ok'])
        self.assertEqual(result['payload'], payload)
        for part in ('state: unsupported', 'reason=unsupported_voice_contract',
                     'invoke_id=synthetic-current-invoke', 'not_dispatched=true',
                     'say_unavailable_reason=session_not_active'):
            self.assertIn(part, result['error'])
        for private in ('gateway_action_id', 'PRIVATE_TOKEN', 'PRIVATE_SCOPE', 'PRIVATE_PHRASE'):
            self.assertNotIn(private, result['error'])
        payload['evidence']['voice_context_diagnostic']['say_unavailable_reason'] = 'debug_voice_blocked'
        self.assertIn('say_unavailable_reason=debug_voice_blocked', self.result(payload)['error'])
        payload['evidence']['voice_context_diagnostic']['say_unavailable_reason'] = 'quiet_voice_blocked'
        self.assertIn('say_unavailable_reason=quiet_voice_blocked', self.result(payload)['error'])

    def test_existing_action_id_and_unknown_dispatch_are_reported_without_new_ids(self):
        result = self.result({'status': 'unknown', 'evidence': {'reason': 'dispatch_outcome_unknown',
            'not_dispatched': None, 'gateway_action_id': 'existing-action', 'project_request_id': 'existing-project'}})
        self.assertIn('not_dispatched=unknown', result['error'])
        self.assertIn('gateway_action_id=existing-action', result['error'])
        self.assertIn('project_request_id=existing-project', result['error'])
        self.assertNotIn('not_dispatched=true', result['error'])
        for reason in ('capability_unavailable', 'speech_unavailable', 'voice_context_changed', 'epoch_changed',
                       'network_device_offline', 'network_not_dispatched', 'network_result_unknown', 'boot_changed'):
            payload = {'status': 'failed', 'evidence': {'reason': reason, 'not_dispatched': True}}
            self.assertIn('reason=' + reason, self.result(payload)['error'])

    def test_success_is_preserved_and_other_failures_do_not_leak_exception_or_arbitrary_text(self):
        success = self.result({'status': 'completed', 'evidence': {'execution_completed': True}}, invoke='older-success')
        self.assertTrue(success['ok'])
        self.assertNotIn('error', success)
        for error in (DeviceError('invalid_parameters', 'PRIVATE_PHRASE PRIVATE_TOKEN'),
                      ValueError('PRIVATE_TOKEN')):
            with self.subTest(error=type(error).__name__):
                result = self.result(error=error)
                self.assertFalse(result['ok'])
                self.assertIn('invoke_id=synthetic-current-invoke', result['error'])
                self.assertIn('not_dispatched=unknown', result['error'])
                self.assertNotIn('PRIVATE_', result['error'])
        result = self.result({'status': 'failed', 'evidence': {'reason': 'private_token',
            'not_dispatched': False, 'gateway_action_id': 'PRIVATE_TOKEN\nheader',
            'voice_context_diagnostic': {'say_unavailable_reason': 'PRIVATE_PHRASE'}}})
        self.assertIn('reason=reason_unavailable', result['error'])
        self.assertIn('not_dispatched=false', result['error'])
        self.assertNotIn('gateway_action_id', result['error'])
        self.assertNotIn('PRIVATE_', result['error'])


if __name__ == '__main__':
    unittest.main()
