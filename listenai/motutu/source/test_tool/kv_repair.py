"""Read-only authorization discovery and exact-row KV repair transactions."""
from __future__ import annotations

import hashlib
import re
import sqlite3
from dataclasses import dataclass, field
from pathlib import Path

from openpyxl import load_workbook
from test_tool import mass_tool_support as s
from test_tool.production_store import BindingStore, fingerprint

FIELDS = {"sn": "SN", "license": "LicenseKey", "app_code": "AppCode", "device_code": "Device Code", "app_id": "AppId"}


@dataclass(frozen=True)
class Record:
    path: Path
    sheet: str
    entry: s.LingxinConfigEntry
    digest: str
    chip: str = ""
    state: str = "AVAILABLE"

    @property
    def location(self):
        return f"{self.path} · {self.sheet} · Excel 第 {self.entry.row} 行"


@dataclass
class SearchResult:
    directory: Path
    chip: str
    recursive: bool
    fallback: Path | None
    matches: list[Record] = field(default_factory=list)
    candidates: list[Record] = field(default_factory=list)
    error: str = ""
    warning: str = ""
    files: int = 0
    catalog: list[Record] = field(default_factory=list, repr=False)


def _chip(value):
    value = str(value).strip()
    if not re.fullmatch(r"[0-9a-fA-F]{16}", value):
        raise ValueError("ChipID 必须是完整的 16 位十六进制字符")
    return value.upper()


def read_workbook(path):
    """Never use LingxinWorkbookStore.load_rows: that API edits missing headers."""
    path = Path(path).resolve()
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    sidecar = path.with_suffix(path.suffix + ".bindings.sqlite3")
    bindings = {}
    if sidecar.exists():
        db = sqlite3.connect(sidecar.as_uri() + "?mode=ro", uri=True)
        db.row_factory = sqlite3.Row
        try:
            bindings = {r["sn"]: dict(r) for r in db.execute("SELECT * FROM bindings")}
        finally:
            db.close()
    records = []
    wb = load_workbook(path, read_only=True, data_only=False)
    try:
        for ws in wb:
            rows = ws.iter_rows(values_only=True)
            header = next(rows, ())
            names = [str(v).strip() if v is not None else "" for v in header]
            if not set(FIELDS.values()).intersection(names):
                continue
            if any(names.count(k) != 1 for k in FIELDS.values()) or names.count("ChipID") > 1:
                raise ValueError(f"{ws.title} 授权表列名缺失或重复")
            indexes = {v: i for i, v in enumerate(names) if v}
            for number, row in enumerate(rows, 2):
                def get(key):
                    index = indexes.get(key)
                    return str(row[index]).strip() if index is not None and index < len(row) and row[index] is not None else ""
                values = [get(k) for k in FIELDS.values()]
                excel_chip = get("ChipID")
                if not any(values) and not excel_chip:
                    continue
                if not all(values) or any(v.startswith("=") for v in values):
                    raise ValueError(f"{ws.title} 第 {number} 行授权不完整或使用了公式")
                chip = _chip(excel_chip) if excel_chip else ""
                entry = s.LingxinConfigEntry(number, *values, chip)
                binding = bindings.get(entry.sn)
                if binding:
                    bound_chip = _chip(binding["chip"])
                    if (chip and chip != bound_chip) or fingerprint(entry) != binding["fingerprint"]:
                        raise ValueError(f"{ws.title} 第 {number} 行与绑定库冲突")
                    chip = bound_chip
                records.append(Record(path, ws.title, entry, digest, chip,
                                      binding["state"] if binding else ("EXCEL_BOUND" if chip else "AVAILABLE")))
    finally:
        wb.close()
    if set(bindings) - {r.entry.sn for r in records}:
        raise ValueError("绑定库含已从工作簿移除的授权，请先恢复原始表")
    if hashlib.sha256(path.read_bytes()).hexdigest() != digest:
        raise ValueError("查询期间文件发生变化，请重试")
    return records


def _conflict(record, catalog):
    """Identical archival copies are allowed; a credential cannot serve two chips."""
    for other in catalog:
        same_sn = other.entry.sn == record.entry.sn
        same_license = other.entry.license_key == record.entry.license_key
        if not (same_sn or same_license):
            continue
        if fingerprint(other.entry) != fingerprint(record.entry) or (other.chip and other.chip != record.chip):
            return f"授权冲突：{record.location} 与 {other.location} 的 SN / License 绑定不一致"
    return ""


def search(directory, chip, recursive=False, fallback=None):
    if not str(directory).strip():
        raise ValueError("请先选择 Excel 目录")
    directory = Path(directory).expanduser().resolve()
    chip = _chip(chip)
    fallback = Path(fallback).expanduser().resolve() if fallback else None
    result = SearchResult(directory, chip, recursive, fallback)
    if not directory.is_dir():
        result.error = "请选择存在的 Excel 目录"
        return result
    try:
        paths = sorted(p for p in (directory.rglob("*") if recursive else directory.iterdir())
                       if p.is_file() and p.suffix.lower() in {".xlsx", ".xls", ".xlsm"}
                       and not p.name.startswith(("~$", ".production-")))
        if any(p.suffix.lower() != ".xlsx" for p in paths):
            raise ValueError("目录含 .xls / .xlsm，请另存为 .xlsx 后查询，避免漏查授权")
        if fallback and fallback.suffix.lower() != ".xlsx":
            raise ValueError("新授权表必须是 .xlsx")
        catalog = []
        for path in paths:
            try:
                catalog.extend(read_workbook(path))
            except Exception as exc:
                raise ValueError(f"无法完整读取 {path.name}（{type(exc).__name__}），请修复文件或绑定库后重试") from None
        result.files = len(paths)
        extra = []
        if fallback and fallback not in paths:
            extra = read_workbook(fallback)
        all_records = catalog + extra
        result.catalog = all_records
        result.matches = [r for r in all_records if r.chip == chip]
        if result.matches:
            if len({fingerprint(r.entry) for r in result.matches}) != 1:
                result.warning = "ChipID 有多套历史授权，请明确选择当前有效文件；不自动采用第一条"
                if all(_conflict(r, all_records) for r in result.matches):
                    result.error = "所有候选授权均有 SN / License 冲突，请先核对授权归属"
            else:
                result.error = next((_conflict(r, all_records) for r in result.matches if _conflict(r, all_records)), "")
        elif fallback:
            pool = [r for r in all_records if r.path == fallback and not r.chip and r.state == "AVAILABLE"]
            # Compare as if assigned to this chip, so any existing assignment is excluded.
            result.candidates = [r for r in pool if not _conflict(Record(r.path, r.sheet, r.entry, r.digest, chip), all_records)]
    except Exception as exc:
        result.error = str(exc) if isinstance(exc, ValueError) else f"目录读取失败（{type(exc).__name__}），不能判定未找到"
        result.candidates = []
    return result


def _refresh_selection(query, selected):
    if query.error:
        raise RuntimeError(query.error)
    fresh = search(query.directory, query.chip, query.recursive, query.fallback)
    if fresh.error:
        raise RuntimeError(fresh.error)
    reviewed = {fingerprint(r.entry) for r in query.matches} or {fingerprint(selected.entry)}
    if any(fingerprint(r.entry) not in reviewed for r in fresh.matches):
        raise RuntimeError("出现未核对的原授权记录，查询结果发生变化，请重新查询；禁止继续分配新授权")
    pool = fresh.matches if fresh.matches else fresh.candidates
    current = next((r for r in pool if (r.path, r.sheet, r.entry.row) == (selected.path, selected.sheet, selected.entry.row)), None)
    if current is None or current.digest != selected.digest or fingerprint(current.entry) != fingerprint(selected.entry):
        raise RuntimeError("查询结果或源表发生变化，请重新查询并选择；未写入设备")
    conflict = selection_error(fresh, current)
    if conflict:
        raise RuntimeError(conflict)
    return current


def selection_error(query, selected):
    return query.error or _conflict(Record(selected.path, selected.sheet, selected.entry, selected.digest, query.chip), query.catalog)


def expected(entry):
    return dict(sn=entry.sn, license=entry.license_key, app_code=entry.app_code,
                device_code=entry.device_code, app_id=entry.app_id, provisioned="1")


def _identity(hardware, chip):
    if hardware.identity() != chip:
        raise RuntimeError("当前连接设备 ChipID 与查询目标不一致，停止操作")


def _verify(hardware, chip, entry):
    _identity(hardware, chip)
    raw = hardware.inspect()
    runtime = hardware.runtime()
    wanted = expected(entry)
    bad = [k for k, v in wanted.items() if raw.get(k) != v or runtime.get(k) != v]
    if raw.get("read_errors") or raw.get("chip_id") != chip or runtime.get("chip_id") != chip or bad:
        raise RuntimeError("KV 回读不一致或不完整（字段：" + "、".join(bad or ["ChipID/读取错误"]) + "），不能确认成功")
    _identity(hardware, chip)
    return raw


def verify_selected(query, selected, hardware, trace=None):
    selected = _refresh_selection(query, selected)
    report = dict(workbook=str(selected.path), sheet=selected.sheet, row=selected.entry.row,
                  verification_method="operator_confirmed_power_cycle")
    run = trace.start(query.chip, {"operation": "kv_repair_verify", **report}) if trace else None
    if trace: trace.bind(run, selected.entry.sn)
    try:
        raw = _verify(hardware, query.chip, selected.entry)
    except Exception:
        if trace: trace.finish(run, "FAIL", {**report, "power_cycle_status": "FAIL"}, "断电后KV复核失败，请检查连接、芯片身份及原始KV")
        raise
    if trace: trace.finish(run, "PASS", {**report, "power_cycle_status": "OPERATOR_CONFIRMED_PASS"})
    return raw


def write_selected(query, selected, hardware, trace, log=lambda text: None):
    """Re-scan and bind the exact reviewed row, then verify Flash and runtime."""
    selected = _refresh_selection(query, selected)
    chip, entry = query.chip, selected.entry
    run = trace.start(chip, {"operation": "kv_repair", "workbook": str(selected.path), "sheet": selected.sheet, "row": entry.row})
    trace.bind(run, entry.sn)
    kv_ok = False
    try:
        _identity(hardware, chip)
        current = hardware.inspect()
        if current.get("chip_id") != chip:
            raise RuntimeError("读取期间设备 ChipID 变化，停止写入")
        for key in current.get("read_errors", {}):
            # Firmware reports absent OR unreadable keys this way. Runtime must be checked too.
            detail = current["read_errors"][key]
            if not re.search(r"flash get user\.lingxin\." + re.escape(key) + r" failed(?:\s|$)", detail):
                raise RuntimeError(f"无法可靠读取设备字段 {key}，请重试；读取失败不等于未配置")
        bad = [k for k, v in expected(entry).items() if k != "provisioned" and current.get(k) and current[k] != v]
        if bad:
            raise RuntimeError("设备已有不同授权字段（" + "、".join(bad) + "），禁止覆盖，请核对原表")
        runtime = hardware.runtime()
        if runtime.get("chip_id") != chip or any(k not in runtime for k in expected(entry)):
            raise RuntimeError("运行时配置回复不完整，不能判定设备未配置，请重新读取")
        different = [k for k, v in expected(entry).items() if k != "provisioned" and runtime.get(k) and runtime[k] != v]
        if different:
            raise RuntimeError("运行时已有不同授权字段（" + "、".join(different) + "），禁止覆盖")
        if not query.matches:
            if runtime.get("provisioned") != "0" or any(runtime.get(k) or current.get(k) for k in FIELDS):
                raise RuntimeError("新授权仅用于运行时确认未配置且无现有授权字段的设备；已有或部分配置请先找回原记录")
        # Reads can take seconds: check source and target again immediately before claiming/writing.
        selected = _refresh_selection(query, selected)
        _identity(hardware, chip)
        bindings = BindingStore(selected.path, selected.sheet)
        bindings.reserve_exact(entry, chip, expected_digest=selected.digest)
        selected = _refresh_selection(query, selected)
        trace.event(run, "kv_repair", "RUNNING", f"{selected.location} · SN={entry.sn}")
        log(f"写入原授权：{selected.location} · SN={entry.sn}")
        # Do not skip a requested repair just because the current runtime looks configured.
        # Discard low-level output: it can contain credentials and full write commands.
        hardware.write(entry, lambda _: None)
        raw = _verify(hardware, chip, entry)
        kv_ok = True
        bindings.verified(entry, chip)
        try:
            bindings.complete(entry, chip)
        except Exception as exc:
            raise RuntimeError(f"设备 KV 已校验，Excel 同步失败（{type(exc).__name__}）；保留原 SN，请关闭 Excel 后重新查询重试") from None
        report = dict(workbook=str(selected.path), sheet=selected.sheet, row=entry.row,
                      kv_status="PASS", excel_status="PASS", power_cycle_status="NOT_VERIFIED")
        trace.finish(run, "PROVISIONED", report)
        return dict(id=run, status="PROVISIONED", chip=chip, sn=entry.sn, config=raw, **report)
    except Exception as exc:
        # Never propagate firmware output / secrets into dialogs or trace records.
        detail = str(exc) if isinstance(exc, RuntimeError) else f"操作失败（{type(exc).__name__}），请重新查询后重试"
        for value in (entry.license_key, entry.app_code, entry.device_code, entry.app_id):
            if value: detail = detail.replace(value, "[授权值]")
        trace.finish(run, "FAIL", {"workbook": str(selected.path), "sheet": selected.sheet, "row": entry.row,
                                  "kv_status": "PASS" if kv_ok else "FAIL", "excel_status": "FAIL" if kv_ok else "NOT_RUN"}, detail)
        raise RuntimeError(detail) from None


class RepairHardware:
    def __init__(self, adb_path, device):
        if device.is_boot or device.state != "device":
            raise ValueError("请选择正常开机的 ADB 设备，Recovery 不能补录 KV")
        self.adb_path, self.device = adb_path, device

    def identity(self):
        try:
            return s.read_chip_id_via_adb(self.adb_path, self.device)
        except Exception as exc:
            raise RuntimeError(f"无法读取真实 ChipID（{type(exc).__name__}），请检查 ADB 连接") from None

    def inspect(self):
        try:
            return s.inspect_factory_kv_via_adb(self.adb_path, self.device)
        except Exception as exc:
            raise RuntimeError(f"无法读取持久化 KV（{type(exc).__name__}），请检查 ADB 连接") from None

    def write(self, entry, log):
        try:
            s.persist_lingxin_config_via_adb(self.adb_path, self.device, entry, log)
        except Exception as exc:
            raise RuntimeError(f"设备写入失败（{type(exc).__name__}），原授权已保留，请重新读取后重试") from None

    def runtime(self):
        try:
            response = s.subprocess.run(
                [str(self.adb_path), *s._adb_selector(self.device), "shell", "lingxin", "config"],
                capture_output=True, text=True, errors="replace", timeout=15,
                env=s.adb_environment(), **s.hidden_subprocess_kwargs(),
            )
            if response.returncode != 0:
                raise RuntimeError("ADB config command failed")
            values = s.parse_lingxin_config_output(response.stdout + "\n" + response.stderr)
            if values.get("provisioned") not in {"0", "1"}:
                raise RuntimeError("Incomplete runtime response")
            # Keep runtime values independent; the general reader overlays raw Flash values.
            values["chip_id"] = self.identity()
            return values
        except Exception as exc:
            raise RuntimeError(f"无法读取运行时 KV（{type(exc).__name__}），请检查 ADB 连接") from None
