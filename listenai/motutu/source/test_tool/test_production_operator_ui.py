"""Operator workflow: real widgets; only device discovery is replaced."""
import tempfile
import time
import unittest
from contextlib import ExitStack
from pathlib import Path
from unittest.mock import patch

from test_tool import mass_production_tool as ui
from test_tool import mass_tool_support as support
from test_tool import production_ui
from test_tool.test_production import make_book


class OperatorUiTest(unittest.TestCase):
    def setUp(self):
        self.stack = ExitStack()
        self.addCleanup(self.stack.close)
        directory = Path(self.stack.enter_context(tempfile.TemporaryDirectory()))
        self.directory = directory
        workbook = directory / 'auth.xlsx'
        make_book(workbook)
        for module, name, value in ((support, 'data_dir', directory), (ui, 'data_dir', directory),
                                    (ui, 'default_lingxin_workbook', workbook),
                                    (ui, 'list_adb_devices', []), (ui, 'list_serial_ports', [])):
            self.stack.enter_context(patch.object(module, name, return_value=value))
        self.app = ui.MassProductionApp()
        self.app.geometry('1180x760+0+0')
        self.panel = self.app.production_panel
        self.app.update()
        self.addCleanup(self.close_app)

    def close_app(self):
        for callback in self.app.tk.call('after', 'info'):
            self.app.tk.call('after', 'cancel', callback)
        self.app.destroy()

    def wait_for_kv(self):
        deadline = time.monotonic() + 3
        while self.panel.busy and time.monotonic() < deadline:
            self.app.update()
            time.sleep(.02)
        self.assertFalse(self.panel.busy)

    def test_home_keeps_kv_actions_values_and_failure_visible_without_scrolling(self):
        p = self.panel
        p._show_kv_error('KV 回读不一致：user.lingxin.sn。请检查当前板子和授权。')
        self.app.update()
        for widget in (p.kv_read_button, p.kv_delete_button, p.kv_error_box,
                       p.authorization_entries['sn'], p.current_value_entries['license']):
            self.assertTrue(widget.winfo_viewable())
            self.assertGreaterEqual(widget.winfo_rooty(), p.content_canvas.winfo_rooty())
            self.assertLess(widget.winfo_rooty() + widget.winfo_height(),
                            p.content_canvas.winfo_rooty() + p.content_canvas.winfo_height())

    def select_kv_device(self):
        device = support.AdbDevice('0011223344556677', 'device', 7, '')
        self.app.adb_device_map = {'test-device': device}
        self.app.download_adb_var.set('test-device')
        return device

    def test_new_board_readback_clears_previous_write_success_and_authorization(self):
        p = self.panel
        config = {'chip_id': '0011223344556677', 'sn': 'SN-A', 'provisioned': '1'}
        p.messages.put(('done', {'status': 'PROVISIONED', 'operation': 'adb_provision',
            'chip': config['chip_id'], 'sn': 'SN-A', 'row': 2, 'config': config,
            'kv_status': 'PASS', 'excel_status': 'PASS',
            'binding': {'row': 2, 'sn': 'SN-A', 'chip': config['chip_id'], 'state': 'COMPLETE'}}))
        p._pump()
        p.messages.put(('event', ('test', 'READBACK', {'chip_id': '8899AABBCCDDEEFF', 'sn': 'SN-B'})))
        p._pump()
        self.assertNotIn('成功', p.kv_result.get())
        self.assertEqual(p.authorization_fields['sn'].get(), '—')
        self.assertNotIn('SN-A', p.authorization_text.get())
        self.assertEqual(p.current_value_fields['sn'].get(), 'SN-B')

    def test_read_same_board_keeps_successful_write_and_excel_row(self):
        p = self.panel
        self.select_kv_device()
        config = {'chip_id': '0011223344556677', 'sn': 'SN-A', 'provisioned': '1'}
        p.written_config = dict(config)
        p.kv_result.set('写入成功')
        p._show_authorization({'row': 2, 'sn': 'SN-A', 'chip': config['chip_id'], 'state': 'COMPLETE'})
        with patch.object(support, 'inspect_factory_kv_via_adb', return_value=config), patch.object(self.app, '_shutdown_peripherals'):
            p.read_current_kv()
            self.wait_for_kv()
        self.assertEqual(p.kv_result.get(), '写入成功')
        self.assertEqual(p.authorization_fields['row'].get(), '2')

    def test_kv_failure_reason_is_visible_and_copyable(self):
        p = self.panel
        p.messages.put(('event', ('kv', 'FAIL', 'KV 回读失败：user.lingxin.sn 不一致')))
        p._pump()
        self.assertIn('user.lingxin.sn', p.kv_error.get())
        self.assertTrue(p.kv_error_box.winfo_manager())

    def test_separate_buttons_and_test_failure_preserves_kv_result(self):
        p = self.panel
        self.assertFalse(hasattr(p, 'board_confirm'))
        self.assertIn('写入 KV', p.provision_button.cget('text'))
        self.assertIn('设备测试', p.test_button.cget('text'))
        p.messages.put(('done', {'operation': 'adb_provision', 'status': 'PROVISIONED',
            'chip': '0011223344556677', 'sn': 'SN-A', 'row': 2,
            'kv_status': 'PASS', 'excel_status': 'PASS'}))
        p._pump()
        written = p.kv_result.get()
        self.assertIn('成功', written)
        p.messages.put(('done', {'operation': 'adb_test', 'status': 'FAIL',
            'chip': '0011223344556677', 'sn': 'SN-A',
            'report': {'checks': {'MIC1': '失败（峰值 0）', '网络': '警告'},
                       'lines': ['MIC1：失败（峰值 0）', '网络：警告']}}))
        p._pump()
        self.app.update_idletasks()
        self.assertEqual(p.kv_result.get(), written)
        self.assertIn('MIC1', p.test_detail.get())
        self.assertIn('峰值 0', p.test_detail.get())
        self.assertFalse(p.flash_panel.winfo_ismapped())

    def test_selected_adb_enables_write_without_confirmation_checkbox(self):
        self.select_kv_device()
        self.panel._sync_actions()
        self.assertEqual(str(self.panel.provision_button.cget('state')), 'normal')

    def test_read_current_kv_does_not_replace_pending_excel_values(self):
        p = self.panel
        self.select_kv_device()
        pending = p.authorization_fields['sn'].get()
        with patch.object(support, 'inspect_factory_kv_via_adb', return_value={'chip_id': '0011223344556677', 'sn': 'DEVICE-SN', 'provisioned': '1'}):
            p.read_current_kv()
            self.wait_for_kv()
        self.assertIn('DEVICE-SN', p.current_kv.get())
        self.assertEqual(p.authorization_fields['sn'].get(), pending)
        self.app.download_adb_var.set('another-device')
        self.assertIn('尚未读取', p.current_kv.get())

    def test_delete_cancel_does_not_touch_device(self):
        p = self.panel
        self.select_kv_device()
        with patch.object(support, 'inspect_factory_kv_via_adb', return_value={'chip_id': '0011223344556677', 'sn': 'DEVICE-SN'}), \
             patch.object(support, 'clear_factory_kv_for_device') as clear, \
             patch.object(production_ui.messagebox, 'askyesno', return_value=False) as confirm:
            p.delete_current_kv()
            self.wait_for_kv()
        clear.assert_not_called()
        self.assertIn('DEVICE-SN', confirm.call_args.args[1])

    def test_delete_refreshes_current_values_and_preserves_binding(self):
        p = self.panel
        device = self.select_kv_device()
        pending = p.authorization_fields['sn'].get()
        snapshot = {'chip_id': '0011223344556677', 'sn': 'DEVICE-SN', 'provisioned': '1'}
        with patch.object(support, 'inspect_factory_kv_via_adb', return_value=snapshot), \
             patch.object(support, 'clear_factory_kv_for_device', return_value={'chip_id': snapshot['chip_id'], 'provisioned': '0'}) as clear, \
             patch.object(production_ui.messagebox, 'askyesno', return_value=True):
            p.delete_current_kv()
            self.wait_for_kv()
        self.assertEqual(clear.call_args.args[1], device)
        self.assertIn('删除完成', p.current_kv.get())
        self.assertEqual(p.authorization_fields['sn'].get(), pending)

    def test_actions_visible_without_a_mandatory_next_board_step(self):
        p = self.panel
        self.assertEqual(p.notebook.tab(str(p), 'text'), '量产操作')
        self.assertFalse(hasattr(p, 'next_button'))
        buttons = [p.prepare_button, p.flash_button, p.connect_button, p.provision_button]
        for a, b in zip(buttons, buttons[1:]):
            self.assertLess(a.winfo_rooty(), b.winfo_rooty())
            self.assertEqual(a.winfo_rootx(), b.winfo_rootx())
        for button in buttons:
            self.assertTrue(button.winfo_viewable())
            self.assertLess(button.winfo_rooty()+button.winfo_height(), self.app.winfo_rooty()+self.app.winfo_height())
        self.assertFalse(p.settings_panel.winfo_ismapped())
        self.assertFalse(p.manual_panel.winfo_ismapped())
        p.authorization_fields['sn'].set('b846dc6b-cd9a-414e-b76c-dbcb08dbc2e4')
        self.app.update_idletasks()
        entry = p.authorization_entries['sn']
        self.assertGreater(entry.winfo_rootx(), p.flash_button.winfo_rootx()+p.flash_button.winfo_width())
        self.assertEqual(entry.xview(), (0.0, 1.0))
        p.prepare_button.invoke()
        self.app.update_idletasks()
        self.assertTrue(p.settings_panel.winfo_ismapped())
        p.prepare_button.invoke()
        self.assertFalse(p.settings_panel.winfo_ismapped())

    def test_new_download_initializes_next_board_but_pending_result_requires_confirmation(self):
        p = self.panel
        p.batch.set('batch-keep')
        p.firmware.set('firmware-keep.lpk')
        p.last_result = {'status': 'PASS', 'chip': 'old-chip', 'sn': 'old-sn'}
        p.authorization_fields['chip'].set('old-chip')
        p.current_detail.set('old-device-detail')
        p._append('old-device-log')
        self.assertTrue(p._initialize_operation('serial'))
        self.assertIsNone(p.last_result)
        self.assertNotEqual(p.authorization_fields['chip'].get(), 'old-chip')
        self.assertEqual(p.batch.get(), 'batch-keep')
        self.assertEqual(p.firmware.get(), 'firmware-keep.lpk')
        self.assertNotIn('old-device', p.current_detail.get())
        self.assertNotIn('old-device', p.log.get('1.0', 'end'))
        p.last_result = {'status': 'PENDING', 'chip': 'pending-chip'}
        p.authorization_fields['chip'].set('pending-chip')
        with patch('test_tool.production_ui.messagebox.askyesno', return_value=False):
            self.assertFalse(p._initialize_operation('serial'))
        self.assertEqual(p.last_result['status'], 'PENDING')
        self.assertEqual(p.authorization_fields['chip'].get(), 'pending-chip')
        with patch('test_tool.production_ui.messagebox.askyesno', return_value=True):
            self.assertTrue(p._initialize_operation('serial'))
        self.assertIsNone(p.last_result)

        p.last_result = {'status': 'INTERRUPTED', 'chip': 'interrupted-chip'}
        p.busy = True
        self.assertFalse(p._initialize_operation('serial'))
        self.assertEqual(p.last_result['status'], 'INTERRUPTED')

    def test_serial_refresh_is_independent_of_adb_and_busy_state_preserves_selection(self):
        p = self.panel
        first = support.SerialPortInfo('COM7', 'fixture')
        with patch.object(ui, 'list_adb_devices', side_effect=AssertionError('ADB must not be queried')), \
             patch.object(ui, 'list_serial_ports', return_value=[first]):
            self.app.refresh_serial_ports()
        self.assertEqual(self.app.serial_port_map, {'COM7 | fixture': 'COM7'})
        self.assertEqual(self.app.download_serial_var.get(), 'COM7 | fixture')
        self.assertIn('COM7 | fixture', p.port.cget('values'))

        p.busy = self.app.peripheral_busy = True
        p._sync_actions()
        with patch.object(ui, 'list_serial_ports', return_value=[support.SerialPortInfo('COM8', 'new')]):
            self.app.refresh_serial_ports()
        self.assertEqual(self.app.download_serial_var.get(), 'COM7 | fixture')
        self.assertEqual(str(p.port.cget('state')), 'disabled')

    def test_authorization_summary_distinguishes_candidate_from_current_binding(self):
        p = self.panel
        p.refresh_inventory()
        self.assertIn('总条数 2', p.inventory_summary.get())
        self.assertIn('可用 2', p.inventory_summary.get())
        self.assertIn('当前候选第 1/2 条', p.inventory_summary.get())
        self.assertIn('Excel 第 2 行', p.inventory_summary.get())
        self.assertIn('授权候选', p.authorization_text.get())
        self.assertIn('尚未绑定', p.authorization_text.get())

        bound = {'row': 3, 'sn': 'SN-B', 'chip': '0011223344556677', 'state': 'RESERVED'}
        p._show_authorization(bound)
        self.assertIn('当前设备已绑定', p.authorization_text.get())
        self.assertNotIn('授权候选', p.authorization_text.get())
        self.assertIn('Excel 第 3 行', p.authorization_text.get())
        p.busy = True
        p.refresh_inventory()
        self.assertEqual(p.authorization_fields['sn'].get(), 'SN-B')

    def test_flash_progress_shows_verified_count_current_partition_and_unknown_spinner(self):
        p = self.panel
        p.messages.put(('flash_progress', {
            'name': 'app', 'file': 'app.bin', 'addr': '0x600000', 'index': 2, 'total': 3,
            'completed': 1, 'stage': '校验', 'percent': None, 'detail': '',
        }))
        p._pump()
        self.assertIn('已完成 1 / 3 BIN', p.flash_progress_text.get())
        self.assertIn('app.bin', p.flash_progress_text.get())
        self.assertIn('0x600000', p.flash_progress_text.get())
        self.assertIn('校验', p.flash_progress_text.get())
        self.assertEqual(str(p.flash_progress_bar.cget('mode')), 'determinate')
        self.assertAlmostEqual(float(p.flash_progress_bar.cget('value')), 100 / 3)

        p.messages.put(('flash_progress', {
            'name': 'app', 'file': 'app.bin', 'addr': '0x600000', 'index': 2, 'total': 3,
            'completed': 1, 'stage': '校验', 'percent': 63, 'detail': '',
        }))
        p._pump()
        self.assertEqual(str(p.flash_progress_bar.cget('mode')), 'determinate')
        self.assertAlmostEqual(float(p.flash_progress_bar.cget('value')), 100 / 3)

    def test_completed_download_prominently_explains_power_on_and_next_stage(self):
        p = self.panel
        p.messages.put(('done', {'status': 'FLASHED', 'detail': '下载已校验'}))
        p._pump()
        self.assertIn('长按电源键', p.result_text.get())
        self.assertIn('写入 KV', p.hint.get())

    def test_authorization_values_are_visible_without_expanding(self):
        self.app.update_idletasks()
        self.assertTrue(self.panel.credential_details.winfo_ismapped())

    def test_worker_interruption_before_flow_creation_releases_busy_state(self):
        p = self.panel
        firmware = self.directory / 'firmware.lpk'
        firmware.write_bytes(b'worker-boundary-fixture')
        p.firmware.set(str(firmware))
        p.operator.set('tester')
        self.app.serial_port_map = {'COM9 | fixture': 'COM9'}
        self.app.download_serial_var.set('COM9 | fixture')

        with patch.object(production_ui.shutil, 'copyfile', side_effect=KeyboardInterrupt('cancelled')):
            p.start('serial')
            deadline = time.monotonic() + 1.0
            while p.busy and time.monotonic() < deadline:
                self.app.update()
                time.sleep(.02)

        self.assertFalse(p.busy)
        self.assertFalse(self.app.peripheral_busy)
        self.assertEqual(p.last_result['status'], 'INTERRUPTED')
        self.assertIn('中断', p.current_stage.get())

    def test_manual_confirmation_only_shown_when_pending_and_busy_locks_rail(self):
        p = self.panel
        p.messages.put(('done', {'status': 'PENDING', 'chip': 'chip', 'sn': 'sn'}))
        p._pump()
        self.app.update_idletasks()
        self.assertTrue(p.manual_panel.winfo_ismapped())
        p.busy = True
        p._sync_actions()
        for button in p.rail_buttons:
            self.assertEqual(str(button.cget('state')), 'disabled')
        p.messages.put(('done', {'status': 'PASS', 'chip': 'chip', 'sn': 'sn'}))
        p._pump()
        self.app.update_idletasks()
        self.assertFalse(p.manual_panel.winfo_ismapped())
        self.assertEqual(str(p.provision_button.cget('state')), 'disabled')
        self.assertEqual(str(p.flash_button.cget('state')), 'normal')
