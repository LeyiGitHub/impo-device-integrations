import asyncio
import json
from pathlib import Path
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest

from impo_devices.core import DeviceError, Controller, Journal, Registry, validate
from impo_devices.wangdaozhang_story import NativeStory, segments
from impo_devices.wangdaozhang_service import NativeWorker


class StoryTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.effects = []
        self.busy = False
        self.boot = 'a' * 32
        self.finished = False
        self.entered = threading.Event()
        self.release = threading.Event()
        self.addCleanup(self.release.set)
        def hello(deadline):
            return dict(boot=self.boot, native_busy=self.busy, playback_state='idle')
        def play(command, params, **kwargs):
            self.effects.append((command, params, kwargs))
            return 'device_received', {}
        def request(op, **kwargs):
            if kwargs['expected_boot'] != self.boot:
                raise DeviceError('boot_changed', 'test')
            if op == 'stop':
                self.effects.append(('stop', {}, kwargs))
                return dict(ok=True, playback_state='interrupted')
            self.entered.set()
            self.release.wait(0.05)
            return dict(ok=True, playback_state='completed' if self.finished else 'accepted',
                        execution_completed=self.finished)
        self.provider = SimpleNamespace(chip='f17c0a1a322ed2ad', handshake=hello,
                                       _execute_playback=play, transport=SimpleNamespace(request=request))
        self.story = NativeStory(self.provider, self.tmp.name)
        self.addCleanup(self.story.close)

    def call(self, command, params=None, id='test'):
        return self.story.execute(command, params or {}, request_id=id, deadline=time.time()+10)

    def publish(self, text='甲' * 170, kind='text'):
        return self.call('story.publish', dict(title='联调故事', content=text, content_kind=kind))

    def wait_done(self):
        self.story.thread.join(3)
        self.assertFalse(self.story.thread.is_alive())

    def test_publication_and_native_read_preserve_full_text_and_have_no_effect(self):
        text='海' * 3000
        first=self.publish(text)[1]
        second=self.publish(text)[1]
        self.assertEqual(first['version'], second['version'])
        self.assertEqual(self.story.read_native()['story']['content'], text)
        self.assertEqual(self.call('story.read')[1]['story']['content'], text)
        self.assertEqual(self.effects, [])
        with self.assertRaises(DeviceError):
            self.call('story.publish', dict(title='x', content='x'*3001))

    def test_real_controller_validation_authorization_and_journal_reach_story_provider(self):
        from impo_devices.wangdaozhang_story import command_specs
        device=dict(id='ls26-office',owner_ref='owner',physical_device_id='chip',enabled=True,
                    aliases=[],commands=list(command_specs()))
        journal=Journal(Path(self.tmp.name)/'operations.sqlite3')
        provider=SimpleNamespace(commands=set(command_specs()),execute=self.story.execute)
        controller=Controller(Registry([device]),journal,{'ls26-office':provider})
        args=dict(title='测试',content='桥边的蓝灯笼',content_kind='text')
        def run(name,params,id):
            return controller.execute('ls26-office','ls26-office',name,params,id,time.time()+10)
        result=run('story.publish',args,'publication')
        self.assertEqual(result['status'],'completed')
        self.assertEqual(run('story.status',{},'read-status')['evidence']['story']['title'],'测试')
        self.assertEqual(run('story.read',{},'read-content')['evidence']['story']['content'],args['content'])
        duplicate=run('story.publish',args,'publication')
        self.assertTrue(duplicate['duplicate'])
        with journal.connect() as db:
            summary=db.execute('SELECT parameters_summary FROM operations WHERE request_id=?',('publication',)).fetchone()[0]
        self.assertNotIn(args['content'],summary)
        for command in ('story.status','story.read','story.play','story.pause','story.resume','story.stop','story.playback_status'):
            validate(command,{})
            with self.assertRaises(DeviceError):validate(command,{'unexpected':True})
        with self.assertRaises(DeviceError):validate('story.hidden',{})
        self.assertFalse(self.effects)

    def test_native_conversation_and_outline_are_never_replaced_by_play(self):
        self.publish(); self.busy=True
        with self.assertRaises(DeviceError): self.call('story.play')
        self.busy=False; self.publish('故事大纲', 'outline')
        with self.assertRaises(DeviceError): self.call('story.play')
        self.assertFalse(self.effects)

    def test_confirmed_segment_completion_frozen_version_and_no_new_publication_switch(self):
        self.publish(); self.call('story.play', id='original')
        self.assertTrue(self.entered.wait(1))
        loaded=self.story.state['loaded_story']['content_sha256']
        self.publish('完全不同的新稿')
        self.finished=True; self.release.set(); self.wait_done()
        self.assertEqual(self.story.state['state'], 'completed')
        self.assertEqual(self.story.state['completed_segments'], 3)
        self.assertEqual(self.story.state['loaded_story']['content_sha256'], loaded)
        self.assertEqual(''.join(e[1]['text'] for e in self.effects), '甲'*170)

    def test_explicit_pause_resume_restarts_only_interrupted_segment_and_stop_discards(self):
        self.story._set(reason='network_device_offline')
        self.publish(); self.call('story.play', id='play')
        self.assertTrue(self.entered.wait(1))
        self.call('story.pause'); self.release.set(); self.wait_done()
        self.assertEqual(self.story.state['state'], 'paused')
        self.assertIsNone(self.story.state['reason'])
        self.assertTrue(self.story.state['resume_context_available'])
        self.finished=True
        self.call('story.resume', id='resume'); self.wait_done()
        self.assertEqual(self.story.state['state'], 'completed')
        self.assertNotEqual(self.effects[0][2]['request_id'], self.effects[2][2]['request_id'])
        self.call('story.stop')
        with self.assertRaises(DeviceError): self.call('story.resume')

    def test_reboot_or_service_restart_cannot_resume_or_automatically_play(self):
        self.publish(); self.call('story.play'); self.assertTrue(self.entered.wait(1))
        self.call('story.pause'); self.release.set(); self.wait_done()
        self.boot='b'*32
        with self.assertRaises(DeviceError): self.call('story.resume')
        before=len(self.effects)
        restarted=NativeStory(self.provider, self.tmp.name)
        with self.assertRaises(DeviceError): restarted.execute('story.resume', {}, request_id='r', deadline=time.time()+5)
        self.assertEqual(len(self.effects),before)
        self.assertFalse(restarted.state['resume_context_available'])

    def test_unknown_acceptance_never_repeats_or_advances_to_next_segment(self):
        self.publish()
        def failed(*args, **kwargs):
            self.effects.append(kwargs)
            return 'unknown', {'reason':'network_result_unknown'}
        self.provider._execute_playback=failed
        self.call('story.play'); self.wait_done()
        self.assertEqual(len(self.effects),1)
        self.assertEqual(self.story.state['state'],'unknown')
        self.assertFalse(self.story.state['resume_context_available'])

    def test_transient_status_failures_only_repeat_reads_and_require_completion(self):
        self.publish('短故事。')
        reads=[]
        errors=['network_device_offline','network_not_dispatched','network_result_unknown']
        def request(op, **kwargs):
            reads.append(op)
            if errors:
                raise DeviceError(errors.pop(0),'temporary read failure')
            return dict(ok=True,playback_state='completed',execution_completed=True)
        self.provider.transport.request=request
        self.call('story.play'); self.wait_done()
        self.assertEqual(reads,['status']*4)
        self.assertEqual(len(self.effects),1)
        self.assertEqual(self.story.state['state'],'completed')
        self.assertEqual(self.story.state['completed_segments'],1)

    def test_boot_change_during_status_read_is_terminal_without_play_replay(self):
        self.publish('短故事。')
        def request(op, **kwargs):raise DeviceError('boot_changed','restarted')
        self.provider.transport.request=request
        self.call('story.play'); self.wait_done()
        self.assertEqual(len(self.effects),1)
        self.assertEqual(self.story.state['state'],'unknown')
        self.assertEqual(self.story.state['reason'],'boot_changed')
        self.assertEqual(self.story.state['completed_segments'],0)

    def test_explicit_stop_of_unknown_story_cannot_cancel_a_newer_short_phrase(self):
        state_file=Path(self.tmp.name)/'native-playback.json'
        self.provider.state_file=state_file
        self.story._set(state='unknown',boot=self.boot,playback_id='old-story')
        state_file.write_text(json.dumps(dict(boot=self.boot,playback_id='new-short-phrase')))
        self.assertEqual(self.call('story.stop')[0],'unknown')
        self.assertEqual(self.story.state['state'],'unknown')
        self.assertFalse(self.effects)
        state_file.write_text(json.dumps(dict(boot=self.boot,playback_id='old-story')))
        def stop(command,params,**kwargs):
            self.effects.append(command)
            return 'device_received',dict(playback_state='interrupted')
        self.provider._execute_playback=stop
        self.assertEqual(self.call('story.stop')[0],'device_received')
        self.assertEqual(self.story.state['state'],'stopped')
        self.assertEqual(self.effects,['speaker.stop'])

    def test_pause_during_real_provider_synthesis_never_starts_delayed_audio(self):
        from impo_devices.wangdaozhang import NativeProvider
        synthesizing=threading.Event(); release=threading.Event(); sent=[]
        def synth(*args):synthesizing.set();release.wait(2);return b'fake-wav'
        def request(op,**kwargs):
            if op=='hello':return dict(ok=True,boot=self.boot,media_origin='https://example.test',native_busy=False,playback_state='idle')
            sent.append(op);return dict(ok=True,boot=self.boot,playback_id=kwargs.get('request_id'),playback_state='accepted')
        transport=SimpleNamespace(request=request)
        audio=SimpleNamespace(origin='https://example.test',add=lambda b:'https://example.test/media.wav')
        provider=NativeProvider({},'chip',self.tmp.name,transport=transport,audio=audio,synthesizer=synth)
        provider.story.execute('story.publish',dict(title='测试',content='一句故事。'),request_id='p',deadline=time.time()+5)
        provider.execute('story.play',{},request_id='play',deadline=time.time()+5)
        self.assertTrue(synthesizing.wait(1))
        provider.execute('story.pause',{},request_id='pause',deadline=time.time()+5)
        release.set();provider.story.thread.join(3)
        self.assertEqual(provider.story.state['state'],'paused')
        self.assertFalse(sent)


class NativeStoryReadTests(unittest.IsolatedAsyncioTestCase):
    async def test_story_tool_full_text_is_not_truncated_or_sent_as_agent_task(self):
        with tempfile.TemporaryDirectory() as td:
            calls=[]
            def received(op, **kwargs): calls.append((op,kwargs)); return {'ok':True}
            story=SimpleNamespace(read_native=lambda:dict(state='published',story=dict(content='海'*3000)))
            p=SimpleNamespace(directory=td, story=story, transport=SimpleNamespace(request=received))
            worker=NativeWorker(None, None, p, 'chip')
            await worker._handle('a'*32, {'call_id':'native-story', 'kind':'story'})
            self.assertEqual(json.loads(calls[0][1]['text'])['story']['content'], '海'*3000)
            recorded=json.loads((Path(td)/'native-story-status.json').read_text())
            self.assertNotIn('海', json.dumps(recorded, ensure_ascii=False))
            self.assertEqual(recorded['native_reply_state'],'submitted')
