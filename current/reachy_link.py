"""Reachy state recorder for the shared, pinned Impo link implementation."""
from impo_devices.link import MonitoredLinkSession, tolerant_connect
import reachy_bridge as bridge
from datetime import datetime, timezone
import fcntl
import hashlib
import json
import logging
import os
import time

EVENT_BYTES = 512 * 1024


def dispatch_event(event, **fields):
    """Bounded private metadata, never audio, plaintext arguments or tokens."""
    try:
        bridge.STATE.mkdir(mode=0o700, parents=True, exist_ok=True)
        path = bridge.STATE / 'dispatch-events.jsonl'
        line = json.dumps({'at': datetime.now(timezone.utc).isoformat(),
                           'event': event, **fields}, ensure_ascii=False) + '\n'
        with (bridge.STATE / 'dispatch-events.lock').open('a') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            if path.exists() and path.stat().st_size >= EVENT_BYTES:
                os.replace(path, path.with_suffix('.previous.jsonl'))
            with path.open('a') as out:
                os.chmod(path, 0o600)
                out.write(line)
    except (OSError, ValueError):
        logging.getLogger(__name__).warning('Dispatch metadata could not be recorded')


class CheckedLinkSession(MonitoredLinkSession):
    def __init__(self, **kwargs):
        self._dispatch_started = {}
        super().__init__(recorder=lambda state: bridge.atomic_json(bridge.STATE / "link-state.json", state), **kwargs)

    def begin_dispatch(self, message):
        operation = str(message.get('id', ''))[:128]
        command = str(message.get('command', ''))[:80]
        self._dispatch_started[operation] = (time.monotonic(), command)
        args = json.dumps(message.get('params', {}), sort_keys=True).encode()
        dispatch_event('received', operation_id=operation, command=command,
                       params_sha256=hashlib.sha256(args).hexdigest())
        return operation

    def end_dispatch(self, operation):
        self._dispatch_started.pop(operation, None)

    async def _invoke(self, message):
        operation = self.begin_dispatch(message)
        try:
            return await super()._invoke(message)
        finally:
            self.end_dispatch(operation)

    async def send(self, message):
        if message.get('method') != 'link.result':
            return await super().send(message)
        operation = str(message.get('id', ''))[:128]
        started, command = self._dispatch_started.get(operation, (None, None))
        fields = {'operation_id': operation, 'command': command,
                  'ok': message.get('ok'),
                  'elapsed_ms': round((time.monotonic() - started) * 1000) if started is not None else None}
        if str(message.get('error', '')).startswith('robot_sleeping:'):
            fields['error_code'] = 'robot_sleeping'
        try:
            result = await super().send(message)
        except Exception:
            dispatch_event('result_write_failed', **fields)
            raise
        dispatch_event('result_written_to_socket', **fields,
                       delivery='socket_write_only_not_server_ack')
        return result
