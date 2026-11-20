#!/usr/bin/env python3
"""Read-only LS26 local Gateway preflight; readiness is not voice acceptance."""
import argparse
import ipaddress
import json
import subprocess
import time
import urllib.error
import urllib.request


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--container', required=True)
    parser.add_argument('--lan-address', required=True)
    parser.add_argument('--port', type=int, required=True)
    args = parser.parse_args()
    ip = ipaddress.ip_address(args.lan_address)
    if ip.version != 4 or not ip.is_private or ip.is_loopback or ip.is_unspecified:
        parser.error('Use the explicitly authorized private LAN IPv4 address')
    if not 1 <= args.port <= 65535:
        parser.error('Invalid port')
    result = subprocess.run(['docker', 'inspect', args.container], capture_output=True, text=True, check=True)
    container = json.loads(result.stdout)[0]
    errors = []
    if not container['State']['Running']:
        errors.append('container_not_running')
    bindings = container['NetworkSettings']['Ports'].get(str(args.port) + '/tcp') or []
    for address in ('127.0.0.1', args.lan_address):
        if not any(b['HostIp'] == address and b['HostPort'] == str(args.port) for b in bindings):
            errors.append('missing_binding:' + address)
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    for address in ('127.0.0.1', args.lan_address):
        for attempt in range(3):
            try:
                with opener.open(f'http://{address}:{args.port}/readyz', timeout=8) as response:
                    if response.status == 200:
                        break
            except (OSError, urllib.error.URLError):
                pass
            if attempt < 2:
                time.sleep(1)
        else:
            errors.append('not_ready:' + address)
    decoder = subprocess.run(['docker', 'exec', args.container,
                              '/opt/device-gateway/bin/ico-decode', '--self-test'],
                             capture_output=True, timeout=10)
    if decoder.returncode:
        errors.append('ico_decoder_self_test_failed')
    print(json.dumps({'passed': not errors, 'checks': ['container', 'effective_port_bindings',
                     'loopback_and_lan_readiness', 'ico_decoder'], 'errors': errors,
                     'excluded': ['device_authentication', 'ASR', 'answer', 'physical_playback',
                                  'acoustic_interruption', 'SaaS_product_inheritance']}, indent=2))
    raise SystemExit(1 if errors else 0)


if __name__ == '__main__':
    main()
