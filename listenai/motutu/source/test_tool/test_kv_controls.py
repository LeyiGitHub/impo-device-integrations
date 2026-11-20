import subprocess
import unittest
from pathlib import Path
from unittest.mock import patch
from test_tool import mass_tool_support as s


class KvControlsTest(unittest.TestCase):
    def setUp(self):
        self.device = s.AdbDevice('0011223344556677', 'device', 7, '')

    def test_inspection_preserves_readable_values_when_another_key_is_missing(self):
        def command(args, *unused, **kwargs):
            key = args[-1]
            if key.endswith('.license'):
                return subprocess.CompletedProcess(args, 0, 'flash get failed\n', '')
            return subprocess.CompletedProcess(args, 0, f'flash get {key}:test-value success\n', '')
        with patch.object(s, 'read_chip_id_via_adb', return_value=self.device.serial), \
             patch.object(s, 'run_process', side_effect=command):
            result = s.inspect_factory_kv_via_adb(Path('adb'), self.device)
        self.assertEqual(result['sn'], 'test-value')
        self.assertIn('license', result['read_errors'])

    def test_delete_rejects_device_or_value_changes_after_confirmation(self):
        expected = {'chip_id': self.device.serial, 'sn': 'before'}
        with patch.object(s, 'inspect_factory_kv_via_adb', return_value={**expected, 'sn': 'after'}), \
             patch.object(s, 'clear_lingxin_config_via_adb') as clear:
            with self.assertRaisesRegex(RuntimeError, '停止删除'):
                s.clear_factory_kv_for_device(Path('adb'), self.device, expected, lambda _: None)
        clear.assert_not_called()

    def test_read_detects_changed_identity(self):
        with patch.object(s, 'read_chip_id_via_adb', side_effect=[self.device.serial, 'ffeeddccbbaa9988']), \
             patch.object(s, 'run_process', return_value=subprocess.CompletedProcess([], 0, '', '')):
            with self.assertRaisesRegex(RuntimeError, '设备发生变化'):
                s.inspect_factory_kv_via_adb(Path('adb'), self.device)

    def test_delete_returns_fresh_empty_values_after_verification(self):
        expected = {'chip_id': self.device.serial, 'sn': 'before', 'provisioned': '1'}
        empty = {'chip_id': self.device.serial, 'sn': '', 'provisioned': '0'}
        with patch.object(s, 'inspect_factory_kv_via_adb', side_effect=[expected, empty]), \
             patch.object(s, 'clear_lingxin_config_via_adb', return_value=empty) as clear:
            result = s.clear_factory_kv_for_device(Path('adb'), self.device, expected, lambda _: None)
        clear.assert_called_once()
        self.assertEqual(result, empty)

    def test_delete_does_not_claim_success_if_values_remain(self):
        expected = {'chip_id': self.device.serial, 'sn': 'before', 'provisioned': '1'}
        with patch.object(s, 'inspect_factory_kv_via_adb', return_value=expected), \
             patch.object(s, 'clear_lingxin_config_via_adb', return_value={'chip_id': self.device.serial, 'provisioned': '0'}):
            with self.assertRaisesRegex(RuntimeError, '仍读到 KV 字段'):
                s.clear_factory_kv_for_device(Path('adb'), self.device, expected, lambda _: None)

    def test_nonzero_command_includes_device_failure_reason(self):
        with patch.object(s.subprocess, 'run', return_value=subprocess.CompletedProcess([], 1, 'KV storage full', '')):
            with self.assertRaisesRegex(RuntimeError, 'KV storage full'):
                s.run_process(['adb', 'shell', 'kv', 'set'], lambda _: None)
