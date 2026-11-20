"""Independent provisioning and testing; real workbook/ledger, simulated board I/O."""
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from test_tool.production_flow import ProductionFlow
from test_tool.production_store import BindingStore, ProductionStore
from test_tool.test_production import make_book


class Board:
    mode = 'adb'
    chip = '0011223344556677'

    def __init__(self):
        self.config = {}
        self.writes = self.tests = 0

    def identity(self): return self.chip
    def application_version(self): return '2.6.9-test'
    def read_config(self): return dict(self.config)

    def provision(self, entry, log):
        self.writes += 1
        self.config = dict(chip_id=self.chip, provisioned='1', sn=entry.sn,
                           license=entry.license_key, app_code=entry.app_code,
                           device_code=entry.device_code, app_id=entry.app_id)
        return dict(self.config)

    def test(self, selected, duration, progress):
        self.tests += 1
        return {'running': True, 'error': ''}


class SplitFlowTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.book = self.root / 'auth.xlsx'
        make_book(self.book)
        self.store = ProductionStore(self.root / 'production.sqlite3')
        self.board = Board()
        self.events = []
        self.flow = ProductionFlow(self.store, self.board, lambda *e: self.events.append(e))
        self.meta = dict(batch='B', station='S', operator='O', selected=[], duration_seconds=5)

    def test_write_finishes_without_tests_and_reports_actual_row_and_readback(self):
        result = self.flow.run(self.book, self.meta)
        self.assertEqual(result['status'], 'PROVISIONED')
        self.assertEqual((self.board.writes, self.board.tests), (1, 0))
        self.assertEqual(result['binding']['row'], 2)
        self.assertEqual(result['kv_status'], 'PASS')
        self.assertEqual(result['excel_status'], 'PASS')
        self.assertEqual(result['config'], self.board.config)
        self.assertEqual(self.store.yield_summary()['devices'], 0)
        self.assertNotIn('license-a', str(self.store.runs()))

    def test_failed_test_does_not_rewrite_or_erase_successful_kv(self):
        written = self.flow.run(self.book, self.meta)
        result = self.flow.test_board({**self.meta, 'selected': ['mic1']})
        self.assertEqual(result['status'], 'FAIL')
        self.assertIn('MIC1', result['error'])
        self.assertIn('峰值 0', result['error'])
        self.assertEqual(result['operation'], 'adb_test')
        self.assertEqual((self.board.writes, self.board.tests), (1, 1))
        self.assertEqual(self.store.runs()[0]['status'], 'PROVISIONED')
        self.assertEqual(BindingStore(self.book).lookup(self.board.chip)['state'], 'COMPLETE')
        self.assertEqual(result['sn'], written['sn'])

    def test_excel_failure_reports_device_success_separately(self):
        with patch.object(BindingStore, 'complete', side_effect=PermissionError('locked')):
            result = self.flow.run(self.book, self.meta)
        self.assertEqual(result['status'], 'FAIL')
        self.assertEqual(result['kv_status'], 'PASS')
        self.assertEqual(result['excel_status'], 'FAIL')
        self.assertEqual(result['config'], self.board.config)
        self.assertEqual(self.board.tests, 0)

    def test_tests_require_valid_current_kv_and_do_not_allocate_authorization(self):
        result = self.flow.test_board({**self.meta, 'selected': ['communication']})
        self.assertEqual(result['status'], 'FAIL')
        self.assertEqual((self.board.writes, self.board.tests), (0, 0))
        self.assertEqual(BindingStore(self.book).records(), [])

    def test_test_only_does_not_need_workbook_and_counts_yield_once(self):
        self.flow.run(self.book, self.meta)
        self.book.unlink()
        result = self.flow.test_board({**self.meta, 'selected': ['communication']})
        self.assertEqual(result['status'], 'PASS')
        summary = self.store.yield_summary()
        self.assertEqual((summary['devices'], summary['first_pass'], summary['final_pass']), (1, 1, 1))

    def test_kv_changed_during_test_is_not_a_pass(self):
        self.flow.run(self.book, self.meta)
        def changed(*args):
            self.board.config['sn'] = 'different'
            return {'running': True, 'error': ''}
        self.board.test = changed
        result = self.flow.test_board({**self.meta, 'selected': ['communication']})
        self.assertEqual(result['status'], 'FAIL')
        self.assertIn('KV', result['error'])

    def test_device_error_is_visible_even_when_selected_sensor_passes(self):
        self.flow.run(self.book, self.meta)
        self.board.test = lambda *args: {'running': False, 'error': 'ADB disconnected', 'mpu': {'status': 0}}
        result = self.flow.test_board({**self.meta, 'selected': ['imu']})
        self.assertEqual(result['status'], 'FAIL')
        self.assertIn('ADB disconnected', result['error'])

    def test_initial_read_failure_does_not_persist_raw_credentials(self):
        self.board.read_config = lambda: (_ for _ in ()).throw(RuntimeError('flash get license:SECRET'))
        result = self.flow.test_board({**self.meta, 'selected': ['communication']})
        self.assertEqual(result['status'], 'FAIL')
        self.assertNotIn('SECRET', str(self.store.runs()))
        self.assertIn('KV', result['error'])
