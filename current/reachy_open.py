"""Authenticated IMPO invocation IDs forwarded to the existing native owner."""
import asyncio
import json
import urllib.error
import urllib.request

from reachy_contract import COMMAND_SPECS, validate


class NativeClient:
    def execute(self, operation_id, command, params):
        try:
            validate(command, params)
            if not isinstance(operation_id, str) or not 1 <= len(operation_id) <= 128:
                raise ValueError('Invalid operation id')
        except (ValueError, TypeError):
            return {'ok': False, 'error': 'invalid_native_capability_parameters', 'not_dispatched': True}
        request = urllib.request.Request('http://127.0.0.1:8042/api/impo/capabilities',
            data=json.dumps({'operation_id': operation_id, 'command': command, 'params': params}).encode(),
            headers={'Content-Type': 'application/json', 'X-Reachy-Local': '1'})
        try:
            op = urllib.request.build_opener(urllib.request.ProxyHandler({}))
            with op.open(request, timeout=12) as response:
                raw = response.read(250001)
                if len(raw) > 250000:
                    raise ValueError('Oversize native response')
                result = json.loads(raw)
                if not isinstance(result, dict) or type(result.get('ok')) is not bool:
                    raise ValueError('Invalid native response')
                return result
        except (OSError, ValueError, urllib.error.URLError):
            return {'ok': False, 'error': 'native_capability_outcome_unknown', 'not_retried': True}


def build_native_session(base):
    class NativeSession(base):
        async def _invoke(self, message):
            if message.get('command') not in COMMAND_SPECS:
                return await super()._invoke(message)
            operation = message.get('id')
            if not isinstance(operation, str) or not 1 <= len(operation) <= 128:
                return
            trace = getattr(self, 'begin_dispatch', None)
            if trace:
                trace(message)
            try:
                result = await asyncio.to_thread(NativeClient().execute, operation,
                    message['command'], message.get('params', {}))
                await self.send({'method': 'link.result', 'id': operation, **result})
            finally:
                if trace:
                    self.end_dispatch(operation)
    return NativeSession
