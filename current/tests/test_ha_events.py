import copy
import asyncio
import json
from datetime import datetime, timezone
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from impo_devices.ha_events import Bridge, EventStore, observation_message


ENTITY = 'event.test_camera_someone_appeared'
SOURCES = {ENTITY: {'kind': 'person_detected', 'room': '客厅', 'device': '摄像头'}}


def event(at):
    stamp = datetime.fromtimestamp(at, timezone.utc).isoformat()
    return {'event_type': 'state_changed', 'time_fired': stamp, 'data': {
        'entity_id': ENTITY, 'old_state': {'state': 'unknown'},
        'new_state': {'state': stamp, 'attributes': {'event_type': 'someone_appeared'}}}}


class HAEventTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.path = Path(self.temp.name)/'events.sqlite3'
        self.store = EventStore(self.path, SOURCES)

    def test_climate_query_preserves_partial_readings_and_update_times(self):
        bridge = Bridge.__new__(Bridge)
        updated = '2026-12-08T05:01:29+00:00'
        readings = [
            {'state': '24.4', 'last_updated': updated,
             'attributes': {'device_class': 'temperature', 'unit_of_measurement': '°C'}},
            {'state': 'unavailable', 'attributes': {}},
        ]
        with patch('impo_devices.ha_events.ha_request',
                   side_effect=[json.dumps(v) for v in readings]) as request:
            result = bridge.command('home.indoor_climate', {}, 5000)
            self.assertTrue(result['ok'])
            temp = result['payload']['temperature']
            self.assertEqual((temp['value'], temp['unit'], temp['last_updated']), (24.4, '°C', updated))
            self.assertFalse(result['payload']['humidity']['available'])
            self.assertFalse(bridge.command('home.indoor_climate', {'entity_id': 'other'})['ok'])
            self.assertEqual(request.call_count, 2)

    def test_person_event_is_deliverable_and_deduplicated_across_restart(self):
        first = self.store.ingest(event(1000), 1001)
        row = self.store.claim(1002)
        self.assertEqual(row['id'], first)
        self.store.finish(first, 'accepted')
        self.store.db.close()
        again = EventStore(self.path, SOURCES)
        self.assertIsNone(again.ingest(event(1000), 1003))
        self.assertIsNone(again.claim(1003))
        self.assertEqual(again.recent()[0]['state'], 'accepted')

    def test_crash_during_send_becomes_unknown_and_is_not_resent(self):
        self.store.ingest(event(1000), 1001)
        self.store.claim(1001)
        self.store.db.close()
        again = EventStore(self.path, SOURCES)
        self.assertIsNone(again.claim(1002))
        self.assertEqual(again.recent()[0]['state'], 'unknown')

    def test_offline_queued_event_expires(self):
        self.store.ingest(event(1000), 1001)
        self.assertIsNone(self.store.claim(1121))
        self.assertEqual(self.store.recent()[0]['state'], 'expired')

    def test_restored_unknown_attribute_only_motion_and_future_are_ignored(self):
        samples = []
        sample = event(1000); sample['data']['old_state'] = None; samples.append(sample)
        sample = event(1000); sample['data']['new_state']['state'] = 'unavailable'; samples.append(sample)
        sample = event(1000); sample['data']['old_state'] = copy.deepcopy(sample['data']['new_state']); samples.append(sample)
        sample = event(1000); sample['data']['entity_id'] = 'event.camera_motion'; samples.append(sample)
        samples.extend([event(800), event(1010)])
        for sample in samples:
            with self.subTest(sample=sample):
                self.assertIsNone(self.store.ingest(sample, 1001))

    def test_cooldown_retains_audit_and_later_event_can_send(self):
        self.store.ingest(event(1000), 1001)
        self.store.ingest(event(1010), 1011)
        self.store.ingest(event(1031), 1032)
        self.assertEqual([r['state'] for r in self.store.recent()], ['queued','suppressed','queued'])
        self.assertEqual(self.store.claim(1032)['occurred'], 1000)
        self.assertEqual(self.store.claim(1032)['occurred'], 1031)
        self.assertIsNone(self.store.claim(1032))

    def test_message_reports_timestamp_without_identity_or_continuous_occupancy(self):
        self.store.ingest(event(1000), 1001)
        message = observation_message(self.store.claim(1001))
        self.assertIn('1970-01-01T00:16:40+00:00', message)
        self.assertIn('不是用户口述指令', message)
        self.assertIn('不能推断人物身份', message)


class DefaultChatDeliveryTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.path = Path(self.temp.name)
        (self.path/'settings.json').write_text(json.dumps({
            'account_scope': 'personal', 'session_id': 'old-invisible-side-chat', 'sources': SOURCES}))
        self.bridge = Bridge(self.path)
        self.addCleanup(self.bridge.store.db.close)
        self.calls = []
        calls, bridge = self.calls, self.bridge

        class Link:
            registered_at = 1

            async def send_chat(self, *args, **kwargs):
                calls.append((args, kwargs))
                bridge.stop.set()
                return {'ok': True, 'status': 200, 'response': '已收到'}

        self.bridge.current = Link()

    async def test_existing_side_chat_setting_does_not_divert_default_chat_delivery(self):
        await self.bridge.send_default_chat('observation', kind='person_detected', identity='event-1')
        self.assertEqual(self.calls, [(('observation',), {})])
        receipt = json.loads((self.path/'last-delivery.json').read_text())
        self.assertEqual(receipt['destination'], 'personal_gadget_default_conversation')
        self.assertEqual(receipt['http_status'], 200)
        self.assertIn('已收到', receipt['response_preview'])
        self.assertEqual((self.path/'last-delivery.json').stat().st_mode & 0o777, 0o600)

    async def test_one_shot_test_is_labeled_and_not_saved_as_person_detection(self):
        request = self.path/'connectivity-test.request'
        request.touch()
        await self.bridge.deliver()
        self.assertFalse(request.exists())
        self.assertEqual(len(self.calls), 1)
        self.assertIn('不是人员检测事件', self.calls[0][0][0])
        self.assertEqual(self.bridge.store.recent(), [])

    async def test_paused_notifications_do_not_send_a_legacy_queued_event(self):
        self.bridge.store.ingest(event(1000), 1001)
        task = asyncio.create_task(self.bridge.deliver())
        await asyncio.sleep(0.02)
        task.cancel()
        await asyncio.gather(task, return_exceptions=True)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.bridge.store.recent()[0]['state'], 'queued')
        self.assertFalse(self.bridge.health['events_forwarding_enabled'])


if __name__ == '__main__':
    unittest.main()
