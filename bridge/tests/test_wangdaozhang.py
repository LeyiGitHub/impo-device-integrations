"""Native companion safeguards; factory firmware/physical audio are separate."""
import asyncio
import io
import json
from pathlib import Path
import tempfile
import time
from types import SimpleNamespace
import unittest
from unittest.mock import patch
import urllib.error
import urllib.request
import wave

from impo_devices.core import Controller, DeviceError, Journal, Registry
from impo_devices.delegation import ImpoDelegateRunner, TaskError, TaskManager, TaskStore
from impo_devices.wangdaozhang_service import NativeWorker
from impo_devices.wangdaozhang import AudioServer, NativeProvider, NativeShell, NativeTransport, private_ipv4

CHIP = "f17c0a1a322ed2ad"
BOOT = "a"*32


class NativeTaskWaitTests(unittest.IsolatedAsyncioTestCase):
    async def test_background_ack_frees_polling_before_final_and_new_request_is_independent(self):
        with tempfile.TemporaryDirectory() as directory:
            store=TaskStore(Path(directory)/'tasks.sqlite3',task_prefix='wd-')
            release=asyncio.Event(); dispatched=[]; calls=[]
            async def runner(task_id, request):
                dispatched.append((task_id,request))
                await release.wait()
                return {'text':'本次查询已完成。'}
            manager=TaskManager(store,runner,retain_cancelled_results=True)
            def received(op,**kw):calls.append((op,kw));return {'ok':True}
            worker=NativeWorker(None,manager,SimpleNamespace(transport=SimpleNamespace(request=received),directory=directory),CHIP)
            first=dict(call_id='first',kind='delegate',request='查询瑞奇状态',remaining_ms=108000,background=True)
            await asyncio.wait_for(worker._handle(BOOT,first),1)
            self.assertEqual([c[0] for c in calls],['accept'])
            self.assertEqual(json.loads(calls[0][1]['text'])['state'],'submitting')
            self.assertEqual(len(worker.result_jobs),1)
            await asyncio.wait_for(worker._handle(BOOT,dict(first,call_id='second',request='查询小微状态')),1)
            await asyncio.wait_for(worker._handle(BOOT,first),1)  # Lost accept receipt: no new task.
            self.assertEqual(len(worker.result_jobs),2)
            self.assertEqual(store.db.execute('SELECT count(*) FROM tasks').fetchone()[0],2)
            release.set()
            await asyncio.gather(*list(worker.result_jobs.values()))
            self.assertEqual(len(dispatched),2)
            self.assertEqual([c[0] for c in calls].count('task_reply'),2)
            self.assertEqual({c[1]['task_id'] for c in calls if c[0]=='task_reply'}, {x[0] for x in dispatched})
            await manager.close();store.db.close()

    async def test_background_lost_accept_still_observes_original_job_without_retry(self):
        with tempfile.TemporaryDirectory() as directory:
            store=TaskStore(Path(directory)/'tasks.sqlite3',task_prefix='wd-');dispatched=[];calls=[]
            async def runner(task_id,request):dispatched.append(task_id);return {'text':'执行结果已返回。'}
            manager=TaskManager(store,runner,retain_cancelled_results=True)
            def received(op,**kw):
                calls.append(op)
                if op=='accept':raise DeviceError('network_result_unknown','receipt lost')
                return {'ok':True}
            worker=NativeWorker(None,manager,SimpleNamespace(transport=SimpleNamespace(request=received),directory=directory),CHIP)
            with self.assertRaises(DeviceError):
                await worker._handle(BOOT,dict(call_id='only',kind='delegate',request='查询瑞奇状态',remaining_ms=108000,background=True))
            await asyncio.gather(*list(worker.result_jobs.values()))
            self.assertEqual(calls,['accept','task_reply']);self.assertEqual(len(dispatched),1)
            await manager.close();store.db.close()

    async def test_background_result_receipt_recovery_repeats_only_identical_result(self):
        with tempfile.TemporaryDirectory() as directory:
            store=TaskStore(Path(directory)/'tasks.sqlite3',task_prefix='wd-');dispatched=[];results=[]
            async def runner(task_id,request):dispatched.append(task_id);return {'text':'当前状态已返回。'}
            manager=TaskManager(store,runner,retain_cancelled_results=True)
            def received(op,**kw):
                if op=='task_reply':
                    results.append(kw)
                    if len(results)==1:raise DeviceError('network_result_unknown','response lost')
                return {'ok':True}
            worker=NativeWorker(None,manager,SimpleNamespace(transport=SimpleNamespace(request=received),directory=directory),CHIP)
            await worker._handle(BOOT,dict(call_id='one',kind='delegate',request='查询瑞奇状态',remaining_ms=108000,background=True))
            await asyncio.gather(*list(worker.result_jobs.values()))
            self.assertEqual(len(dispatched),1);self.assertEqual(len(results),2)
            self.assertEqual(results[0]['text'],results[1]['text'])
            self.assertEqual(results[0]['task_id'],results[1]['task_id'])
            await manager.close();store.db.close()

    async def test_queued_job_deadline_expires_before_it_can_dispatch(self):
        with tempfile.TemporaryDirectory() as directory:
            store=TaskStore(Path(directory)/'tasks.sqlite3',task_prefix='wd-')
            lock=asyncio.Lock();release=asyncio.Event();dispatched=[]
            async def runner(task_id,request):
                async with lock:
                    dispatched.append(task_id)
                    await release.wait()
                    return {'text':'完成'}
            manager=TaskManager(store,runner,retain_cancelled_results=True)
            first=manager.start(CHIP,BOOT,'first','查询一',deadline=time.time()+1)
            await asyncio.sleep(0)
            second=manager.start(CHIP,BOOT,'second','查询二',deadline=time.time()+0.02)
            await asyncio.sleep(0.04)
            self.assertEqual(manager.query(second['task_id'],CHIP,BOOT,'second')['state'],'unknown')
            release.set();await asyncio.gather(*list(manager.jobs.values()))
            self.assertEqual(dispatched,[first['task_id']])
            await manager.close();store.db.close()

    async def test_background_query_is_snapshot_and_never_waits_or_resubmits(self):
        with tempfile.TemporaryDirectory() as directory:
            store=TaskStore(Path(directory)/'tasks.sqlite3',task_prefix='wd-')
            item,_=store.start(CHIP,BOOT,'old','原任务')
            manager=TaskManager(store,retain_cancelled_results=True);calls=[]
            def received(op,**kw):calls.append((op,kw));return {'ok':True}
            worker=NativeWorker(None,manager,SimpleNamespace(transport=SimpleNamespace(request=received),directory=directory),CHIP)
            await asyncio.wait_for(worker._handle(BOOT,dict(call_id='query',kind='last_result',remaining_ms=108000,background=True)),1)
            self.assertEqual(json.loads(calls[-1][1]['text'])['task_id'],item['task_id'])
            self.assertEqual(json.loads(calls[-1][1]['text'])['state'],'pending')
            self.assertFalse(manager.jobs);store.db.close()

    async def test_no_argument_latest_result_is_scoped_and_never_dispatches(self):
        with tempfile.TemporaryDirectory() as directory:
            store=TaskStore(Path(directory)/'tasks.sqlite3',task_prefix='wd-')
            manager=TaskManager(store,retain_cancelled_results=True)
            old,_=store.start(CHIP,BOOT,'original','拍一张照片')
            store.update(old['task_id'],'reply_received',{'text':'当前画面有人，照片已存。'})
            store.start('other-chip',BOOT,'foreign','其他设备任务')
            store.start(CHIP,'b'*32,'foreign-boot','旧启动任务')
            calls=[]
            def received(op,**kwargs):calls.append((op,kwargs));return {'ok':True}
            worker=NativeWorker(None,manager,SimpleNamespace(transport=SimpleNamespace(request=received),directory=directory),CHIP)
            await worker._handle(BOOT,dict(call_id='latest',kind='last_result',remaining_ms=24000))
            value=json.loads(calls[-1][1]['text'])
            self.assertEqual(value['task_id'],old['task_id'])
            self.assertEqual(value['state'],'reply_received')
            self.assertTrue(value['from_previous_turn'])
            self.assertEqual(value['platform_reply']['text'],'当前画面有人，照片已存。')
            self.assertFalse(manager.jobs)
            await worker._handle('c'*32,dict(call_id='empty',kind='last_result',remaining_ms=24000))
            self.assertEqual(json.loads(calls[-1][1]['text'])['error'],'no_task_current_boot')
            self.assertEqual([op for op,_ in calls],['reply','reply'])
            self.assertEqual(store.db.execute('SELECT count(*) FROM tasks').fetchone()[0],3)
            store.db.close()

    async def test_short_native_wait_keeps_remote_job_and_result_query_never_dispatches(self):
        with tempfile.TemporaryDirectory() as directory:
            store = TaskStore(Path(directory)/"tasks.sqlite3", task_prefix="wd-")
            release = asyncio.Event()
            dispatched = []
            async def runner(task_id, request):
                dispatched.append(task_id)
                await release.wait()
                return {"text": "瑞奇在线"}
            manager = TaskManager(store, runner, retain_cancelled_results=True)
            calls = []
            def received(op, **kwargs):
                calls.append((op, kwargs))
                return {"ok":True}
            transport = SimpleNamespace(request=received)
            worker = NativeWorker(None, manager, SimpleNamespace(transport=transport,directory=directory), CHIP)
            worker.wait_seconds = 0.01
            await worker._handle(BOOT, {"call_id":"cloud-one", "kind":"delegate", "request":"查询瑞奇在线状态", "remaining_ms":24000})
            task_id = dispatched[0]
            result = json.loads(calls[-1][1]["text"])
            self.assertEqual(result["state"], "submitting")
            self.assertTrue(result['result_pending'])
            self.assertEqual(result['execution_state'],'unconfirmed')
            self.assertEqual(result['next_tool'],'impo_task_result')
            self.assertEqual(result['next_arguments'],{'task_id':task_id})
            self.assertLessEqual(len(calls[-1][1]['text'].encode()),780)
            self.assertIn(task_id, manager.jobs)
            release.set()
            await asyncio.gather(*list(manager.jobs.values()))
            await worker._handle(BOOT, {"call_id":"cloud-two", "kind":"result", "task_id":task_id, "remaining_ms":24000})
            result = json.loads(calls[-1][1]["text"])
            self.assertEqual(result["state"], "reply_received")
            self.assertEqual(result["platform_reply"]["text"], "瑞奇在线")
            self.assertEqual(dispatched, [task_id])
            self.assertEqual(json.loads((Path(directory)/'native-tool-status.json').read_text())['native_reply_state'],'submitted')
            await worker._handle("b"*32, {"call_id":"foreign", "kind":"result", "task_id":task_id, "remaining_ms":24000})
            self.assertEqual(json.loads(calls[-1][1]["text"])["state"], "error")
            self.assertEqual(dispatched, [task_id])
            await manager.close()
            store.db.close()


    async def test_sixty_six_second_vision_job_returns_final_without_model_polling_or_replay(self):
        with tempfile.TemporaryDirectory() as directory:
            store=TaskStore(Path(directory)/'tasks.sqlite3',task_prefix='wd-')
            release=asyncio.Event(); dispatched=[]; calls=[]; elapsed=0.0
            async def runner(task_id,request):
                dispatched.append(task_id)
                await release.wait()
                return {'text':'瑞奇三个方向找过了，照片已存；当前画面未找到手机。'}
            manager=TaskManager(store,runner,retain_cancelled_results=True)
            def received(op,**kw):calls.append((op,kw));return {'ok':True}
            worker=NativeWorker(None,manager,SimpleNamespace(transport=SimpleNamespace(request=received),directory=directory),CHIP)
            async def advance(seconds):
                nonlocal elapsed
                elapsed+=seconds
                if elapsed>=66:release.set()
                await asyncio.sleep(0)
            clock=SimpleNamespace(time=time.time,monotonic=lambda:elapsed)
            runtime=SimpleNamespace(sleep=advance,to_thread=asyncio.to_thread)
            pending=dict(call_id='vision-call',kind='delegate',request='让瑞奇三个方向找手机',remaining_ms=108000)
            with patch('impo_devices.wangdaozhang_service.time',clock),patch('impo_devices.wangdaozhang_service.asyncio',runtime):
                await worker._handle(BOOT,pending)
                self.assertGreaterEqual(elapsed,66)
                self.assertEqual(len(calls),1)
                value=json.loads(calls[0][1]['text'])
                self.assertEqual(value['state'],'reply_received')
                self.assertIn('三个方向',value['platform_reply']['text'])
                await worker._handle(BOOT,pending)
            self.assertEqual(len(dispatched),1)
            self.assertEqual(store.db.execute('SELECT count(*) FROM tasks').fetchone()[0],1)
            history=json.loads((Path(directory)/'native-tool-events.json').read_text())
            self.assertEqual([row['task_state'] for row in history],['reply_received']*2)
            self.assertEqual(history[0]['wait_budget_seconds'],95)
            await manager.close();store.db.close()

    async def test_unknown_remote_outcome_never_becomes_not_sent_or_a_retry(self):
        with tempfile.TemporaryDirectory() as directory:
            store=TaskStore(Path(directory)/'tasks.sqlite3',task_prefix='wd-');dispatched=[];calls=[]
            async def uncertain(task_id,request):
                dispatched.append(task_id)
                raise TimeoutError('The physical action may already have happened')
            manager=TaskManager(store,uncertain,retain_cancelled_results=True)
            def received(op,**kw):calls.append((op,kw));return {'ok':True}
            worker=NativeWorker(None,manager,SimpleNamespace(transport=SimpleNamespace(request=received),directory=directory),CHIP)
            await worker._handle(BOOT,dict(call_id='uncertain',kind='delegate',request='让瑞奇点头',remaining_ms=108000))
            value=json.loads(calls[-1][1]['text'])
            self.assertEqual(value['state'],'unknown')
            self.assertEqual(value['execution_state'],'unconfirmed')
            self.assertIn('可能已经执行',value['message'])
            self.assertEqual(value['next_tool'],'task_result')
            await worker._handle(BOOT,dict(call_id='read-only',kind='last_result',remaining_ms=108000))
            self.assertEqual(len(dispatched),1)
            self.assertLessEqual(len(calls[-1][1]['text'].encode()),780)
            await manager.close();store.db.close()


class NativeWireTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.transport = NativeTransport({'usb_serial': CHIP}, CHIP, self.tmp.name)

    def shell(self, **changes):
        value = dict(chip=CHIP, protocol=1, extension='wangdaozhang-native/0.2.3', boot=BOOT, id='wire', ok=True)
        value.update(changes)
        shell = SimpleNamespace(process=SimpleNamespace(stdin=io.BytesIO()), buffer='')
        def until(predicate):
            self.assertTrue(predicate('IMPO_NATIVE '+json.dumps(value)+'\n'))
        shell._until = until
        return shell

    def test_actual_response_identity_protocol_extension_and_boot_are_checked(self):
        for changes in ({'chip':'0'*16}, {'protocol':True}, {'protocol':2},
                        {'extension':'unrecognized'}, {'boot':'bad'}, {'boot':'b'*32}):
            with self.subTest(changes=changes), self.assertRaises(DeviceError):
                self.transport._exchange(self.shell(**changes), {'id':'wire','op':'stop','boot':BOOT},time.time()+5)
        value = self.transport._exchange(self.shell(),{'id':'wire','op':'status','boot':BOOT},time.time()+5)
        self.assertTrue(value['ok'])

    def test_expired_operation_cannot_write_to_usb(self):
        shell = self.shell()
        with self.assertRaises(DeviceError):
            self.transport._exchange(shell, {'id':'wire','op':'play'},time.time()-1)
        self.assertEqual(shell.process.stdin.getvalue(),b'')

    def test_native_delivery_evidence_excludes_tool_arguments_and_transcripts(self):
        shell = NativeShell('unused', [], time.time()+5)
        shell.event_path = Path(self.tmp.name)/'wire.json'
        call = {'id':'native-call', 'params':{'name':'impo_delegate', 'arguments':{'request':'private utterance'}}}
        reply = {'id':'native-call', 'result':{'name':'impo_delegate','isError':False,
                 'content':[{'text':json.dumps({'state':'submitting','unrelated':'private result'})}]}}
        shell.buffer = ('MCP message received: '+json.dumps(call)+'\nMCP call response received: '+json.dumps(reply)
                        +'\nMCP async response sent successfully to cloud\nAuthorization: private credential')
        with patch('impo_devices.ls26_usb.Shell._until',return_value='wire-response'):
            self.assertEqual(shell._until(lambda _:True),'wire-response')
        value = shell.event_path.read_text()
        self.assertNotIn('private',value)
        events = json.loads(value)
        self.assertEqual([e['event'] for e in events],['native_call','native_response','native_async_sent'])
        self.assertEqual(events[1]['state'],'submitting')

    def test_overlong_request_id_cannot_open_a_shell(self):
        with patch.object(self.transport.usb,'_selector') as selector, self.assertRaises(DeviceError):
            self.transport.request('play',request_id='x'*97,deadline=time.time()+5)
        selector.assert_not_called()

    def test_queries_and_usb_health_share_one_shell_until_explicit_close(self):
        class PersistentShell:
            opens = closes = 0
            def __init__(self, adb, selector, deadline):
                self.process = SimpleNamespace(poll=lambda: None, stdin=io.BytesIO())
                self.observations = []
            def __enter__(self):
                type(self).opens += 1
                return self
            def __exit__(self,*args): type(self).closes += 1
            def chip_id(self):
                # The legacy USB provider still verifies this for health.
                # Native RPCs use the chip from their own framed handshake.
                self.legacy_chip_reads = getattr(self,'legacy_chip_reads',0)+1
                return CHIP
            def version(self): return '3.1.0-test'
            def volume(self): return 100
            def _until(self,predicate):
                import base64
                command = self.process.stdin.getvalue().split(b'impo ')[-1].strip()
                q = json.loads(base64.b64decode(command))
                self.last_request = q
                self.buffer = 'IMPO_NATIVE '+json.dumps(dict(protocol=1,extension='wangdaozhang-native/0.2.3',command_encoded_max=1900,
                                                            boot=BOOT,chip=CHIP,id=q['id'],ok=True))+'\n'
                assert predicate(self.buffer)
        t = NativeTransport({'usb_serial':CHIP},CHIP,self.tmp.name,shell_class=PersistentShell)
        self.addCleanup(t.close)
        with patch.object(t.usb,'_selector',return_value=['-s',CHIP]), patch.object(t.usb,'_usb_presence',return_value=True):
            t.request('hello',deadline=time.time()+5)
            t.request('hello',deadline=time.time()+5)
            self.assertFalse(hasattr(t.session,'legacy_chip_reads'))
            state, _ = t.execute_usb('device.health',{},request_id='health',deadline=time.time()+5)
            self.assertEqual(state,'completed')
            self.assertEqual(PersistentShell.opens,1)
            self.assertEqual(PersistentShell.closes,0)
            with self.assertRaises(DeviceError):
                t.request('play',request_id='must-not-play',expected_boot='b'*32,deadline=time.time()+5)
            self.assertEqual(PersistentShell.closes,1)


class FakeAudio:
    origin = "http://192.168.8.1:8771"
    calls = 0

    def add(self, data):
        self.calls += 1
        return self.origin + "/" + "b"*64 + ".wav"


class FakeTransport:
    def __init__(self):
        self.hello = dict(ok=True, chip=CHIP, boot=BOOT, protocol=1,
                          media_origin=FakeAudio.origin, native_busy=False,
                          playback_state="idle")
        self.calls = []
        self.drop = False
        self.busy_on_play = False

    def request(self, op, **kwargs):
        if op == "hello":
            return dict(self.hello)
        self.calls.append((op, kwargs))
        if self.drop:
            raise TimeoutError()
        if self.busy_on_play and op == "play":
            return dict(self.hello, ok=False, error="native_voice_busy")
        return dict(self.hello, playback_id=kwargs.get("request_id") if op == "play" else kwargs["playback_id"],
                    playback_state="accepted" if op == "play" else "completed", execution_completed=op == "status")


class NativePlaybackTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.directory = Path(self.tmp.name)
        self.transport, self.audio, self.synthesis_calls = FakeTransport(), FakeAudio(), []

        def synthesize(text, directory, deadline):
            self.synthesis_calls.append(text)
            return b"test-wav"

        self.provider = NativeProvider({}, CHIP, self.directory, transport=self.transport,
                                       audio=self.audio, synthesizer=synthesize)

    def run_command(self, command="speaker.say", params=None, request_id="test-1"):
        return self.provider.execute(command, params if params is not None else {"text": "你好"},
                                     request_id=request_id, deadline=time.time()+5)

    def test_original_conversation_busy_prevents_synthesis_and_dispatch(self):
        self.transport.hello["native_busy"] = True
        state, receipt = self.run_command()
        self.assertEqual(state, "failed")
        self.assertEqual(receipt["reason"], "native_voice_busy")
        self.assertTrue(receipt["not_dispatched"])
        self.assertFalse(self.transport.calls or self.synthesis_calls)

    def test_accepted_is_not_playback_or_human_hearing(self):
        state, receipt = self.run_command()
        self.assertEqual(state, "device_received")
        self.assertIsNone(receipt["execution_started"])
        self.assertIsNone(receipt["execution_completed"])
        self.assertFalse(receipt["playback_completed"])
        self.assertEqual(receipt["audible_effect"], "not_observed")
        saved = self.provider.state_file.read_text()
        self.assertNotIn("你好", saved)
        self.assertNotIn(".wav", saved)

    def test_existing_ownership_is_preserved_when_new_play_is_busy(self):
        self.run_command()
        old = self.provider.state_file.read_bytes()
        self.transport.hello["playback_state"] = "accepted"
        state, receipt = self.run_command(request_id="different-request")
        self.assertEqual(state, "failed")
        self.assertEqual(receipt["reason"], "playback_busy")
        self.assertEqual(self.provider.state_file.read_bytes(), old)
        self.assertEqual(len(self.transport.calls), 1)

    def test_lost_play_reply_stays_unknown_and_durable_controller_does_not_replay(self):
        self.transport.drop = True
        device = dict(id="wd", owner_ref="owner", physical_device_id=CHIP, enabled=True,
                      commands=["speaker.say"])
        path = self.directory / "operations.sqlite3"
        for _ in range(2):
            controller = Controller(Registry([device]), Journal(path), {"wd": self.provider})
            result = controller.execute("wd", "wd", "speaker.say", {"text": "你好"}, "same-id", time.time()+5)
            self.assertEqual(result["status"], "unknown")
        self.assertEqual(len(self.transport.calls), 1)
        self.assertEqual(json.loads(self.provider.state_file.read_text())["state"], "issuance_unknown")

    def test_no_known_owner_never_stops_the_original_conversation(self):
        state, receipt = self.run_command("speaker.stop", {})
        self.assertEqual(state, "completed")
        self.assertEqual(receipt["playback_state"], "not_owned")
        self.assertTrue(receipt["not_dispatched"])
        self.assertFalse(self.transport.calls)

    def test_status_and_stop_are_fenced_to_saved_boot_and_playback(self):
        self.run_command()
        state, receipt = self.run_command("speaker.playback_status", {}, "readback")
        self.assertEqual(state, "completed")
        self.assertTrue(receipt["playback_completed"])
        _, args = self.transport.calls[-1]
        self.assertEqual(args["expected_boot"], BOOT)
        self.assertEqual(args["playback_id"], "test-1")

    def test_wrong_media_origin_and_invalid_text_cannot_dispatch(self):
        self.transport.hello["media_origin"] = "http://other.invalid"
        state, receipt = self.run_command()
        self.assertEqual(state, "failed")
        self.assertFalse(self.transport.calls or self.synthesis_calls)
        with self.assertRaises(DeviceError):
            self.run_command(params={"text": "https://example.com"})


class AudioLeaseTests(unittest.TestCase):
    def test_finite_private_ipv4_only(self):
        for value in ("0.0.0.0", "127.0.0.1", "8.8.8.8", "::1", "example.com"):
            with self.assertRaises(DeviceError):
                private_ipv4(value)

    def test_only_expected_ip_with_live_opaque_asset_can_fetch_and_ranges_work(self):
        audio = AudioServer("192.168.8.1", 8771, "192.168.8.2")
        # Test-only loopback binding avoids depending on any actual office LAN.
        audio.host, audio.port, audio.device_ip = "127.0.0.1", 0, "127.0.0.1"
        self.addCleanup(audio.close)
        path = audio.add(b"0123456789").split(":0", 1)[1]
        url = f"http://127.0.0.1:{audio.server.server_address[1]}"
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        with opener.open(url+path) as response:
            self.assertEqual(response.read(), b"0123456789")
        request = urllib.request.Request(url+path, headers={"Range": "bytes=2-5"})
        with opener.open(request) as response:
            self.assertEqual(response.status, 206)
            self.assertEqual(response.read(), b"2345")
        request = urllib.request.Request(url+path,method='HEAD')
        with opener.open(request) as response:
            self.assertEqual(response.headers['Content-Length'],'10')
            self.assertEqual(response.headers['Accept-Ranges'],'bytes')
            self.assertEqual(response.read(),b'')
        request = urllib.request.Request(url+path,headers={'Range':'bytes=6-32767'})
        with opener.open(request) as response:
            self.assertEqual(response.headers['Content-Range'],'bytes 6-9/10')
            self.assertEqual(response.read(),b'6789')
        for suffix in ("/../identity.json", "/", path+"?token=wrong"):
            with self.assertRaises(urllib.error.HTTPError) as error:
                opener.open(url+suffix)
            self.assertEqual(error.exception.code, 404)
        audio.device_ip = "192.168.8.2"
        with self.assertRaises(urllib.error.HTTPError) as error:
            opener.open(url+path)
        self.assertEqual(error.exception.code, 404)
        audio.device_ip = "127.0.0.1"
        audio.assets[path]["expires"] = 0
        with self.assertRaises(urllib.error.HTTPError) as error:
            opener.open(url+path)
        self.assertEqual(error.exception.code, 404)


class NativeDelegationTests(unittest.IsolatedAsyncioTestCase):
    async def test_new_ledger_namespace_cannot_open_old_sources(self):
        with tempfile.TemporaryDirectory() as td:
            path = Path(td)/"tasks.sqlite3"
            store = TaskStore(path, task_prefix="wd-")
            task, _ = store.start("chip", "boot", "call", "瑞奇在吗")
            self.assertTrue(task["task_id"].startswith("wd-"))
            store.db.close()
            for prefix in ("xw-", "rb-"):
                with self.assertRaises(TaskError):
                    TaskStore(path, task_prefix=prefix)

    async def test_native_model_arguments_are_never_labelled_original_asr(self):
        class Channel:
            def __init__(self):
                self.message = None
                self.reducer = SimpleNamespace(state={"active": None})
            async def submit(self, task_id, message, **kwargs):
                self.message = message
                self.task_id = task_id
            async def next_reply(self, **kwargs):
                return dict(request_id=self.task_id, text="ok", message_id="reply", parent_message_id="parent")
        channel = Channel()
        runner = ImpoDelegateRunner(channel, source_kind="wangdaozhang_native")
        result = await runner("wd-test", "瑞奇在吗")
        self.assertEqual(result["request_id"], "wd-test")
        self.assertIn('"device_request":"瑞奇在吗"', channel.message)
        self.assertNotIn('"user_request"', channel.message)
        self.assertIn("不能视为已经核验的逐字 ASR 原话", channel.message)
        self.assertIn("不要追加旧照片的描述",channel.message)
        self.assertIn("不要承诺联网后自动补做",channel.message)


if __name__ == "__main__":
    unittest.main()
