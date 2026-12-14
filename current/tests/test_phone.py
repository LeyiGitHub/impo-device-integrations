"""SIMULATED tests: local fake HA only; no real phone or push service is contacted."""
from concurrent.futures import ThreadPoolExecutor
from dataclasses import FrozenInstanceError, replace
from datetime import datetime, timedelta, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import tempfile
import threading
import time
import unittest
from unittest.mock import patch

from impo_devices.phone import PhoneConfig, PhoneError, PhoneProvider


class FakeHA(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        self.server.gets.append(self.path)
        if self.server.get_status != 200:
            self.send_response(self.server.get_status)
            if self.server.get_status == 302:
                self.send_header("Location", "/unexpected-redirect-target")
            self.end_headers()
            return
        body = json.dumps(self.server.state).encode()
        self.send_response(200)
        self.end_headers()
        self.wfile.write(body)

    def do_POST(self):
        payload = json.loads(self.rfile.read(int(self.headers.get('Content-Length', '0'))))
        self.server.posts.append((self.path, payload, self.headers.get('Authorization')))
        if self.server.change_on_post:
            self.server.state = dict(self.server.state, last_updated='2026-11-02T01:00:01+00:00')
        if self.server.post_delay:
            time.sleep(self.server.post_delay)
        self.send_response(self.server.post_status)
        self.end_headers()
        try:
            self.wfile.write(b'[]')
        except (BrokenPipeError, ConnectionResetError):
            pass


class PhoneTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = ThreadingHTTPServer(('127.0.0.1', 0), FakeHA)
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()
        cls.thread.join()

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.env = patch.dict(os.environ, {'REPLACE_WITH_PRIVATE_CREDENTIAL': 'test-secret-never-log'})
        self.env.start()
        self.addCleanup(self.env.stop)
        self.server.posts, self.server.gets = [], []
        self.server.get_status = self.server.post_status = 200
        self.server.post_delay = 0
        self.server.change_on_post = False
        self.server.state = {
            'entity_id': 'device_tracker.bound_iphone', 'state': 'home',
            'attributes': {'latitude': 30.1234567, 'longitude': 120.2345678, 'gps_accuracy': 12},
            'last_changed': '2026-11-01T01:00:00+00:00',
            'last_updated': '2026-11-02T01:00:00+00:00',
            'last_reported': '2026-11-02T01:00:00+00:00'}
        self.config = PhoneConfig(
            base_url='http://127.0.0.1:' + str(self.server.server_port),
            tracker_entity_id='device_tracker.bound_iphone', notify_service='notify.mobile_app_bound_iphone',
            journal_path=str(Path(self.temp.name).resolve() / 'phone.sqlite3'),
            refresh_wait_seconds=.12, poll_interval_seconds=.05, timeout_seconds=.2)
        self.phone = PhoneProvider(self.config)

    def test_time_semantics_do_not_promote_state_or_query_time_to_sampling(self):
        result = self.phone.locate()
        self.assertEqual(result['area_or_place'], 'home')
        self.assertEqual(result['coordinates']['latitude'], 30.1234567)
        self.assertIsNone(result['sampling_at'])
        self.assertIsNone(result['phone_reported_at'])
        self.assertEqual(result['freshness']['status'], 'unknown')
        self.assertEqual(result['phone_online'], 'unknown')
        self.assertIsNone(result['room'])
        self.assertNotEqual(result['queried_at'], result['server_state_updated_at'])
        self.assertEqual(self.server.posts, [])

    def test_verified_attributes_keep_sample_report_server_times_separate(self):
        old = (datetime.now(timezone.utc) - timedelta(hours=2)).isoformat()
        report = datetime.now(timezone.utc).isoformat()
        self.server.state['attributes'].update(gps_sample_time=old, phone_upload_time=report)
        phone = PhoneProvider(replace(self.config, sampled_at_attribute='gps_sample_time', reported_at_attribute='phone_upload_time'))
        result = phone.locate()
        self.assertEqual(result['sampling_at'], old)
        self.assertEqual(result['phone_reported_at'], report)
        self.assertEqual(result['freshness']['status'], 'stale')
        self.assertEqual(result['server_state_updated_at'], '2026-11-02T01:00:00+00:00')

    def test_future_or_unzoned_sample_never_claims_fresh(self):
        phone = PhoneProvider(replace(self.config, sampled_at_attribute='gps_sample_time'))
        for sample in ((datetime.now(timezone.utc) + timedelta(days=1)).isoformat(), '2026-11-02T00:00:00'):
            self.server.state['attributes']['gps_sample_time'] = sample
            self.assertEqual(phone.locate()['freshness']['status'], 'unknown')

    def test_unavailable_and_bad_coordinates_remain_unknown(self):
        self.server.state['state'] = 'unavailable'
        self.server.state['attributes'].update(latitude=float('nan'), longitude=181, gps_accuracy=-2)
        result = self.phone.locate()
        self.assertIsNone(result['coordinates'])
        self.assertIsNone(result['accuracy_m'])
        self.assertIsNone(result['area_or_place'])
        self.assertEqual(result['data_status'], 'unavailable')

    def test_refresh_sends_once_then_times_out_to_cached_evidence(self):
        started = time.monotonic()
        result = self.phone.locate(refresh=True, request_id='refresh1')
        self.assertLess(time.monotonic() - started, .8)
        self.assertEqual(result['refresh']['status'], 'timed_out')
        self.assertEqual(len(self.server.posts), 1)
        self.assertEqual(self.server.posts[0][1], {'message': 'request_location_update'})
        self.assertEqual(result['server_state_updated_at'], '2026-11-02T01:00:00+00:00')
        self.assertEqual(result['freshness']['status'], 'unknown')
        result = PhoneProvider(self.config).locate(refresh=True, request_id='refresh1')
        self.assertEqual(result['refresh']['status'], 'duplicate_not_resent')
        self.assertEqual(len(self.server.posts), 1)

    def test_changed_state_is_not_claimed_as_new_gps_fix(self):
        self.server.change_on_post = True
        result = self.phone.locate(refresh=True)
        self.assertEqual(result['refresh']['status'], 'newer_state_observed')
        self.assertEqual(result['refresh']['causality'], 'unconfirmed')
        self.assertIsNone(result['sampling_at'])
        self.assertEqual(result['freshness']['status'], 'unknown')

    def test_alert_uses_official_ios_payload_without_android_confirmation(self):
        result = self.phone.alert('alert1')
        self.assertEqual(result['status'], 'submitted')
        self.assertEqual(result['delivery'], 'unknown')
        self.assertEqual(result['sound'], 'unknown')
        path, payload, authorization = self.server.posts[0]
        self.assertEqual(path, '/api/services/notify/mobile_app_bound_iphone')
        self.assertEqual(authorization, 'Bearer test-secret-never-log')
        self.assertEqual(payload['data']['push']['sound'], {'name': 'default', 'critical': 1, 'volume': 1})
        self.assertNotIn('confirmation', payload['data'])
        self.assertIsNone(result['execution_completed'])

    def test_alert_is_durable_across_provider_restart(self):
        self.phone.alert('same-alert')
        duplicate = PhoneProvider(self.config).alert('same-alert')
        self.assertEqual(len(self.server.posts), 1)
        self.assertTrue(duplicate['duplicate'])
        self.assertEqual(duplicate['status'], 'submitted')

    def test_concurrent_alerts_submit_once(self):
        providers = [PhoneProvider(self.config) for _ in range(8)]
        with ThreadPoolExecutor(max_workers=8) as pool:
            results = list(pool.map(lambda p: p.alert('race1'), providers))
        self.assertEqual(len(self.server.posts), 1)
        self.assertEqual(sum(not r['duplicate'] for r in results), 1)
        self.assertTrue(all(r['status'] in {'submitted', 'unknown'} for r in results))

    def test_timeout_is_unknown_and_is_never_retried(self):
        self.server.post_delay = .15
        phone = PhoneProvider(replace(self.config, timeout_seconds=.05))
        result = phone.alert('timeout1')
        self.assertEqual(result['status'], 'unknown')
        self.assertEqual(result['error_code'], 'unreachable')
        self.assertEqual(phone.alert('timeout1')['status'], 'unknown')
        self.assertEqual(len(self.server.posts), 1)
        # Allow the fake handler to finish before the next test resets shared state.
        time.sleep(.17)

    def test_error_response_does_not_imply_no_effect(self):
        self.server.post_status = 500
        result = self.phone.alert('failed-http')
        self.assertEqual(result['status'], 'unknown')
        self.assertTrue(self.phone.alert('failed-http')['duplicate'])
        self.assertEqual(len(self.server.posts), 1)

    def test_collision_changed_binding_or_action_does_not_dispatch(self):
        self.phone.alert('collision1')
        with self.assertRaises(PhoneError) as caught:
            PhoneProvider(replace(self.config, alert_volume=.5)).alert('collision1')
        self.assertEqual(caught.exception.code, 'request_conflict')
        with self.assertRaises(PhoneError):
            self.phone.locate(refresh=True, request_id='collision1')
        self.assertEqual(len(self.server.posts), 1)

    def test_crash_intent_is_unknown_and_never_replayed(self):
        # Simulate durable pre-dispatch intent without claiming whether a push left.
        with patch.object(self.phone._http, 'request', side_effect=KeyboardInterrupt):
            with self.assertRaises(KeyboardInterrupt):
                self.phone.alert('crashed1')
        result = PhoneProvider(self.config).alert('crashed1')
        self.assertEqual(result['status'], 'unknown')
        self.assertTrue(result['duplicate'])
        self.assertEqual(len(self.server.posts), 0)

    def test_invalid_parameters_and_immutable_config(self):
        for value in (True, float('nan'), -1, 61, '1'):
            with self.assertRaises(PhoneError):
                self.phone.locate(wait_seconds=value)
        for value in ('', '../bad', 'a\nsecret', 'x' * 129, None):
            with self.assertRaises(PhoneError):
                self.phone.alert(value)
        for value in (None, 1, 'false'):
            with self.assertRaises(PhoneError):
                self.phone.locate(refresh=value)
        with self.assertRaises(FrozenInstanceError):
            self.config.alert_volume = .1
        self.assertEqual(self.server.posts, [])

    def test_bound_origin_entities_and_tls_configuration(self):
        for field, value in (
            ('base_url', 'http://192.168.1.2:8123'), ('base_url', 'https://u:p@host/'),
            ('base_url', 'https://host/path'), ('base_url', 'https://host/?token=secret'),
            ('base_url', 'https://host/#fragment'), ('base_url', 'https://host/\n'),
            ('tracker_entity_id', 'device_tracker.x/../../secrets'),
            ('notify_service', 'notify.everyone'), ('alert_volume', float('nan')),
            ('alert_volume', True), ('alert_volume', 1.1), ('journal_path', ':memory:'),
            ('sampled_at_attribute', 'last_updated'), ('reported_at_attribute', 'last_reported')):
            with self.subTest(field=field, value=value), self.assertRaises(PhoneError):
                replace(self.config, **{field: value})

    def test_journal_is_private_and_contains_neither_coords_nor_token(self):
        self.phone.alert('private1')
        result = self.phone.locate()
        raw = Path(self.config.journal_path).read_bytes()
        self.assertNotIn(b'test-secret-never-log', raw)
        self.assertNotIn(str(result['coordinates']['latitude']).encode(), raw)
        self.assertEqual(Path(self.config.journal_path).stat().st_mode & 0o777, 0o600)

    def test_safe_errors_and_missing_credentials(self):
        self.server.get_status = 401
        with self.assertRaises(PhoneError) as caught:
            self.phone.locate()
        self.assertEqual(caught.exception.code, 'unauthorized')
        self.assertNotIn('test-secret-never-log', str(caught.exception))
        self.assertNotIn('127.0.0.1', str(caught.exception))
        with patch.dict(os.environ, {'REPLACE_WITH_PRIVATE_CREDENTIAL': ''}), self.assertRaises(PhoneError):
            PhoneProvider(self.config)

    def test_execute_enforces_deadline_and_no_caller_targets(self):
        status, result = self.phone.execute('phone.alert', {}, request_id='expired1', deadline=time.time() - 1)
        self.assertEqual(status, 'expired')
        self.assertTrue(result['not_dispatched'])
        for params in ({'target': 'somebody'}, {'volume': 1}, {'url': 'https://other'}):
            with self.assertRaises(PhoneError):
                self.phone.execute('phone.alert', params, request_id='badparams', deadline=time.time() + 10)
        status, result = self.phone.execute('phone.locate', {}, request_id='read1', deadline=time.time() + 10)
        self.assertEqual(status, 'completed')
        self.assertEqual(result['completion_scope'], 'provider_evidence_query')
        self.assertEqual(self.server.posts, [])

    def test_refresh_poll_failure_preserves_initial_record_without_resend(self):
        original = self.phone._http.request
        reads = 0
        def request(method, path, payload=None, timeout=None):
            nonlocal reads
            if method == 'GET':
                reads += 1
                if reads > 1:
                    raise PhoneError('unreachable', 'Safe simulated timeout')
            return original(method, path, payload, timeout)
        with patch.object(self.phone._http, 'request', side_effect=request):
            result = self.phone.locate(refresh=True, request_id='pollfailed1')
        self.assertEqual(result['refresh']['status'], 'poll_failed')
        self.assertEqual(result['refresh']['submission_status'], 'submitted')
        self.assertEqual(result['coordinates']['latitude'], 30.1234567)
        self.assertEqual(len(self.server.posts), 1)

    def test_refresh_submission_unknown_does_not_loop_or_retry(self):
        self.server.post_status = 500
        result = self.phone.locate(refresh=True, request_id='unknown-refresh')
        self.assertEqual(result['refresh']['status'], 'unknown')
        self.assertEqual(len(self.server.posts), 1)
        self.assertEqual(len(self.server.gets), 1)
        self.assertIsNone(result['sampling_at'])

    def test_redirect_is_rejected_without_following_with_bearer_token(self):
        self.server.get_status = 302
        with self.assertRaises(PhoneError) as caught:
            self.phone.locate()
        self.assertEqual(caught.exception.code, 'redirect_rejected')
        self.assertEqual(len(self.server.gets), 1)

    def test_expired_deadline_between_claim_and_dispatch_does_not_send(self):
        result = self.phone.alert('expired-direct', deadline=time.time() - 1)
        self.assertEqual(result['status'], 'expired')
        self.assertEqual(self.server.posts, [])
        result = self.phone.alert('expired-direct', deadline=time.time() + 10)
        self.assertTrue(result['duplicate'])
        self.assertEqual(result['status'], 'expired')
        self.assertEqual(self.server.posts, [])

    def test_malformed_tracker_state_has_safe_schema_error(self):
        self.server.state['state'] = ['invalid']
        with self.assertRaises(PhoneError) as caught:
            self.phone.locate()
        self.assertEqual(caught.exception.code, 'invalid_response')

    def test_bound_tracker_identity_is_checked(self):
        self.server.state['entity_id'] = 'device_tracker.other_phone'
        with self.assertRaises(PhoneError) as caught:
            self.phone.locate()
        self.assertEqual(caught.exception.code, 'invalid_response')


if __name__ == '__main__':
    unittest.main()
