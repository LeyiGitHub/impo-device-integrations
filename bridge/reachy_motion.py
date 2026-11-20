"""Finite Cartesian Reachy motions with measured, explicitly approximate results.

User chose to continue despite tracking error. The 6 degree pose check is
informational, independently of completion; actual faults and gross deviation
still stop a trajectory. Servo gains and daemon mechanical limits stay intact.
"""
from datetime import datetime, timezone
import json
import math
from pathlib import Path
import time
import uuid

import reachy_bridge as b


class MotionInterrupted(b.BridgeError):
    """Carry this run's evidence, including requests made before a failure."""
    def __init__(self, error, report):
        super().__init__(str(error))
        self.report = report

ANGULAR_TOLERANCE = 6.0
TRANSLATION_TOLERANCE_MM = 8.0
DEFAULT_DURATION = 1.0
BODY_DURATION = 1.2
ANTENNA_DURATION = .65
FEEDBACK_SETTLE = .15
GESTURES = {'nod', 'shake', 'tilt', 'curious', 'happy', 'bow', 'stretch', 'dance'}
DIRECTIONS = {'left', 'right', 'up', 'down', 'center'}
COMMANDS = {'reachy.look', 'reachy.turn', 'reachy.pose', 'reachy.gesture',
            'reachy.antennas', 'reachy.wake', 'reachy.sleep', 'reachy.scan'}


def number(value, low, high, name):
    if (isinstance(value, bool) or not isinstance(value, (int, float))
            or not math.isfinite(value) or not low <= value <= high):
        raise b.BridgeError(f'{name} must be a finite number between {low} and {high}')
    return value


def validate_parameters(command, params):
    required = {'reachy.look': {'direction'}, 'reachy.turn': {'degrees'},
                'reachy.pose': set(), 'reachy.gesture': {'action'},
                'reachy.antennas': {'left_degrees', 'right_degrees'},
                'reachy.wake': {'confirm'}, 'reachy.sleep': {'confirm'}, 'reachy.scan': set()}
    optional = {'reachy.look': {'degrees', 'duration'}, 'reachy.turn': {'duration'},
                'reachy.pose': {'yaw', 'pitch', 'roll', 'x_mm', 'y_mm', 'z_mm', 'body_yaw', 'duration'},
                'reachy.gesture': {'degrees', 'duration'}, 'reachy.antennas': {'duration'},
                'reachy.wake': set(), 'reachy.sleep': set(), 'reachy.scan': {'span_degrees', 'duration'}}
    if command not in COMMANDS or not isinstance(params, dict):
        raise b.BridgeError('Unknown motion command or invalid parameters')
    if required[command] - params.keys() or params.keys() - required[command] - optional[command]:
        raise b.BridgeError('Unexpected or missing motion parameters')
    if 'duration' in params:
        number(params['duration'], .5, 4, 'duration')
    if command == 'reachy.scan':
        if 'span_degrees' in params:
            number(params['span_degrees'], 15, 45, 'span_degrees')
        if 'duration' in params:
            number(params['duration'], .5, 2, 'duration')
    elif command in ('reachy.wake', 'reachy.sleep'):
        if params['confirm'] is not True:
            raise b.BridgeError('Lifecycle moves require confirm=true and an explicit user request')
    elif command == 'reachy.look':
        direction = params['direction']
        if not isinstance(direction, str) or direction not in DIRECTIONS:
            raise b.BridgeError('direction must be left, right, up, down, or center')
        if 'degrees' in params:
            if direction == 'center':
                raise b.BridgeError('center does not accept degrees')
            number(params['degrees'], 4, 60 if direction in ('left','right') else 30, 'degrees')
    elif command == 'reachy.turn':
        number(params['degrees'], -60, 60, 'degrees')
    elif command == 'reachy.pose':
        if not params.keys() - {'duration'}:
            raise b.BridgeError('Specify at least one pose coordinate')
        for k, v in params.items():
            if k == 'duration':
                continue
            limit = 120 if k == 'body_yaw' else 60 if k == 'yaw' else 30 if k in ('pitch','roll') else 20
            number(v, -limit, limit, k)
    elif command == 'reachy.gesture':
        if not isinstance(params['action'], str) or params['action'] not in GESTURES:
            raise b.BridgeError('Unknown bounded gesture')
        if 'degrees' in params:
            if params['action'] not in {'nod', 'shake', 'tilt'}:
                raise b.BridgeError('Only nod, shake and tilt accept degrees')
            number(params['degrees'], 4, 25, 'degrees')
    elif command == 'reachy.antennas':
        for k in ('left_degrees', 'right_degrees'):
            number(params[k], -85, 85, k)


def check_target(point):
    head = b.finite_numbers(point['head_pose'], b.POSE_KEYS)
    body = number(point['body_yaw'], -math.radians(120), math.radians(120), 'body yaw')
    if (abs(head['roll']) > math.radians(35) or abs(head['pitch']) > math.radians(35)
            or abs(head['yaw']) > math.radians(170)
            or abs(head['yaw'] - body) > math.radians(60)
            or any(abs(head[k]) > .03 for k in ('x','y','z'))):
        raise b.BridgeError('Target exceeds this bridge motion envelope; no motion submitted')
    if 'antennas' in point:
        if not isinstance(point['antennas'], list) or len(point['antennas']) != 2:
            raise b.BridgeError('Expected left and right antenna positions')
        for angle in point['antennas']:
            number(angle, -math.radians(85), math.radians(85), 'antenna angle')


def ensure_awake(state):
    head = b.finite_numbers(state.get('head_pose'), b.POSE_KEYS)
    antennas = state.get('antennas_position')
    if (not isinstance(antennas, list) or len(antennas) != 2
            or any(isinstance(v, bool) or not isinstance(v, (float,int)) or not math.isfinite(v) for v in antennas)):
        raise b.BridgeError('Cannot read antenna positions')
    if head['z'] < -.03 or any(abs(v) > math.radians(120) for v in antennas):
        raise b.BridgeError('Robot appears asleep. Ask the user to explicitly request wake; no automatic wake.')


def build_plan(state, command, params, *, body_turn=False):
    validate_parameters(command, params)
    head = b.finite_numbers(state.get('head_pose'), b.POSE_KEYS)
    body = number(state.get('body_yaw'), -math.pi, math.pi, 'current body yaw')
    base = {'head_pose': head, 'body_yaw': body}
    points = []
    if command == 'reachy.scan':
        angle = math.radians(params.get('span_degrees', 30))
        if body_turn:
            # Every target is derived from ONE baseline; do not accumulate
            # measured holding errors into the next body/head target.
            points = [{'body_yaw': body + a, 'head_pose': dict(head,
                       x=math.cos(a)*head['x']-math.sin(a)*head['y'],
                       y=math.sin(a)*head['x']+math.cos(a)*head['y'],
                       yaw=head['yaw']+a)} for a in (angle, 0., -angle)] + [base]
        else:
            points = [{**base, 'head_pose': {**head, 'yaw': body + a}}
                      for a in (angle, 0., -angle)] + [base]
    elif command == 'reachy.look':
        pose = dict(head)
        direction = params['direction']
        angle = math.radians(params.get('degrees', 30 if direction in ('left','right') else 20))
        if direction in ('left','right'):
            pose['yaw'] = body + (angle if direction == 'left' else -angle)
        elif direction in ('up','down'):
            pose['pitch'] = -angle if direction == 'up' else angle
        else:
            pose.update(x=0, y=0, z=0, yaw=body, pitch=0, roll=0)
        points = [{'head_pose':pose, 'body_yaw':body}]
    elif command in ('reachy.turn','reachy.pose'):
        new_body = body + math.radians(params['degrees']) if command == 'reachy.turn' else math.radians(params.get('body_yaw',math.degrees(body)))
        delta = new_body - body
        if abs(delta) > math.radians(60) + 1e-9:
            raise b.BridgeError('One body turn is limited to 60 degrees; no movement submitted')
        # Follow the rotating body with the head, preserving its relative pose.
        pose = dict(head, x=math.cos(delta)*head['x']-math.sin(delta)*head['y'],
                    y=math.sin(delta)*head['x']+math.cos(delta)*head['y'], yaw=head['yaw']+delta)
        if command == 'reachy.pose':
            for k in ('roll','pitch','yaw'):
                if k in params:
                    pose[k] = math.radians(params[k]) + (new_body if k == 'yaw' else 0)
            for k in ('x','y','z'):
                if k+'_mm' in params:
                    pose[k] = params[k+'_mm']/1000
        points = [{'head_pose':pose, 'body_yaw':new_body}]
    elif command == 'reachy.antennas':
        points = [{**base, 'antennas':[math.radians(params['left_degrees']), math.radians(params['right_degrees'])], 'antenna_only':True}]
    elif command == 'reachy.gesture':
        action = params['action']
        angle = math.radians(params.get('degrees', 25 if action == 'shake' else 18))
        def pose(**changes):
            return {**base, 'head_pose':{**head, **{k:head[k]+v for k,v in changes.items()}}}
        antennas = state['antennas_position']
        def antenna_point(point, delta):
            return {**point, 'antennas':[antennas[0]+delta, antennas[1]-delta]}
        if action in ('nod','shake','tilt'):
            axis = {'nod':'pitch','shake':'yaw','tilt':'roll'}[action]
            points = [pose(**{axis:angle}), pose(**{axis:-angle}), base]
        elif action == 'bow':
            points = [pose(pitch=math.radians(23), z=-.008), base]
        elif action == 'stretch':
            points = [pose(pitch=-math.radians(12), z=.012), base]
        elif action == 'curious':
            points = [antenna_point(pose(roll=math.radians(15), pitch=-math.radians(8)),math.radians(20)), {**base,'antennas':antennas}]
        elif action in ('happy','dance'):
            swing = [1,-1] if action == 'happy' else [1,-1,1,-1]
            points = [antenna_point(pose(roll=math.radians(12)*v,
                       yaw=math.radians(12)*v),math.radians(25)*v) for v in swing]
            points.append({**base,'antennas':antennas})
    else:
        raise b.BridgeError('Lifecycle movement is handled separately')
    # Validate the whole plan BEFORE sending any target, including the return.
    for point in points:
        check_target(point)
    return points


def measure(state, target):
    actual = b.finite_numbers(state.get('head_pose'), b.POSE_KEYS)
    errors = {k:actual[k]-target['head_pose'][k] for k in b.POSE_KEYS}
    angles = {k:math.degrees(errors[k]) for k in ('roll','pitch','yaw')}
    angles['body_yaw'] = math.degrees(state['body_yaw']-target['body_yaw'])
    translations = {k:errors[k]*1000 for k in ('x','y','z')}
    if 'antennas' in target:
        observed = state.get('antennas_position')
        if not isinstance(observed,list) or len(observed)!=2:
            raise b.BridgeError('Invalid antenna feedback')
        for i,v in enumerate(observed):
            number(v,-math.pi,math.pi,'antenna feedback')
            angles['antenna_'+str(i)] = math.degrees(v-target['antennas'][i])
    # An antenna-only action must not fail on unrelated head holding drift.
    checked = {k:v for k,v in angles.items() if not target.get('antenna_only') or k.startswith('antenna_')}
    finite = all(math.isfinite(v) for v in (*angles.values(),*translations.values()))
    return {'angular_errors_degrees':angles, 'translation_errors_mm':translations,
            'within_2_degrees':finite and all(abs(v)<=2 for v in checked.values()),
            'within_tolerance':finite and all(abs(v)<=ANGULAR_TOLERANCE for v in checked.values())
                and (target.get('antenna_only') or all(abs(v)<=TRANSLATION_TOLERANCE_MM for v in translations.values()))}


def boot_id():
    path=Path('/proc/sys/kernel/random/boot_id')
    return path.read_text().strip() if path.exists() else 'unavailable'


def planning_state(robot):
    """Use intended targets, so following errors do not become new commands.

    Copying measured xyz/rotation into each next target progressively bakes
    holding error into successive gestures. The daemon owns the authoritative
    target where available. Daemon 1.10 can advertise target fields but omit
    them from its response model; then reuse only our own recent target with
    same-boot, idle and matching-feedback checks. Never reuse across reboot.
    """
    state = robot.get('/api/state/full?with_target_head_pose=true&with_target_body_yaw=true&with_target_antenna_positions=true')
    if state.get('target_head_pose') is None:
        previous=read_reference() or last_motion() or {}
        steps=previous.get('steps') or []
        last=steps[-1] if steps else {}
        observed=last.get('observed') or {}
        try:
            age=(datetime.now(timezone.utc)-datetime.fromisoformat(previous['updated_at'])).total_seconds()
            difference=measure(state,{'head_pose':observed['head_pose'],'body_yaw':observed['body_yaw'],
                                      'antennas':observed['antennas_position']})
            matching=(all(abs(v)<1.5 for v in difference['angular_errors_degrees'].values())
                      and all(abs(v)<3 for v in difference['translation_errors_mm'].values()))
            reusable=(previous.get('url')==robot.url and previous.get('boot_id')==boot_id()
                      and previous.get('phase') in ('completed','failed_or_interrupted')
                      and previous.get('move_id') is None and 0<=age<=600 and matching
                      and 'head_pose' in last.get('target',{}))
        except (KeyError,TypeError,ValueError,b.BridgeError):
            reusable=False
        if reusable:
            desired=last['target']
            antennas=desired.get('antennas',previous.get('planning_reference',{}).get('antennas_position',observed['antennas_position']))
            return {**state,'head_pose':desired['head_pose'],'body_yaw':desired['body_yaw'],
                    'antennas_position':antennas,'reference_source':'own_recent_target_matching_feedback'}
        # A fresh baseline anchors translation to SDK neutral. It does not
        # repeatedly import holding drift into future commands.
        return {**state,'head_pose':{**state['head_pose'],'x':0.,'y':0.,'z':0.},
                'reference_source':'fresh_neutral_translation_baseline'}
    pose = b.finite_numbers(state.get('target_head_pose'),b.POSE_KEYS)
    body = number(state.get('target_body_yaw'),-math.pi,math.pi,'target body yaw')
    antennas = state.get('target_antennas_position')
    if not isinstance(antennas,list) or len(antennas)!=2:
        raise b.BridgeError('Daemon target antennas unavailable; no movement submitted')
    for v in antennas:
        number(v,-math.pi,math.pi,'target antenna')
    return {**state,'head_pose':pose,'body_yaw':body,'antennas_position':antennas,
            'reference_source':'daemon_target'}


def read_reference():
    path=b.STATE/'motion-reference.json'
    try:
        return json.loads(path.read_text()) if path.exists() and path.stat().st_size<50_000 else None
    except (OSError,ValueError):
        return None


def check_observed(state, point, feedback):
    """Position accuracy is advisory; faults/gross deviation are not."""
    head=b.finite_numbers(state.get('head_pose'),b.POSE_KEYS)
    body=number(state.get('body_yaw'),-math.radians(160),math.radians(160),'observed body yaw')
    if (any(abs(head[k])>math.radians(40) for k in ('roll','pitch'))
            or abs(head['yaw']-body)>math.radians(65)
            or any(abs(head[k])>.05 for k in ('x','y','z'))):
        raise b.BridgeError('Observed pose outside motion limits; remaining steps stopped')
    checked=feedback['angular_errors_degrees']
    if point.get('antenna_only'):
        checked={k:v for k,v in checked.items() if k.startswith('antenna_')}
    if (any(abs(v)>15 for v in checked.values())
            or (not point.get('antenna_only') and any(abs(v)>20 for v in feedback['translation_errors_mm'].values()))):
        raise b.BridgeError('Gross tracking deviation over15deg/20mm; remaining steps stopped')


def check_backend(robot):
    daemon=robot.get('/api/daemon/status')
    backend=daemon.get('backend_status') or {}
    if (daemon.get('state')!='running' or backend.get('ready') is False
            or daemon.get('error') or backend.get('error')):
        raise b.BridgeError('Daemon/backend reports a fault or is not ready; movement stopped')


def step_duration(state, point, params, command):
    """Requested duration with displacement-based peak-speed limits."""
    head=b.finite_numbers(state['head_pose'],b.POSE_KEYS)
    body_delta=abs(state['body_yaw']-point['body_yaw'])
    default=BODY_DURATION if command=='reachy.turn' or body_delta>math.radians(1) else DEFAULT_DURATION
    requested=params.get('duration',default)
    angular_delta=max(abs(head[k]-point['head_pose'][k]) for k in ('roll','pitch','yaw'))
    translation_mm=max(abs(head[k]-point['head_pose'][k])*1000 for k in ('x','y','z'))
    effective=max(requested,1.875*angular_delta/math.radians(75),
                  1.875*body_delta/math.radians(50),1.875*translation_mm/30)
    return {'requested_duration_seconds':requested,'effective_duration_seconds':effective,
            'duration_extended_for_displacement':effective>requested+1e-6}


def perform(robot, command, params, *, guard=None, after_step=None, body_turn=False):
    validate_parameters(command, params)
    if body_turn and command != 'reachy.scan':
        raise b.BridgeError('Body survey mode is only available for a finite scan')
    run_id = uuid.uuid4().hex
    cancel = b.STATE / (run_id+'.cancel')
    active = b.STATE / 'active.json'
    receipt = {'run_id':run_id, 'url':robot.url, 'action':command,
               'move_id':None, 'started_at':datetime.now(timezone.utc).isoformat()}
    report = {**receipt, 'verified':False, 'completed':False, 'steps':[], 'move_requests':[],
              'boot_id':boot_id(),
              'angular_tolerance_degrees':ANGULAR_TOLERANCE,
              'translation_tolerance_mm':TRANSLATION_TOLERANCE_MM,
              'pose_accuracy_required_for_completion':False,
              'accuracy_note':'User accepted tracking errors. completed means trajectory ended with feedback; verified independently reports6deg/8mm accuracy, not2deg.'}
    report['verification_kind']='pose_accuracy'
    if command in ('reachy.gesture', 'reachy.scan'):
        report['return_attempted'] = False
    if command in ('reachy.wake','reachy.sleep'):
        report.update(verification_kind='lifecycle_pose', angular_tolerance_degrees=None,
                      translation_tolerance_mm=None,
                      accuracy_note='Only wake/sleep pose confirmed; no angular accuracy claim.')
    finished = False
    started_monotonic=time.monotonic()
    def save(phase):
        report.update(receipt, phase=phase, updated_at=datetime.now(timezone.utc).isoformat())
        b.atomic_json(b.STATE/'last_result.json',report)
        b.atomic_json(active,receipt)
    with b.movement_lock():
        if guard:
            guard()
        state = robot.preflight(require_enabled=command!='reachy.wake')
        check_backend(robot)
        if command not in ('reachy.wake','reachy.sleep'):
            ensure_awake(state)
            reference = planning_state(robot)
            report['planning_reference'] = reference
            report['measured_start'] = state
            points = build_plan(reference,command,params,body_turn=body_turn)
        else:
            points = [{}]
        save('started')
        try:
            for index,point in enumerate(points):
                if guard:
                    guard()
                if cancel.exists():
                    raise b.BridgeError('Movement cancelled')
                if index:
                    current=robot.preflight()
                    check_backend(robot)
                else:
                    current=state
                receipt['target'] = point
                timing={}
                if not point.get('antenna_only'):
                    if command in ('reachy.wake','reachy.sleep'):
                        endpoint = '/api/move/play/'+('wake_up' if command=='reachy.wake' else 'goto_sleep')
                        body = {}
                    else:
                        endpoint = '/api/move/goto'
                        timing=step_duration(current,point,params,command)
                        body = {'head_pose':point['head_pose'], 'body_yaw':point['body_yaw'],
                                'duration':timing['effective_duration_seconds'],'interpolation':'minjerk'}
                    request_record = {'step': index, 'endpoint': endpoint,
                                      'state': 'outcome_unknown', 'move_id': None}
                    if command in ('reachy.gesture', 'reachy.scan') and index == len(points) - 1:
                        report['return_attempted'] = True
                    report['move_requests'].append(request_record)
                    save('requesting_move')
                    reply = robot.post(endpoint,body)
                    move_id = reply.get('uuid') if isinstance(reply,dict) else None
                    try:
                        uuid.UUID(move_id)
                    except (ValueError,TypeError,AttributeError) as e:
                        raise b.BridgeError('Submitted move has no valid ID; outcome unknown, no retry') from e
                    receipt['move_id'] = move_id
                    request_record.update(state='submitted', move_id=move_id)
                    save('move_submitted')
                    deadline = time.monotonic()+(15 if command in ('reachy.wake','reachy.sleep') else 7)
                    while True:
                        if guard:
                            guard()
                        if cancel.exists():
                            raise b.BridgeError('Movement cancelled')
                        running = robot.get('/api/move/running')
                        if not isinstance(running,list):
                            raise b.BridgeError('Invalid running moves; outcome unknown')
                        if not any(m.get('uuid')==move_id for m in running):
                            break
                        if time.monotonic()>deadline:
                            raise b.BridgeError('Move did not finish; no retry')
                        time.sleep(.1)
                    receipt['move_id'] = None
                    request_record['state'] = 'ended'
                if 'antennas' in point:
                    save('streaming_antennas')
                    timing['antenna_duration_seconds']=b.stream_antennas(
                        robot,point['antennas'],cancel,duration=params.get('duration',ANTENNA_DURATION), guard=guard)
                # Feedback reads only: no corrective commands or repeated actions.
                deadline = time.monotonic()+(1.2 if command in ('reachy.wake','reachy.sleep') else FEEDBACK_SETTLE)
                while True:
                    observed = robot.get('/api/state/full')
                    if command in ('reachy.wake','reachy.sleep'):
                        head = b.finite_numbers(observed.get('head_pose'),b.POSE_KEYS)
                        antenna = observed.get('antennas_position') or []
                        folded = len(antenna)==2 and all(abs(v)>math.radians(120) for v in antenna)
                        ok = (head['z']<-.03 and folded) if command=='reachy.sleep' else (head['z']>-.025 and len(antenna)==2 and all(abs(v)<math.radians(85) for v in antenna) and observed.get('control_mode')=='enabled')
                        feedback = {'within_tolerance':ok, 'within_2_degrees':False, 'lifecycle_pose_check':True}
                    else:
                        if observed.get('control_mode')!='enabled':
                            raise b.BridgeError('Motor mode changed during movement')
                        feedback = measure(observed,point)
                    if feedback['within_tolerance'] or time.monotonic()>=deadline:
                        break
                    time.sleep(.1)
                report['steps'].append({'target':point,'observed':observed,'timing':timing,**feedback})
                save('step_checked')
                check_backend(robot)
                if command in ('reachy.wake','reachy.sleep'):
                    if not feedback['within_tolerance']:
                        raise b.BridgeError('Lifecycle pose not confirmed; no retry or further movement')
                    (b.STATE/'motion-reference.json').unlink(missing_ok=True)
                else:
                    check_observed(observed,point,feedback)
                    # Keep a separate reference even when legacy antenna
                    # commands overwrite last_result.json.
                    b.atomic_json(b.STATE/'motion-reference.json',{
                        **report,'steps':[report['steps'][-1]],'phase':'completed'})
                if after_step:
                    if guard:
                        guard()
                    if cancel.exists():
                        raise b.BridgeError('Movement cancelled')
                    after_step(index, point, observed, feedback, cancel)
            pose_verified=all(s['within_tolerance'] for s in report['steps'])
            report.update(ok=True, completed=True, verified=pose_verified,
                          within_2_degrees=all(s['within_2_degrees'] for s in report['steps']),
                          returned_to_original_pose=command in ('reachy.gesture', 'reachy.scan'),
                          return_tolerance_degrees=ANGULAR_TOLERANCE if command in ('reachy.gesture', 'reachy.scan') else None,
                          actual_state=observed)
            report['elapsed_seconds']=round(time.monotonic()-started_monotonic,3)
            if not pose_verified:
                report['warning']='Trajectory completed, but pose accuracy was not verified within6deg/8mm. User elected to continue despite positioning errors. No corrective retries performed.'
            if command in ('reachy.gesture', 'reachy.scan'):
                return_error = measure(observed,{'head_pose':state['head_pose'],
                                       'body_yaw':state['body_yaw']})
                report['return_error_from_measured_start'] = return_error
                report['return_attempted']=True
                report['returned_to_original_pose'] = bool(return_error['within_tolerance'] and report['steps'][-1]['within_tolerance'])
            finished = True
            save('completed')
            return report
        except BaseException as e:
            report['error'] = str(e)
            save('failed_or_interrupted')
            if isinstance(e, Exception):
                raise MotionInterrupted(e, report) from e
            raise
        finally:
            if not finished and receipt['move_id']:
                try:
                    running = robot.get('/api/move/running')
                    if any(m.get('uuid')==receipt['move_id'] for m in running):
                        robot.post('/api/move/stop',{'uuid':receipt['move_id']})
                except Exception:
                    pass
            if finished:
                active.unlink(missing_ok=True)
            cancel.unlink(missing_ok=True)


def last_motion():
    path = b.STATE/'last_result.json'
    try:
        return json.loads(path.read_text()) if path.exists() and path.stat().st_size<50_000 else None
    except (OSError,ValueError):
        return None
