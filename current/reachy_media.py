"""Bounded asynchronous downloads and explicit, silent audio preparation."""
import asyncio
import hashlib
import io
import json
from pathlib import Path
import time
from urllib.parse import urljoin, urlsplit
import uuid

MAX_BYTES = 32 * 1024 * 1024
DOWNLOAD_SECONDS = 90
CONNECT_SECONDS = 8
READ_SECONDS = 15
CACHE_SECONDS = 1800


class DownloadFailure(ValueError):
    def __init__(self, code, details):
        super().__init__(code)
        self.code, self.details = code, dict(details)


def checked_url(value):
    p = urlsplit(value)
    if (p.scheme not in ('http', 'https') or not p.hostname or p.username or
            p.password or p.fragment or any(c.isspace() for c in value)):
        raise ValueError('invalid_audio_url')
    p.port
    return value


async def download(url, progress=lambda value: None):
    import aiohttp
    started = time.monotonic()
    info = {'stage': 'connecting', 'received_bytes': 0,
            'total_budget_seconds': DOWNLOAD_SECONDS,
            'connect_budget_seconds': CONNECT_SECONDS, 'read_idle_budget_seconds': READ_SECONDS}

    def report(**fields):
        info.update(fields, elapsed_ms=round((time.monotonic() - started) * 1000))
        progress(dict(info))

    try:
        current = checked_url(url)
        # One total deadline across redirects; no automatic retry or playback.
        async with asyncio.timeout(DOWNLOAD_SECONDS), aiohttp.ClientSession(
                timeout=aiohttp.ClientTimeout(total=None, connect=CONNECT_SECONDS,
                                              sock_read=READ_SECONDS), trust_env=False) as client:
            for redirects in range(5):
                report(stage='connecting', redirects=redirects)
                async with client.get(current, allow_redirects=False) as response:
                    if response.status in (301, 302, 303, 307, 308):
                        current = checked_url(urljoin(current, response.headers.get('Location', '')))
                        continue
                    if response.status != 200:
                        report(http_status=response.status)
                        raise DownloadFailure('audio_download_http_error', info)
                    if response.content_length is not None and response.content_length > MAX_BYTES:
                        raise DownloadFailure('audio_download_size_limit', info)
                    data = bytearray()
                    report(stage='reading')
                    async for part in response.content.iter_chunked(65536):
                        if len(data) + len(part) > MAX_BYTES:
                            raise DownloadFailure('audio_download_size_limit', info)
                        data.extend(part)
                        report(received_bytes=len(data))
                    if not data:
                        raise DownloadFailure('audio_download_empty', info)
                    report(stage='downloaded')
                    return bytes(data)
            raise DownloadFailure('audio_download_redirect_limit', info)
    except DownloadFailure:
        raise
    except TimeoutError:
        report()
        code = ('audio_download_total_timeout' if info['elapsed_ms'] >= DOWNLOAD_SECONDS * 1000
                else 'audio_download_connect_or_headers_timeout' if info['stage'] == 'connecting'
                else 'audio_download_read_timeout')
        raise DownloadFailure(code, info) from None
    except aiohttp.ClientError as error:
        report(error_type=type(error).__name__)
        raise DownloadFailure('audio_download_network_error', info) from None


def validate_audio(data):
    import soundfile as sf
    value = sf.info(io.BytesIO(data))
    if (value.channels not in (1, 2) or not 8000 <= value.samplerate <= 96000 or
            not 0 < value.duration <= 1800):
        raise ValueError('unsupported_audio_format_or_duration')
    return {'duration_seconds': value.duration, 'sample_rate': value.samplerate,
            'channels': value.channels}


class Preparations:
    def __init__(self, state_dir, db):
        self.db = db
        self.root = Path(state_dir) / 'impo-audio-cache'
        self.root.mkdir(mode=0o700, parents=True, exist_ok=True)
        self.task = None
        self.current = None
        db.execute('CREATE TABLE IF NOT EXISTS audio_preparations (id TEXT PRIMARY KEY, result TEXT)')
        for key, raw in db.execute('SELECT id,result FROM audio_preparations').fetchall():
            job = json.loads(raw)
            if job['state'] == 'preparing':
                job.update(state='unknown', reason='native_process_restarted_no_retry')
                self.save(job)
        self.prune()

    def save(self, job):
        job['updated_unix_ms'] = round(time.time() * 1000)
        self.db.execute('INSERT OR REPLACE INTO audio_preparations VALUES (?,?)',
                        (job['preparation_id'], json.dumps(job)))
        self.db.commit()

    def status(self, key):
        row = self.db.execute('SELECT result FROM audio_preparations WHERE id=?', (key,)).fetchone()
        if not row:
            raise ValueError('preparation_not_found')
        job = json.loads(row[0])
        if job['state'] == 'ready' and time.time() * 1000 >= job['expires_unix_ms']:
            job.update(state='expired'); self.save(job)
            (self.root / key).unlink(missing_ok=True)
        return job

    def prune(self):
        rows = self.db.execute('SELECT id FROM audio_preparations ORDER BY rowid DESC').fetchall()
        ready = 0
        for index, (key,) in enumerate(rows):
            job = self.status(key)
            if job['state'] == 'ready':
                ready += 1
                if ready > 2:
                    job.update(state='expired', reason='cache_evicted'); self.save(job)
                    (self.root / key).unlink(missing_ok=True)
            if index >= 64 and job['state'] != 'preparing':
                (self.root / key).unlink(missing_ok=True)
                self.db.execute('DELETE FROM audio_preparations WHERE id=?', (key,))
        self.db.commit()
        retained = {key for key, raw in self.db.execute('SELECT id,result FROM audio_preparations')
                    if json.loads(raw)['state'] == 'ready'}
        for path in self.root.iterdir():
            if (len(path.name) == 32 and all(c in '0123456789abcdef' for c in path.name)
                    and path.name not in retained and (path.is_file() or path.is_symlink())):
                path.unlink()

    async def start(self, url):
        if self.task and not self.task.done():
            raise ValueError('audio_preparation_busy_query_original_id')
        self.prune()
        # Evict before fetching: ready blobs plus the pending blob stay <=64MiB.
        ready = [key for key, in self.db.execute('SELECT id FROM audio_preparations ORDER BY rowid DESC').fetchall()
                 if self.status(key)['state'] == 'ready']
        for key in ready[1:]:
            job = self.status(key); job.update(state='expired', reason='cache_evicted'); self.save(job)
            (self.root / key).unlink(missing_ok=True)
        key = uuid.uuid4().hex
        job = {'preparation_id': key, 'state': 'preparing', 'url_sha256': hashlib.sha256(url.encode()).hexdigest(),
               'created_unix_ms': round(time.time() * 1000), 'silent': True, 'playback_started': False}
        self.save(job); self.current = key
        self.task = asyncio.create_task(self._run(job, url))
        return dict(job)

    async def _run(self, job, url):
        path = self.root / job['preparation_id']
        last = 0.
        def progress(value):
            nonlocal last
            job['download'] = value
            if time.monotonic() - last >= .5:
                self.save(job); last = time.monotonic()
        try:
            data = await download(url, progress)
            details = await asyncio.to_thread(validate_audio, data)
            path.touch(mode=0o600, exist_ok=False)
            writer = asyncio.create_task(asyncio.to_thread(path.write_bytes, data))
            try:
                await asyncio.shield(writer)
            except asyncio.CancelledError:
                # Finish the bounded local write before unlinking. Cancelling
                # to_thread alone does not stop its underlying filesystem work.
                await writer
                raise
            job.update(state='ready', bytes=len(data), sha256=hashlib.sha256(data).hexdigest(),
                       expires_unix_ms=round((time.time() + CACHE_SECONDS) * 1000), **details)
        except asyncio.CancelledError:
            path.unlink(missing_ok=True); job.update(state='cancelled', reason='explicit_cancel_or_shutdown')
            raise
        except DownloadFailure as error:
            job.update(state='failed', reason=error.code, download=error.details)
        except Exception as error:
            path.unlink(missing_ok=True); job.update(state='failed', reason='audio_preparation_failed',
                                                    error_type=type(error).__name__)
        finally:
            self.save(job)

    async def data(self, key, url):
        job = self.status(key)
        if job['state'] != 'ready':
            raise ValueError('audio_preparation_not_ready_no_fallback_download')
        if job['url_sha256'] != hashlib.sha256(url.encode()).hexdigest():
            raise ValueError('audio_preparation_url_mismatch')
        path = self.root / job['preparation_id']
        if not path.is_file() or path.is_symlink() or path.stat().st_size != job['bytes'] or job['bytes'] > MAX_BYTES:
            raise ValueError('prepared_audio_cache_unavailable')
        data = await asyncio.to_thread(path.read_bytes)
        if hashlib.sha256(data).hexdigest() != job['sha256']:
            raise ValueError('prepared_audio_cache_changed')
        return data

    async def cancel(self, key):
        self.status(key)
        if self.current == key and self.task and not self.task.done():
            self.task.cancel(); await asyncio.gather(self.task, return_exceptions=True)
            job = self.status(key)
            if job['state'] == 'preparing':
                job.update(state='cancelled', reason='explicit_cancel_or_shutdown'); self.save(job)
        return self.status(key)

    async def close(self):
        if self.task and not self.task.done():
            await self.cancel(self.current)
