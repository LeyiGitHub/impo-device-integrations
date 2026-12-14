"""Exercise finite motion and fault behavior through a real local HTTP server."""
import copy
import http.server
import json
import math
from pathlib import Path
import tempfile
import threading
import unittest
from unittest.mock import patch
import uuid

import reachy_bridge as bridge
import reachy_gadget as gadget
import reachy_motion as motion
from test_reachy_bridge import Daemon


class MotionDaemon(Daemon):
    def do_GET(self):
        if self.path=='/api/daemon/status' and self.server.backend_error:
            self.server.requests.append(('GET',self.path,None))
            self.send_response(200);self.send_header('Content-Type','application/json');self.end_headers()
            self.wfile.write(json.dumps({'state':'running','backend_status':{'ready':True,'error':self.server.backend_error}}).encode());return
        if self.path.startswith('/api/state/full?'):
            self.server.requests.append(('GET',self.path,None))
            if self.server.commanded is None:
                self.server.commanded=copy.deepcopy(self.server.robot_state)
            desired=self.server.commanded
            result={**self.server.robot_state,'target_head_pose':desired['head_pose'],
                    'target_body_yaw':desired['body_yaw'],
                    'target_antennas_position':desired['antennas_position']}
            if self.server.omit_targets:
                result=copy.deepcopy(self.server.robot_state)
            self.send_response(200);self.send_header('Content-Type','application/json');self.end_headers()
            self.wfile.write(json.dumps(result).encode());return
        super().do_GET()

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        self.server.requests.append(('POST',self.path,body))
        if self.path=='/api/move/goto':
            self.server.commanded['head_pose']=dict(body['head_pose'])
            self.server.commanded['body_yaw']=body['body_yaw']
            self.server.robot_state['head_pose'] = dict(body['head_pose'])
            self.server.robot_state['head_pose']['yaw'] -= math.radians(self.server.yaw_error)
            self.server.robot_state['body_yaw'] = body['body_yaw']
        elif self.path=='/api/move/set_target':
            self.server.robot_state['antennas_position'] = body['target_antennas']
            self.server.commanded['antennas_position'] = body['target_antennas']
        elif self.path=='/api/move/play/goto_sleep':
            self.server.robot_state['head_pose'].update(z=-.044,pitch=.45)
            self.server.robot_state['antennas_position']=[-3.05,3.05]
        elif self.path=='/api/move/play/wake_up':
            self.server.robot_state['head_pose']={k:0.0 for k in bridge.POSE_KEYS}
            self.server.robot_state['antennas_position']=[0.,0.]
            self.server.robot_state['control_mode']='enabled'
        self.send_response(200)
        self.send_header('Content-Type','application/json')
        self.end_headers()
        self.wfile.write(json.dumps({'status':'ok'} if self.path.endswith('set_target') else
                        {} if self.server.missing_id else {'uuid':str(uuid.uuid4())}).encode())


class MotionTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.state_patch = patch.object(bridge,'STATE',Path(self.tmp.name))
        self.state_patch.start()
        self.addCleanup(self.state_patch.stop)
        self.server = http.server.ThreadingHTTPServer(('127.0.0.1',0),MotionDaemon)
        self.server.robot_state = {'control_mode':'enabled','head_pose':{k:0.0 for k in bridge.POSE_KEYS},
                                   'body_yaw':0.,'antennas_position':[0.,0.]}
        self.server.requests=[]
        self.server.commanded=None
        self.server.omit_targets=False
        self.server.backend_error=None
        self.server.yaw_error=0
        self.server.missing_id=False
        self.server.app=None
        self.server.lock={'state':'free'}
        self.thread=threading.Thread(target=self.server.serve_forever,daemon=True)
        self.thread.start()
        self.robot=bridge.Robot('http://127.0.0.1:'+str(self.server.server_port))

    def tearDown(self):
        self.server.shutdown();self.server.server_close();self.thread.join()

    def posts(self):
        return [r for r in self.server.requests if r[0]=='POST']

    def test_approximate_look_completes_and_exposes_real_error_without_fake_precision(self):
        self.server.yaw_error=3
        result=motion.perform(self.robot,'reachy.look',{'direction':'left'})
        self.assertTrue(result['verified'])
        self.assertFalse(result['within_2_degrees'])
        self.assertFalse(result['returned_to_original_pose'])
        self.assertAlmostEqual(result['steps'][0]['angular_errors_degrees']['yaw'],-3)
        self.assertAlmostEqual(math.degrees(result['actual_state']['head_pose']['yaw']),27)
        self.assertEqual(len(self.posts()),1)
        self.assertFalse((bridge.STATE/'active.json').exists())

    def test_gesture_returns_with_approximate_flag_not_exact_position_claim(self):
        self.server.yaw_error=3
        result=motion.perform(self.robot,'reachy.gesture',{'action':'nod'})
        self.assertEqual(len(self.posts()),3)
        self.assertTrue(result['returned_to_original_pose'])
        self.assertEqual(result['return_tolerance_degrees'],6)
        self.assertFalse(result['within_2_degrees'])

    def test_gross_deviation_stops_remaining_steps_without_return_or_retry(self):
        self.server.yaw_error=16
        with self.assertRaisesRegex(bridge.BridgeError,'Gross tracking deviation'):
            motion.perform(self.robot,'reachy.gesture',{'action':'nod'})
        self.assertEqual(len(self.posts()),1)
        receipt=json.loads((bridge.STATE/'last_result.json').read_text())
        self.assertFalse(receipt['completed'])
        self.assertFalse(receipt['verified'])
        self.assertEqual(len(receipt['steps']),1)

    def test_user_accepted_error_does_not_fake_verification_or_stop_the_gesture(self):
        self.server.yaw_error=7
        result=motion.perform(self.robot,'reachy.gesture',{'action':'nod'})
        self.assertEqual(len(self.posts()),3)
        self.assertTrue(result['completed'])
        self.assertFalse(result['verified'])
        self.assertFalse(result['returned_to_original_pose'])
        self.assertIn('not verified',result['warning'])

    def test_body_turn_rotates_head_pose_with_body(self):
        self.server.robot_state['head_pose'].update(x=.01,y=.002,yaw=math.radians(10))
        result=motion.perform(self.robot,'reachy.turn',{'degrees':30})
        point=self.posts()[0][2]
        self.assertAlmostEqual(math.degrees(point['body_yaw']),30)
        self.assertAlmostEqual(math.degrees(point['head_pose']['yaw']),40)
        self.assertAlmostEqual(point['head_pose']['x'],.01*math.cos(math.pi/6)-.002*.5)
        self.assertTrue(result['verified'])

    def test_unknown_move_id_is_not_replayed(self):
        self.server.missing_id=True
        with self.assertRaisesRegex(bridge.BridgeError,'outcome unknown'):
            motion.perform(self.robot,'reachy.look',{'direction':'right'})
        self.assertEqual(len(self.posts()),1)

    def test_sleeping_robot_does_not_auto_wake(self):
        self.server.robot_state['head_pose']['z']=-.044
        self.server.robot_state['antennas_position']=[-3.05,3.05]
        with self.assertRaisesRegex(bridge.BridgeError,'asleep'):
            motion.perform(self.robot,'reachy.look',{'direction':'left'})
        self.assertEqual(self.posts(),[])

    def test_busy_app_is_not_stopped_or_taken_over(self):
        self.server.app={'state':'running'}
        with self.assertRaisesRegex(bridge.BridgeError,'app may be active'):
            motion.perform(self.robot,'reachy.turn',{'degrees':30})
        self.assertEqual(self.posts(),[])

    def test_entire_gesture_plan_checked_before_any_motion(self):
        self.server.robot_state['head_pose']['pitch']=math.radians(25)
        with self.assertRaisesRegex(bridge.BridgeError,'envelope'):
            motion.perform(self.robot,'reachy.gesture',{'action':'nod'})
        self.assertEqual(self.posts(),[])

    def test_all_gestures_have_finite_valid_plan_and_original_return(self):
        state=copy.deepcopy(self.server.robot_state)
        for name in motion.GESTURES:
            with self.subTest(name=name):
                plan=motion.build_plan(state,'reachy.gesture',{'action':name})
                self.assertLessEqual(len(plan),5)
                self.assertEqual(plan[-1]['head_pose'],state['head_pose'])
                self.assertEqual(plan[-1]['body_yaw'],state['body_yaw'])

    def test_bad_motion_parameters_rejected_before_child_or_robot_access(self):
        invalid=[('reachy.look',{'direction':'center','degrees':20}),
                 ('reachy.look',{'direction':'up','degrees':31}),
                 ('reachy.turn',{'degrees':True}), ('reachy.turn',{'degrees':61}),
                 ('reachy.pose',{'yaw':float('nan')}),('reachy.pose',{'x_mm':21}),
                 ('reachy.pose',{'duration':2}),('reachy.pose',{'joints':[1,2]}),
                 ('reachy.gesture',{'action':'dance','degrees':20}),
                 ('reachy.wake',{'confirm':'true'}),('reachy.sleep',{}),
                 ('reachy.antennas',{'left_degrees':86,'right_degrees':0})]
        with patch.object(gadget.subprocess,'run') as child:
            for command,params in invalid:
                with self.subTest(command=command,params=params):
                    self.assertFalse(gadget.ReachyExecutor().run(command,params)['ok'])
            child.assert_not_called()

    def test_body_limit_and_relative_look_are_checked(self):
        state=copy.deepcopy(self.server.robot_state)
        state['body_yaw']=math.radians(110)
        state['head_pose']['yaw']=math.radians(110)
        with self.assertRaisesRegex(bridge.BridgeError,'body yaw'):
            motion.build_plan(state,'reachy.turn',{'degrees':20})
        left=motion.build_plan(state,'reachy.look',{'direction':'left','degrees':20})[0]
        self.assertAlmostEqual(math.degrees(left['head_pose']['yaw']),130)

    def test_repeated_gestures_do_not_bake_tracking_error_into_next_target(self):
        self.server.yaw_error=3
        for _ in range(2):
            result=motion.perform(self.robot,'reachy.gesture',{'action':'nod'})
            self.assertTrue(result['verified'])
        self.assertEqual(len(self.posts()),6)
        self.assertTrue(all(abs(p[2]['head_pose']['yaw'])<1e-9 for p in self.posts()))
        self.assertAlmostEqual(math.degrees(result['actual_state']['head_pose']['yaw']),-3)

    def test_center_restores_neutral_translation_instead_of_accumulated_drift(self):
        self.server.robot_state['head_pose'].update(x=-.006,y=.014,z=-.009)
        result=motion.perform(self.robot,'reachy.look',{'direction':'center'})
        self.assertTrue(result['verified'])
        self.assertEqual([self.posts()[0][2]['head_pose'][k] for k in ('x','y','z')],[0,0,0])

    def test_daemon_omitting_target_fields_uses_matching_own_target_without_drift(self):
        self.server.omit_targets=True
        self.server.yaw_error=3
        for _ in range(2):
            result=motion.perform(self.robot,'reachy.gesture',{'action':'nod'})
            self.assertTrue(result['verified'])
        self.assertEqual(result['planning_reference']['reference_source'],'own_recent_target_matching_feedback')
        self.assertTrue(all(abs(p[2]['head_pose']['yaw'])<1e-9 for p in self.posts()))

    def test_cached_target_is_not_reused_after_reboot_or_external_movement(self):
        self.server.omit_targets=True
        motion.perform(self.robot,'reachy.look',{'direction':'left'})
        with patch.object(motion,'boot_id',return_value='new-boot'):
            ref=motion.planning_state(self.robot)
            self.assertEqual(ref['reference_source'],'fresh_neutral_translation_baseline')
        self.server.robot_state['head_pose']['yaw']+=math.radians(10)
        self.assertEqual(motion.planning_state(self.robot)['reference_source'],'fresh_neutral_translation_baseline')

    def test_lifecycle_verification_never_claims_angular_accuracy(self):
        for command in ('reachy.sleep','reachy.wake'):
            with self.subTest(command=command):
                result=motion.perform(self.robot,command,{'confirm':True})
                self.assertTrue(result['completed'])
                self.assertTrue(result['verified'])
                self.assertEqual(result['verification_kind'],'lifecycle_pose')
                self.assertIsNone(result['angular_tolerance_degrees'])
                self.assertFalse(result['within_2_degrees'])

    def test_ignored_accuracy_does_not_ignore_hardware_fault(self):
        self.server.backend_error='MotorOverheatError'
        with self.assertRaisesRegex(bridge.BridgeError,'reports a fault'):
            motion.perform(self.robot,'reachy.gesture',{'action':'nod'})
        self.assertEqual(self.posts(),[])

    def test_speed_parameter_reaches_daemon_and_is_reported(self):
        result=motion.perform(self.robot,'reachy.look',{'direction':'left','degrees':10,'duration':.5})
        self.assertAlmostEqual(self.posts()[0][2]['duration'],.5)
        self.assertEqual(result['steps'][0]['timing']['requested_duration_seconds'],.5)
        self.assertFalse(result['steps'][0]['timing']['duration_extended_for_displacement'])

    def test_large_turn_cannot_use_too_short_a_duration(self):
        result=motion.perform(self.robot,'reachy.turn',{'degrees':60,'duration':.5})
        duration=self.posts()[0][2]['duration']
        self.assertGreaterEqual(duration,1.875*60/50-1e-9)
        self.assertTrue(result['steps'][0]['timing']['duration_extended_for_displacement'])

    def test_combined_gesture_waits_for_head_before_streaming_antennas(self):
        result=motion.perform(self.robot,'reachy.gesture',{'action':'happy'})
        requests=self.server.requests
        head=next(i for i,x in enumerate(requests) if x[0]=='POST' and x[1]=='/api/move/goto')
        antenna=next(i for i,x in enumerate(requests[head+1:],head+1) if x[0]=='POST' and x[1]=='/api/move/set_target')
        wait=next(i for i,x in enumerate(requests[head+1:],head+1) if x[0]=='GET' and x[1]=='/api/move/running')
        self.assertLess(wait,antenna)
        self.assertTrue(result['completed'])

    def test_duration_bounds_apply_to_every_public_motion_entry(self):
        valid={'reachy.look':{'direction':'left'},'reachy.turn':{'degrees':10},
               'reachy.pose':{'yaw':10},'reachy.gesture':{'action':'nod'},
               'reachy.antennas':{'left_degrees':0,'right_degrees':0},
               'reachy.antenna':{'action':'wiggle'}}
        for command,params in valid.items():
            with self.subTest(command=command):
                gadget.validate(command,{**params,'duration':.5})
                for invalid in (.49,4.1,True,float('nan')):
                    with self.assertRaises(bridge.BridgeError):
                        gadget.validate(command,{**params,'duration':invalid})


if __name__=='__main__':
    unittest.main()
