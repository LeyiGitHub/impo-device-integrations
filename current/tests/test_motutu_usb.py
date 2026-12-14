import tempfile
import time
import unittest
from pathlib import Path
from impo_devices.core import Controller,DeviceError,Journal,Registry,validate
from impo_devices.motutu_usb import MotutuUSBProvider

CHIP='63180b1a4e31d59d'

class FakeShell:
    chip=CHIP
    firmware='2.7.4-06cfa448'
    effects=[]
    fail_effect=False
    reply='ok'
    def __init__(self,*a):pass
    def __enter__(self):return self
    def __exit__(self,*a):pass
    def chip_id(self):return self.chip
    def version(self):return self.firmware
    def _command(self,cmd,pattern):
        import re
        if cmd=='v2hw status':text='\nboard=arcs_mini_v2_1 actuators=ready\nListenAI:/$'
        elif cmd=='v2hw gait status':text='\ngait ready=yes busy=no action=stop cycles=0 last_error=0 (status=0)\nok\nListenAI:/$'
        else:
            self.effects.append(cmd)
            if self.fail_effect:raise DeviceError('usb_disconnected','Lost after submission')
            text='\n'+self.reply+'\n'
        return re.search(pattern,text)

class Provider(MotutuUSBProvider):
    def _selector(self,deadline):return ['-t','1']

class MotutuTests(unittest.TestCase):
    def setUp(self):
        self.tmp=tempfile.TemporaryDirectory();self.addCleanup(self.tmp.cleanup)
        self.path=Path(self.tmp.name)
        FakeShell.chip=CHIP;FakeShell.firmware='2.7.4-06cfa448';FakeShell.effects=[];FakeShell.fail_effect=False;FakeShell.reply='ok'
        self.p=Provider({'usb_serial':CHIP,'lock_path':str(self.path/'usb.lock')},CHIP,shell_class=FakeShell)
    def run_action(self):
        return self.p.execute('robot.action',{'action':'handshake'},request_id='one',deadline=time.time()+5)
    def test_wrong_chip_never_moves(self):
        FakeShell.chip='0000000000000000'
        state,e=self.run_action();self.assertEqual(state,'failed');self.assertTrue(e['not_dispatched']);self.assertEqual(FakeShell.effects,[])
    def test_changed_firmware_never_moves(self):
        FakeShell.firmware='3.0.0-other'
        state,e=self.run_action();self.assertEqual(state,'failed');self.assertTrue(e['not_dispatched']);self.assertEqual(FakeShell.effects,[])
    def test_receipt_does_not_claim_completion(self):
        state,e=self.run_action();self.assertEqual(state,'device_received');self.assertIsNone(e['execution_completed']);self.assertFalse(e['physical_completion_observed'])
        self.assertEqual(FakeShell.effects,['v2hw gait handshake 1'])
    def test_disconnect_outcome_not_replayed_by_controller(self):
        FakeShell.fail_effect=True
        d={'id':'motutu','owner_ref':'owner','physical_device_id':CHIP,'enabled':True,'commands':['robot.action']}
        c=Controller(Registry([d]),Journal(self.path/'ops.db'),{'motutu':self.p})
        args=('motutu','motutu','robot.action',{'action':'handshake'},'same-id',time.time()+5)
        a=c.execute(*args);b=c.execute(*args)
        self.assertEqual(a['status'],'unknown');self.assertTrue(b['duplicate']);self.assertEqual(len(FakeShell.effects),1)
    def test_no_continuous_motion_or_shell_injection(self):
        for params in [{'action':'forward','cycles':0},{'action':'forward','cycles':True},{'action':'forward\rreboot'},{'action':'assembly'},{'action':'flip','cycles':3}]:
            with self.subTest(params=params),self.assertRaises(DeviceError):validate('robot.action',params)

    def test_local_wake_rejection_is_not_reported_as_disconnect(self):
        from impo_devices.runtime import _operation_error
        FakeShell.reply='v2hw command failed: -13'
        state,e=self.run_action()
        self.assertEqual(state,'failed');self.assertEqual(e['reason'],'local_wake_required')
        self.assertEqual(e['device_error_code'],-13);self.assertTrue(e['device_received'])
        self.assertFalse(e['execution_started']);self.assertFalse(e['not_dispatched'])
        message=_operation_error(state,e,'request-1')
        self.assertIn('reason=local_wake_required',message);self.assertIn('device_error_code=-13',message)
        self.assertNotIn('reason_unavailable',message)

    def test_usb_maintenance_lock_is_explicitly_busy(self):
        import fcntl
        from impo_devices.runtime import _operation_error
        with (self.path/'usb.lock').open('a') as lock:
            fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
            state,e=self.run_action()
        self.assertEqual(e['reason'],'usb_busy');self.assertTrue(e['not_dispatched'])
        self.assertEqual(FakeShell.effects,[])
        self.assertIn('reason=usb_busy',_operation_error(state,e,'busy-request'))

    def test_action_specific_cycle_rules_match_original_firmware(self):
        state,e=self.p.execute('robot.action',{'action':'pushup'},request_id='push',deadline=time.time()+5)
        self.assertEqual(FakeShell.effects,['v2hw gait pushup 4'])
        for action,n in [('pushup',1),('pushup',2),('backflip',2),('flip','bad')]:
            with self.subTest(action=action,n=n),self.assertRaises(DeviceError):validate('robot.action',{'action':action,'cycles':n})

if __name__=='__main__':unittest.main()
