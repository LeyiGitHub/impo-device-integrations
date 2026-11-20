"""Frozen-package check. Never opens ADB or issues a device command."""
import json
import os
import sys
import tempfile
from unittest.mock import patch
from pathlib import Path
from tkinterdnd2 import TkinterDnD

from test_tool.mass_tool_support import bundled_resource_root, load_v2_bench_module
from test_tool.peripheral_suite import load_tool


def run(output: Path) -> int:
    result = {"ok": False, "hardware_accessed": False, "modules": []}
    try:
        bench = load_v2_bench_module()
        assert "PA13" in bench.HTML
        result["modules"].append("v2_test_bench")
        for name in ("tdoa_direction_dashboard", "nfc_board_pair_test",
                     "nfc_peer_dashboard", "nfc_speed_test", "quadruped_motion_studio"):
            module = load_tool(name)
            result["modules"].append(name)
            sys.modules.pop(module.__name__, None)
        root = bundled_resource_root()
        for relative in ("tools/quadruped_studio_assets/index.html",
                         "tools/quadruped_studio_assets/studio.js",
                         "tools/quadruped_studio_assets/imu-mounting.js",
                         "tools/adb/adb.exe", "tools/cskburn/cskburn.exe"):
            if not (root / relative).is_file():
                raise FileNotFoundError(relative)
        if not (root / "res/arcs-mini/boot.bin").is_file():
            raise FileNotFoundError("res/arcs-mini/boot.bin")
        window = TkinterDnD.Tk()
        window.withdraw()
        window.update_idletasks()
        result["tk"] = window.tk.call("info", "patchlevel")
        result["tkdnd"] = window.tk.call("package", "require", "tkdnd")
        window.destroy()
        # Build the real production UI with isolated synthetic operator data and no device discovery.
        from test_tool import mass_production_tool as ui
        from test_tool import mass_tool_support as support
        from test_tool.production_store import TOOL_VERSION
        from test_tool.mic_test_audio import test_tone_wav
        import winsound
        assert test_tone_wav().startswith(b"RIFF")
        assert callable(winsound.PlaySound)
        result["mic_test_tone_available"] = True
        # Exercise the actual frozen data path before isolating synthetic UI data.
        with tempfile.TemporaryDirectory(prefix="mass-profile-check-") as profile:
            with patch.dict(os.environ, {"LOCALAPPDATA": profile}):
                writable = support.data_dir()
                with tempfile.TemporaryFile(dir=writable) as probe:
                    probe.write(b"writable")
        result["data_directory_writable"] = True
        with tempfile.TemporaryDirectory(prefix="mass-package-check-") as temp:
            directory = Path(temp)
            with patch.object(support, "data_dir", return_value=directory), \
                 patch.object(ui, "data_dir", return_value=directory), \
                 patch.object(ui, "default_lingxin_workbook", return_value=None), \
                 patch.object(ui, "list_adb_devices", return_value=[]), \
                 patch.object(ui, "list_serial_ports", return_value=[]):
                app = ui.MassProductionApp()
                try:
                    app.withdraw()
                    app.update_idletasks()
                    assert app.notebook.index(app.production_panel) == 0
                    assert app.production_panel.mode.get() == "serial"
                    assert app.repair_panel.winfo_exists()
                    assert app.notebook.index(app.repair_panel) == 1
                    assert app.production_panel.flash_button.winfo_exists()
                    assert app.production_panel.provision_button.winfo_exists()
                    assert not hasattr(app.production_panel, "board_confirm")
                    assert app.production_panel.test_button.winfo_exists()
                    assert app.production_panel.show_credentials.get()
                    assert app.production_panel.cancel_button.winfo_exists()
                    assert app.production_panel.kv_read_button.winfo_exists()
                    assert app.production_panel.kv_delete_button.winfo_exists()
                    assert app.production_panel.current_kv_text.winfo_exists()
                    assert app.production_panel.current_value_entries["license"].winfo_exists()
                    app.production_panel._show_kv_error("PACKAGE-CHECK: KV readback mismatch")
                    assert "KV readback mismatch" in app.production_panel.kv_error.get()
                    assert app.production_panel.kv_error_box.winfo_manager()
                    assert "servo_manual" not in app.production_panel.test_items
                    # Verify frozen Excel parsing/UI, without any production credentials.
                    from openpyxl import Workbook
                    book = Workbook()
                    book.active.append(["SN", "LicenseKey", "AppCode", "Device Code", "AppId", "ChipID"])
                    book.active.append(["PACKAGE-CHECK", "dummy-license", "dummy-app", "dummy-code", "dummy-id", ""])
                    path = directory / "synthetic.xlsx"
                    book.save(path)
                    book.close()
                    app.lingxin_workbook_var.set(str(path))
                    app.production_panel.refresh_inventory()
                    assert "PACKAGE-CHECK" in app.production_panel.authorization_text.get()
                    assert app.production_panel.authorization_fields["sn"].get() == "PACKAGE-CHECK"
                    assert app.production_panel.credential_fields["license"].get() == "dummy-license"
                    from test_tool.kv_repair import search
                    app.repair_panel.directory.set(str(directory))
                    app.repair_panel.chip.set("0011223344556677")
                    app.repair_panel.fallback.set(str(path))
                    app.repair_panel._display_query(search(directory, "0011223344556677", fallback=path))
                    assert app.repair_panel._selected_record().entry.sn == "PACKAGE-CHECK"
                    assert str(app.repair_panel.new_button["state"]) == "normal"
                    assert str(app.repair_panel.write_button["state"]) == "disabled"
                    result["kv_repair_ui"] = True
                    app.selftest_duration_var.set("5")
                    app._save_selftest_template_named("package-check")
                    app.selftest_duration_var.set("30")
                    app._apply_selftest_template("package-check")
                    assert app.selftest_duration_var.get() == "5"
                    app.production_panel.store.export(directory / "empty-yield.xlsx")
                    result["production_tabs"] = len(app.notebook.tabs())
                    result["production_ui"] = True
                    result["tool_version"] = TOOL_VERSION
                    result["pcb_com_first"] = True
                    result["production_mode"] = "split_kv_test"
                    result["modules"].extend(["production_store", "production_flow", "production_ui", "kv_repair", "kv_repair_ui"])
                finally:
                    for callback in app.tk.call("after", "info"):
                        app.tk.call("after", "cancel", callback)
                    app.destroy()
        result["ok"] = True
    except Exception as exc:
        result["error"] = f"{type(exc).__name__}: {exc}"
    output.write_text(json.dumps(result, ensure_ascii=False, indent=2), encoding="utf-8")
    return 0 if result["ok"] else 1
