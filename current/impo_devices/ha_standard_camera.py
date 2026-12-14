"""Personal gateway controls for the fixed Xiaomi Standard 2K camera."""
import json
import math
import time

from .ha_camera import CameraError
from .ha_camera_api import request, snapshot

CAMERA = 'camera.xiaomi_standard_2k'
MODEL = 'isa.camera.hlc7'
SETTINGS = {
    'power': 'switch.isa_cn_1037287262_hlc7_on_p_2_1',
    'indicator': 'light.isa_cn_1037287262_hlc7_s_3_indicator_light',
    'motion_detection': 'switch.isa_cn_1037287262_hlc7_motion_detection_p_5_1',
}
SET_COMMAND = 'standard_2k.set'
SET_SPEC = {
    'description': 'Set power, indicator light or motion detection on the fixed Xiaomi Standard 2K camera. Report HA readback.',
    'required': {'setting': {'type': 'string', 'enum': list(SETTINGS)},
                 'enabled': {'type': 'boolean'}},
    'optional': {}, 'timeout_ms': 15000,
}


def command(name, params, timeout_ms):
    budget = 30 if timeout_ms is None else timeout_ms / 1000
    if not math.isfinite(budget) or budget < 1:
        raise CameraError('invalid_camera_deadline')
    end = time.monotonic() + min(budget - 0.25, 30)

    def remaining():
        seconds = end - time.monotonic()
        if seconds <= 0:
            raise CameraError('camera_deadline_exceeded')
        return seconds

    def state(entity):
        return json.loads(request('states/' + entity, remaining()))['state']

    if name == 'camera.capture':
        return snapshot(CAMERA, {'camera_model': MODEL, 'room': '门口'}, remaining())
    if name == 'camera.status':
        return {'source': CAMERA, 'camera_model': MODEL, 'room': '门口',
                **{key: state(entity) for key, entity in SETTINGS.items()}}
    if not isinstance(params, dict) or set(params) != {'setting', 'enabled'}:
        raise CameraError('expected_setting_and_enabled')
    setting, enabled = params['setting'], params['enabled']
    if not isinstance(setting, str) or setting not in SETTINGS or type(enabled) is not bool:
        raise CameraError('invalid_standard_camera_setting')
    entity = SETTINGS[setting]
    target = 'on' if enabled else 'off'
    if state(entity) != target:
        request('services/' + entity.split('.')[0] + '/turn_' + target,
                remaining(), {'entity_id': entity})
    observed = state(entity)
    while observed != target and end - time.monotonic() > 0.5:
        time.sleep(0.4)
        observed = state(entity)
    if observed != target:
        raise CameraError('standard_camera_setting_unconfirmed')
    return {'source': CAMERA, 'room': '门口', 'setting': setting, 'state': observed}
