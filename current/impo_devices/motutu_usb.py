# LEGACY / 历史桥接方案，已暂时放弃。对应设备最终采用原生 IMPO 直连。
# Retained for reference; not a current deployment entry. See docs/CONNECTION_STATUS.md.
"""QiuQiu tools over its original V2.1 firmware. No firmware or binding writes."""
from __future__ import annotations

import fcntl
import os
from pathlib import Path
import re
import subprocess
import time

from .core import DeviceError, utc
from .ls26_usb import LS26USBProvider

ACTIONS = ('stand','prone','sit','forward','backward','runforward','runbackward',
           'left','right','handshake','left-handshake','greeting','scratch','spin',
           'kiss','dance','jump','wiggle-butt','pushup','stretch','idle_scratch',
           'kick','serve','forehand','backhand','double-backhand','music','flip','backflip')
SPECS = {
    'robot.status': {'description': 'Read QiuQiu original firmware gait, battery, touch, IMU and RGB status. Positions and completion are software observations, not physical feedback.', 'required': {}, 'optional': {}},
    'robot.action': {'description': 'Submit ONE finite action to the original gait queue. After boot, first wake QiuQiu locally with its main button. local_wake_required means firmware rejected the action; USB is still reachable. Never bypass that guard. Keep away from edges; flips/jumps need a clear floor. Receipt is not physical completion. Never replay unknown outcomes.', 'required': {'action': {'type':'string','enum':list(ACTIONS)}}, 'optional': {'cycles': {'type':'integer','minimum':1,'maximum':4,'description':'Finite cycles: default 1 except pushup defaults to 4 (only 3 or 4); backflip only 1. Never continuous.'}}},
    'robot.stop': {'description': 'Stop QiuQiu original gait queue once; this affects all native queued motions, not a particular request. Does not stop speech.', 'required': {}, 'optional': {}},
    'robot.set_light': {'description': 'Set existing RGB strip colour at its current pixel count. Uses original driver and calibration. Does not change brightness calibration or pixel count.', 'required': {c:{'type':'integer','minimum':0,'maximum':255} for c in ('red','green','blue')}, 'optional': {}},
    'robot.release_light': {'description':'Release manual RGB ownership to QiuQiu original automatic light effects.', 'required':{},'optional':{}},
}

def validate_robot(command, params):
    if not isinstance(params,dict):raise DeviceError('invalid_parameters','Expected object')
    if command in ('robot.status','robot.stop','robot.release_light'):
        valid=not params
    elif command=='robot.action':
        n=params.get('cycles',4 if params.get('action')=='pushup' else 1)
        valid=(not set(params)-{'action','cycles'} and params.get('action') in ACTIONS
               and type(n) is int and 1<=n<=4)
        if params.get('action') in ('flip','backflip') and type(n) is int and n>2:valid=False
        if params.get('action')=='pushup' and type(n) is int and n<3:valid=False
        if params.get('action')=='backflip' and n!=1:valid=False
    elif command=='robot.set_light':
        valid=set(params)=={'red','green','blue'} and all(type(n) is int and 0<=n<=255 for n in params.values())
    else:valid=False
    if not valid:raise DeviceError('invalid_parameters','Invalid or unbounded robot command')

class MotutuUSBProvider(LS26USBProvider):
    commands={'device.health','speaker.set_volume',*SPECS}

    def __init__(self,config,physical_device_id,**kwargs):
        super().__init__(config,physical_device_id,**kwargs)
        self.expected_firmware=config.get('expected_firmware','2.7.4-06cfa448')
        self.lock_path=Path(config.get('lock_path',str(Path.home()/'.codex'/('motutu-'+self.chip+'.lock'))))

    @staticmethod
    def query(shell,cmd):
        match=shell._command(cmd,r'(?s).*?\r?\nListenAI:/\$')
        text=match.group(0)
        if 'v2hw command failed:' in text:raise DeviceError('capability_unavailable','Original firmware rejected query')
        return text

    def snapshot(self,shell):
        result={}
        probes={
            'gait':('v2hw gait status',r'gait ready=(yes|no) busy=(yes|no) action=([a-zA-Z0-9_-]+) cycles=(\d+) last_error=(-?\d+) \(status=(-?\d+)\)'),
            'touch':('v2hw touch all',r'touch (PA09|PA13): status=(-?\d+) \(ok\) level=([01])'),
            'interaction':('v2hw interaction status',r'interaction ready=(yes|no) inhibited=(yes|no) pose=([a-zA-Z0-9_-]+) last=([a-zA-Z0-9_-]+)'),
            'rgb':('v2hw rgb status',r'RGB_STATE count=(\d+) rgb=(\d+),(\d+),(\d+) brightness=(\d+) owner=([a-z]+)'),
            'battery':('v2hw power',r'level=(\d+)% battery=([a-zA-Z0-9_-]+)'),
        }
        for key,(cmd,pattern) in probes.items():
            text=self.query(shell,cmd)
            matches=re.findall(pattern,text)
            result[key]={'observed':bool(matches),'values':matches}
        if not result['gait']['observed']:raise DeviceError('invalid_response','No original gait status')
        return result

    def execute(self,command,params,*,request_id,deadline):
        from .core import validate
        validate(command,params)
        if command not in self.commands:raise DeviceError('unsupported','Unsupported QiuQiu command')
        if command=='speaker.set_volume' and params['volume']<10:raise DeviceError('invalid_parameters','Minimum volume 10')
        evidence={'source':'motutu_original_firmware_usb','physical_device_id':self.chip,'request_id':request_id,
                  'queried_at':utc(),'not_retried':True,'device_received':None,'execution_completed':None,
                  'physical_completion_observed':False,'firmware_replaced':False}
        dispatched=False
        self.lock_path.parent.mkdir(parents=True,exist_ok=True)
        with self.lock_path.open('a') as lock:
            try:
                fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
            except BlockingIOError:
                return 'failed',dict(evidence,not_dispatched=True,reason='usb_busy',
                                     physical_online=None,execution_started=False,
                                     retry_policy='wait_for_usb_release_then_new_explicit_request')
            try:
                with self.shell_class(self.adb,self._selector(deadline),deadline) as shell:
                    if shell.chip_id()!=self.chip:raise DeviceError('identity_conflict','Wrong physical chip')
                    version=shell.version()
                    if version!=self.expected_firmware:raise DeviceError('firmware_changed','Reinspect original firmware tools')
                    evidence.update(firmware_version=version,physical_online=True)
                    board=self.query(shell,'v2hw status')
                    if 'board=arcs_mini_v2_1 actuators=ready' not in board:raise DeviceError('identity_conflict','V2.1 not ready')
                    if command in ('device.health','robot.status'):
                        evidence['robot']=self.snapshot(shell)
                        evidence['volume']=shell.volume()
                        return 'completed',dict(evidence,execution_completed=True,completion_scope='read_only_original_firmware_query')
                    if command=='speaker.set_volume':
                        evidence['previous_volume']=shell.volume();dispatched=True
                        reported=shell.set_volume(params['volume']);stored=shell.volume()
                        if reported!=params['volume'] or stored!=reported:return 'unknown',dict(evidence,reason='volume_readback_mismatch')
                        return 'device_received',dict(evidence,device_received=True,stored_volume=stored,audible_effect='not_observed')
                    if command=='robot.action':
                        text=self.query(shell,'v2hw gait status')
                        if not re.search(r'gait ready=yes busy=no ',text):return 'failed',dict(evidence,not_dispatched=True,reason='device_busy')
                        cmd='v2hw gait '+params['action']+' '+str(params.get('cycles',4 if params['action']=='pushup' else 1))
                    elif command=='robot.stop':cmd='v2hw gait stop'
                    elif command=='robot.release_light':cmd='v2hw rgb release'
                    else:cmd='v2hw rgb set '+' '.join(str(params[c]) for c in ('red','green','blue'))
                    if time.time()>=deadline:return 'expired',dict(evidence,not_dispatched=True)
                    dispatched=True
                    match=shell._command(cmd,r'(?:\r?\n)(ok|v2hw command failed: -?\d+)\r?\n')
                    if match.group(1)!='ok':
                        code=int(match.group(1).rsplit(' ',1)[1])
                        reason={-13:'local_wake_required',-16:'device_busy',-22:'device_invalid_parameters'}.get(code,'device_rejected')
                        return 'failed',dict(evidence,device_received=True,not_dispatched=False,
                                             execution_started=False,execution_completed=False,
                                             reason=reason,device_error_code=code,
                                             native_command=cmd,
                                             requires_local_wake=code==-13)
                    return 'device_received',dict(evidence,device_received=True,acknowledged_at=utc(),completion_scope='original_firmware_command_accepted',native_command=cmd)
            except (DeviceError,OSError,subprocess.SubprocessError) as e:
                return ('unknown' if dispatched else 'failed'),dict(evidence,not_dispatched=not dispatched,reason=getattr(e,'code','usb_transport_failure'))
