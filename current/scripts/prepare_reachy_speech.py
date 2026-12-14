"""Prepare the native quiet-dispatch/TTS adapter offline, without deployment."""
import argparse
import difflib
import hashlib
import json
from pathlib import Path
import py_compile
import shutil


def replace(source, old, new):
    if source.count(old) != 1:
        raise ValueError('Native source changed; review this integration point: ' + old[:100])
    return source.replace(old, new, 1)


def prepare(baseline, output):
    repo = Path(__file__).resolve().parent.parent
    output.mkdir(mode=0o700)
    runtime = (baseline / 'runtime.py').read_text()
    runtime = replace(runtime, 'from .reachy_voice_routes import VoiceRoutes\n',
        'from .reachy_voice_routes import VoiceRoutes\nfrom . import reachy_dispatch_mode as dispatch_mode\n')
    runtime = replace(runtime, '    async def wake(self, source="keyword", keyword=None):\n',
        '    async def wake(self, source="keyword", keyword=None):\n'
        '        if dispatch_mode.enabled(self) and source != "impo_story":\n'
        '            if source == "local_control":\n'
        '                await dispatch_mode.hold_awake(self)\n'
        '            return\n')
    runtime = replace(runtime, '        if self.capabilities:\n            self.capabilities.set_awake(False)\n        self.event(reason)',
        '        if self.capabilities:\n'
        '            if dispatch_mode.enabled(self):\n'
        '                await dispatch_mode.hold_awake(self)\n'
        '            else:\n'
        '                self.capabilities.set_awake(False)\n'
        '        self.event(reason)')
    runtime = replace(runtime, '    async def on_state(self, state, seen_active):\n',
        '    async def on_state(self, state, seen_active):\n'
        '        if dispatch_mode.enabled(self) and "quiet_gate" in state:\n'
        '            return\n')
    runtime = replace(runtime, '            self.sound_reaction.observe(pcm)\n',
        '            if not dispatch_mode.enabled(self):\n'
        '                self.sound_reaction.observe(pcm)\n')
    runtime = replace(runtime, '            self.speech = speech\n            if self.editor.active:\n',
        '            self.speech = speech\n'
        '            if dispatch_mode.enabled(self):\n'
        '                continue  # Sensors stay local; no KWS or dialogue upload.\n'
        '            if self.editor.active:\n')
    runtime = replace(runtime, '            "wake_count": self.wake_count,\n',
        '            "speech_policy": dispatch_mode.status(self),\n'
        '            "wake_count": self.wake_count,\n')
    runtime = replace(runtime, '                await self.capabilities.start()\n',
        '                await self.capabilities.start()\n'
        '                if dispatch_mode.enabled(self):\n'
        '                    await dispatch_mode.hold_awake(self)\n')
    config = (baseline / 'config.py').read_text()
    config = replace(config, '    dual_wake_enabled: bool = False\n',
        '    dual_wake_enabled: bool = False\n    impo_dispatch_only: bool = False\n')
    config = replace(config, '    def validate(self):\n',
        '    def validate(self):\n'
        '        if type(self.impo_dispatch_only) is not bool:\n'
        '            raise ValueError("impo_dispatch_only must be boolean")\n')
    (output / 'runtime.py').write_text(runtime)
    (output / 'config.py').write_text(config)
    for name in ['reachy_native.py', 'reachy_contract.py', 'reachy_dispatch_mode.py']:
        shutil.copy2(repo / name, output / name)
    for path in output.glob('*.py'):
        py_compile.compile(str(path), doraise=True)
    patch = ''.join(''.join(difflib.unified_diff((baseline/n).read_text().splitlines(True),
        (output/n).read_text().splitlines(True), fromfile='a/'+n, tofile='b/'+n)) for n in ['runtime.py','config.py'])
    (output / 'native.patch').write_text(patch)
    (output / 'baseline.json').write_text(json.dumps({n:hashlib.sha256((baseline/n).read_bytes()).hexdigest()
        for n in ['runtime.py','config.py']}, indent=2))


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('baseline', type=Path)
    parser.add_argument('output', type=Path)
    args = parser.parse_args()
    prepare(args.baseline, args.output)
    print(json.dumps({'prepared': True, 'deployed': False, 'output': str(args.output)}))
