"""Operate the user's already-open HAOS ttyd terminal; no credential logging."""
import argparse
import asyncio
import base64
import json
import os
import re
import textwrap
import uuid

from websockets.asyncio.client import connect


async def run(command, timeout=30, host=None):
    host = host or os.environ.get('IMPO_HA_HOST', '192.168.31.47')
    if not re.fullmatch(r'[A-Za-z0-9.-]+', host):
        raise ValueError('Use a hostname or IPv4 address without a port or URL')
    async with connect(f'ws://{host}:7681/ws', subprotocols=['tty'],
                       origin=f'http://{host}:7681', proxy=None,
                       open_timeout=8, max_size=2**22) as ws:
        await ws.send(json.dumps({'AuthToken': '', 'columns': 160, 'rows': 40}))
        async def until(pattern, seconds):
            result = ''
            async with asyncio.timeout(seconds):
                while not re.search(pattern, result):
                    frame = await ws.recv()
                    if isinstance(frame, bytes) and frame[:1] == b'0':
                        result += frame[1:].decode(errors='replace')
            return result
        initial = await until(r'ha >|root@[^\r\n]*#', 20)
        if 'ha >' in initial:
            await ws.send(b'0login\r')
            await until(r'root@[^\r\n]*#', 10)
        await ws.send(b'0stty -echo\r')
        await until(r'root@[^\r\n]*#', 5)
        marker = 'IMPO_' + uuid.uuid4().hex
        encoded = base64.b64encode(command.encode()).decode()
        # Linux canonical PTYs limit a single input line to about 4 KiB.
        # Wrap the here-document so file transfer cannot truncate a command.
        wrapped = (f"PS2=''\nprintf '%s\\n' '{marker}'\nbase64 -d <<'{marker}_DATA' | sh\n" +
                   '\n'.join(textwrap.wrap(encoded, 76)) +
                   f"\n{marker}_DATA\nprintf '\\n%s\\n' '{marker}_END'\n")
        await ws.send(b'0' + wrapped.encode())
        result = await until(re.escape(marker + '_END'), timeout)
        result = result.split(marker, 1)[-1].rsplit(marker + '_END', 1)[0]
        return re.sub(r'\x1b\[[0-9;?]*[A-Za-z]', '', result).replace('\r', '').strip()


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('command_file')
    parser.add_argument('--timeout', type=int, default=30)
    parser.add_argument('--host', help='Verified HA hostname or IPv4 address after a network move')
    args = parser.parse_args()
    from pathlib import Path
    print(asyncio.run(run(Path(args.command_file).read_text(), args.timeout, args.host)))
