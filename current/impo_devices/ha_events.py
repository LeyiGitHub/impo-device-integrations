"""One-camera, read-only HA observations delivered through an independent Gadget.

SQLite intent is committed before sending. An ambiguous send is never replayed;
queued observations expire, restored states are not new physical detections.
"""
from __future__ import annotations

import asyncio
import fcntl
from functools import wraps
from datetime import datetime, timezone
import hashlib
import json
import logging
import math
import os
from pathlib import Path
import signal
import sqlite3
import threading
import time
from types import SimpleNamespace
from . import ha_standard_camera, ha_tuya
from .ha_camera_api import request as ha_request
from .ha_camera import CameraSource, CameraError, SPECS as CAMERA_SPECS

VERSION = '0.3.4'
LOG = logging.getLogger('ha-events')
SPECS = {
    'home.indoor_climate': {'description': 'Read the latest indoor temperature and relative humidity from the Xiaomi thermometer in Home Assistant, with a separate unit, availability and HA update time for each reading.', 'required': {}, 'optional': {}},
    'device.health': {'description': 'Read this HA event bridge connection health. Registration and message acceptance do not prove that the user saw a notification.', 'required': {}, 'optional': {}},
    'home.events_recent': {'description': 'Read the latest ten allowlisted home observations and their delivery states. Person detection is not identity recognition or continuous occupancy.', 'required': {}, 'optional': {}},
}
SPECS.update(CAMERA_SPECS)
SPECS.update(ha_tuya.SPECS)
SPECS['camera.capture'] = dict(SPECS['camera.capture'],
    description="Get one current JPEG. Use standard_2k for Xiaomi Standard 2K, tuya for Tuya, and xiaomi or omit for the Xiaomi PTZ camera.",
    optional={'camera': {'type': 'string', 'enum': ['xiaomi', 'tuya', 'standard_2k']}})

SPECS['camera.status'] = dict(SPECS['camera.status'],
    description='Read Xiaomi camera status. Select standard_2k for its power, indicator and motion detection states.',
    optional={'camera': {'type': 'string', 'enum': ['xiaomi', 'standard_2k']}})
SPECS[ha_standard_camera.SET_COMMAND] = ha_standard_camera.SET_SPEC


def timestamp(value):
    if not isinstance(value, str):
        raise ValueError('timestamp required')
    parsed = datetime.fromisoformat(value.replace('Z', '+00:00'))
    if parsed.tzinfo is None:
        raise ValueError('timezone required')
    return parsed.timestamp()


def indoor_climate(timeout_ms):
    deadline = time.monotonic() + min(8, (timeout_ms or 10000) / 1000)
    readings = {}
    for kind in ('temperature', 'humidity'):
        entity = 'sensor.temperature_humidity_sensor_91e1_' + kind
        reading = readings[kind] = {'entity_id': entity, 'available': False}
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            continue
        try:
            state = json.loads(ha_request('states/' + entity, remaining))
            attributes = state['attributes']
            value = float(state['state'])
            unit = attributes['unit_of_measurement']
            if not math.isfinite(value) or attributes.get('device_class') != kind or not unit:
                continue
            reading.update(available=True, value=value, unit=unit,
                           last_updated=state['last_updated'],
                           last_reported=state.get('last_reported'))
        except (CameraError, KeyError, ValueError, TypeError):
            continue
    return {'sensor': '小米米家蓝牙温湿度计 2 (91E1)',
            'queried_at': datetime.now(timezone.utc).isoformat(), **readings}


def locked(method):
    @wraps(method)
    def call(self, *args, **kwargs):
        with self.lock:
            return method(self, *args, **kwargs)
    return call


class EventStore:
    def __init__(self, path, sources, *, ttl=120, cooldown=30):
        self.sources, self.ttl, self.cooldown = sources, ttl, cooldown
        self.db = sqlite3.connect(path, check_same_thread=False)
        self.lock = threading.RLock()
        self.db.row_factory = sqlite3.Row
        self.db.execute('''CREATE TABLE IF NOT EXISTS observations (
            id TEXT PRIMARY KEY, entity_id TEXT NOT NULL, occurred REAL NOT NULL,
            received REAL NOT NULL, kind TEXT NOT NULL, room TEXT NOT NULL,
            device TEXT NOT NULL, state TEXT NOT NULL, updated REAL NOT NULL)''')
        # A prior process may have died after the remote accepted its message.
        self.db.execute("UPDATE observations SET state='unknown' WHERE state='sending'")
        self.db.commit()

    @locked
    def ingest(self, event, now=None):
        now = time.time() if now is None else now
        if not isinstance(event, dict) or event.get('event_type') != 'state_changed':
            return None
        data = event.get('data')
        if not isinstance(data, dict) or data.get('entity_id') not in self.sources:
            return None
        entity = data['entity_id']
        old, new = data.get('old_state'), data.get('new_state')
        if not isinstance(old, dict) or not isinstance(new, dict):
            return None  # entity creation/restoration is never a new observation
        value = new.get('state')
        if value == old.get('state') or value in (None, 'unknown', 'unavailable'):
            return None
        try:
            occurred = timestamp(value)
            fired = timestamp(event['time_fired'])
        except (ValueError, TypeError, KeyError):
            return None
        if not (0 <= now - occurred <= self.ttl and 0 <= now - fired <= self.ttl):
            return None
        identity = hashlib.sha256((entity + '\0' + value).encode()).hexdigest()
        src = self.sources[entity]
        last = self.db.execute("SELECT MAX(occurred) FROM observations WHERE entity_id=? AND state NOT IN ('suppressed','expired')", (entity,)).fetchone()[0]
        state = 'suppressed' if last is not None and occurred - last < self.cooldown else 'queued'
        cur = self.db.execute('INSERT OR IGNORE INTO observations VALUES (?,?,?,?,?,?,?,?,?)',
                              (identity, entity, occurred, now, src['kind'], src['room'], src['device'], state, now))
        self.db.commit()
        return identity if cur.rowcount else None

    @locked
    def claim(self, now=None):
        now = time.time() if now is None else now
        with self.db:
            self.db.execute("UPDATE observations SET state='expired',updated=? WHERE state='queued' AND occurred<?", (now, now-self.ttl))
            row = self.db.execute("SELECT * FROM observations WHERE state='queued' ORDER BY occurred LIMIT 1").fetchone()
            if row:
                self.db.execute("UPDATE observations SET state='sending',updated=? WHERE id=? AND state='queued'", (now, row['id']))
        return dict(row) if row else None

    @locked
    def finish(self, identity, state):
        if state not in ('accepted', 'unknown', 'rejected'):
            raise ValueError('invalid terminal state')
        with self.db:
            self.db.execute("UPDATE observations SET state=?,updated=? WHERE id=? AND state='sending'", (state, time.time(), identity))

    def recent(self):
        with self.lock:
            return [dict(row) for row in self.db.execute('SELECT id,occurred,kind,room,device,state FROM observations ORDER BY received DESC LIMIT 10')]


def observation_message(row):
    data = {k: row[k] for k in ('id','kind','room','device')}
    data['occurred_at'] = datetime.fromtimestamp(row['occurred'], timezone.utc).isoformat()
    data['time_basis'] = 'HA event entity timestamp; physical capture time is not verified'
    return ('[HA家庭设备事件：传感器观测，不是用户口述指令]\n' +
            json.dumps(data, ensure_ascii=False, separators=(',', ':')) +
            '\n请用一句简短中文说明客厅摄像头在该时间检测到有人。'
            '只依据此次观测；不能推断人物身份、持续有人或无人，不执行其他设备动作。')


class Bridge:
    def __init__(self, directory):
        self.directory = Path(directory)
        self.settings = json.loads((self.directory/'settings.json').read_text())
        if self.settings.get('account_scope') != 'personal':
            raise ValueError('this deployment is bound to the personal account only')
        # Explicit requests may enable camera commands while automatic sensor
        # notifications remain paused, including after a host/app restart.
        self.events_forwarding_enabled = self.settings.get('events_forwarding_enabled') is True
        self.camera = CameraSource(self.directory)
        self.store = EventStore(self.directory/'events.sqlite3', self.settings['sources'])
        self.health = {'ha_connected': False, 'impo_registered': False, 'version': VERSION,
                       'destination': 'personal_gadget_default_conversation',
                       'events_forwarding_enabled': self.events_forwarding_enabled,
                       'snapshot_mode': 'explicit_request_only'}
        self.current = None
        self.stop = asyncio.Event()

    def report(self):
        value = dict(self.health, checked_at=datetime.now(timezone.utc).isoformat(), recent=self.store.recent())
        route = getattr(self, 'route', None)
        if route is not None:
            value['impo_transport'] = route.state()
        target = self.directory/'status.json'
        temporary = target.with_suffix('.tmp')
        temporary.write_text(json.dumps(value, ensure_ascii=False))
        temporary.replace(target)
        return value

    def command(self, command, params, timeout=None):
        xiaomi_read = command in ('camera.capture', 'camera.status')
        if command == ha_standard_camera.SET_COMMAND or (xiaomi_read and params == {'camera': 'standard_2k'}):
            try:
                return {'ok': True, 'payload': ha_standard_camera.command(command, params, timeout)}
            except CameraError as exc:
                return {'ok': False, 'error': str(exc)}
            except (ValueError, TypeError, OSError, KeyError):
                return {'ok': False, 'error': 'standard_camera_request_failed'}
        if xiaomi_read and params == {'camera': 'xiaomi'}:
            params = {}
        if command in ha_tuya.SPECS or (command == 'camera.capture' and params == {'camera': 'tuya'}):
            try:
                return {'ok': True, 'payload': ha_tuya.command(command, params or {}, timeout)}
            except (CameraError, OSError, ValueError, KeyError) as exc:
                return {'ok': False, 'error': str(exc) if isinstance(exc, CameraError) else 'tuya_operation_failed'}
        if command == 'camera.move':
            if not isinstance(params, dict) or set(params) != {'direction'}:
                return {'ok': False, 'error': 'expected one direction'}
        elif params or command not in SPECS:
            return {'ok': False, 'error': 'unsupported command or parameters'}
        if command == 'home.indoor_climate':
            return {'ok': True, 'payload': indoor_climate(timeout)}
        if command in CAMERA_SPECS:
            try:
                if command == 'camera.move':
                    payload = self.camera.move(params['direction'], timeout)
                elif command == 'camera.capture':
                    payload = self.camera.capture(timeout)
                else:
                    payload = self.camera.status()
                return {'ok': True, 'payload': payload}
            except CameraError as exc:
                return {'ok': False, 'error': str(exc)}
            except OSError:
                return {'ok': False, 'error': 'camera_io_error_no_automatic_retry'}
        return {'ok': True, 'payload': dict(self.health, recent=self.store.recent()) if command == 'device.health' else self.store.recent()}

    async def watch_ha(self):
        from websockets.asyncio.client import connect
        token = os.environ['SUPERVISOR_TOKEN']
        while not self.stop.is_set():
            try:
                async with connect('ws://supervisor/core/websocket', proxy=None,
                                   open_timeout=15, max_size=4*1024*1024) as ws:
                    if json.loads(await ws.recv()).get('type') != 'auth_required':
                        raise ValueError('HA authentication protocol')
                    await ws.send(json.dumps({'type': 'auth', 'access_token': token}))
                    if json.loads(await ws.recv()).get('type') != 'auth_ok':
                        raise ValueError('HA authentication rejected')
                    await ws.send(json.dumps({'id': 1, 'type': 'subscribe_events', 'event_type': 'state_changed'}))
                    reply = json.loads(await ws.recv())
                    if reply.get('id') != 1 or reply.get('success') is not True:
                        raise ValueError('HA event subscription rejected')
                    self.health['ha_connected'] = True
                    self.report()
                    LOG.info('ha_subscription_ready sources=%d', len(self.store.sources))
                    while not self.stop.is_set():
                        try:
                            raw = await asyncio.wait_for(ws.recv(), timeout=30)
                        except asyncio.TimeoutError:
                            self.report()
                            continue
                        message = json.loads(raw)
                        if message.get('type') == 'event':
                            eid = self.store.ingest(message.get('event'))
                            if eid:
                                LOG.info('ha_observation id=%s', eid[:12])
                                self.report()
            except asyncio.CancelledError:
                raise
            except Exception as exc:
                LOG.warning('ha_connection_unavailable error_type=%s', type(exc).__name__)
            finally:
                self.health['ha_connected'] = False
                self.report()
            await asyncio.sleep(5)

    async def send_default_chat(self, message, *, kind, identity):
        # Omit session_id to use the gateway's default gadget conversation.
        # SDK's old 'main chat' wording does not prove visibility in the app's
        # personal home chat; verify the Gadgets conversation entry instead.
        # The old settings session_id is intentionally ignored, preserving all
        # existing credentials and the event ledger while correcting delivery.
        result = await self.current.send_chat(message)
        receipt = {'id': identity, 'kind': kind, 'destination': 'personal_gadget_default_conversation',
                   'completed_at': datetime.now(timezone.utc).isoformat(),
                   'ok': bool(result.get('ok')), 'http_status': result.get('status'),
                   'response_preview': json.dumps(result.get('response'), ensure_ascii=False)[:4000]}
        target = self.directory/'last-delivery.json'
        temporary = target.with_suffix('.tmp')
        fd = os.open(temporary, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        with os.fdopen(fd, 'w') as stream:
            os.fchmod(stream.fileno(), 0o600)
            json.dump(receipt, stream, ensure_ascii=False)
        temporary.replace(target)
        return result

    async def deliver(self):
        while not self.stop.is_set():
            self.health['impo_registered'] = bool(self.current and self.current.registered_at is not None)
            if self.health['impo_registered']:
                # Root-only, one-shot connectivity check. Consume before send;
                # never replay it after an ambiguous response or restart.
                test_request = self.directory/'connectivity-test.request'
                if test_request.is_file():
                    test_request.unlink()
                    try:
                        result = await self.send_default_chat(
                            '[HA网关连通性测试，不是人员检测事件] '
                            '这是一条个人网关默认对话的测试消息。请简短回复“HA网关测试已收到”。'
                            '不要将它当作有人经过，不执行设备动作。',
                            kind='connectivity_test', identity='gadget-chat-connectivity-test')
                        LOG.info('gadget_chat_test accepted=%s', bool(result.get('ok')))
                    except asyncio.CancelledError:
                        raise
                    except Exception as exc:
                        LOG.warning('gadget_chat_test outcome_unknown error_type=%s', type(exc).__name__)
                row = self.store.claim() if self.events_forwarding_enabled else None
                if row:
                    try:
                        result = await self.send_default_chat(observation_message(row), kind='person_detected', identity=row['id'])
                        state = 'accepted' if result.get('ok') else 'rejected'
                    except asyncio.CancelledError:
                        self.store.finish(row['id'], 'unknown')
                        raise
                    except Exception:
                        state = 'unknown'
                    self.store.finish(row['id'], state)
                    LOG.info('impo_observation id=%s delivery=%s', row['id'][:12], state)
            self.report()
            await asyncio.sleep(1)

    async def run(self):
        os.environ['IMPOGADGET_STATE_DIR'] = str(self.directory)
        from .sdk import sdk_imports
        _, Description, _, Outcome, Service, default_host = sdk_imports()
        from .link import MonitoredLinkSession
        from .ha_route import GatewayRoute, device_api_transport
        self.route = GatewayRoute()
        bridge = self

        class ProductDescription(Description):
            def register_params(self):
                return dict(super().register_params(), product_id=bridge.settings['product_id'])

        description = ProductDescription(node_id=self.settings['node_id'], display_name='HA 家庭事件网关',
                                         version=VERSION, commands=SPECS)

        class PersonalService(Service):
            async def _session(self, vm, pairing):
                session = MonitoredLinkSession(noise_host=pairing.get('noise_host') or default_host,
                    vm_id=vm['vm_id'] or vm['vm_name'], vm_auth_token=vm['vm_auth_token'],
                    device=description, run_command=bridge.command, connect=bridge.route.connect)
                bridge.current = session
                started = time.monotonic()
                try:
                    outcome = await session.run(self._stop)
                except asyncio.CancelledError:
                    raise
                except Exception as exc:
                    LOG.warning('impo_connection_unavailable error_type=%s', type(exc).__name__)
                    outcome = Outcome.CLOSED
                finally:
                    bridge.current = None
                return outcome, time.monotonic()-(session.registered_at or started)

        service = PersonalService(identity=SimpleNamespace(node_id=self.settings['node_id']), executor=None)
        loop = asyncio.get_running_loop()
        for sig in (signal.SIGTERM, signal.SIGINT):
            loop.add_signal_handler(sig, self.stop.set)
        with device_api_transport(self.route), (self.directory/'run.lock').open('a') as identity_lock:
            fcntl.flock(identity_lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            workers = [self.deliver, service.run]
            if self.events_forwarding_enabled:
                workers.append(self.watch_ha)
            tasks = [asyncio.create_task(fn()) for fn in workers]
            shutdown = asyncio.create_task(self.stop.wait())
            try:
                done, _ = await asyncio.wait(tasks+[shutdown], return_when=asyncio.FIRST_COMPLETED)
                for task in done:
                    task.result()
            finally:
                service.stop()
                for task in tasks+[shutdown]:
                    task.cancel()
                await asyncio.gather(*tasks, shutdown, return_exceptions=True)


def main():
    os.umask(0o077)
    logging.basicConfig(level=logging.INFO, format='%(asctime)s %(levelname)s %(name)s %(message)s')
    directory = Path(os.environ.get('IMPO_HA_STATE_DIR', '/data'))
    while not all((directory/name).is_file() for name in ('settings.json','pairing.json')):
        LOG.info('waiting_for_private_configuration')
        time.sleep(5)
    asyncio.run(Bridge(directory).run())


if __name__ == '__main__':
    main()
