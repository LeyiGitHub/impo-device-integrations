"""Distinguish command receipt, device result and socket delivery without replay."""
import json
from pathlib import Path
import tempfile
import time
import unittest
from unittest.mock import AsyncMock, patch

import reachy_bridge as bridge
import reachy_link as link
from reachy_open import build_native_session, NativeClient


class AuditTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.temp = tempfile.TemporaryDirectory();self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        p = patch.object(bridge, 'STATE', self.root);p.start();self.addCleanup(p.stop)
        self.s = object.__new__(link.CheckedLinkSession)
        self.s._dispatch_started = {}

    def events(self):
        return [json.loads(row) for row in (self.root / 'dispatch-events.jsonl').read_text().splitlines()]

    async def test_one_received_command_has_a_correlated_result_without_plaintext_args(self):
        async def invoke(message):
            await self.s.send({'method': 'link.result', 'id': message['id'], 'ok': False,
                              'error': 'robot_sleeping: no target sent'})
        with patch.object(link.MonitoredLinkSession, '_invoke', side_effect=invoke), \
                patch.object(link.MonitoredLinkSession, 'send', new=AsyncMock()) as send:
            await self.s._invoke({'id': 'operation-1', 'command': 'reachy.antenna',
                                  'params': {'private_text': 'do not retain this text'}})
        self.assertEqual(send.await_count, 1)
        rows = self.events()
        self.assertEqual([r['event'] for r in rows], ['received', 'result_written_to_socket'])
        self.assertEqual(rows[1]['operation_id'], rows[0]['operation_id'])
        self.assertEqual(rows[1]['error_code'], 'robot_sleeping')
        self.assertEqual(rows[1]['delivery'], 'socket_write_only_not_server_ack')
        self.assertNotIn('do not retain', (self.root / 'dispatch-events.jsonl').read_text())
        self.assertEqual(self.s._dispatch_started, {})

    async def test_failed_result_write_never_retries_or_claims_no_motion(self):
        self.s._dispatch_started['operation-2'] = (time.monotonic(), 'reachy.antenna')
        with patch.object(link.MonitoredLinkSession, 'send', new=AsyncMock(side_effect=OSError)) as send:
            with self.assertRaises(OSError):
                await self.s.send({'method': 'link.result', 'id': 'operation-2', 'ok': True})
        self.assertEqual(send.await_count, 1)
        row = self.events()[0]
        self.assertEqual(row['event'], 'result_write_failed')
        self.assertTrue(row['ok'])  # Device outcome and network delivery differ.

    async def test_native_prepare_has_correlated_receipt_and_fast_result(self):
        session = object.__new__(build_native_session(link.CheckedLinkSession))
        session._dispatch_started = {}
        with patch.object(NativeClient, 'execute', return_value={'ok': True, 'payload': {'state': 'preparing'}}), \
                patch.object(link.MonitoredLinkSession, 'send', new=AsyncMock()):
            await session._invoke({'id': 'native-prepare', 'command': 'speaker.prepare_url',
                                   'params': {'action': 'start', 'url': 'https://example.com/secret?token=private'}})
        rows = self.events()
        self.assertEqual([r['event'] for r in rows], ['received', 'result_written_to_socket'])
        self.assertTrue(all(r['command'] == 'speaker.prepare_url' for r in rows))
        self.assertIsNotNone(rows[1]['elapsed_ms'])
        self.assertNotIn('token=private', json.dumps(rows))

    async def test_metadata_rotation_retains_at_most_one_previous_file(self):
        with patch.object(link, 'EVENT_BYTES', 1):
            for i in range(4):link.dispatch_event('fixture', operation_id=str(i))
        self.assertEqual(self.events()[0]['operation_id'], '3')
        previous = self.root / 'dispatch-events.previous.jsonl'
        self.assertEqual(json.loads(previous.read_text())['operation_id'], '2')
        self.assertEqual((self.root / 'dispatch-events.jsonl').stat().st_mode & 0o777, 0o600)
