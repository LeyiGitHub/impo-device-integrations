"""Local RAM-only audio/vision watcher, launched only after explicit arm.

Only event JPEGs and scalar metadata leave RAM. No audio is saved or uploaded.
No motor, wake, daemon-start/stop, or media-release calls are present.
"""
import base64
from collections import deque
import hashlib
import json
import signal
import sys
import threading
import time

import reachy_bridge as b
import reachy_watch as watch


class CameraFrameGate:
    """Bound work by arrival time: this daemon's IPC frames all have PTS=0."""
    def __init__(self,clock=time.monotonic):
        self.clock=clock;self.next_frame=-float('inf')

    def accept(self):
        arrival=self.clock()
        if arrival<self.next_frame:
            return False
        self.next_frame=arrival+.5
        return True


class Sensors:
    def __init__(self):
        import cv2
        import gi
        import numpy as np
        gi.require_version('Gst','1.0')
        from gi.repository import Gst
        self.cv2=cv2;self.np=np;self.Gst=Gst
        cv2.setNumThreads(1)
        Gst.init(None)
        self.pipelines=[];self.audio_values=deque(maxlen=64);self.lock=threading.Lock()
        self.audio_chunks=0
        self.camera_frames=0
        self.camera_frame_gate=CameraFrameGate()
        self.audio_error=None;self.background=None;self.previous_gray=None

    def start(self):
        Gst=self.Gst
        # unixfdsrc on this daemon supplies repeated PTS=0. videorate drops
        # every frame after the first; limit work before conversion using our
        # monotonic clock instead, without modifying the daemon's timestamps.
        self.camera=Gst.parse_launch('unixfdsrc name=watchsource socket-path=/tmp/reachymini_camera_socket ! '
            'queue leaky=downstream max-size-buffers=1 ! '
            'videoscale ! videoconvert ! video/x-raw,format=BGR,width=960,height=540 ! '
            'appsink name=watchcamera sync=false max-buffers=1 drop=true')
        self.camera.get_by_name('watchsource').get_static_pad('src').add_probe(
            Gst.PadProbeType.BUFFER,self.on_camera_buffer)
        self.camera_sink=self.camera.get_by_name('watchcamera');self.pipelines.append(self.camera)
        self.camera.set_state(Gst.State.PLAYING)
        try:
            # Existing ALSA plug/dsnoop source permits shared capture without
            # stopping the daemon or another audio client.
            self.audio=Gst.parse_launch('alsasrc device=reachymini_audio_src ! '
                'audioconvert ! audioresample ! audio/x-raw,format=F32LE,channels=1,rate=16000 ! '
                'appsink name=watchaudio emit-signals=true sync=false max-buffers=2 drop=true')
            self.audio.get_by_name('watchaudio').connect('new-sample',self.on_audio)
            self.pipelines.append(self.audio);self.audio.set_state(Gst.State.PLAYING)
        except Exception as e:
            self.audio_error=type(e).__name__+': '+str(e)[:180]

    def on_camera_buffer(self,pad,info):
        return self.Gst.PadProbeReturn.OK if self.camera_frame_gate.accept() else self.Gst.PadProbeReturn.DROP

    def on_audio(self,sink):
        sample=sink.emit('pull-sample')
        if sample is not None:
            buf=sample.get_buffer();ok,mapping=buf.map(self.Gst.MapFlags.READ)
            if ok:
                try:
                    values=self.np.frombuffer(mapping.data,dtype='<f4')
                    rms=float(self.np.sqrt(self.np.mean(values*values))) if values.size else 0.
                    with self.lock:
                        self.audio_values.append(rms)
                        self.audio_chunks+=1
                finally:
                    buf.unmap(mapping)
        return self.Gst.FlowReturn.OK

    def pull(self):
        # Match the already-working photo reader's startup allowance. Once
        # flowing, a missing frame still stops the watcher promptly.
        sample=self.camera_sink.emit('try-pull-sample',(6 if not self.camera_frames else 2)*self.Gst.SECOND)
        if sample is None:
            message=self.camera.get_bus().pop_filtered(self.Gst.MessageType.ERROR)
            if message:
                error,debug=message.parse_error()
                raise RuntimeError('Camera pipeline: '+str(error)+'; '+str(debug)[:250])
            raise RuntimeError('Camera produced no frame; watch stopped without restarting media')
        buf=sample.get_buffer();ok,mapping=buf.map(self.Gst.MapFlags.READ)
        if not ok:
            raise RuntimeError('Camera frame map failed')
        try:
            width=sample.get_caps().get_structure(0).get_value('width')
            height=sample.get_caps().get_structure(0).get_value('height')
            image=self.np.frombuffer(mapping.data,dtype=self.np.uint8).reshape(height,width,3).copy()
            self.camera_frames+=1
        finally:
            buf.unmap(mapping)
        with self.lock:
            rms=max(self.audio_values,default=0.);self.audio_values.clear()
        if hasattr(self,'audio'):
            message=self.audio.get_bus().pop_filtered(self.Gst.MessageType.ERROR)
            if message:
                error,_=message.parse_error();self.audio_error=str(error)[:180]
                self.audio.set_state(self.Gst.State.NULL)
        return image,rms

    def motion(self,image):
        cv2=self.cv2
        gray=cv2.cvtColor(cv2.resize(image,(320,180)),cv2.COLOR_BGR2GRAY)
        gray=cv2.GaussianBlur(gray,(9,9),0)
        if self.background is None:
            self.background=gray.astype('float32');self.previous_gray=gray
            return 0.
        # Frame-to-frame motion plus slowly adapting background; both are
        # required to avoid alerting on a stationary piece of furniture.
        difference=cv2.absdiff(gray,cv2.convertScaleAbs(self.background))
        changed=cv2.threshold(difference,22,255,cv2.THRESH_BINARY)[1]
        changed=cv2.morphologyEx(changed,cv2.MORPH_OPEN,self.np.ones((3,3),self.np.uint8))
        fraction=float(self.np.count_nonzero(changed))/gray.size
        temporal=float(self.np.count_nonzero(cv2.absdiff(gray,self.previous_gray)>12))/gray.size
        cv2.accumulateWeighted(gray,self.background,.025 if fraction<.65 else .5)
        self.previous_gray=gray
        self.motion_fraction=fraction
        self.temporal_fraction=temporal
        return fraction if temporal>.002 else 0.

    def photo(self,image):
        for quality in (65,50,35):
            ok,jpeg=self.cv2.imencode('.jpg',image,[self.cv2.IMWRITE_JPEG_QUALITY,quality])
            if ok and len(jpeg)<=140_000:
                data=jpeg.tobytes()
                return {'data_base64':base64.b64encode(data).decode(),'sha256':hashlib.sha256(data).hexdigest(),
                        'width':image.shape[1],'height':image.shape[0]}
        raise RuntimeError('Event frame exceeded JPEG budget; no replacement capture')

    def close(self):
        for pipeline in self.pipelines:
            pipeline.set_state(self.Gst.State.NULL)


def inspect():
    """Check dependencies and source names without activating any sensor."""
    import importlib.util
    from pathlib import Path
    required={name:importlib.util.find_spec(name) is not None for name in ('cv2','numpy','gi')}
    import gi
    gi.require_version('Gst','1.0')
    from gi.repository import Gst
    Gst.init(None)
    elements={name:Gst.ElementFactory.find(name) is not None for name in
              ('unixfdsrc','appsink','videoscale','videoconvert','alsasrc','audioconvert','audioresample')}
    audio=Path('/home/pollen/.asoundrc')
    return {'sensor_activated':False,'modules':required,'gstreamer_elements':elements,
            'camera_ipc_exists':Path('/tmp/reachymini_camera_socket').exists(),
            'audio_source_configured':audio.exists() and 'reachymini_audio_src' in audio.read_text()}


def self_test():
    sensors=Sensors()
    black=sensors.np.zeros((540,960,3),dtype=sensors.np.uint8)
    first=black.copy();first[100:300,100:250]=255
    second=black.copy();second[100:300,160:310]=255
    samples=[sensors.motion(image) for image in (black,first,second)]
    gate=watch.EventGate({'warmup_seconds':0})
    detections=[gate.update(v,0) for v in samples]
    jpeg=sensors.photo(second)
    # No human-shaped content: a small moving rectangle and a room-wide
    # brightness change must still qualify under the owner's change policy.
    sensors.background=None
    sensors.motion(black)
    small=black.copy();small[200:248,200:248]=255
    small_fraction=sensors.motion(small)
    small_change=watch.EventGate({'warmup_seconds':0}).update(small_fraction,0)
    sensors.background=None
    sensors.motion(black)
    brightness_fraction=sensors.motion(black+200)
    brightness_change=watch.EventGate({'warmup_seconds':0}).update(brightness_fraction,0)
    return {'sensor_activated':False,'synthetic_motion_fractions':samples,
            'motion_change_detection_passed':detections==[None,'visual_activity',None],
            'synthetic_small_change_fraction':small_fraction,
            'small_change_without_face_detected':small_change=='visual_activity',
            'global_brightness_change_detected':brightness_change=='visual_activity',
            'visual_statistics':gate.statistics('synthetic','off')['counts'],
            'sudden_sound_logic_passed':watch.EventGate({'warmup_seconds':0}).update(0,.1)=='sudden_sound',
            'jpeg_bytes':len(base64.b64decode(jpeg['data_base64'])),'jpeg_dimensions':[jpeg['width'],jpeg['height']]}


def run():
    c=watch.config();generation=c.get('generation')
    if not c.get('active'):
        return
    stopped=False
    def stop(signum,frame):
        nonlocal stopped
        stopped=True
    signal.signal(signal.SIGTERM,stop)
    sensors=None;gate=watch.EventGate(c);robot=b.Robot('http://127.0.0.1:8000',timeout=1)
    last_pose=None;last_status=0.;last_statistics=0.;last_event=None;events=0;begun=time.monotonic()
    try:
        watch.record_runtime(generation,state='starting_sensors',camera='starting',audio='starting',audio_recording_saved=False)
        sensors=Sensors();sensors.start()
        watch.record_runtime(generation,state='warming_up',audio_recording_saved=False)
        while not stopped:
            current=watch.config()
            if not current.get('active') or current.get('generation')!=generation or time.time()>=current.get('expires_epoch',0):
                break
            began=time.monotonic();image,rms=sensors.pull()
            current=watch.config()
            if not current.get('active') or current.get('generation')!=generation or time.time()>=current.get('expires_epoch',0):
                break
            suppressed=False
            suppression_reason=None
            try:
                # Do not compete with commands or mistake robot movements for
                # office activity. Own lock also covers photo commands.
                with b.movement_lock():
                    state=robot.get('/api/state/full')
                    if robot.get('/api/move/running'):
                        suppressed=True;suppression_reason='robot_move_running'
                    pose=b.finite_numbers(state['head_pose'],b.POSE_KEYS)
                    if last_pose and any(abs(pose[k]-last_pose[k])>(.003 if k in ('x','y','z') else .035) for k in b.POSE_KEYS):
                        suppressed=True;suppression_reason='head_pose_changed'
                    last_pose=pose
            except b.BridgeError as e:
                suppressed=True;suppression_reason=str(e)[:200]
            if suppressed:
                sensors.background=None
            fraction=sensors.motion(image)
            previous_segments=gate.counts['visual_activity_segments']
            kind=gate.update(fraction,rms,suppressed=suppressed)
            if kind:
                details={'motion_fraction':round(fraction,4),'audio_rms':round(rms,5),
                         'door_sound_confirmed':False,'audio_error':sensors.audio_error,
                         'face_or_person_detection_used':False,
                         'visual_activity_segments':gate.counts['visual_activity_segments']}
                try:
                    photo=sensors.photo(image)
                except RuntimeError as e:
                    photo=None;details['photo_error']=str(e)
                # Recheck authorization immediately before persisting event.
                current=watch.config()
                if current.get('active') and current.get('generation')==generation:
                    last_event=watch.store_event(generation,kind,details,photo);events+=1
                    gate.counts['alert_records_created']+=1
            if time.monotonic()-last_status>3 or kind or gate.counts['visual_activity_segments']!=previous_segments:
                if sensors.audio_chunks==0 and time.monotonic()-begun>10 and not sensors.audio_error:
                    sensors.audio_error='No microphone samples received; sound detection unavailable'
                phase='warming_up' if time.monotonic()<gate.quiet_until else 'watching'
                if time.monotonic()-last_statistics>=10 or kind or gate.counts['visual_activity_segments']!=previous_segments:
                    b.atomic_json(watch.directory()/'statistics.json',gate.statistics(generation,phase))
                    last_statistics=time.monotonic()
                watch.record_runtime(generation,state=phase,activity_totals=dict(gate.counts),
                                     camera='active',audio='error' if sensors.audio_error else 'active' if sensors.audio_chunks else 'starting',
                                     audio_error=sensors.audio_error,events_detected=events,last_event_id=last_event,
                                     microphone_chunks_processed=sensors.audio_chunks,
                                     camera_frames_processed=sensors.camera_frames,
                                     last_motion_fraction=round(fraction,5),last_audio_rms=round(rms,6),
                                     suppressed=suppressed,suppression_reason=suppression_reason,
                                     warmup_remaining_seconds=round(max(0,gate.quiet_until-time.monotonic()),1),
                                     audio_recording_saved=False)
                last_status=time.monotonic()
            time.sleep(max(0,.5-(time.monotonic()-began)))
    except Exception as e:
        watch.record_sensor_failure(generation,type(e).__name__+': '+str(e),audio_recording_saved=False)
        raise
    finally:
        if sensors:
            sensors.close()
        previous=watch.read_json(watch.directory()/'runtime.json',{})
        gate.close_segment()
        phase='sensor_failed' if previous.get('state')=='sensor_failed' else 'off'
        b.atomic_json(watch.directory()/'statistics.json',gate.statistics(generation,phase))
        if previous.get('state')!='sensor_failed':
            watch.record_runtime(generation,state='off',sensors_closed=True,events_detected=events,last_event_id=last_event)


if __name__=='__main__':
    if sys.argv[1:]==['--inspect']:
        print(json.dumps(inspect()))
    elif sys.argv[1:]==['--self-test']:
        print(json.dumps(self_test()))
    elif sys.argv[1:]:
        raise SystemExit('Only --inspect, --self-test or no arguments supported')
    else:
        run()
