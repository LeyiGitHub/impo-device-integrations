#!/usr/bin/env python3
"""Package an explicitly supplied vendor decoder without changing protocols."""
import argparse
import json
from pathlib import Path
import re
import shutil
import subprocess
import tempfile


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--base-image', required=True)
    parser.add_argument('--decoder', required=True, type=Path)
    parser.add_argument('--tag', required=True)
    args = parser.parse_args()
    for value in (args.base_image, args.tag):
        if not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9._/:@-]+', value):
            parser.error('Invalid image reference')
    if not args.decoder.is_file():
        parser.error('Supply the authorized decoder file; this script never downloads it')
    inspected = subprocess.run(['docker', 'image', 'inspect', args.base_image],
                               capture_output=True, text=True, check=True)
    base = json.loads(inspected.stdout)[0]
    if base['Os'] != 'linux' or base['Architecture'] != 'amd64':
        parser.error('This vendor decoder requires a linux/amd64 base image')
    # The temporary context has exactly two files and never includes env/config
    # files, certificates, the repository, or unrelated vendor artifacts.
    with tempfile.TemporaryDirectory(prefix='gateway-ico-build-') as directory:
        root = Path(directory)
        shutil.copyfile(args.decoder, root / 'ico-decode')
        shutil.copyfile(Path(__file__).resolve().parents[1] / 'deploy/Dockerfile.ico-overlay', root / 'Dockerfile')
        subprocess.run(['docker', 'build', '--platform', 'linux/amd64', '--build-arg',
                        'GATEWAY_IMAGE=' + args.base_image, '-t', args.tag, directory], check=True)
    subprocess.run(['docker', 'run', '--rm', '--network', 'none', '--platform', 'linux/amd64',
                    '--entrypoint', '/opt/device-gateway/bin/ico-decode', args.tag, '--self-test'], check=True)
    print('Local image built and decoder self-test passed. No image pushed or service deployed.')


if __name__ == '__main__':
    main()
