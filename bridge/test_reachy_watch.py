"""Watch authorization, debounce, event-photo binding and non-replayed sends."""
import asyncio
import base64
import hashlib
import json
from pathlib import Path
import tempfile
import time
import unittest
from unittest.mock import patch

import reachy_bridge as bridge
import reachy_gadget as gadget
import reachy_watch as watch
import watch_sensor_remote as sensor


class WatchTests(unittest.TestCase):
    def setUp(self):
        self.tmp=tempfile.TemporaryDirectory();self.addCleanup(self.tmp.cleanup)
        self.state=patch.object(bridge,'STATE',Path(self.tmp.name));self.state.start();self.addCleanup(self.state.stop)

    def photo(self):
        data=b'\xff\xd8event-frame\xff\xd9'
        return {'data_base64':base64.b64encode(data).decode(),'sha256':hashlib.sha256(data).hexdigest(),'width':960,'height':540}

    def test_off_by_default_and_status_does_not_open_sensors(self):
        with patch.object(gadget,'subprocess') as child,patch.object(bridge,'Robot') as robot:
            result=gadget.execute('reachy.watch',{'action':'status'})
            self.assertFalse(result['active']);robot.assert_not_called();child.run.assert_not_called()

    def test_start_requires_explicit_confirm_and_is_finite(self):
        with self.assertRaises(bridge.BridgeError):
            gadget.execute('reachy.watch',{'action':'start'})
        result=gadget.execute('reachy.watch',{'action':'start','confirm':True,'duration_minutes':2})
        self.assertTrue(result['active']);self.assertEqual(result['config']['warmup_seconds'],20)
        self.assertAlmostEqual(result['config']['expires_epoch']-time.time(),120,delta=1)
        self.assertFalse(gadget.execute('reachy.watch',{'action':'stop'})['active'])

    def test_bounds_and_caller_paths_are_rejected_before_execution(self):
        for params in [{'action':'start','confirm':True,'duration_minutes':999},
                       {'action':'start','confirm':True,'cooldown_seconds':True},
                       {'action':'start','confirm':True,'sensitivity':'unknown'},
                       {'action':'stop','confirm':True},{'action':'status','path':'/etc/passwd'},
                       {'action':'test_message','confirm':False}]:
            with self.subTest(params=params),self.assertRaises(bridge.BridgeError):
                gadget.execute('reachy.watch',params)
        for event_id in ('../last-photo','/etc/passwd','a'*33,True):
            with self.subTest(event_id=event_id),self.assertRaises(bridge.BridgeError):
                gadget.execute('reachy.watch.photo',{'event_id':event_id})

    def test_warmup_cooldown_and_robot_motion_suppression(self):
        t=[0.];gate=watch.EventGate({'warmup_seconds':20,'cooldown_seconds':120},clock=lambda:t[0])
        self.assertIsNone(gate.update(.1,.1))
        t[0]=21;self.assertEqual(gate.update(.1,0),'visual_activity')
        t[0]=30;self.assertIsNone(gate.update(.2,.5))
        t[0]=150;self.assertIsNone(gate.update(.1,0,suppressed=True))
        t[0]=154;self.assertIsNone(gate.update(.1,0))
        t[0]=156;self.assertEqual(gate.update(.1,0),'visual_activity')
        self.assertEqual(gate.counts['suppressed_frames'],1)
        self.assertEqual(gate.counts['changed_frames'],3)

    def test_global_exposure_change_counts_without_person_filter(self):
        gate=watch.EventGate({'warmup_seconds':0})
        self.assertEqual(gate.update(.9,0),'visual_activity')
        self.assertEqual(gate.counts['visual_activity_segments'],1)
        self.assertIsNone(gate.update(float('nan'),0))
        self.assertIsNone(gate.update(.1,float('inf')))
        self.assertEqual(gate.counts['changed_frames'],1)

    def test_small_brief_changes_count_during_notification_cooldown(self):
        t=[0.];gate=watch.EventGate({'warmup_seconds':0,'cooldown_seconds':120},clock=lambda:t[0])
        self.assertEqual(gate.update(.004,0),'visual_activity')
        t[0]=.5;self.assertIsNone(gate.update(0,0))
        t[0]=2.;self.assertIsNone(gate.update(0,0))
        t[0]=3.;self.assertIsNone(gate.update(.004,0))
        self.assertEqual(gate.counts['visual_activity_segments'],2)
        self.assertEqual(gate.counts['changed_frames'],2)

    def test_continuous_change_is_one_segment_until_two_seconds_quiet(self):
        t=[0.];gate=watch.EventGate({'warmup_seconds':0},clock=lambda:t[0])
        for value in (0.,.5,1.,1.5,2.):
            t[0]=value;gate.update(.2,0)
        self.assertEqual(gate.counts['visual_activity_segments'],1)
        t[0]=4.;gate.update(0,0)
        self.assertFalse(gate.segments[0]['active'])
        t[0]=4.5;gate.update(.2,0)
        self.assertEqual(gate.counts['visual_activity_segments'],2)
        self.assertEqual(gate.segments[0]['changed_frames'],5)

    def test_statistics_retain_totals_beyond_bounded_timeline_and_after_stop(self):
        c=watch.configure({'action':'start','confirm':True})['config']
        t=[0.];gate=watch.EventGate({'warmup_seconds':0},clock=lambda:t[0])
        for index in range(205):
            t[0]=index*3;gate.update(.1,0)
        gate.close_segment()
        bridge.atomic_json(watch.directory()/'statistics.json',gate.statistics(c['generation'],'off'))
        self.assertEqual(watch.status()['statistics_scope'],'current_session')
        watch.configure({'action':'stop'})
        result=watch.status()
        self.assertEqual(result['statistics_scope'],'previous_session')
        self.assertEqual(result['statistics']['counts']['visual_activity_segments'],205)
        self.assertEqual(len(result['statistics']['recent_visual_segments']),200)
        self.assertEqual(result['statistics']['older_segments_omitted'],5)

    def test_sensor_run_counts_and_saves_change_without_face_or_person_api(self):
        clock=[0.];owner=self
        class PlainChangeSensors:
            audio_chunks=1;audio_error=None
            def __init__(self):self.camera_frames=0;self.background=None
            def start(self):pass
            def pull(self):
                self.camera_frames+=1;clock[0]+=.5
                if self.camera_frames==4:watch.configure({'action':'stop'})
                return object(),0.
            def motion(self,image):return .004
            def photo(self,image):return owner.photo()
            def close(self):pass
        real_gate=watch.EventGate
        watch.configure({'action':'start','confirm':True,'duration_minutes':2})
        with patch.object(sensor,'Sensors',PlainChangeSensors),patch.object(bridge,'Robot') as robot,\
             patch.object(watch,'EventGate',side_effect=lambda c:real_gate({**c,'warmup_seconds':0},clock=lambda:clock[0])),\
             patch.object(sensor.time,'sleep'):
            robot.return_value.get.side_effect=lambda path:[] if path=='/api/move/running' else {'head_pose':{key:0. for key in bridge.POSE_KEYS}}
            sensor.run()
        result=watch.status();stats=result['statistics']
        self.assertFalse(result['active']);self.assertEqual(stats['phase'],'off')
        self.assertEqual(stats['counts']['changed_frames'],3)
        self.assertEqual(stats['counts']['visual_activity_segments'],1)
        self.assertEqual(stats['counts']['alert_records_created'],1)
        self.assertFalse(result['recent_events'][0]['details']['face_or_person_detection_used'])
        self.assertNotIn('person_activity',json.dumps(result))

    def test_sudden_sound_is_not_claimed_to_be_door_opening(self):
        gate=watch.EventGate({'warmup_seconds':0})
        self.assertEqual(gate.update(0,.1),'sudden_sound')
        message=watch.event_message({'event':'sudden_sound','captured_at':'time','event_id':'a'*32})
        self.assertIn('尚未确认是否为开门声',message)

    def test_event_photo_is_bound_to_event_and_never_recaptures(self):
        event_id=watch.store_event('g','visual_activity',{},self.photo())
        with patch.object(gadget.subprocess,'run') as child,patch.object(bridge,'Robot') as robot:
            result=gadget.execute('reachy.watch.photo',{'event_id':event_id})
            self.assertTrue(result['reused']);self.assertEqual(result['event_id'],event_id)
            self.assertEqual(result['sha256'],self.photo()['sha256'])
            robot.assert_not_called();child.assert_not_called()

    def test_missing_or_corrupt_photo_never_falls_back_to_camera(self):
        with patch.object(gadget.subprocess,'run') as child:
            with self.assertRaisesRegex(bridge.BridgeError,'no new photo'):
                watch.event_photo('a'*32)
            bad=self.photo();bad['sha256']='0'*64
            event_id=watch.store_event('g','sudden_sound',{},bad)
            with self.assertRaisesRegex(bridge.BridgeError,'no new photo'):
                watch.event_photo(event_id)
            child.assert_not_called()

    def test_photo_retention_is_bounded_and_metadata_excludes_image(self):
        for _ in range(watch.MAX_EVENTS+3):
            watch.store_event('g','visual_activity',{},self.photo())
        self.assertEqual(len(list((watch.directory()/'events').glob('*.json'))),watch.MAX_EVENTS)
        result=watch.status()
        self.assertEqual(len(result['recent_events']),watch.MAX_EVENTS)
        self.assertNotIn('data_base64',json.dumps(result))

    def test_setup_message_is_fixed_and_does_not_arm(self):
        result=gadget.execute('reachy.watch',{'action':'test_message','confirm':True})
        self.assertFalse(result['watch_active']);self.assertTrue(result['queued'])
        self.assertEqual(result['delivery'],'not_yet_confirmed')

    def test_sensor_startup_failure_is_retained_without_rearming(self):
        watch.configure({'action':'start','confirm':True,'duration_minutes':2})
        with patch.object(sensor,'Sensors',side_effect=RuntimeError('camera negotiation failed')):
            with self.assertRaisesRegex(RuntimeError,'camera negotiation failed'):
                sensor.run()
        result=watch.status()
        self.assertEqual(result['runtime']['state'],'sensor_failed')
        self.assertIn('camera negotiation failed',result['last_sensor_failure']['error'])
        watch.configure({'action':'stop'})
        self.assertFalse(watch.status()['active'])
        self.assertIn('camera negotiation failed',watch.status()['last_sensor_failure']['error'])

    def test_repeated_zero_camera_timestamps_do_not_stall_arrival_sampling(self):
        arrival=[0.];gate=sensor.CameraFrameGate(clock=lambda:arrival[0])
        accepted=[]
        for index in range(71):
            # Actual camera probe:71 buffers with identical PTS=0 over7sec.
            arrival[0]=index/10
            if gate.accept():accepted.append(arrival[0])
        self.assertEqual(len(accepted),15)
        self.assertTrue(all(b-a>=.5 for a,b in zip(accepted,accepted[1:])))


class Sender:
    registered_at=1.
    def __init__(self,error=None):
        self.calls=[];self.error=error
    async def send_chat(self,text):
        self.calls.append(text)
        if self.error:
            raise self.error
        return {'ok':True,'status':200}


class DeliveryTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.tmp=tempfile.TemporaryDirectory();self.addCleanup(self.tmp.cleanup)
        self.state=patch.object(bridge,'STATE',Path(self.tmp.name));self.state.start();self.addCleanup(self.state.stop)
        self.c=watch.configure({'action':'start','confirm':True})['config']

    async def test_accepted_send_is_not_equated_to_phone_delivery_and_not_repeated(self):
        event_id=watch.store_event(self.c['generation'],'visual_activity',{},None)
        sender=Sender();m=watch.WatchManager(lambda:sender,asyncio.Event(),'python','helper')
        await m.deliver();await m.deliver()
        record=watch.read_json(watch.directory()/'events'/(event_id+'.json'))
        self.assertEqual(record['delivery'],'api_accepted');self.assertEqual(len(sender.calls),1)
        self.assertNotIn('phone_delivered',record)

    async def test_unknown_send_outcome_is_never_automatically_replayed(self):
        event_id=watch.store_event(self.c['generation'],'sudden_sound',{},None)
        sender=Sender(TimeoutError());m=watch.WatchManager(lambda:sender,asyncio.Event(),'python','helper')
        await m.deliver();await m.deliver()
        record=watch.read_json(watch.directory()/'events'/(event_id+'.json'))
        self.assertEqual(record['delivery'],'unknown_not_retried');self.assertEqual(len(sender.calls),1)

    async def test_stop_prevents_unsent_event_notification(self):
        event_id=watch.store_event(self.c['generation'],'visual_activity',{},None)
        watch.configure({'action':'stop'})
        sender=Sender();m=watch.WatchManager(lambda:sender,asyncio.Event(),'python','helper')
        await m.deliver()
        self.assertEqual(sender.calls,[])
        self.assertEqual(watch.read_json(watch.directory()/'events'/(event_id+'.json'))['delivery'],'not_sent_inactive_or_stale')

    async def test_service_restart_disarms_without_launching_sensors(self):
        stop=asyncio.Event();m=watch.WatchManager(lambda:None,stop,'python','helper')
        with patch.object(asyncio,'create_subprocess_exec') as child:
            task=asyncio.create_task(m.run());await asyncio.sleep(.03)
            stop.set();await task
            self.assertFalse(watch.config()['active']);child.assert_not_called()

    async def test_sensor_exit_disarms_once_and_preserves_error_across_off_loop(self):
        stop=asyncio.Event();m=watch.WatchManager(lambda:None,stop,'python','helper')
        class FailedChild:
            returncode=1
        async def launch(*args,**kwargs):
            watch.record_sensor_failure(watch.config()['generation'],'Camera: not-negotiated')
            return FailedChild()
        with patch.object(asyncio,'create_subprocess_exec',side_effect=launch) as child:
            task=asyncio.create_task(m.run())
            try:
                await asyncio.sleep(.03)
                watch.configure({'action':'start','confirm':True})
                for _ in range(100):
                    if watch.config().get('reason')=='sensor_process_exited_no_auto_restart':
                        break
                    await asyncio.sleep(.02)
                await asyncio.sleep(.55)
                result=watch.status()
                self.assertFalse(result['active'])
                self.assertEqual(result['runtime']['state'],'sensor_failed')
                self.assertEqual(result['runtime']['error'],'Camera: not-negotiated')
                self.assertEqual(result['last_sensor_failure']['sensor_exit_code'],1)
                self.assertEqual(child.call_count,1)
            finally:
                stop.set();await task

    async def test_delayed_test_message_allows_backgrounding_and_sends_once(self):
        result=watch.configure({'action':'test_message','confirm':True,'delay_seconds':90})
        sender=Sender();m=watch.WatchManager(lambda:sender,asyncio.Event(),'python','helper')
        await m.deliver();self.assertEqual(sender.calls,[])
        path=watch.directory()/'test-message.json';record=watch.read_json(path)
        with patch.object(time,'time',return_value=record['not_before_epoch']+1):
            await m.deliver();await m.deliver()
        self.assertEqual(len(sender.calls),1)
        self.assertEqual(result['delay_seconds'],90)

    async def test_expired_pending_test_is_not_sent_late(self):
        watch.configure({'action':'test_message','confirm':True,'delay_seconds':5})
        path=watch.directory()/'test-message.json';record=watch.read_json(path)
        sender=Sender();m=watch.WatchManager(lambda:sender,asyncio.Event(),'python','helper')
        with patch.object(time,'time',return_value=record['expires_epoch']+1):
            await m.deliver()
        self.assertEqual(sender.calls,[])
        self.assertEqual(watch.read_json(path)['delivery'],'not_sent_expired')


if __name__=='__main__':
    unittest.main()
