"""Prepare an isolated, reviewed SDK tree for the physical V2.1 QiuQiu.

Never modifies the shared Yunbao/Mini2 checkout. Runtime networking and voice
remain on the official SDK. Generated images and device secrets stay private.
"""
import argparse
import json
import shutil
import subprocess
import hashlib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
BASE = ROOT / 'impo-arcs-mini-firmware'

def prepare(target):
    target = target.resolve()
    if not target.exists():
        shutil.copytree(BASE / 'upstream', target, ignore=shutil.ignore_patterns(
            '.git', 'build', 'build-*', 'tmp', 'local.conf', '__pycache__'))
    shutil.copy2(BASE / 'upstream/arcs/build.sh', target / 'arcs/build.sh')
    board = target / 'arcs/boards/arcs_mini_v2_1/gadget'
    original = (BASE / 'upstream/arcs/boards/arcs_mini_v2_1/gadget/board_robot_dog.c').read_text()
    start = original.index('static const char s_instructions[] =')
    end = original.index('static gadget_board_t s_board', start)
    instructions = (
        '你是球球（摩突突），只有四条腿的小型四足机器人，没有手臂、摄像头。'
        '使用自身 Wi-Fi 原生直连 IMPO；USB 只用于供电和维护，不依赖 Mac。'
        '用户要求动作时调用已注册的 dog.pose、dog.trick、chassis 工具，不要只描述或编造动作。'
        '不要自行附加动作。每次只执行一个有限动作，不重试结果不明确的请求，不补做重连前的动作。'
        '受理不代表完成，通过 chassis.status 检查当前动作及 last_error。'
        '行走前确认远离桌沿；翻滚跳跃只在用户确认的空旷地面执行。'
        '触摸背部启动原生麦克风语音，回复由自身喇叭播放。用用户的语言简短回答。'
    )
    original = original[:start] + 'static const char s_instructions[] =\n    ' + json.dumps(instructions, ensure_ascii=False) + ';\n\n' + original[end:]
    original = original.replace('"ARCS Robot Dog"', '"球球（摩突突）"').replace(
        '"arcs-mini-v2.1-dog"', '"motutu-v2.1-native"').replace(
        'b4066283-da1a-4c2f-922a-bfa1ad4804e9', '185cf36b-c812-4cc8-b082-7b373123ea84')
    original = original.replace('static lisa_device_t *s_amp_gpio;', 'int motutu_local_start(void);\nstatic lisa_device_t *s_amp_gpio;')
    original = original.replace('dog_light_start();', 'dog_light_start();\n    motutu_local_start();')
    (board / 'board_robot_dog.c').write_text(original)

    # Core playback receipts and voice metrics are shared with the reviewed SDK.
    # QiuQiu is headless: do not pull in Yunbao's screen, camera or persona.
    support = target / 'arcs/components/motutu_support'
    support.mkdir(parents=True, exist_ok=True)
    for name in ['impo_arcs_receipt.c', 'impo_arcs_reply_probe.c']:
        shutil.copy2(BASE / 'sdk/src' / name, support / name)
    shutil.copytree(BASE / 'sdk/include', support / 'include', dirs_exist_ok=True)
    shutil.copy2(BASE / 'sdk/src/impo_arcs_wake_resources.c', support / 'impo_arcs_wake_resources.c')
    wake = BASE / 'upstream/arcs/boards/arcs_mini_yunbao/gadget'
    for name in ['yunbao_wake.c', 'yunbao_wake.h', 'yunbao_wake_policy.h']:
        shutil.copy2(wake / name, support / name)
    for name in ['motutu_local.c', 'motutu_music.c', 'motutu_music.h']:
        shutil.copy2(Path(__file__).parent / name, support / name)
    # Exact original asset: it also occurs byte-for-byte in the original CP.
    source = Path('/Users/wyg/工程/xiaoweisoul/references/smart-car')
    music = subprocess.check_output(['git', '-C', str(source), 'show',
                                     '06cfa448:res/arcs-mini/tone/131_music.mp3'])
    assert hashlib.sha256(music).hexdigest() == '68009ca4e512a646085371233afe79c394ccdb427aebe1298406437fb26e1c41'
    data = 'const unsigned char motutu_music_data[] = {\n' + ',\n'.join(
        ','.join(str(n) for n in music[i:i+32]) for i in range(0, len(music), 32)) + '\n};\n'
    data += f'const unsigned int motutu_music_size = {len(music)};\n'
    (support / 'motutu_music_data.c').write_text(data)
    (support / 'CMakeLists.txt').write_text('''listenai_library_named(motutu_support)
listenai_include_directories(${CMAKE_CURRENT_SOURCE_DIR}/include)
listenai_include_directories(${CMAKE_CURRENT_SOURCE_DIR})
listenai_library_sources(impo_arcs_receipt.c impo_arcs_reply_probe.c
 impo_arcs_wake_resources.c yunbao_wake.c motutu_local.c motutu_music.c motutu_music_data.c)
''')
    gait = (BASE / 'upstream/arcs/boards/arcs_mini_v2_1/gadget/dog_gait.c').read_text()
    gait = gait.replace('#include "dog_gait.h"', '#include "dog_gait.h"\n#include "motutu_music.h"')
    gait = gait.replace('#if 0 /* impo-gadget-arcs: needs voice_player_beat_music_*; kept for when audio lands. */', '')
    gait = gait.replace('#endif\n\nstatic void run_music_beat(void)\n{\n    status_set(false, SERVICE_V2_GAIT_ACTION_MUSIC_BEAT, 0U, -ENOTSUP);\n}', '')
    gait = gait.replace('return -ENOTSUP;   /* see run_music_beat() */', '*cycles = 0U;\n        break;')
    gait = gait.replace('MUSIC_BEAT needs the beat-music player; it answers -ENOTSUP until audio lands.', 'MUSIC_BEAT uses the original asset through the SDK speaker, with DAC progress.')
    gait = gait.replace('The DANCE RGB light show (rgb_effect) is dropped; the motion is unchanged.', 'The original DANCE RGB show is driven by dog_light while its gait is busy.')
    (board / 'dog_gait.c').write_text(gait)
    commands = (BASE / 'upstream/arcs/boards/arcs_mini_v2_1/gadget/dog_commands.c').read_text()
    commands = commands.replace('#define MOTION_MAX_MS   20000', '#define MOTION_MAX_MS   28000')
    commands = commands.replace('{ "dance", SERVICE_V2_GAIT_ACTION_DANCE, 0, 11250 },', '{ "dance", SERVICE_V2_GAIT_ACTION_DANCE, 0, 11250 },\n    { "music", SERVICE_V2_GAIT_ACTION_MUSIC_BEAT, 0, 22000 },')
    commands = commands.replace('\\"dance\\",\\"handstand\\"', '\\"dance\\",\\"music\\",\\"handstand\\"')
    commands = commands.replace('dance, handstand, front_flip', 'dance, music (original 19-second local beat music and gait), handstand, front_flip')
    commands = commands.replace('if (st.last_error != 0) {\n        cJSON_AddNumberToObject(p, "last_error", st.last_error);\n    }', 'cJSON_AddNumberToObject(p, "last_error", st.last_error);\n    cJSON_AddNumberToObject(p, "cycles_done", st.cycles_done);')
    (board / 'dog_commands.c').write_text(commands)
    show = subprocess.check_output(['git', '-C', str(source), 'show',
        '06cfa448:apps/arcs-mini/services/service_v2_rgb_show.h']).decode()
    (board / 'motutu_rgb_show.h').write_text(show.replace('service_v2_rgb_effect_policy.h', 'dog_actuators.h'))
    light = (BASE / 'upstream/arcs/boards/arcs_mini_v2_1/gadget/dog_light.c').read_text()
    light = light.replace('#include "dog_board.h"', '#include "dog_board.h"\n#include "dog_motion.h"\n#include "motutu_rgb_show.h"')
    light = light.replace('for (;;) {\n        look_t', 'bool dancing = false; uint32_t dance_since = 0;\n    for (;;) {\n        look_t')
    key = 'dog_light_frame(l.effect, l.color, l.brightness * MAX_BRIGHTNESS / 100, t, px);'
    light = light.replace(key, key + '''
        dog_motion_status_t motion = {0};
        dog_motion_get_status(&motion);
        bool dance = motion.busy && motion.current == SERVICE_V2_GAIT_ACTION_DANCE;
        if (dance && !dancing) dance_since = (uint32_t)plat_uptime_ms();
        dancing = dance;
        if (dance && !s_manual) {
            service_v2_rgb_color_t original[5];
            service_v2_rgb_show_frame(SERVICE_V2_RGB_SHOW_DANCE,
                (uint32_t)plat_uptime_ms() - dance_since, original);
            for (int i = 0; i < 5; i++) px[i] = (dog_rgb_t){original[i].red, original[i].green, original[i].blue};
        }''')
    (board / 'dog_light.c').write_text(light)
    conf = target / 'arcs/boards/arcs_mini_v2_1/overlay.conf'
    config = (BASE / 'upstream/arcs/boards/arcs_mini_v2_1/overlay.conf').read_text()
    # ADB has its own shell buffer, independent of LISA_SHELL_BUFFER_SIZE.
    # Letter-shell divides it by six for history; 1024 cannot hold pair set.
    conf.write_text(config + '\nCONFIG_ADB_SHELL_BUFFER_SIZE=6144\nCONFIG_ACOMP=y\nCONFIG_ACOMP_WAKEUP=y\nCONFIG_ACOMP_WAKEUP_ALGORITHM_TYPE_SINGLE_MIC=y\nCONFIG_ACOMP_WAKEUP_ALGORITHM_TYPE_DUAL_MIC=n\n')
    cmake = (board / 'CMakeLists.txt').read_text()
    include = 'add_subdirectory(${CMAKE_CURRENT_SOURCE_DIR}/../../../components/motutu_support ${CMAKE_BINARY_DIR}/motutu_support)\n'
    if include not in cmake:
        (board / 'CMakeLists.txt').write_text(include + cmake)
    # Identity adapter only. Same physical device retains its user-owned pairing;
    # tokens and protocol are untouched. Empty override keeps the upstream default.
    identity = target / 'arcs/link/link_identity.c'
    code = identity.read_text()
    old = 'snprintf(s_id.node_id, sizeof(s_id.node_id), "%s-%02x%02x%02x", CONFIG_GADGET_NODE_PREFIX, m[3], m[4], m[5]);'
    new = 'if (CONFIG_GADGET_NODE_ID[0]) snprintf(s_id.node_id, sizeof(s_id.node_id), "%s", CONFIG_GADGET_NODE_ID);\n    else ' + old
    if new not in code:
        assert old in code
        identity.write_text(code.replace(old, new))
    kconfig = target / 'arcs/app/Kconfig'
    code = kconfig.read_text()
    if 'config GADGET_NODE_ID\n' not in code:
        kconfig.write_text(code.replace('config GADGET_NODE_PREFIX', 'config GADGET_NODE_ID\n\tstring "Existing same-device node identity for native migration"\n\tdefault ""\n\nconfig GADGET_NODE_PREFIX'))
    return target

if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('--sdk', type=Path, required=True)
    print(prepare(parser.parse_args().sdk))
