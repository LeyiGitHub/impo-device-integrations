"""Bounded Impo capabilities composed from existing Reachy interfaces."""
from datetime import datetime, timezone
import fcntl
import json
import math
import time
import urllib.error
import urllib.request

import reachy_bridge as b
import reachy_motion as motion

VIEWS = ('left', 'center', 'right')
DANCES = ('routine', 'routine_gentle', 'routine_playful', 'pendulum_swing',
          'head_tilt_roll', 'side_to_side_sway')
EMOTIONS = {'happy': 'happy', 'curious': 'curious', 'greet': 'bow',
            'nod': 'nod', 'shake': 'shake', 'bow': 'bow', 'stretch': 'stretch'}
SCAN_TTL = 600

COMMAND_SPECS = {
    'reachy.capabilities': {
        'description': '发现瑞奇能力/使用示例。Read the registered capability catalogue; no movement, photo, microphone capture or playback.',
        'required': {}, 'optional': {}, 'timeout_ms': 5000},
    'reachy.dance': {
        'description': '跳舞/轻柔舞/俏皮舞/停止跳舞/舞蹈状态。Use the existing Gateway dance controller, not a second writer. start requires an already awake robot and Gateway posture=awake; never auto-wake. Default gentle routine, repeat1, at most2. A started/running response is NOT completion; query status. stop cancels only Gateway dance, not an emergency stop or audio stop. Leave movement space before starting.',
        'required': {'action': {'type': 'string', 'description': 'start, status, stop'}},
        'optional': {'move': {'type': 'string', 'description': ', '.join(DANCES) + '; start only; default routine_gentle'},
                     'repeat': {'type': 'number', 'description': 'start only: integer1-2, default1'}},
        'timeout_ms': 60000},
    'reachy.emote': {
        'description': '情绪动作/开心/好奇/鞠躬打招呼/点头/摇头/伸懒腰。One finite existing gesture with a return attempt; not emotion recognition. No audio/photo/auto-wake. Refuse while voice/controller is busy; 6deg/8mm verification is independent of completion.',
        'required': {'emotion': {'type': 'string', 'description': ', '.join(EMOTIONS)}},
        'optional': {'duration': {'type': 'number', 'description': 'Per step0.5-2 seconds, default1'}},
        'timeout_ms': 50000},
    'reachy.center': {
        'description': '抬头回正/头部回中。Neutralize the head relative to the CURRENT body direction, without turning the body to boot-forward. Holds the pose; no wake/photo. Refuse when voice/controller is busy.',
        'required': {}, 'optional': {'duration': {'type': 'number', 'description': '0.5-2 seconds, default1'}},
        'timeout_ms': 20000},
    'reachy.scan': {
        'description': '环视查看/左右看看/查找可见物品/看看有没有人。Explicitly requested three-view survey: left, center, right head turns with ONE photo each, then attempt return to original head pose. Body stays fixed; default +/-30deg, NOT360deg or full-room coverage. No identity recognition, continuous monitoring or automatic wake/retry. Refuse while voice/controller busy. Returns metadata; then call camera.capture with scan_id+view for EACH cached image (no recapture), and OPEN all three before answering. reachy.scan.photo is an equivalent cache reader. Report limited coverage, actual angles and return verification. A visual change alone does not prove a person is present.',
        'required': {}, 'optional': {
            'span_degrees': {'type': 'number', 'description': '15-45 degrees each side relative to body; default30'},
            'duration': {'type': 'number', 'description': 'Per turn0.5-2 seconds, default1'}},
        'timeout_ms': 65000},
    'reachy.scan.photo': {
        'description': 'Read ONE already cached scan/search image (no movement/retake). Exact scan_id and view required. Latest survey only, expires after10min. Open each photo before describing/searching. If missing, report missing; never silently recapture. camera.capture(scan_id,view) is an equivalent cache reader; omitting those parameters takes a current front view.',
        'required': {'scan_id': {'type': 'string', 'description': 'Exact32-character lowercase hexadecimal scan_id'},
                     'view': {'type': 'string', 'description': 'left, center, right'}},
        'optional': {}, 'timeout_ms': 5000},
    'reachy.voice': {
        'description': '语音状态/开启瑞奇语音对话/退出语音对话。status is read-only and distinguishes local standby from cloud offline. start/stop only for explicit voice-session requests with confirm=true; start can raise the head, begin microphone upload and enable existing face tracking; stop returns to standby/rest. Calls the existing LifeLike Gateway, NOT Impo voice. Mechanical reachy.wake alone does not start this session. No story playback capability is implied.',
        'required': {'action': {'type': 'string', 'description': 'status, start, stop'}},
        'optional': {'confirm': {'type': 'boolean', 'description': 'true required for explicit start/stop; omit for status'}},
        'timeout_ms': 25000},
    'reachy.tracking': {
        'description': '人脸跟随/看着画面中的人/关闭跟随/跟随状态。Use existing Gateway head/body face tracking, not identity recognition or active-speaker identification. start requires explicit request with confirm=true and an already awake voice session; no automatic wake/camera upload. Local camera analysis may move head/body. enabled only means configured; following_face=true is separate evidence of current following. stop changes tracking only, not voice or all background motion.',
        'required': {'action': {'type': 'string', 'description': 'status, start, stop'}},
        'optional': {'confirm': {'type': 'boolean', 'description': 'start only: true after explicit face-follow request'}},
        'timeout_ms': 20000},
    'reachy.volume': {
        'description': '查看音量/调节瑞奇扬声器音量。get is read-only; set requires explicit requested percent0-100, then reads actual volume back. Daemon may play its volume-test sound when setting. Does not register general TTS/music playback or change microphone gain.',
        'required': {'action': {'type': 'string', 'description': 'get, set'}},
        'optional': {'percent': {'type': 'number', 'description': 'set only: integer0-100'}},
        'timeout_ms': 10000},
}


def validate(command, params):
    spec = COMMAND_SPECS[command]
    if not isinstance(params, dict) or set(spec['required']) - params.keys() or params.keys() - set(spec['required']) - set(spec['optional']):
        raise b.BridgeError('Unexpected or missing capability parameters')
    if command == 'reachy.dance':
        if params['action'] not in ('start', 'status', 'stop'):
            raise b.BridgeError('Dance action must be start, status or stop')
        if params['action'] != 'start' and set(params) != {'action'}:
            raise b.BridgeError('Only dance start accepts move/repeat')
        if params.get('move', 'routine_gentle') not in DANCES:
            raise b.BridgeError('Unknown bounded dance')
        if type(params.get('repeat', 1)) is not int or not 1 <= params.get('repeat', 1) <= 2:
            raise b.BridgeError('Dance repeat must be integer1-2')
    elif command == 'reachy.emote':
        if not isinstance(params['emotion'], str) or params['emotion'] not in EMOTIONS:
            raise b.BridgeError('Unknown finite emotion gesture')
    elif command == 'reachy.scan.photo':
        sid = params['scan_id']
        if not isinstance(sid, str) or len(sid) != 32 or any(c not in '0123456789abcdef' for c in sid):
            raise b.BridgeError('Invalid scan_id; paths are not accepted')
        if params['view'] not in VIEWS:
            raise b.BridgeError('Unknown survey view')
    elif command == 'reachy.voice':
        if params['action'] not in ('status', 'start', 'stop'):
            raise b.BridgeError('Voice action must be status, start or stop')
        if params['action'] == 'status':
            if set(params) != {'action'}:
                raise b.BridgeError('Voice status takes no confirmation parameter')
        elif params.get('confirm') is not True:
            raise b.BridgeError('Explicit voice session start/stop requires confirm=true')
    elif command == 'reachy.tracking':
        if params['action'] not in ('status', 'start', 'stop'):
            raise b.BridgeError('Tracking action must be status, start or stop')
        if params['action'] == 'start':
            if params.get('confirm') is not True:
                raise b.BridgeError('Explicit face tracking start requires confirm=true')
        elif set(params) != {'action'}:
            raise b.BridgeError('Only tracking start accepts confirm')
    elif command == 'reachy.volume':
        if params['action'] == 'get':
            if set(params) != {'action'}:
                raise b.BridgeError('Volume get takes no percent')
        elif params['action'] == 'set':
            if type(params.get('percent')) is not int or not 0 <= params['percent'] <= 100:
                raise b.BridgeError('Volume percent must be integer0-100')
        else:
            raise b.BridgeError('Volume action must be get or set')
    if 'duration' in params:
        motion.number(params['duration'], .5, 2, 'duration')
    if command == 'reachy.scan':
        motion.validate_parameters(command, params)


class Gateway:
    """Only two fixed local endpoints; no caller-controlled URL or action."""
    def __init__(self):
        self.http = urllib.request.build_opener(urllib.request.ProxyHandler({}))

    def request(self, body=None):
        request = urllib.request.Request(
            'http://127.0.0.1:8042/api/' + ('status' if body is None else 'control'),
            data=None if body is None else json.dumps(body).encode(),
            headers={'Content-Type': 'application/json', 'X-Reachy-Local': '1'})
        try:
            with self.http.open(request, timeout=3 if body is None else 50 if body.get('action') == 'dance' else 18) as response:
                raw = response.read(1_000_001)
                if len(raw) > 1_000_000:
                    raise b.BridgeError('Gateway response exceeds size budget')
                value = json.loads(raw)
                if not isinstance(value, dict):
                    raise b.BridgeError('Invalid Gateway state')
                return value
        except urllib.error.HTTPError as error:
            raise b.BridgeError('Gateway rejected command: HTTP' + str(error.code) + '; inspect voice/dance status, do not auto-retry') from error
        except (OSError, ValueError, urllib.error.URLError) as error:
            raise b.BridgeError('Local voice Gateway unavailable' + ('; command outcome unknown, do not retry' if body is not None else '')) from error


def voice_summary(value):
    return {k: value.get(k) for k in ('state', 'response_state', 'gateway', 'mode', 'wake_phrase',
            'control_connected', 'media_connected', 'capture_started', 'speaker_playing',
            'speech_active', 'last_error', 'playback_failures')}


class ControllerBlocked(b.BridgeError):
    def __init__(self, blockers):
        self.blockers = blockers
        detail = ', '.join(k + '=' + json.dumps(v) for k, v in blockers.items())
        super().__init__('Voice/motion controller is busy or not ready (' + detail +
                         '); independent movement stopped. No takeover or automatic retry.')


class SurveyInterrupted(b.BridgeError):
    """A failed return/guard must not erase already captured photos or motion."""
    def __init__(self, error, payload):
        self.payload = payload
        payload['next'] = ('Task interrupted. Read/open only the cached views listed for this scan_id; '
                           'do not take replacement photos or rerun. Report captured photo count and visual '
                           'coverage separately from the interrupted motion/return and its exact blockers.')
        movement = payload.get('motion') or payload.get('wake_motion') or {}
        message = ('Survey incomplete: cached_photos=' + str(len(payload['views'])) +
                   '/3, checked_motion_steps=' + str(len(movement.get('steps', []))) +
                   ', return_to_original_pose=unconfirmed, scan_id=' + payload['scan_id'] +
                   '. Cause: ' + str(error) + '. Read only the listed same-scan cached views; '
                   'do not claim nothing executed or automatically repeat movement/capture.')
        super().__init__(message)


class IdleGuard:
    """Cooperative checks, not an atomic cross-process lock or emergency stop."""
    def __init__(self, gateway):
        self.gateway = gateway

    def __call__(self):
        state = self.gateway.request()
        caps = state.get('capabilities') or {}
        dance = caps.get('dance') or {}
        tracking = caps.get('head_tracking') or {}
        checks = {'voice_state': (state.get('state') != 'standby', state.get('state')),
                  'posture': (caps.get('posture') not in ('resting', 'awake'), caps.get('posture')),
                  'dance_state': (dance.get('state') in ('starting', 'running'), dance.get('state'))}
        flags = {'speaker_playing': state.get('speaker_playing'),
                 # speech_active is raw local VAD even in standby (ambient
                 # speech/motor noise), not ownership of a voice session.
                 # Active sessions/uploads/playback remain blocking below.
                 'capture_started': state.get('capture_started'),
                 'editor_active': (state.get('editor') or {}).get('active'),
                 'motion_busy': caps.get('motion_busy'),
                 'local_game_active': (state.get('local_game') or {}).get('active'),
                 'enrollment_active': bool(state.get('enrollment')),
                 'media_playing': (state.get('media_playback') or {}).get('playing'),
                 'following_face': tracking.get('following_face'),
                 'following_with_body': tracking.get('following_with_body')}
        blockers = {k: value for k, (blocked, value) in checks.items() if blocked}
        blockers.update({k: True for k, value in flags.items() if value})
        if blockers:
            raise ControllerBlocked(blockers)


def scan_metadata():
    path = b.STATE / 'last-scan.json'
    try:
        if not path.exists():
            return None
        if path.stat().st_size > 30_000:
            raise ValueError('Oversized metadata')
        value = json.loads(path.read_text())
        age = time.time() - value['created_at_unix']
        return {**value, 'expired': not 0 <= age <= SCAN_TTL}
    except (OSError, ValueError, KeyError, TypeError):
        return {'available': False, 'error': 'Invalid survey cache metadata'}


def scan_photo(params, read_photo):
    metadata = scan_metadata()
    if not metadata or metadata.get('scan_id') != params['scan_id'] or metadata.get('expired'):
        raise b.BridgeError('Survey image missing/expired; no movement or new photo taken')
    if params['view'] not in {v['view'] for v in metadata.get('views', [])}:
        raise b.BridgeError('This survey view was not captured; no replacement taken')
    path = b.STATE / 'scan-cache' / (params['view'] + '.json')
    photo = read_photo(path)
    if photo.get('scan_id') != params['scan_id'] or photo.get('view') != params['view']:
        raise b.BridgeError('Cached survey image does not match requested scan/view')
    return {**photo, 'reused': True}


def survey(robot, params, capture_photo, *, search=None):
    # Keep metadata completion/failure updates serialized too, after the
    # motion executor releases its separate movement lock.
    b.STATE.mkdir(parents=True, exist_ok=True)
    with (b.STATE / 'scan.lock').open('a') as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError as error:
            raise b.BridgeError('A survey is already active; do not repeat it') from error
        return _survey(robot, params, capture_photo, search=search)


def _survey(robot, params, capture_photo, *, search=None):
    import uuid
    sid = uuid.uuid4().hex
    guard = IdleGuard(Gateway())
    now = datetime.now(timezone.utc).isoformat()
    meta = {'scan_id': sid, 'created_at': now, 'created_at_unix': time.time(),
            'expires_after_seconds': SCAN_TTL, 'phase': 'capturing', 'completed': False,
            'capture_completed': False, 'stage': 'preflight', 'views': [],
            'coverage': 'Three head directions relative to current body; not360deg/full-room coverage'}
    if search is not None:
        meta.update(purpose='target_search', target=search['target'], target_kind=search['target_kind'],
                    movement='body_turn', mechanical_wake_performed=False,
                    coverage='Three body orientations around the initial direction; not360deg/full-room coverage',
                    recognition={'state': 'pending_impo_visual_review', 'found': None,
                                 'identity_recognition': False})
        # Make a failed/no-photo attempt visible instead of silently exposing
        # the previous survey as if it belonged to this new search.
        b.atomic_json(b.STATE / 'last-scan.json', meta)

    def capture(index, target, observed, feedback, cancel):
        if index >= len(VIEWS):
            return
        # Allow current camera frames to settle after motion; the SDK still
        # provides no verified exposure timestamp for this IPC frame.
        time.sleep(.2)
        guard()
        if cancel.exists():
            raise b.BridgeError('Survey cancelled before capture')
        meta['stage'] = 'capture_' + VIEWS[index]
        photo = capture_photo(scan=True)
        # Preserve a successfully read frame BEFORE any later guard/pose check.
        # Its pose association remains unverified if that later check fails.
        view = VIEWS[index]
        record = {**photo, 'scan_id': sid, 'view': view,
                  'pose_at_read_start': observed, 'pose_at_read_end': None,
                  'actual_yaw_relative_body_degrees': math.degrees(observed['head_pose']['yaw'] - observed['body_yaw']),
                  'actual_body_yaw_degrees': math.degrees(observed['body_yaw']),
                  'actual_camera_yaw_degrees': math.degrees(observed['head_pose']['yaw']),
                  'pose_accuracy_verified': False, 'pose_attribution_verified': False,
                  'exposure_timestamp_verified': False}
        directory = b.STATE / 'scan-cache'
        directory.mkdir(parents=True, exist_ok=True)
        if not meta['views']:
            for old in VIEWS:
                (directory / (old + '.json')).unlink(missing_ok=True)
        fields = ('view', 'photo_id', 'captured_at', 'actual_yaw_relative_body_degrees',
                  'actual_body_yaw_degrees', 'actual_camera_yaw_degrees',
                  'pose_accuracy_verified', 'pose_attribution_verified', 'exposure_timestamp_verified')
        b.atomic_json(directory / (view + '.json'), record)
        meta['views'].append({k: record[k] for k in fields})
        meta['capture_completed'] = len(meta['views']) == len(VIEWS)
        meta['stage'] = 'validate_' + view
        b.atomic_json(b.STATE / 'last-scan.json', meta)
        guard()
        if cancel.exists():
            raise b.BridgeError('Survey cancelled during capture; no further movement')
        end = robot.get('/api/state/full')
        b.finite_numbers(end.get('head_pose'), b.POSE_KEYS)
        if end.get('control_mode') != 'enabled':
            raise b.BridgeError('Motor mode changed while reading survey frame; no further movement')
        after_feedback = motion.measure(end, target)
        motion.check_observed(end, target, after_feedback)
        if search is not None and any(abs(math.degrees(end['head_pose']['yaw']) -
                v['actual_camera_yaw_degrees']) < 5 for v in meta['views'][:-1]):
            raise b.BridgeError('Search viewing directions did not separate by five degrees; no result inferred')
        view = VIEWS[index]
        record = {**photo, 'scan_id': sid, 'view': view,
                  'pose_at_read_start': observed, 'pose_at_read_end': end,
                  'actual_yaw_relative_body_degrees': math.degrees(end['head_pose']['yaw'] - end['body_yaw']),
                  'actual_body_yaw_degrees': math.degrees(end['body_yaw']),
                  'actual_camera_yaw_degrees': math.degrees(end['head_pose']['yaw']),
                  'pose_accuracy_verified': feedback['within_tolerance'] and after_feedback['within_tolerance'],
                  'pose_attribution_verified': True,
                  'exposure_timestamp_verified': False}
        b.atomic_json(directory / (view + '.json'), record)
        meta['views'][-1] = {k: record[k] for k in fields}
        meta['stage'] = 'return' if index == len(VIEWS) - 1 else 'move_next_view'
        b.atomic_json(b.STATE / 'last-scan.json', meta)

    try:
        if search is not None:
            guard()
            state = robot.preflight(require_enabled=False)
            try:
                motion.ensure_awake(state)
            except b.BridgeError as error:
                if not str(error).startswith('Robot appears asleep'):
                    raise
                if not search['wake_if_needed']:
                    raise
                meta['stage'] = 'mechanical_wake'
                meta['wake_motion'] = motion.perform(robot, 'reachy.wake', {'confirm': True}, guard=guard)
                meta['mechanical_wake_performed'] = True
                b.atomic_json(b.STATE / 'last-scan.json', meta)
        meta['stage'] = 'scan_motion'
        result = motion.perform(robot, 'reachy.scan', params, guard=guard, after_step=capture,
                                body_turn=search is not None)
        meta.update(phase='completed', stage='completed', completed=True, returned_to_original_pose=result['returned_to_original_pose'])
        b.atomic_json(b.STATE / 'last-scan.json', meta)
        return {**meta, 'motion': result, 'next': 'For EACH view call camera.capture with scan_id and view (cached image, no capture), OPEN the image, then infer only what all images show.'}
    except BaseException as error:
        cause = error.__cause__ if isinstance(error, motion.MotionInterrupted) else error
        if isinstance(error, motion.MotionInterrupted):
            meta['wake_motion' if meta['stage'] == 'mechanical_wake' else 'motion'] = error.report
        if isinstance(cause, ControllerBlocked):
            meta['blockers'] = cause.blockers
        if meta['views'] or search is not None:
            meta.update(phase='failed_or_interrupted', error=str(error), returned_to_original_pose=False)
            b.atomic_json(b.STATE / 'last-scan.json', meta)
        if isinstance(error, Exception):
            raise SurveyInterrupted(error, meta) from error
        raise


def execute(command, params, robot, *, capture_photo, read_photo, all_commands):
    validate(command, params)
    if command == 'reachy.capabilities':
        return {'commands': sorted(all_commands), 'dance_moves': list(DANCES),
                'emotion_gestures': list(EMOTIONS), 'survey_views': list(VIEWS),
                'examples': ['开启瑞奇语音对话，再跳一段轻柔舞，然后查看舞蹈状态', '让瑞奇停止跳舞',
                             '唤醒瑞奇，再环视左右，逐张查看照片，看看可见区域有没有人',
                             '让瑞奇转身拍三张照片，找找红色杯子',
                             '让瑞奇从三个方向看看有没有人，不区分身份',
                             '让瑞奇做个好奇的动作', '查看瑞奇语音状态',
                             '开启瑞奇语音对话', '查看瑞奇音量', '查看瑞奇人脸跟随状态'],
                'search_recognition_owner': 'IMPO opens all three same-scan cached images; search returns no local visual verdict',
                'boundaries': ['Explicit reachy.search may mechanically wake an idle robot when wake_if_needed=true; never starts voice. Other independent gestures/survey do not auto-wake',
                    'Independent gestures/survey require idle voice controller',
                    'Survey is not360deg, continuous monitoring or identity recognition',
                    'Registered capability does not prove physical acceptance; story controls use the separate LifeLike route, not general Impo TTS']}
    if command == 'reachy.scan.photo':
        return scan_photo(params, read_photo)
    if command == 'reachy.volume':
        if params['action'] == 'set':
            robot.post('/api/volume/set', {'volume': params['percent']})
        actual = robot.get('/api/volume/current')
        percent = actual.get('volume')
        if type(percent) is not int or not 0 <= percent <= 100:
            raise b.BridgeError('Invalid actual volume readback')
        return {'percent': percent, 'requested_percent': params.get('percent'),
                'verified': percent == params['percent'] if params['action'] == 'set' else True,
                'sound_observed': False}
    gateway = Gateway()
    if command == 'reachy.voice':
        if params['action'] == 'status':
            value = gateway.request()
        else:
            with b.movement_lock():
                value = gateway.request({'action': 'wake' if params['action'] == 'start' else 'sleep'})
        return {**voice_summary(value), 'route': 'LifeLike, separate from Impo Gadget audio'}
    if command == 'reachy.tracking':
        if params['action'] == 'status':
            value = gateway.request()
        elif params['action'] == 'stop':
            value = gateway.request({'action': 'tracking_off'})
        else:
            with b.movement_lock():
                state = robot.preflight()
                motion.ensure_awake(state)
                current = gateway.request()
                if (current.get('capabilities') or {}).get('posture') != 'awake':
                    raise b.BridgeError('Explicitly start the voice session before face tracking; no automatic wake')
                value = gateway.request({'action': 'tracking_on'})
        tracking = (value.get('capabilities') or {}).get('head_tracking')
        if not isinstance(tracking, dict):
            raise b.BridgeError('Gateway returned no tracking state; outcome unknown, no retry')
        return {'tracking': tracking, 'owner': 'reachy-gateway',
                'identity_recognition': False, 'physical_observation': 'not_observed'}
    if command == 'reachy.dance':
        if params['action'] == 'status':
            value = gateway.request()
        elif params['action'] == 'stop':
            value = gateway.request({'action': 'stop_dance'})
        else:
            with b.movement_lock():
                state = robot.preflight()
                motion.ensure_awake(state)
                current = gateway.request()
                caps = current.get('capabilities') or {}
                if caps.get('posture') != 'awake' or caps.get('motion_busy') or (current.get('editor') or {}).get('active'):
                    raise b.BridgeError('Gateway is not awake/idle for dance; explicitly start voice session first, no automatic wake')
                if (caps.get('dance') or {}).get('state') in ('starting', 'running'):
                    raise b.BridgeError('Dance already active; query/stop it, do not replay')
                value = gateway.request({'action': 'dance', 'move': params.get('move', 'routine_gentle'), 'repeat': params.get('repeat', 1)})
        dance = (value.get('capabilities') or {}).get('dance')
        if not isinstance(dance, dict):
            raise b.BridgeError('Gateway returned no dance receipt; outcome unknown, no retry')
        return {'dance': dance, 'completed': dance.get('state') == 'completed',
                'owner': 'reachy-gateway', 'physical_observation': 'not_observed',
                'stop_scope': 'Gateway dance only'}
    if command == 'reachy.scan':
        return survey(robot, params, capture_photo)
    guard = IdleGuard(gateway)
    if command == 'reachy.center':
        return motion.perform(robot, 'reachy.look', {'direction': 'center', **params}, guard=guard)
    if command == 'reachy.emote':
        result = motion.perform(robot, 'reachy.gesture',
            {'action': EMOTIONS[params['emotion']], **{k: v for k, v in params.items() if k == 'duration'}}, guard=guard)
        return {**result, 'emotion': params['emotion'], 'emotion_recognition': False}
    raise b.BridgeError('Unsupported capability')
