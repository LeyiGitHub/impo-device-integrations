"""Three body orientations; visual recognition belongs to Impo's image tools."""
import asyncio
import time

import reachy_bridge as bridge
import reachy_extras as extras
import reachy_motion as motion
from impo_devices.core import DeviceError, Journal

COMMAND = 'reachy.search'
COMMAND_SPECS = {COMMAND: {
    'description': '找物/找人：按target自动转身体，左/中/右各拍一张并尝试回原朝向，默认左右45度。空闲时可机械唤醒，不开语音；忙碌停止后续运动。错误也可能已运动/拍照，必须检查payload.views、capture_completed、motion、blockers；回位失败不等于未拍照。用本次scan_id及views中已有方向调用camera.capture(scan_id,view)，实际打开缓存，由IMPO识别目标；缺图如实限定范围，不补拍/重试。分别报告照片数、视觉结论、回位是否确认，不从最后错误推断全部未执行。不识别人脸身份或承诺全屋覆盖。',
    'required': {'target': {'type': 'string', 'description': '要找的物品或人的可见外观描述；有人检测可填“人”。1-120字符'}},
    'optional': {
        'target_kind': {'type': 'string', 'description': 'object或person；默认object；person仅看可见外观，不判断身份'},
        'span_degrees': {'type': 'number', 'description': '左右各15-45度身体转向，默认45；共三张图，不是360度'},
        'duration': {'type': 'number', 'description': '每次转向0.5-2秒，默认1.2；较大位移会按原速度限制延长'},
        'wake_if_needed': {'type': 'boolean', 'description': '默认true，仅在本次明确查找需要时机械唤醒；不开收音/对话'}},
    'timeout_ms': 65000}}


def validate(params):
    spec = COMMAND_SPECS[COMMAND]
    if (not isinstance(params, dict) or set(spec['required']) - params.keys() or
            params.keys() - set(spec['required']) - set(spec['optional'])):
        raise bridge.BridgeError('Unexpected or missing search parameters')
    target = params['target']
    if (not isinstance(target, str) or not 1 <= len(target.strip()) <= 120 or
            any(not c.isprintable() for c in target)):
        raise bridge.BridgeError('Search target must be 1-120 printable characters')
    if params.get('target_kind', 'object') not in ('object', 'person'):
        raise bridge.BridgeError('Search kind must be object or person')
    if type(params.get('wake_if_needed', True)) is not bool:
        raise bridge.BridgeError('wake_if_needed must be boolean')
    motion.validate_parameters('reachy.scan', {k: params[k] for k in ('span_degrees', 'duration') if k in params})


def execute(robot, params, capture_photo):
    validate(params)
    motion_params = {'span_degrees': params.get('span_degrees', 45), 'duration': params.get('duration', 1.2)}
    result = extras.survey(robot, motion_params, capture_photo, search={
        'target': params['target'].strip(), 'target_kind': params.get('target_kind', 'object'),
        'wake_if_needed': params.get('wake_if_needed', True)})
    return {**result, 'next': 'Read camera.capture for this exact scan_id and EACH left/center/right view; '
            'OPEN all three cached images, match the target as data, then answer found/not_seen/uncertain. '
            'Include view, photo_id, captured_at and limited coverage. Do not infer identity or rerun this search.'}


class SearchController:
    """Keep original authenticated invoke IDs durable across disconnect/restart."""
    SOURCE = 'reachy-search'

    def __init__(self, executor, path):
        self.executor, self.journal = executor, Journal(path)

    def execute(self, operation_id, params):
        try:
            validate(params)
            fresh, previous = self.journal.begin(self.SOURCE, operation_id, 'reachy', 'reachy',
                                                 COMMAND, params, time.time() + 65)
            if not fresh:
                payload = previous['evidence'].get('search', {})
                return {'ok': previous['status'] == 'submitted',
                        'payload': {**payload, 'operation': previous},
                        **({'error': previous['evidence'].get('reason', 'search_capture_outcome_unknown')}
                           if previous['status'] != 'submitted' else {})}
        except (bridge.BridgeError, DeviceError, OSError, ValueError) as error:
            return {'ok': False, 'error': str(error)}
        try:
            result = self.executor.run(COMMAND, params)
        except Exception as error:
            result = {'ok': False, 'error': 'search_executor_' + type(error).__name__}
        payload = result.get('payload', {})
        captured = len(payload.get('views', [])) == 3
        complete = result.get('ok') and payload.get('completed') and captured
        # Submitted means capture work finished; recognition and physical pose
        # verification remain independent evidence, never a fabricated match.
        evidence = {'search': payload, 'capture_completed': captured,
                    'recognition_completed': False, 'physical_execution_verified': False,
                    'not_retried': True}
        if not complete:
            evidence['reason'] = result.get('error', 'search_capture_outcome_unknown')
        receipt = self.journal.finish(self.SOURCE, operation_id, 'submitted' if complete else 'unknown', evidence)
        return {'ok': bool(complete), 'payload': {**payload, 'operation': receipt},
                **({'error': evidence['reason']} if not complete else {})}


def build_search_session(base, controller):
    class SearchSession(base):
        async def _invoke(self, message):
            if message.get('command') != COMMAND:
                return await super()._invoke(message)
            operation = message.get('id')
            if not isinstance(operation, str) or not 1 <= len(operation) <= 128:
                return
            result = await asyncio.to_thread(controller.execute, operation, message.get('params', {}))
            await self.send({'method': 'link.result', 'id': operation, **result})
    return SearchSession
