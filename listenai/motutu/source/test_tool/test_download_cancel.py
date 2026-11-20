import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest.mock import patch
from test_tool import mass_tool_support as s


class DownloadCancelTest(unittest.TestCase):
    def test_release_version_accepts_git_hash_but_not_other_releases(self):
        from test_tool.production_flow import version_matches
        self.assertTrue(version_matches('2.6.6-a30506a1', '2.6.6'))
        self.assertFalse(version_matches('2.6.60-a30506a1', '2.6.6'))
        self.assertFalse(version_matches('2.6.6-beta', '2.6.6'))
        self.assertFalse(version_matches('2.6.6-a30506a1', '2.6.6-deadbeef'))
    def test_cancel_stops_silent_child_and_releases_worker(self):
        event = threading.Event()
        timer = threading.Timer(.3, event.set)
        timer.start()
        start = time.monotonic()
        try:
            with self.assertRaises(KeyboardInterrupt):
                s.run_process([sys.executable, '-c', 'import time; time.sleep(30)'],
                              lambda _: None, stream=True, cancel_event=event)
        finally:
            timer.cancel()
        self.assertLess(time.monotonic() - start, 5)

    def test_frozen_data_uses_writable_user_profile(self):
        with tempfile.TemporaryDirectory() as temp, \
             patch.object(sys, 'frozen', True, create=True), \
             patch.object(s, 'app_runtime_dir', return_value=Path(temp) / 'program'), \
             patch.dict(s.os.environ, {'LOCALAPPDATA': temp}):
            self.assertEqual(s.data_dir(), Path(temp) / 'LifelikeCoreMassTool' / 'data')

    def test_upgrade_copies_legacy_database_without_removing_original(self):
        import sqlite3
        from contextlib import closing
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            legacy = root / 'program' / 'data'
            legacy.mkdir(parents=True)
            with closing(sqlite3.connect(legacy / 'production.sqlite3')) as db:
                db.execute('create table evidence(value text)')
                db.execute("insert into evidence values ('synthetic')")
                db.commit()
            with patch.object(sys, 'frozen', True, create=True), \
                 patch.object(s, 'app_runtime_dir', return_value=legacy.parent), \
                 patch.dict(s.os.environ, {'LOCALAPPDATA': str(root / 'profile')}):
                migrated = s.data_dir()
                with closing(sqlite3.connect(migrated / 'production.sqlite3')) as db:
                    self.assertEqual(db.execute('select value from evidence').fetchone()[0], 'synthetic')
                self.assertTrue((legacy / 'production.sqlite3').exists())
