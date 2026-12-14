"""Shared, bounded commands for the Reachy native application and IMPO."""
import math
from urllib.parse import urlsplit


def text(limit=160):
    return {'type': 'string', 'minLength': 1, 'maxLength': limit}


def choice(*values):
    return {'type': 'string', 'enum': list(values)}


def integer(low, high):
    return {'type': 'integer', 'minimum': low, 'maximum': high}


def spec(description, required=None, optional=None):
    return {'description': description, 'required': required or {},
            'optional': optional or {}, 'timeout_ms': 15000}


PLAYBACK = text(128)
URL = text(2048)
BOOL = {'type': 'boolean'}
ITEM = {'type': 'object', 'properties': {'url': URL, 'title': text()},
        'required': ['url'], 'additionalProperties': False}
COMMAND_SPECS = {
    'speaker.say': spec('按IMPO明确指令播报指定文字，最多500字。仅调用TTS，不经过聊天、不执行文字里的指令，不开启收音或动作。返回playback_id；queued/synthesizing不等于已说完，按原ID查询completed。暂停/继续/停止复用speaker.pause/resume/stop；忙碌拒绝，未知不重发。', {'text': text(500)}),
    'speaker.policy': spec('查询或设置说话策略。dispatch_only为安静调度：禁用自动唤醒和自由语音收音，保持抬头，仅执行IMPO明确下发的播报/动作；interactive恢复双唤醒词对话。set须confirm=true，会结束当前对话并持久保存。正在执行动作或本接口播报时拒绝，先按原ID停止。', {'action': choice('get', 'set')}, {'mode': choice('dispatch_only', 'interactive'), 'confirm': BOOL}),
    'speaker.play_url': spec('播放HTTP(S)音频，与IMPO无声动作/舞蹈可并行；同一时刻一个音频任务，外部音频/对话仍互斥。立即返回playback_id，下载后台执行，不按30秒等待整段播完。可带speaker.prepare_url已ready的preparation_id，必须对应同一URL；缓存未就绪不回退下载。queued不是起播，查询原ID及download阶段/耗时/失败原因；未知不重发。', {'url': URL}, {'title': text(), 'preparation_id': PLAYBACK}),
    'speaker.prepare_url': spec('演出前静默下载并校验一个音频，不播放、不运动。start带url，立即返回preparation_id；status/cancel只带原preparation_id。轮询原ID到ready后再把url和preparation_id给speaker.play_url，现场无需外网下载。单次总90秒、连接8秒、读空闲15秒，最多32MiB；缓存最多两份/30分钟。failed/unknown不自动重试，准备取消不停止已播音频或动作。', {'action': choice('start', 'status', 'cancel')}, {'url': URL, 'preparation_id': PLAYBACK}),
    'speaker.play_playlist': spec('播放有限音频列表，最多20首。使用原生音频输出；不自动循环。保留playback_id，查询实际completed/interrupted/failed；不从受理或idle推断听完。', {'items': {'type': 'array', 'minItems': 1, 'maxItems': 20, 'items': ITEM}}),
    'speaker.play_local': spec('播放本地音频。name必须来自speaker.catalogue的原生媒体目录；不是任意文件读取。不开语音、不运动。', {'name': text()}),
    'speaker.play_effect': spec('播放一个已安装短音效：count、dance1、confused1、impatient1。不移动机器人；不是文字转语音。', {'name': choice('count', 'dance1', 'confused1', 'impatient1')}),
    'speaker.playback_status': spec('查询原playback_id的queued/synthesizing/downloading/playing/paused/completed/interrupted/failed/unknown。queued仅受理；合成失败不会出声，读取reason/failure_stage/synthesis.cause/elapsed_ms，不从播放器失败计数0推断合成成功。completed依据物理输出，不证明人听见。并行支持看speaker.catalogue或impo_resources.parallel_motion_audio_supported；parallel_motion_audio为当前音频兼容状态，空闲false不是不支持。旧舞蹈不代表本次执行。', optional={'playback_id': PLAYBACK}),
    'speaker.catalogue': spec('只读列出本地可播放音频和短音效，以及播放能力限制；不扫描任意路径，不发声。'),
    'reachy.sensors': spec('只读现有感知：IMU、声音方向/音量、触碰推断和视觉跟随状态。不启动摄像头、录音或跟随，不传音视频。无新鲜数据返回unavailable；不是持续人体存在或身份识别。', optional={'kind': choice('all', 'imu', 'sound', 'touch', 'vision')}),
    'reachy.behavior': spec('查询/设置说话摆动、呼吸微动开关。set仅明确要求且confirm=true，原控制器已醒且空闲才允许；不自动唤醒。不是新增独立电机写入器。', {'action': choice('status', 'set')}, {'confirm': BOOL, 'speech_wobble': BOOL, 'breathing': BOOL}),
    'reachy.game': spec('原生木头人小游戏：status/start/pause/resume/stop。start/resume须confirm=true；最多10轮；默认observation_demo且move=false。solo/group须明确move=true且原生校准已通过。不开放trial或强制姿态恢复，不绕过原生保护；暂停/停止不代表姿态已恢复。', {'action': choice('status', 'start', 'pause', 'resume', 'stop')}, {'confirm': BOOL, 'rounds': integer(1, 10), 'mode': choice('observation_demo', 'solo', 'group'), 'move': BOOL}),
    'reachy.interaction': spec('查询/设置原生对话空闲退出时间和single/duplex/duplex_no_interrupt模式。set须confirm=true且当前无对话/播放/游戏；修改模式会重连原生云。不开启对话、不改变唤醒词或身份。', {'action': choice('get', 'set')}, {'confirm': BOOL, 'idle_exit_timeout_ms': integer(5000, 300000), 'mode': choice('single', 'duplex', 'duplex_no_interrupt')}),
    'reachy.display': spec('原生配套网页显示：status/text/image/qrcode/emotion/loading/clear/brightness/led。surface=paired_browser，Reachy没有实体屏或实体灯带；viewer_connected不等于用户已看到。qrcode的url须已是二维码图片。不是向其他盒子屏幕发送图片。', {'action': choice('status', 'text', 'image', 'qrcode', 'emotion', 'loading', 'clear', 'brightness', 'led')}, {'text': text(500), 'url': URL, 'emotion': text(40), 'duration_ms': integer(1000, 300000), 'percent': integer(0, 100), 'led': choice('on', 'off', 'normal', 'fast', 'slow')}),
    'reachy.alarm': spec('管理机器人本地持久闹钟：QUERY/CREATE/UPDATE/DELETE/DISMISS/SNOOZE。仅按用户明确时间与时区设置；重启后保留。铃声不是语音播报；未知年份工作日/农历不猜测，遵守原生校历限制。', {'action': choice('QUERY', 'CREATE', 'UPDATE', 'DELETE', 'DISMISS', 'SNOOZE')}, {
        'id': text(128), 'alarm_type': choice('ONCE', 'DAILY', 'WEEKLY', 'WORKDAY', 'WEEKEND', 'MONTHLY', 'YEARLY', 'CUSTOM'),
        'calendar_type': choice('GREGORIAN', 'LUNAR'), 'time': text(16), 'date': text(16), 'timezone': text(80),
        'lunar_date': text(5), 'holiday_name': text(20), 'day_of_week': integer(1, 7), 'day_of_month': integer(1, 31),
        'month_of_year': integer(1, 12), 'text': text(160), 'snooze_enabled': BOOL, 'snooze_interval': integer(1, 30), 'snooze_count': integer(1, 10)}),
}
for _action in ('pause', 'resume', 'stop', 'next', 'previous', 'replay'):
    COMMAND_SPECS['speaker.' + _action] = spec(
        '控制本接口拥有的原播放任务：' + _action + '。必须使用原playback_id；不停止原生对话、故事或其他应用声音。结果未知不重发。', {'playback_id': PLAYBACK})


def check(value, schema):
    kind = schema['type']
    valid = {'string': lambda: isinstance(value, str), 'integer': lambda: type(value) is int,
             'boolean': lambda: type(value) is bool, 'array': lambda: isinstance(value, list),
             'object': lambda: isinstance(value, dict)}[kind]()
    if not valid:
        raise ValueError('Invalid parameter type: ' + kind)
    if 'enum' in schema and value not in schema['enum']:
        raise ValueError('Unknown parameter value')
    if kind == 'string' and (not schema.get('minLength', 0) <= len(value) <= schema.get('maxLength', 4096)
                             or any(ord(c) < 32 and c not in '\n\t' for c in value)):
        raise ValueError('Invalid text length or control character')
    if kind == 'integer' and not schema.get('minimum', -math.inf) <= value <= schema.get('maximum', math.inf):
        raise ValueError('Parameter outside range')
    if kind == 'array':
        if not schema.get('minItems', 0) <= len(value) <= schema.get('maxItems', 100):
            raise ValueError('Invalid list size')
        for item in value:
            check(item, schema['items'])
    if kind == 'object':
        props = schema['properties']
        if set(value) - set(props) or set(schema.get('required', [])) - set(value):
            raise ValueError('Unexpected or missing parameters')
        for key, item in value.items():
            check(item, props[key])


def validate(command, params):
    if not isinstance(command, str) or command not in COMMAND_SPECS:
        raise ValueError('Unknown native capability')
    s = COMMAND_SPECS[command]
    check(params, {'type': 'object', 'properties': {**s['required'], **s['optional']}, 'required': list(s['required'])})
    urls = [params['url']] if 'url' in params else []
    urls += [item['url'] for item in params.get('items', [])]
    for url in urls:
        try:
            p = urlsplit(url)
            if p.scheme not in ('http', 'https') or not p.hostname or p.username or p.password or p.fragment or any(c.isspace() for c in url):
                raise ValueError()
            p.port
        except ValueError:
            raise ValueError('Expected an HTTP(S) URL without credentials or fragment') from None
    if command == 'speaker.play_local' and (params['name'] in ('.', '..') or any(c in params['name'] for c in '/\\:')):
        raise ValueError('Use a catalogue file name, not a path')
    action = params.get('action')
    if command == 'speaker.say' and not params['text'].strip():
        raise ValueError('Speech text must not be blank')
    if command == 'speaker.prepare_url':
        expected = {'action', 'url'} if action == 'start' else {'action', 'preparation_id'}
        if set(params) != expected:
            raise ValueError('Preparation start requires only url; status/cancel requires only preparation_id')
    if command == 'speaker.policy':
        if action == 'get' and set(params) != {'action'}:
            raise ValueError('Policy get takes no settings')
        if action == 'set' and (params.get('confirm') is not True or 'mode' not in params):
            raise ValueError('Policy set requires explicit mode and confirm=true')
    if command in ('reachy.behavior', 'reachy.interaction'):
        setting = action == 'set'
        if not setting and set(params) != {'action'}:
            raise ValueError('Read-only action takes no settings')
        fields = {'speech_wobble', 'breathing'} if command == 'reachy.behavior' else {'idle_exit_timeout_ms', 'mode'}
        if setting and (params.get('confirm') is not True or not fields.intersection(params)):
            raise ValueError('Explicit set requires confirm=true and a setting')
    if command == 'reachy.game':
        allowed = {'action', 'confirm'} if action == 'resume' else {'action'}
        if action == 'start':
            allowed |= {'confirm', 'rounds', 'mode', 'move'}
        if set(params) - allowed:
            raise ValueError('Unexpected game action parameters')
        if action in ('start', 'resume') and params.get('confirm') is not True:
            raise ValueError('Game start/resume requires confirm=true')
        if action == 'start' and params.get('mode', 'observation_demo') != 'observation_demo' and params.get('move') is not True:
            raise ValueError('Competitive mode requires explicit move=true')
    if command == 'reachy.display':
        fields = {'status': set(), 'text': {'text'}, 'image': {'url', 'text', 'duration_ms'}, 'qrcode': {'url', 'text', 'duration_ms'},
                  'emotion': {'emotion', 'duration_ms'}, 'loading': {'text'}, 'clear': set(), 'brightness': {'percent'}, 'led': {'led'}}[action]
        required = {'text': 'text', 'image': 'url', 'qrcode': 'url', 'emotion': 'emotion', 'brightness': 'percent', 'led': 'led'}.get(action)
        if set(params) - fields - {'action'} or required and required not in params:
            raise ValueError('Unexpected or missing display parameters')
    if command == 'reachy.alarm':
        if action == 'QUERY' and set(params) != {'action'}:
            raise ValueError('QUERY takes no settings')
        if action in ('DELETE', 'DISMISS', 'SNOOZE') and (set(params) != {'action', 'id'}):
            raise ValueError('Alarm control requires the original id only')
        if action == 'UPDATE' and 'id' not in params:
            raise ValueError('Alarm update requires original id')
