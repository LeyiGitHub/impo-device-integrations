"""Single-board, fail-closed production pipeline. No Tk calls in device workers."""
from __future__ import annotations

import hashlib
import json
import re
from pathlib import Path

from test_tool import mass_tool_support as s
from test_tool.production_store import BindingStore
from test_tool.mic_test_audio import collect_test_window

STATUS = {"通过": "PASS", "失败": "FAIL", "待确认": "PENDING"}
STEP_NAMES = {"flash": "COM 下载", "kv": "步骤 1 · 写入 KV", "test": "步骤 2 · 设备测试"}


def version_matches(actual, expected):
    """A release version accepts only a hexadecimal Git suffix; full builds match exactly."""
    return actual == expected or bool(re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", expected) and
                                    re.fullmatch(re.escape(expected) + r"-[0-9a-fA-F]{7,40}", actual))


def config_fingerprint(config):
    values = {key: config.get(key, "") for key in ("sn", "license", "app_code", "device_code", "app_id")}
    if config.get("provisioned") != "1" or not all(values.values()):
        raise RuntimeError("最终复核失败：设备 KV 不完整或已清除，请重新量产")
    return hashlib.sha256(json.dumps(values, sort_keys=True, ensure_ascii=False).encode("utf-8")).hexdigest()


def redact(text, entry):
    for secret in (entry.license_key, entry.app_code, entry.device_code, entry.app_id):
        if secret:
            text = str(text).replace(secret, "[授权值]")
    return text


def provision_bound(workbook, adb_path, device, log):
    """Shared by the guided workflow and advanced/manual KV import."""
    chip = s.read_chip_id_via_adb(adb_path, device)
    store = BindingStore(workbook)
    entry = store.reserve(chip)
    config = write_bound_config(adb_path, device, chip, entry, log)
    store.verified(entry, chip)
    try:
        store.complete(entry, chip)
    except PermissionError as exc:
        raise RuntimeError(f"设备 KV 已回读通过，Excel 未保存。请关闭 Excel 后重试，将保留原 SN={entry.sn}。") from exc
    return config


def write_bound_config(adb_path, device, chip, entry, log):
    if s.read_chip_id_via_adb(adb_path, device) != chip:
        raise RuntimeError("设备已切换，停止写入 KV")
    current = s.read_lingxin_config_via_adb(adb_path, device)
    if current.get("chip_id") != chip:
        raise RuntimeError("设备身份已切换，停止写入 KV")
    expected = {"sn": entry.sn, "license": entry.license_key, "app_code": entry.app_code,
                "device_code": entry.device_code, "app_id": entry.app_id}
    if current.get("provisioned") == "1" and current.get("sn") not in {"", entry.sn}:
        raise RuntimeError(f"尚未写入：设备已有不同 SN（设备：{current.get('sn')}；待写：{entry.sn}），禁止一键覆盖。请核对所选设备和授权表；仅在确认需要重新配参时，在高级配置删除旧配置后重试")
    if current.get("provisioned") != "1" or any(current.get(k) != v for k, v in expected.items()):
        s.persist_lingxin_config_via_adb(adb_path, device, entry, log)
    # Separate final read, not a write command's success message or cached result.
    config = s.read_lingxin_config_via_adb(adb_path, device)
    if config.get("chip_id") != chip or config.get("provisioned") != "1" or any(config.get(k) != v for k, v in expected.items()):
        raise RuntimeError("KV 独立回读不一致（字段：" + "、".join(k for k, v in {**expected, "chip_id": chip, "provisioned": "1"}.items() if config.get(k) != v) + "）；保留预留授权，禁止放行")
    log(f"KV 独立回读通过：ChipID={chip} / SN={entry.sn}")
    return config


class ProductionFlow:
    def __init__(self, store, hardware, emit):
        self.store, self.hardware, self.emit = store, hardware, emit

    def run(self, workbook, metadata):
        if getattr(self.hardware, "mode", "adb") == "serial":
            return self.download(metadata)
        return self.provision(workbook, metadata)

    def provision(self, workbook, metadata):
        """Write/read back one reserved row, then stop. Never starts PCB tests."""
        metadata = {**metadata, "selected": [], "operation": "adb_provision",
                    "flash_identity_verified": False, "operator_target_confirmed": False}
        self._validate_operator(metadata)
        chip = ""
        run = self.store.start(chip, metadata)
        entry = None
        config = None
        binding = None
        kv_status, excel_status = "NOT_RUN", "NOT_RUN"
        def event(status, detail=""):
            text = redact(str(detail), entry) if entry else str(detail)
            self.store.event(run, "kv", status, text)
            self.emit("kv", status, text)
        def result(status, error=""):
            report = {"kv_status": kv_status, "excel_status": excel_status,
                      "workbook": str(workbook), "row": entry.row if entry else None}
            if config and kv_status == "PASS":
                report.update(kv_fingerprint=config_fingerprint(config), firmware_version=version)
            self.store.finish(run, status, report, error=error)
            return {"id": run, "operation": "adb_provision", "status": status, "chip": chip,
                    "sn": entry.sn if entry else "", "binding": binding, "config": config,
                    **report, "error": error}
        try:
            event("RUNNING", "读取所选 ADB 的 ChipID 和应用版本")
            chip = self.hardware.identity()
            self.store.identify(run, chip)
            version = self.hardware.application_version()
            expected_version = str(metadata.get("expected_version", "")).strip()
            if expected_version and not version_matches(version, expected_version):
                raise RuntimeError(f"尚未写入 KV：应用版本不匹配：期望 {expected_version}，实际 {version}")
            bindings = BindingStore(workbook)
            entry = bindings.reserve(chip)
            self.store.bind(run, entry.sn)
            def show_entry():
                nonlocal binding
                binding = next(r for r in bindings.inventory() if r["sn"] == entry.sn)
                binding = {**binding, "preview": False, "workbook": str(workbook)}
                self.emit("kv", "BINDING", binding)
            show_entry()
            event("RUNNING", f"Excel 第 {entry.row} 行 · SN {entry.sn}：写入并独立回读，不启动测试")
            kv_status = "FAIL"
            config = self.hardware.provision(entry, lambda text: event("INFO", text))
            expected = dict(sn=entry.sn, license=entry.license_key, app_code=entry.app_code,
                            device_code=entry.device_code, app_id=entry.app_id)
            if config.get("chip_id") != chip or any(config.get(k) != v for k, v in expected.items()):
                raise RuntimeError("KV 返回的芯片或字段不匹配")
            config_fingerprint(config)
            kv_status = "PASS"
            self.emit("kv", "READBACK", config)
            bindings.verified(entry, chip)
            excel_status = "FAIL"
            event("INFO", "设备 KV 回读通过，正在回填并校验 Excel ChipID")
            try:
                bindings.complete(entry, chip)
            except PermissionError as exc:
                raise RuntimeError("设备 KV 已通过，Excel 保存失败。请关闭 Excel 后重试，原 SN 已保留。") from exc
            excel_status = "PASS"
            show_entry()
            event("PASS", f"KV 写入及回读成功；Excel 第 {entry.row} 行 ChipID 已回填；设备测试尚未执行")
            return result("PROVISIONED")
        except Exception as exc:
            detail = redact(str(exc), entry) if entry else str(exc)
            event("FAIL", detail)
            return result("FAIL", detail)

    @staticmethod
    def _validate_operator(metadata):
        for key in ("batch", "station", "operator"):
            if not str(metadata.get(key, "")).strip():
                raise ValueError("请填写批次、工位和操作员")

    def test_board(self, metadata):
        """Read the device's current KV and run tests without touching the workbook."""
        self._validate_operator(metadata)
        duration = s.validate_selftest_duration(metadata["duration_seconds"])
        selected = [item for item in metadata["selected"] if item != "servo_manual"]
        if not selected or any(item not in s.SELF_TEST_ITEM_LABELS for item in selected):
            raise ValueError("请至少选择一项有效测试项目")
        metadata = {**metadata, "selected": selected, "operation": "adb_test",
                    "flash_identity_verified": False, "operator_target_confirmed": False}
        run = self.store.start("", metadata)
        chip, sn, config = "", "", None
        def event(status, detail=""):
            self.store.event(run, "test", status, detail)
            self.emit("test", status, detail)
        def read_config():
            try:
                return self.hardware.read_config()
            except Exception as exc:
                # Malformed KV replies may contain credentials, even before a full config exists.
                raise RuntimeError(f"读取设备 KV 失败（{type(exc).__name__}），请检查 ADB 连接及设备配置后重试") from None
        try:
            event("RUNNING", "读取当前设备身份与 KV；本步骤不写入、不分配授权")
            chip = self.hardware.identity()
            self.store.identify(run, chip)
            version = self.hardware.application_version()
            expected = str(metadata.get("expected_version", "")).strip()
            if expected and not version_matches(version, expected):
                raise RuntimeError(f"应用版本不匹配：期望 {expected}，实际 {version}")
            config = read_config()
            if config.get("chip_id") != chip:
                raise RuntimeError("设备身份变化，停止测试")
            kv_fingerprint = config_fingerprint(config)
            sn = config["sn"]
            self.store.bind(run, sn)
            self.emit("test", "READBACK", config)
            guidance = "MIC 采集就绪后电脑自动播放测试音，请开启扬声器、把板子靠近扬声器" if set(selected) & {"mic1", "mic2"} else "不执行舵机动作"
            event("RUNNING", f"开始 {duration} 秒 PCB 检测；{guidance}")
            snapshot = self.hardware.test(selected, duration, lambda remain: self.emit("test", "PROGRESS", str(remain)))
            after = read_config()
            if self.hardware.identity() != chip or after.get("chip_id") != chip or config_fingerprint(after) != kv_fingerprint:
                raise RuntimeError("测试前后设备身份或 KV 发生变化，请重新测试")
            if self.hardware.application_version() != version:
                raise RuntimeError("测试前后固件版本变化，请重新测试")
            report = s.evaluate_summary_snapshot(snapshot, selected, duration)
            report.update(firmware_version=version, kv_fingerprint=kv_fingerprint)
            status = STATUS[report["overall"]]
            detail = "\n".join(report["lines"])
            error = "；".join(f"{name}：{value}" for name, value in report["checks"].items()
                             if not str(value).startswith("通过"))
            if snapshot.get("error"):
                error = "设备错误：" + str(snapshot["error"]) + ("；" + error if error else "")
            event(status, detail)
            self.store.finish(run, status, report, error=error)
            return {"id": run, "operation": "adb_test", "status": status, "chip": chip,
                    "sn": sn, "report": report, "error": error, "config": config}
        except Exception as exc:
            detail = str(exc)
            if config:
                for key in ("license", "app_id", "app_code", "device_code"):
                    if config.get(key): detail = detail.replace(config[key], "[授权值]")
            event("FAIL", detail)
            self.store.finish(run, "FAIL", error=detail)
            return {"id": run, "operation": "adb_test", "status": "FAIL", "chip": chip,
                    "sn": sn, "error": detail}

    def download(self, metadata):
        """COM programming is an unidentified operation, never a board qualification."""
        for key in ("batch", "station", "operator"):
            if not str(metadata.get(key, "")).strip():
                raise ValueError("请填写批次、工位和操作员")
        run = self.store.start("", {**metadata, "operation": "com_download", "selected": [],
                                     "flash_identity_verified": False})
        def event(status, detail):
            self.store.event(run, "flash", status, str(detail))
            self.emit("flash", status, str(detail))
        try:
            event("RUNNING", "COM 逐分区下载并校验；完成后请手动开机")
            self.hardware.flash(lambda text: event("INFO", text))
            detail = "下载校验完成。请手动开机，刷新并选择本块板的正常 ADB，再依次写入 KV、设备测试。当前尚未配参或测试，不能放行。"
            event("PASS", detail)
            self.store.finish(run, "FLASHED")
            return {"id": run, "status": "FLASHED", "chip": "", "sn": "", "detail": detail}
        except KeyboardInterrupt as exc:
            detail = "COM 下载已中断" + (f"：{exc}" if str(exc) else "")
            event("INTERRUPTED", detail)
            self.store.finish(run, "INTERRUPTED", error=detail)
            return {"id": run, "status": "INTERRUPTED", "chip": "", "sn": "", "error": detail}
        except Exception as exc:
            event("FAIL", str(exc))
            self.store.finish(run, "FAIL", error=str(exc))
            return {"id": run, "status": "FAIL", "chip": "", "sn": "", "error": str(exc)}

    def confirm_manual(self, run, results):
        row = next(r for r in self.store.runs() if r["id"] == run)
        if self.hardware is None or self.hardware.identity() != row["chip"]:
            raise RuntimeError("当前设备与待确认记录不一致，禁止保存人工结果")
        if row["status"] != "PENDING":
            raise ValueError("仅允许确认尚未放行的人工项目；失败请重新测试")
        report = row["report"]
        try:
            current = self.hardware.final_state()
            if not report.get("kv_fingerprint") or current.get("kv_fingerprint") != report["kv_fingerprint"]:
                raise RuntimeError("最终复核失败：KV 与本次已验证参数不同，请重新量产")
            if not report.get("firmware_version") or current.get("version") != report["firmware_version"]:
                raise RuntimeError("最终复核失败：固件版本已变化，请重新量产")
        except Exception as exc:
            self.store.event(run, "test", "PENDING", f"人工放行前复核未通过：{exc}")
            raise
        for item, value in results.items():
            label = s.SELF_TEST_ITEM_LABELS.get(item)
            if item != "rgb_manual" or item not in report["selected"]:
                raise ValueError("不允许覆盖自动检测结果")
            if value not in {"通过", "失败"}:
                raise ValueError("请明确选择人工项目通过或失败")
            report["checks"][label] = f"{value}（人工确认）"
        report["overall"] = s.summarize_checks(report["checks"])
        status = STATUS[report["overall"]]
        report["lines"] = [f"{key}：{value}" for key, value in report["checks"].items()]
        self.store.event(run, "test", status, "人工确认：" + str(results))
        error = "；".join(f"{key}：{value}" for key, value in report["checks"].items() if not str(value).startswith("通过"))
        self.store.finish(run, status, report, error=error)
        return status, report


class ProductionHardware:
    def __init__(self, adb_path, cskburn_path, device, lpk, mode="adb", port="", baud=3000000,
                 progress=None, cancel_event=None):
        self.adb_path, self.cskburn_path = adb_path, cskburn_path
        self.device, self.lpk, self.mode, self.port, self.baud = device, lpk, mode, port, baud
        self.chip = None
        self.selected_names = None
        self.progress = progress
        self.cancel_event = cancel_event

    def identity(self):
        if self.mode != "adb" or not self.device or self.device.is_boot or self.device.state != "device":
            raise RuntimeError("写入 KV 或测试必须选择已手动开机的正常 ADB 设备")
        chip = s.read_chip_id_via_adb(self.adb_path, self.device)
        if self.chip and chip != self.chip:
            raise RuntimeError("设备已切换，请重新选择本机后开始")
        self.chip = chip
        return self.chip

    def application_version(self):
        return s.read_application_version(self.adb_path, self.device, self.chip)

    def flash(self, log):
        if self.mode == "adb":
            s.flash_lpk_via_adb(self.lpk, self.adb_path, self.device, log, selected_names=self.selected_names,
                                progress=self.progress, cancel_event=self.cancel_event)
        else:
            s.flash_lpk_via_serial(self.lpk, self.cskburn_path, self.port, self.baud, log,
                                   selected_names=self.selected_names, progress=self.progress, cancel_event=self.cancel_event)
            log("COM 下载校验完成；请手动开机，再选择正常 ADB 执行写入 KV 或设备测试")
            return None
        self.device, version = s.wait_for_application(self.adb_path, self.chip, log)
        return version

    def provision(self, entry, log):
        return write_bound_config(self.adb_path, self.device, self.chip, entry, log)

    def read_config(self):
        return s.read_lingxin_config_via_adb(self.adb_path, self.device)

    def final_state(self):
        version = self.application_version()
        config = s.read_lingxin_config_via_adb(self.adb_path, self.device)
        if config.get("chip_id") != self.chip:
            raise RuntimeError("最终复核失败：设备身份变化")
        return {"kv_fingerprint": config_fingerprint(config), "version": version}

    def test(self, selected, duration, progress):
        if s.read_chip_id_via_adb(self.adb_path, self.device) != self.chip:
            raise RuntimeError("测试前设备身份不匹配")
        monitor = s.AdbMonitor(self.adb_path)
        try:
            monitor.start(self.device.transport_id)
            snapshot = collect_test_window(monitor, selected, duration, progress)
        finally:
            monitor.stop()
        if s.read_chip_id_via_adb(self.adb_path, self.device) != self.chip:
            raise RuntimeError("测试后设备身份不匹配")
        return snapshot
