"""Prepare a reviewed native local-standby keyword patch; no deployment."""
import argparse
import difflib
import hashlib
import json
from pathlib import Path
import py_compile


def prepare(baseline, keywords, tokens, output):
    repo = Path(__file__).resolve().parent.parent
    release = repo / 'deploy/reachy-local-standby'
    expected = json.loads((release / 'baseline.json').read_text())
    source = (baseline / 'runtime.py').read_bytes()
    if hashlib.sha256(source).hexdigest() != expected['runtime.py']:
        raise ValueError('Native runtime changed; review integration before preparing')
    source = source.decode()
    old = '            if keyword:\n                await self.wake(keyword=keyword)\n'
    new = ('            if keyword:\n'
           '                if await dispatch_mode.handle_keyword(self, keyword):\n'
           '                    continue  # Local control never becomes a cloud question.\n'
           '                await self.wake(keyword=keyword)\n')
    if source.count(old) != 1:
        raise ValueError('Keyword dispatch integration point changed')
    names = [line.split(' @')[-1].strip() for line in keywords.read_text().splitlines() if line.strip()]
    if names != ['悟空悟空', '瑞奇']:
        raise ValueError('Keyword catalogue changed; preserve and review existing phrases')
    phrase = 'ān j ìng d ài m ìng @安静待命'
    vocabulary = {line.split()[0] for line in tokens.read_text().splitlines() if line.strip()}
    if any(token not in vocabulary for token in phrase.split(' @')[0].split()):
        raise ValueError('Standby pronunciation not supported by the installed KWS tokens')
    files = {'runtime.py': source.replace(old, new),
             'reachy_dispatch_mode.py': (repo / 'reachy_dispatch_mode.py').read_text(),
             'keywords.txt': keywords.read_text().rstrip() + '\n' + phrase + '\n'}
    output.mkdir(mode=0o700)
    patch = []
    for name, text in files.items():
        target = output / name
        target.write_text(text)
        if target.suffix == '.py':py_compile.compile(str(target), doraise=True)
        before = keywords.read_text() if name == 'keywords.txt' else (baseline / name).read_text()
        patch.extend(difflib.unified_diff(before.splitlines(True), text.splitlines(True),
                                         fromfile='a/' + name, tofile='b/' + name))
    (output / 'native.patch').write_text(''.join(patch))


if __name__ == '__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('baseline', type=Path)
    p.add_argument('keywords', type=Path)
    p.add_argument('tokens', type=Path)
    p.add_argument('output', type=Path)
    args = p.parse_args()
    prepare(args.baseline, args.keywords, args.tokens, args.output)
