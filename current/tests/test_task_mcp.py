"""Local MCP-shaped fixtures, not Runtime registration or device acceptance."""
import asyncio
from copy import deepcopy
from dataclasses import asdict, replace
from datetime import datetime, timezone
import json
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest

from impo_devices.chat import ChatChannel
from impo_devices.durable_turns import DELIVERY_CONTRACT, DurableTurnReducer
from impo_devices.task_bridge import TaskBridge, TaskContext, TaskSpec
from impo_devices.task_mcp import PROTOCOL_VERSION, TOOL_NAME, TaskMCPHandler, TaskMCPError
from impo_devices.uplink import EPOCH_KEYS, SCOPE_KEYS
from tests.test_turns import SCOPE, event


class TaskMCPTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.path = Path(temporary.name)
        self.scope = {key:key.replace('_','-') for key in SCOPE_KEYS}
        self.scope['source_node_id'] = SCOPE['node_id']
        self.context = TaskContext(self.scope,'lifelike','source-session','run-1','turn-1','call-1',
            'action-1','execution-1',1,{k:1 for k in EPOCH_KEYS},0,1060)
        self.spec = TaskSpec('lamp-1','light.set_power',{'on':True})
        self.spec2 = TaskSpec('lamp-2','light.set_level',{'level':10})
        self.calls = []
        self.reply = True
        self.make_bridge()
        self.addCleanup(lambda:self.bridge.close())
        self.handler = self.make_handler()

    def make_bridge(self):
        self.reducer = DurableTurnReducer(**SCOPE,state_path=self.path/'task-replies.json',delivery_contract=DELIVERY_CONTRACT)
        session = SimpleNamespace(_device=SimpleNamespace(node_id=SCOPE['node_id']),registered_at=1)
        self.channel = ChatChannel(session,self.reducer)
        async def submit(request_id,text,**kwargs):
            self.calls.append((request_id,text))
            self.reducer.begin(request_id)
            self.reducer.accept_ack(request_id,{'message_id':'user-1'})
            if self.reply:
                self.reducer.feed_event(event(text='设备已执行'),**SCOPE)
            return {'request_id':request_id,'status':'accepted'}
        self.channel.submit = submit
        async def authorize(*args):
            return True  # Fixture only, not a production authority resolver.
        self.bridge = TaskBridge(channel=self.channel,scope=self.scope,state_path=self.path/'task-bridge-v1.sqlite3',
            allowed_specs=[self.spec,self.spec2],authorize=authorize,clock=lambda:1000)

    async def authenticate(self, peer):
        return 'fixture-runtime' if peer == 'fixture-authenticated-peer' else None

    async def resolve(self, principal, meta):
        self.assertEqual(principal,'fixture-runtime')
        return self.context

    def make_handler(self, **kwargs):
        options = dict(bridge=self.bridge,authenticate=self.authenticate,resolve_context=self.resolve,reply_wait_seconds=0)
        options.update(kwargs)
        return TaskMCPHandler(**options)

    def meta(self):
        result = {key:getattr(self.context,key) for key in ('run_id','turn_id','action_id','execution_id','session_id','generation')}
        result.update({key:self.scope[key] for key in ('tenant_id','product_id','device_id')})
        result.update(connection_epoch='1',deadline_at=datetime.fromtimestamp(1060,timezone.utc).isoformat().replace('+00:00','Z'),
            timeout_ms=30000,idempotency_key='fixture-action-key',trace_id='fixture-trace')
        return result

    def request(self, **params):
        value = dict(name=TOOL_NAME,arguments=asdict(self.spec),_meta=self.meta())
        value.update(params)
        return {'jsonrpc':'2.0','id':7,'method':'tools/call','params':value}

    async def handle(self, request=None):
        return await self.handler.handle(request or self.request(),'fixture-authenticated-peer')

    async def test_initialize_list_notification_match_runtime_shapes(self):
        result = await self.handle({'jsonrpc':'2.0','id':'init-1','method':'initialize','params':{
            'protocolVersion':PROTOCOL_VERSION,'capabilities':{},'clientInfo':{'name':'agent-runtime-service','version':'v1'}}})
        self.assertEqual(result.response['result']['protocolVersion'],PROTOCOL_VERSION)
        self.assertIsNone(result.receipt)
        self.assertIsNone((await self.handle({'jsonrpc':'2.0','method':'notifications/initialized','params':{}})).response)
        result = await self.handle({'jsonrpc':'2.0','id':2,'method':'tools/list','params':{}})
        tool = result.response['result']['tools'][0]
        self.assertEqual(tool['name'],TOOL_NAME)
        self.assertEqual(tool['_meta']['state_owner'],'lifelike')
        self.assertNotIn('tool_profile_sha256',tool['_meta'])
        self.assertCountEqual(tool['inputSchema']['enum'],[asdict(self.spec),asdict(self.spec2)])
        self.assertFalse(tool['inputSchema']['additionalProperties'])
        self.assertEqual(self.calls,[])

    async def test_authentication_is_required_even_for_discovery(self):
        self.handler = self.make_handler(authenticate=None)
        result = await self.handle({'jsonrpc':'2.0','id':1,'method':'tools/list','params':{}})
        self.assertEqual(result.response['error']['message'],'authentication_required')
        self.handler = self.make_handler()
        result = await self.handler.handle(self.request(),'untrusted-peer')
        self.assertEqual(result.response['error']['code'],-32001)
        self.assertEqual(self.calls,[])

    async def test_missing_resolver_or_missing_trusted_epochs_rejected(self):
        self.handler = self.make_handler(resolve_context=None)
        self.assertIn('error',(await self.handle()).response)
        async def incomplete(*args):
            return replace(self.context,epochs={'connection_epoch':1})
        self.handler = self.make_handler(resolve_context=incomplete)
        self.assertIn('error',(await self.handle()).response)
        self.assertEqual(self.calls,[])

    async def test_all_original_metadata_must_match_trusted_context(self):
        for key in ('run_id','turn_id','action_id','execution_id','session_id','generation',
                    'tenant_id','product_id','device_id','connection_epoch','deadline_at','timeout_ms'):
            meta = self.meta()
            del meta[key]
            with self.subTest(key=key):
                self.assertIn('error',(await self.handle(self.request(_meta=meta))).response)
        for key,value in [('run_id','another'),('generation',True),('connection_epoch','2'),('device_id','another'),
                          ('tool_call_id','not-the-original-call')]:
            meta = {**self.meta(),key:value}
            self.assertIn('error',(await self.handle(self.request(_meta=meta))).response)
        self.assertEqual(self.calls,[])

    async def test_schema_and_execution_reject_cross_product_and_prompt(self):
        for arguments in ({**asdict(self.spec),'target_ref':'lamp-2'},
                          {**asdict(self.spec),'parameters':{'prompt':'do anything'}},
                          {**asdict(self.spec),'url':'https://example.invalid'},
                          {**asdict(self.spec),'parameters':{'on':False}}):
            result = await self.handle(self.request(arguments=arguments))
            self.assertEqual(result.response['error']['message'],'task_spec_not_approved')
        self.assertEqual(self.calls,[])

    async def test_prepared_platform_text_is_not_completion_or_receipt(self):
        prepared = await self.handle()
        response,receipt = prepared.response,prepared.receipt
        self.assertIsNotNone(receipt)
        value = response['result']['structuredContent']
        self.assertEqual(json.loads(response['result']['content'][0]['text']),value)
        self.assertEqual(value['platform_replies'][0]['text'],'设备已执行')
        self.assertEqual(value['execution_state'],'unknown')
        self.assertIsNone(value['tool_result'])
        self.assertEqual(value['physical_observation'],{'state':'not_observed'})
        self.assertFalse(value['remote_completion_proven'])
        self.assertFalse(value['automatic_retry_allowed'])
        self.assertNotIn('continuation',value)
        self.assertNotIn('delivery_id',json.dumps(response))
        self.assertEqual(receipt.context,self.context)
        self.assertEqual(self.reducer.delivery_record('assistant-1')['delivery_state'],'intent')
        self.assertEqual(self.bridge.evidence(receipt.task_id)['wait_state'],'accepted')

    async def test_http_success_never_ack_and_true_applied_receipt_required(self):
        pending = (await self.handle()).receipt
        with self.assertRaisesRegex(TaskMCPError,'applied_continuation'):
            await self.handler.acknowledge(pending,{'http_status':200},'fixture-authenticated-peer')
        self.assertEqual(self.reducer.delivery_record('assistant-1')['delivery_state'],'intent')
        async def verify(principal,descriptor,receipt):
            return (principal == descriptor.principal and receipt == {
                'fixture_original_run_applied':descriptor.context.run_id,
                'response_sha256':descriptor.response_sha256})
        self.handler.verify_receipt = verify
        with self.assertRaises(TaskMCPError):
            await self.handler.acknowledge(pending,{'http_status':200},'fixture-authenticated-peer')
        result = await self.handler.acknowledge(pending,{
            'fixture_original_run_applied':pending.context.run_id,'response_sha256':pending.response_sha256},
            'fixture-authenticated-peer')
        self.assertEqual(result['wait_state'],'returned')
        self.assertEqual(result['execution_state'],'unknown')
        self.assertEqual(self.reducer.pending_deliveries(),[])

    async def test_restart_duplicate_returns_query_only_without_submit_or_text_resume(self):
        first = await self.handle()
        self.bridge.close()
        self.make_bridge()
        self.handler = self.make_handler()
        request = self.request()
        request['id'] = 'retry-new-rpc-id'
        result = await self.handle(request)
        self.assertIsNone(result.receipt)
        value = result.response['result']['structuredContent']
        self.assertEqual(value['platform_replies'],[])
        self.assertEqual(value['reason'],'existing_result_query_only')
        self.assertEqual(value['submission_state'],'accepted')
        self.assertEqual(len(self.calls),1)
        self.assertEqual(self.reducer.delivery_record(first.receipt.message_id)['delivery_state'],'intent')

    async def test_wait_timeout_closes_only_local_output_unknown_stays_unknown(self):
        async def unknown(request_id,text,**kwargs):
            self.calls.append((request_id,text))
            self.reducer.begin(request_id)
            raise TimeoutError('fixture private failure')
        self.channel.submit = unknown
        result = await self.handle()
        value = result.response['result']['structuredContent']
        self.assertEqual(value['wait_state'],'cancelled')
        self.assertEqual(value['submission_state'],'unknown')
        self.assertFalse(value['remote_cancel_confirmed'])
        self.assertIsNone(result.receipt)
        await self.handle()
        self.assertEqual(len(self.calls),1)

    async def test_caller_cancellation_persists_original_task_tombstone(self):
        self.reply = False
        self.handler = self.make_handler(reply_wait_seconds=30)
        pending = asyncio.create_task(self.handle())
        for _ in range(30):
            await asyncio.sleep(0)
            if self.reducer.status == 'accepted':
                break
        pending.cancel()
        with self.assertRaises(asyncio.CancelledError):
            await pending
        task_id = self.bridge.task_id(self.context)
        self.assertEqual(self.bridge.evidence(task_id)['wait_state'],'cancelled')
        self.reducer.feed_event(event(),**SCOPE)
        self.assertEqual(self.bridge.evidence(task_id)['platform_replies'],[])
        await self.handle()
        self.assertEqual(len(self.calls),1)

    async def test_runtime_deadline_caps_wait_even_if_config_longer(self):
        self.reply = False
        self.handler = self.make_handler(reply_wait_seconds=30)
        request = self.request(_meta={**self.meta(),'timeout_ms':5})
        result = await asyncio.wait_for(self.handle(request),1)
        self.assertEqual(result.response['result']['structuredContent']['reason'],'local_call_deadline_ended')
        self.assertEqual(self.reducer.status,'cancelled')

    async def test_callback_secrets_and_malformed_rpc_never_echo(self):
        async def bad(*args):
            raise RuntimeError('fixture-secret-token')
        self.handler = self.make_handler(authenticate=bad)
        self.assertNotIn('fixture-secret-token',json.dumps((await self.handle()).response))
        self.handler = self.make_handler()
        for mutation in ({'id':True},{'method':'unknown'},{'params':[]},{'extra':'bad'}):
            self.assertIn('error',(await self.handle({**self.request(),**mutation})).response)
        self.assertEqual(self.calls,[])

    async def test_expired_original_task_is_query_only_not_a_fresh_submit(self):
        await self.handle()
        self.bridge.clock = lambda:1061
        result = await self.handle()
        self.assertIsNone(result.receipt)
        value = result.response['result']['structuredContent']
        self.assertEqual(value['submission_state'],'accepted')
        self.assertEqual(value['platform_replies'],[])
        self.assertEqual(value['reason'],'original_task_deadline_ended_query_only')
        self.assertEqual(len(self.calls),1)

    async def test_authority_resolution_consumes_rpc_timeout_before_dispatch(self):
        async def slow(*args):
            await asyncio.sleep(0.02)
            return self.context
        self.handler.resolve_context = slow
        result = await self.handle(self.request(_meta={**self.meta(),'timeout_ms':5}))
        self.assertEqual(result.response['error']['message'],'task_deadline_expired')
        self.assertEqual(self.calls,[])

    async def test_different_principal_and_cancelled_late_receipt_cannot_resume(self):
        prepared = await self.handle()
        async def another(peer):
            return 'another-runtime'
        self.handler.authenticate = another
        with self.assertRaisesRegex(TaskMCPError,'principal_mismatch'):
            await self.handler.acknowledge(prepared.receipt,{},'different-peer')
        self.handler.authenticate = self.authenticate
        async def fixture_verified(*args):
            return True  # Authenticated applied receipt simulation only.
        self.handler.verify_receipt = fixture_verified
        self.bridge.cancel(prepared.receipt.task_id)
        result = await self.handler.acknowledge(prepared.receipt,{},'fixture-authenticated-peer')
        self.assertEqual(result['wait_state'],'cancelled')
        self.assertEqual(result['platform_replies'],[])
        self.assertEqual(self.reducer.status,'cancelled')

    async def test_existing_runtime_unixnano_integer_ids_are_preserved_exactly(self):
        nano = 1793696400123456789
        requests = [
            {'jsonrpc':'2.0','id':nano,'method':'initialize','params':{'protocolVersion':PROTOCOL_VERSION}},
            {'jsonrpc':'2.0','id':nano+1,'method':'tools/list','params':{}},
            {**self.request(),'id':nano+2},
        ]
        for request in requests:
            result = await self.handle(request)
            self.assertNotIn('error',result.response)
            self.assertEqual(result.response['id'],request['id'])
            self.assertEqual(json.loads(json.dumps(result.response))['id'],request['id'])
            if result.receipt:
                self.assertEqual(result.receipt.rpc_id,request['id'])
        for invalid in (True,2**63,-2**63-1,float(nano)):
            result = await self.handle({**self.request(),'id':invalid})
            self.assertEqual(result.response['error']['message'],'invalid_request_id')


if __name__ == '__main__':
    unittest.main()
