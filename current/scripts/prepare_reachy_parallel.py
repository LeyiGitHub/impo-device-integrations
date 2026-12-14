"""Build an exact-file Reachy candidate offline; deployment is a separate step."""
import argparse
import difflib
import hashlib
import json
from pathlib import Path
import py_compile
import sys

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
import reachy_contract
import reachy_gadget


def manifest(base):
    value = json.loads(json.dumps(base))
    current = {x['name']: x for x in value['commands']}
    updated = set(reachy_contract.COMMAND_SPECS) | {'reachy.dance'}
    for name in sorted(updated):
        spec = reachy_gadget.COMMAND_SPECS[name]
        current[name] = {'name': name, 'description': spec['description'][:500],
            'parameters': {'type': 'object', 'properties': {**spec['required'], **spec['optional']},
                           'required': list(spec['required']), 'additionalProperties': False}}
    value['commands'] = list(current.values())
    value['systemPrompt'] += (' 已支持一个IMPO音频任务与一个有限动作/舞蹈并行，音频不再因无声舞蹈占用而拒绝或中断。'
        '同类任务仍互斥，原生对话/故事/其他音频优先。状态读取reachy.voice status的impo_resources/impo_playback及reachy.dance status。'
        '并行不代表同时起播或同步节拍；保留独立playback_id/dance_id并分别查终态，停止其中一个不等于停止另一个。'
        '音频命令快速返回编号，后台下载/合成/播放；没有所有命令统一30秒上限，不能把下载TimeoutError当作动作时长限制。'
        '演出前用speaker.prepare_url action=start url静默准备，按preparation_id查status到ready，'
        '再将同一url及preparation_id传给speaker.play_url，避免现场等待公网；准备失败/过期不自动补下载或重试。'
        'prepare不发声、不改变原播放。下载失败读取download.stage/elapsed_ms/received_bytes/reason，'
        '区分连接或响应头超时、读空闲超时、总预算耗尽和HTTP错误。未知调用结果不重发。')
    value['scenarios'] = [x for x in value['scenarios'] if x['name'] != '边跳舞边播放音频']
    value['scenarios'].append({'name': '边跳舞边播放音频',
        'when': '用户明确要求瑞奇一边做动作或跳舞，一边播放指定音频、音乐或台词。',
        'instructions': '只针对授权瑞奇。先查询机械awake及无其他动作/外部音频或会话。指定URL先speaker.prepare_url start，'
        '用原preparation_id查询到ready，再起播speaker.play_url(url,preparation_id)和reachy.dance start；'
        '两条都受理后分别查询playback_id/dance_id的状态，不等待前一个completed才派发另一个。'
        '也支持先动作再起音频；单个命令不自动带另一个输出。queued/starting不是起播或完成，'
        '下载失败/未知就停止后续未发步骤，不自动重试。明确停止整场须分别停止原音频和本次舞蹈，'
        '只停音频时保留动作，只停舞时保留音频。并行不是节拍同步；不得承诺两条网络调用同毫秒起播。'})
    return value


def prepare(baseline, output, manifest_path):
    output.mkdir(parents=True, exist_ok=False)
    native = baseline / 'native'; bridge = baseline / 'bridge'
    before = json.loads((baseline.parent / 'baseline-hashes.json').read_text())
    native_base = '/home/pollen/reachy_game_trial-20260929/app-v11/reachy_gateway/'
    bridge_base = '/home/pollen/.local/share/impo-reachy/gadget/'
    runtime = (native / 'runtime.py').read_text()
    needle = '            "impo_playback": self.impo_capabilities.playback() if getattr(self, "impo_capabilities", None) else {},\n'
    assert runtime.count(needle) == 1, 'runtime status integration point changed'
    runtime = runtime.replace(needle, needle + '            "impo_resources": self.impo_capabilities.resources() if getattr(self, "impo_capabilities", None) else {},\n')
    files = [('native/runtime.py', native_base + 'runtime.py', runtime)]
    files += [('native/' + n, native_base + n, (ROOT/n).read_text())
              for n in ['reachy_native.py', 'reachy_contract.py', 'reachy_media.py']]
    files += [('bridge/' + n, bridge_base + n, (ROOT/n).read_text())
              for n in ['reachy_contract.py', 'reachy_gadget.py', 'reachy_extras.py', 'reachy_link.py', 'reachy_open.py']]
    plan = {'baseline': before, 'files': []}
    patches = []
    for rel, target, source in files:
        dst = output / rel; dst.parent.mkdir(parents=True, exist_ok=True); dst.write_text(source)
        py_compile.compile(str(dst), doraise=True)
        existing = baseline / rel
        if existing.exists():
            assert hashlib.sha256(existing.read_bytes()).hexdigest() == before[target], target
        else:
            assert rel == 'native/reachy_media.py', 'missing source snapshot ' + rel
        patches.extend(difflib.unified_diff(existing.read_text().splitlines(True) if existing.exists() else [],
            source.splitlines(True), fromfile='a/'+rel, tofile='b/'+rel))
        plan['files'].append({'source': rel, 'target': target, 'sha256': hashlib.sha256(dst.read_bytes()).hexdigest(),
                              'new': not existing.exists(), 'mode': 0o644})
    (output/'plan.json').write_text(json.dumps(plan,indent=2))
    (output/'source.patch').write_text(''.join(patches))
    value = manifest(json.loads(manifest_path.read_text()))
    (output/'reachy.manifest.candidate.json').write_text(json.dumps(value,ensure_ascii=False,indent=2)+'\n')
    print(json.dumps({'changed_files':len(files),'commands':len(value['commands']),'scenarios':len(value['scenarios'])}))


if __name__ == '__main__':
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('baseline',type=Path);p.add_argument('output',type=Path);p.add_argument('manifest',type=Path)
    a=p.parse_args();prepare(a.baseline,a.output,a.manifest)
