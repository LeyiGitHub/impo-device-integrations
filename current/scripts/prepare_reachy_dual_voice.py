"""Prepare a reviewed native patch offline; never connects to the robot."""
import argparse
import hashlib
import json
from pathlib import Path
import py_compile
import shutil
import subprocess


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('baseline', type=Path, help='Fresh copy of the active reachy_gateway package')
    parser.add_argument('output', type=Path, help='New empty candidate directory')
    args = parser.parse_args()
    repo = Path(__file__).resolve().parent.parent
    patch_dir = repo / 'deploy/reachy-dual-voice'
    hashes = json.loads((patch_dir / 'baseline.json').read_text())
    for name, expected in hashes.items():
        actual = hashlib.sha256((args.baseline / name).read_bytes()).hexdigest()
        if actual != expected:
            raise SystemExit('Native baseline changed; review and regenerate the patch before deployment: ' + name)
    args.output.mkdir(mode=0o700)
    for name in hashes:
        shutil.copy2(args.baseline / name, args.output / name)
    subprocess.run(['patch', '--batch', '-p1', '-i', str(patch_dir / 'native.patch'),
                    '-d', str(args.output.resolve())], check=True, capture_output=True)
    shutil.copy2(repo / 'reachy_voice_routes.py', args.output / 'reachy_voice_routes.py')
    for path in args.output.glob('*.py'):
        py_compile.compile(str(path), doraise=True)
    print(json.dumps({'prepared': True, 'files': sorted(p.name for p in args.output.glob('*.py')),
                      'deployed': False}))


if __name__ == '__main__':
    main()
