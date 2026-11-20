"""Offline contract/fault tests; fixtures authorize no real platform effects."""
import asyncio
from dataclasses import asdict, replace
import json
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

from impo_devices.chat import ChatChannel
from impo_devices.durable_turns import DELIVERY_CONTRACT, DurableTurnReducer
from impo_devices.task_bridge import CONTRACT, TaskBridge, TaskBridgeError, TaskContext, TaskSpec
from impo_devices.uplink import EPOCH_KEYS, SCOPE_KEYS
from tests.test_turns import SCOPE, event


class TaskBridgeTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.directory = Path(temporary.name)
        self.scope = {key: key.replace('_', '-') for key in SCOPE_KEYS}
        self.scope['source_node_id'] = SCOPE['node_id']
        self.context = TaskContext(scope=self.scope, owner='lifelike', session_id='source-session',
            run_id='run-1', turn_id='turn-1', tool_call_id='call-1', action_id='action-1',
            execution_id='execution-1', generation=1, epochs={k: 1 for k in EPOCH_KEYS},
            capture_fence=0, deadline_at=1060)
        self.spec = TaskSpec('approved-lamp', 'light.set_power', {'on': True})
        self.calls = []
        self.now = 1000
        self.make_channel()
        self.bridge = self.open()
        self.addCleanup(lambda: self.bridge.close())

    def make_channel(self):
        self.reducer = DurableTurnReducer(**SCOPE, state_path=self.directory/'task-replies.json',
                                          delivery_contract=DELIVERY_CONTRACT)
        session = SimpleNamespace(_device=SimpleNamespace(node_id=SCOPE['node_id']), registered_at=1)
        self.channel = ChatChannel(session, self.reducer)
        async def submit(request_id, text, **kwargs):
            self.calls.append((request_id, text))
            self.reducer.begin(request_id)
            self.reducer.accept_ack(request_id, {'message_id': 'user-1'})
            return {'request_id': request_id, 'status': 'accepted'}
        self.channel.submit = submit

    async def authorize(self, context, spec, phase):
        return True  # Synthetic fixture only: never used by a real runtime.

    def open(self, **options):
        values = dict(channel=self.channel, scope=self.scope,
            state_path=self.directory/'task-bridge-v1.sqlite3', allowed_specs=[self.spec],
            authorize=self.authorize, clock=lambda: self.now)
        values.update(options)
        return TaskBridge(**values)

    def reopen(self, **options):
        self.bridge.close()
        self.make_channel()
        self.bridge = self.open(**options)

    async def ready(self):
        evidence = await self.bridge.submit(self.context, self.spec)
        self.reducer.feed_event(event(text='设备已经完成'), **SCOPE)
        return evidence['task_id']

    async def test_default_deny_and_exact_whitelist(self):
        self.reopen(authorize=None)
        result = await self.bridge.submit(self.context, self.spec)
        self.assertEqual(result['submission_state'], 'not_dispatched')
        self.assertEqual(self.calls, [])
        self.reopen(allowed_specs=[])
        await self.bridge.submit(replace(self.context, turn_id='turn-2'), self.spec)
        self.assertEqual(self.calls, [])

    async def test_no_prompt_url_nested_or_untrusted_owner(self):
        for parameters in ({'text':'hi'}, {'value':'https://x'}, {'value':{}}, {'value':'do something'}, {'value':float('nan')}):
            with self.assertRaises(TaskBridgeError):
                await self.bridge.submit(self.context, replace(self.spec, parameters=parameters))
        with self.assertRaises(TaskBridgeError):
            await self.bridge.submit(replace(self.context, owner='impo'), self.spec)
        self.assertEqual(self.calls, [])

    async def test_structured_submit_once_and_text_never_means_execution(self):
        task = await self.ready()
        result = await self.bridge.submit(self.context, self.spec)
        self.assertEqual(len(self.calls), 1)
        self.assertEqual(json.loads(self.calls[0][1]), {'contract':CONTRACT, 'task':asdict(self.spec)})
        self.assertEqual(result['platform_replies'][0]['text'], '设备已经完成')
        self.assertEqual(result['continuation'], asdict(self.context))
        self.assertEqual(result['execution_state'], 'unknown')
        self.assertEqual(result['remote_turn_state'], 'unknown')
        self.assertIsNone(result['tool_result'])
        self.assertEqual(result['physical_observation'], {'state':'not_observed'})
        self.assertFalse(result['remote_cancel_confirmed'])
        self.assertEqual(result['task_id'], task)

    async def test_changed_call_action_generation_cannot_create_second_slot(self):
        await self.ready()
        for field, value in [('tool_call_id','call-2'), ('action_id','action-2'), ('run_id','run-2'),
                             ('execution_id','execution-2'), ('generation',2), ('capture_fence',1)]:
            context = replace(self.context, **{field:value})
            self.assertEqual(self.bridge.task_id(context), self.bridge.task_id(self.context))
            with self.assertRaisesRegex(TaskBridgeError, 'continuation_conflict'):
                await self.bridge.submit(context, self.spec)
        with self.assertRaisesRegex(TaskBridgeError, 'spec_conflict'):
            await self.bridge.submit(self.context, replace(self.spec, parameters={'on':False}))
        self.assertEqual(len(self.calls), 1)

    async def test_submission_unknown_survives_restart_without_retry(self):
        async def unknown(request_id, text, **kw):
            self.calls.append((request_id,text))
            self.reducer.begin(request_id)
            raise TimeoutError('private exception must not escape')
        self.channel.submit = unknown
        result = await self.bridge.submit(self.context, self.spec)
        self.assertEqual(result['submission_state'], 'unknown')
        self.reopen()
        result = await self.bridge.submit(self.context, self.spec)
        self.assertEqual(result['wait_state'], 'unknown')
        self.assertEqual(len(self.calls), 1)

    async def test_prearrival_tombstone_and_late_reply(self):
        task = self.bridge.task_id(self.context)
        self.bridge.cancel(task)
        self.reopen()
        self.assertEqual((await self.bridge.submit(self.context,self.spec))['wait_state'], 'cancelled')
        self.assertEqual(self.calls, [])

    async def test_cancel_during_authorization_never_submits(self):
        entered, release = asyncio.Event(), asyncio.Event()
        async def authorize(*args):
            entered.set()
            await release.wait()
            return True
        self.bridge.authorize = authorize
        pending = asyncio.create_task(self.bridge.submit(self.context,self.spec))
        await entered.wait()
        self.bridge.cancel(self.bridge.task_id(self.context))
        release.set()
        self.assertEqual((await pending)['wait_state'], 'cancelled')
        self.assertEqual(self.calls, [])

    async def test_cancel_ack_race_suppresses_late_final(self):
        entered, release = asyncio.Event(), asyncio.Event()
        async def submit(request_id, text, **kw):
            self.calls.append((request_id,text))
            self.reducer.begin(request_id)
            entered.set()
            try:
                await release.wait()
            except asyncio.CancelledError:
                pass  # Exercise an ACK racing the cancellation request.
            # ACK can arrive after the local cancellation fence; it proves
            # submission acceptance only and cannot reopen reducer output.
            return {'request_id':request_id, 'status':'accepted'}
        self.channel.submit = submit
        pending = asyncio.create_task(self.bridge.submit(self.context,self.spec))
        await entered.wait()
        task = self.bridge.task_id(self.context)
        self.bridge.cancel(task)
        release.set()
        self.assertEqual((await pending)['wait_state'], 'cancelled')
        self.reducer.feed_event(event(), **SCOPE)
        self.assertEqual(self.bridge.evidence(task)['platform_replies'], [])
        self.assertEqual(self.bridge.evidence(task)['submission_state'], 'accepted')

    async def test_delivery_bound_to_original_context_and_one_attempt(self):
        task = await self.ready()
        for change in ({'action_id':'action-2'}, {'generation':2}, {'capture_fence':1},
                       {'epochs':{**self.context.epochs,'audio_epoch':2}}):
            with self.assertRaisesRegex(TaskBridgeError,'continuation_conflict'):
                await self.bridge.prepare_result_delivery(task,'assistant-1',replace(self.context,**change))
        first = await self.bridge.prepare_result_delivery(task,'assistant-1',self.context)
        self.assertTrue(first['dispatch_allowed'])
        self.reopen()
        second = await self.bridge.prepare_result_delivery(task,'assistant-1',self.context)
        self.assertFalse(second['dispatch_allowed'])
        result = self.bridge.ack_result_delivery(task,'assistant-1',first['delivery_id'],self.context)
        self.assertEqual(result['wait_state'], 'returned')
        self.assertEqual(result['execution_state'], 'unknown')
        self.assertEqual(result['platform_replies'], [])
        self.assertNotIn('设备已经完成', self.reducer.path.read_text())

    async def test_concurrent_prepare_has_only_one_delivery_permit(self):
        task = await self.ready()
        results = await asyncio.gather(*(self.bridge.prepare_result_delivery(task,'assistant-1',self.context) for _ in range(2)))
        self.assertEqual(sum(r['dispatch_allowed'] for r in results), 1)

    async def test_delivery_authorization_or_deadline_revocation_cancels(self):
        task = await self.ready()
        async def revoked(*args):
            return False
        self.bridge.authorize = revoked
        result = await self.bridge.prepare_result_delivery(task,'assistant-1',self.context)
        self.assertFalse(result['dispatch_allowed'])
        self.assertEqual(result['evidence']['wait_state'], 'cancelled')
        self.assertEqual(self.reducer.pending_deliveries(), [])

    async def test_crash_between_delivery_ledgers_is_query_only(self):
        task = await self.ready()
        with patch.object(self.reducer,'prepare_delivery',side_effect=OSError('fixture crash')):
            with self.assertRaises(OSError):
                await self.bridge.prepare_result_delivery(task,'assistant-1',self.context)
        self.reopen()
        self.assertEqual(self.reducer.peek_reply()['delivery_state'], 'ready')
        result = await self.bridge.prepare_result_delivery(task,'assistant-1',self.context)
        self.assertFalse(result['dispatch_allowed'])

    async def test_crash_after_receipt_before_reducer_ack_is_reconciled(self):
        task = await self.ready()
        prepared = await self.bridge.prepare_result_delivery(task,'assistant-1',self.context)
        with patch.object(self.reducer,'ack_delivery',side_effect=OSError('fixture crash')):
            with self.assertRaises(OSError):
                self.bridge.ack_result_delivery(task,'assistant-1',prepared['delivery_id'],self.context)
        self.reopen()
        self.assertEqual(self.bridge.evidence(task)['wait_state'], 'returned')
        self.assertEqual(self.reducer.pending_deliveries(), [])
        self.assertEqual(self.reducer.status, 'closed')

    async def test_cancel_crash_reconciles_and_failed_reconcile_refuses_startup(self):
        task = await self.ready()
        with patch.object(self.channel,'cancel',side_effect=OSError('fixture crash')):
            with self.assertRaises(OSError):
                self.bridge.cancel(task)
        self.bridge.close()
        self.make_channel()
        with patch.object(self.channel,'cancel',side_effect=OSError('fixture crash')):
            with self.assertRaises(OSError):
                self.open()
        self.bridge = self.open()
        self.assertEqual(self.reducer.status, 'cancelled')
        self.assertEqual(self.reducer.pending_deliveries(), [])

    async def test_sqlite_save_failure_prevents_submit_and_requires_reopen(self):
        self.bridge.db.execute('PRAGMA query_only=ON')
        with self.assertRaisesRegex(TaskBridgeError, 'persistence_failed'):
            await self.bridge.submit(self.context,self.spec)
        with self.assertRaisesRegex(TaskBridgeError, 'requires_reopen'):
            self.bridge.evidence(self.bridge.task_id(self.context))
        self.assertEqual(self.calls, [])
        self.reopen()
        self.assertEqual((await self.bridge.submit(self.context,self.spec))['wait_state'], 'accepted')

    async def test_private_lock_capacity_and_host_owned_channel(self):
        with self.assertRaisesRegex(TaskBridgeError, 'already_running'):
            self.open()
        with patch('impo_devices.task_bridge.MAX_TURNS',0):
            with self.assertRaisesRegex(TaskBridgeError,'history_full'):
                await self.bridge.submit(self.context,self.spec)
        with patch.object(self.channel,'close') as close:
            self.bridge.close()
            close.assert_not_called()
        self.bridge = self.open()
        self.assertEqual((self.directory/'task-bridge-v1.sqlite3').stat().st_mode & 0o777,0o600)

    async def test_new_turn_blocked_until_explicit_cancel(self):
        task = await self.ready()
        with self.assertRaisesRegex(TaskBridgeError, 'close_previous'):
            await self.bridge.submit(replace(self.context,turn_id='turn-2'),self.spec)
        self.bridge.cancel(task)
        await self.bridge.submit(replace(self.context,turn_id='turn-2'),self.spec)
        self.assertEqual(len(self.calls),2)

    async def test_wrong_parent_or_second_reply_cannot_be_selected(self):
        task = await self.ready()
        self.reducer.feed_event(event(message='unrelated',parent='other-user'),**SCOPE)
        self.reducer.feed_event(event(message='assistant-2'),**SCOPE)
        for message in ('unrelated','assistant-2'):
            with self.assertRaisesRegex(TaskBridgeError,'not_deliverable'):
                await self.bridge.prepare_result_delivery(task,message,self.context)
        await self.bridge.prepare_result_delivery(task,'assistant-1',self.context)
        with self.assertRaisesRegex(TaskBridgeError,'already_selected'):
            await self.bridge.prepare_result_delivery(task,'assistant-2',self.context)

    async def test_intent_persisted_before_submit_and_crash_never_retries(self):
        class ProcessCrash(BaseException):
            pass
        async def crash(request_id,text,**kwargs):
            row = self.bridge.db.execute('SELECT status,submission_state FROM tasks').fetchone()
            self.assertEqual(tuple(row), ('intent','unknown'))
            self.calls.append((request_id,text))
            raise ProcessCrash()
        self.channel.submit = crash
        with self.assertRaises(ProcessCrash):
            await self.bridge.submit(self.context,self.spec)
        self.reopen()
        result = await self.bridge.submit(self.context,self.spec)
        self.assertEqual(result['wait_state'],'unknown')
        self.assertEqual(result['reason'],'restart_after_intent')
        self.assertEqual(len(self.calls),1)

    async def test_reserved_crash_never_runs_authorization_or_submit_again(self):
        class ProcessCrash(BaseException):
            pass
        async def crash(*args):
            raise ProcessCrash()
        self.bridge.authorize = crash
        with self.assertRaises(ProcessCrash):
            await self.bridge.submit(self.context,self.spec)
        self.reopen()
        self.assertEqual((await self.bridge.submit(self.context,self.spec))['wait_state'],'not_dispatched')
        self.assertEqual(self.calls,[])

    async def test_expired_delivery_cancels_without_continuation(self):
        task = await self.ready()
        self.now = 1061
        result = await self.bridge.prepare_result_delivery(task,'assistant-1',self.context)
        self.assertFalse(result['dispatch_allowed'])
        self.assertEqual(result['evidence']['wait_state'],'cancelled')
        self.assertEqual(result['evidence']['submission_state'],'accepted')

    async def test_late_result_after_cancel_cannot_resume_next_turn(self):
        task = await self.ready()
        prepared = await self.bridge.prepare_result_delivery(task,'assistant-1',self.context)
        self.bridge.cancel(task)
        next_context = replace(self.context,turn_id='turn-2',action_id='action-2',generation=2)
        await self.bridge.submit(next_context,self.spec)
        result = self.bridge.ack_result_delivery(task,'assistant-1',prepared['delivery_id'],self.context)
        self.assertEqual(result['wait_state'],'cancelled')
        self.assertEqual(self.reducer.state['active']['request_id'],self.bridge._request_id(self.bridge.task_id(next_context)))

    async def test_real_chat_lock_wait_cancel_never_dispatches(self):
        self.channel.submit = ChatChannel.submit.__get__(self.channel, ChatChannel)
        ready = asyncio.get_running_loop().create_future()
        ready.set_result(None)
        self.channel.subscription = SimpleNamespace(ready=ready,done=asyncio.get_running_loop().create_future())
        class Transport:
            def encrypt_http_request(inner,*args,**kwargs):
                self.calls.append(args)
                raise AssertionError('cancelled task must not reach transport')
        self.channel.session._transport = Transport()
        self.channel.session._requests = {}
        await self.channel.submit_lock.acquire()
        pending = asyncio.create_task(self.bridge.submit(self.context,self.spec))
        for _ in range(20):
            await asyncio.sleep(0)
            if self.bridge._submission is not None:
                break
        self.assertIsNotNone(self.bridge._submission)
        self.assertIsNone(self.reducer.state['active'])
        task = self.bridge.task_id(self.context)
        self.bridge.cancel(task)
        self.channel.submit_lock.release()
        result = await asyncio.wait_for(pending,1)
        self.assertEqual(result['wait_state'],'cancelled')
        self.assertEqual(self.calls,[])
        self.assertIsNone(self.reducer.state['active'])
        self.reopen()
        await self.bridge.submit(self.context,self.spec)
        self.assertEqual(self.calls,[])


if __name__ == '__main__':
    unittest.main()
