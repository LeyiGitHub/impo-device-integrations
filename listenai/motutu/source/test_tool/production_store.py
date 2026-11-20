"""Durable production evidence and authorization allocation (no credentials in trace DB)."""
from __future__ import annotations

import hashlib
import json
import os
import sqlite3
import tempfile
import uuid
from contextlib import contextmanager
from datetime import datetime
from pathlib import Path

from openpyxl import Workbook, load_workbook
from openpyxl.styles import Alignment, Font, PatternFill

from test_tool.mass_tool_support import LingxinConfigEntry, LingxinWorkbookStore, normalize_chip_id

TOOL_VERSION = "1.2.7"


class OperatorLease:
    """Prevent two instances sharing an operator directory from controlling the board."""
    def __init__(self, path):
        self.path = Path(path)
        self.handle = None

    def __enter__(self):
        self.path.parent.mkdir(parents=True, exist_ok=True)
        self.handle = self.path.open("a+b")
        try:
            if self.path.stat().st_size == 0:
                self.handle.write(b"0")
                self.handle.flush()
            self.handle.seek(0)
            if os.name == "nt":
                import msvcrt
                msvcrt.locking(self.handle.fileno(), msvcrt.LK_NBLCK, 1)
            else:
                import fcntl
                fcntl.flock(self.handle.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError as exc:
            self.handle.close()
            raise RuntimeError("量产工具已在运行，请切回已有窗口；禁止同时操作同一设备") from exc
        return self

    def __exit__(self, *args):
        self.handle.close()  # OS releases lock even after process termination.


def now():
    return datetime.now().astimezone().isoformat(timespec="seconds")


def encode(value):
    return json.dumps(value, ensure_ascii=False, sort_keys=True)


class Database:
    def __init__(self, path):
        self.path = Path(path).resolve()
        self.path.parent.mkdir(parents=True, exist_ok=True)

    @contextmanager
    def connect(self):
        db = sqlite3.connect(self.path, timeout=10)
        db.row_factory = sqlite3.Row
        try:
            db.execute("PRAGMA synchronous=FULL")
            db.execute("BEGIN IMMEDIATE")
            yield db
            db.commit()
        except BaseException:
            db.rollback()
            raise
        finally:
            db.close()


def fingerprint(entry):
    fields = (entry.sn, entry.license_key, entry.app_code, entry.device_code, entry.app_id)
    return hashlib.sha256(encode(fields).encode("utf-8")).hexdigest()


class BindingStore(Database):
    """One sidecar per authorization workbook; copying only Excel forks the inventory."""
    def __init__(self, workbook, sheet=None):
        self.workbook = Path(workbook).resolve()
        self.sheet = sheet
        if not self.workbook.is_file():
            raise FileNotFoundError(f"授权 Excel 不存在：{self.workbook}")
        super().__init__(self.workbook.with_suffix(self.workbook.suffix + ".bindings.sqlite3"))
        with self.connect() as db:
            db.execute("""CREATE TABLE IF NOT EXISTS bindings (
                chip TEXT PRIMARY KEY, sn TEXT NOT NULL UNIQUE, fingerprint TEXT NOT NULL,
                state TEXT NOT NULL, updated TEXT NOT NULL)""")

    def _worksheet(self, wb):
        return wb[self.sheet] if self.sheet is not None else wb.active

    def _entries(self, wb):
        ws = self._worksheet(wb)
        indexes = LingxinWorkbookStore()._header_indexes(ws)
        entries = []
        for row in range(2, ws.max_row + 1):
            def get(key):
                return str(ws.cell(row, indexes[key]).value or "").strip() if key in indexes else ""
            values = [get(key) for key in ("SN", "LicenseKey", "AppCode", "Device Code", "AppId")]
            if not any(values):
                continue
            if not all(values):
                raise ValueError(f"授权 Excel 第 {row} 行参数不完整")
            chip = get("ChipID")
            entries.append(LingxinConfigEntry(row, *values, normalize_chip_id(chip) if chip else ""))
        if len({e.sn for e in entries}) != len(entries):
            raise ValueError("授权 Excel 存在重复 SN，请先修正")
        chips = [e.chip_id for e in entries if e.chip_id]
        if len(set(chips)) != len(chips):
            raise ValueError("授权 Excel 同一个 ChipID 对应多个 SN")
        return entries

    def reserve(self, chip):
        chip = normalize_chip_id(chip)
        with self.connect() as db:
            wb = load_workbook(self.workbook)
            try:
                entries = self._entries(wb)
            finally:
                wb.close()
            # Import pre-existing completed Excel assignments, checking conflicting ledgers.
            for entry in entries:
                if not entry.chip_id:
                    continue
                old = db.execute("SELECT * FROM bindings WHERE chip=? OR sn=?", (entry.chip_id, entry.sn)).fetchone()
                if old and (old["chip"] != entry.chip_id or old["sn"] != entry.sn):
                    raise ValueError("Excel 与授权绑定库冲突，禁止覆盖；请核对原始表")
                if not old:
                    db.execute("INSERT INTO bindings VALUES (?,?,?,?,?)",
                               (entry.chip_id, entry.sn, fingerprint(entry), "COMPLETE", now()))
            old = db.execute("SELECT * FROM bindings WHERE chip=?", (chip,)).fetchone()
            if old:
                entry = next((e for e in entries if e.sn == old["sn"]), None)
                if entry is None or fingerprint(entry) != old["fingerprint"]:
                    raise ValueError("已预留授权内容发生变更或被删除，请恢复原始授权表后重试")
                return entry
            reserved = {r[0] for r in db.execute("SELECT sn FROM bindings")}
            entry = next((e for e in entries if not e.chip_id and e.sn not in reserved), None)
            if entry is None:
                raise ValueError("授权已用完（含失败待恢复的预留记录），请更换授权表")
            db.execute("INSERT INTO bindings VALUES (?,?,?,?,?)", (chip, entry.sn, fingerprint(entry), "RESERVED", now()))
            return entry

    def lookup(self, chip):
        with self.connect() as db:
            row = db.execute("SELECT * FROM bindings WHERE chip=?", (normalize_chip_id(chip),)).fetchone()
            return dict(row) if row else None

    def reserve_exact(self, entry, chip, expected_digest=None):
        """Claim only the reviewed row; repair must never fall through to a new SN."""
        chip = normalize_chip_id(chip)
        with self.connect() as db:
            if expected_digest and hashlib.sha256(self.workbook.read_bytes()).hexdigest() != expected_digest:
                raise ValueError("授权表发生变化，请重新查询")
            wb = load_workbook(self.workbook)
            try:
                current = next((e for e in self._entries(wb) if e.row == entry.row), None)
            finally:
                wb.close()
            if current is None or fingerprint(current) != fingerprint(entry):
                raise ValueError("授权表所选行发生变化，请重新查询")
            if expected_digest and hashlib.sha256(self.workbook.read_bytes()).hexdigest() != expected_digest:
                raise ValueError("预留期间授权表发生变化，请重新查询")
            if current.chip_id and current.chip_id != chip:
                raise ValueError("所选行已绑定其他芯片，禁止覆盖")
            old = db.execute("SELECT * FROM bindings WHERE chip=? OR sn=?", (chip, entry.sn)).fetchall()
            if any(r["chip"] != chip or r["sn"] != entry.sn or r["fingerprint"] != fingerprint(entry) for r in old):
                raise ValueError("所选行与绑定库冲突，禁止换号")
            if not old:
                db.execute("INSERT INTO bindings VALUES (?,?,?,?,?)", (chip, entry.sn, fingerprint(entry), "RESERVED", now()))
            return current

    def inventory(self):
        """Local UI only: never copy credentials into trace events/reports."""
        with self.connect() as db:
            wb = load_workbook(self.workbook)
            try:
                entries = self._entries(wb)
            finally:
                wb.close()
            records = {r["sn"]: dict(r) for r in db.execute("SELECT * FROM bindings")}
            return [dict(row=e.row, sn=e.sn, license=e.license_key, app_code=e.app_code,
                         device_code=e.device_code, app_id=e.app_id,
                         chip=e.chip_id or records.get(e.sn, {}).get("chip", ""),
                         state=records.get(e.sn, {}).get("state", "COMPLETE" if e.chip_id else "AVAILABLE"))
                    for e in entries]

    def records(self):
        with self.connect() as db:
            return [dict(row) for row in db.execute("SELECT * FROM bindings ORDER BY updated,chip")]

    def verified(self, entry, chip):
        with self.connect() as db:
            cursor = db.execute("UPDATE bindings SET state='VERIFIED', updated=? WHERE chip=? AND sn=? AND fingerprint=?",
                                (now(), normalize_chip_id(chip), entry.sn, fingerprint(entry)))
            if cursor.rowcount != 1:
                raise ValueError("授权绑定不匹配，无法标记回读通过")

    def complete(self, entry, chip):
        chip = normalize_chip_id(chip)
        with self.connect() as db:
            binding = db.execute("SELECT * FROM bindings WHERE chip=?", (chip,)).fetchone()
            if not binding or binding["sn"] != entry.sn or binding["state"] not in {"VERIFIED", "COMPLETE"}:
                raise ValueError("必须先完成设备 KV 回读校验")
            wb = load_workbook(self.workbook)
            temp = None
            try:
                current = next((e for e in self._entries(wb) if e.sn == entry.sn), None)
                if current is None or fingerprint(current) != binding["fingerprint"]:
                    raise ValueError("授权表已变更，设备已写入，禁止换行分配")
                if current.chip_id and current.chip_id != chip:
                    raise ValueError("授权表该行已绑定其他芯片")
                ws = self._worksheet(wb)
                indexes = LingxinWorkbookStore()._header_indexes(ws)
                column = indexes.get("ChipID", ws.max_column + 1)
                ws.cell(1, column, "ChipID")
                ws.cell(current.row, column, chip)
                fd, name = tempfile.mkstemp(suffix=".xlsx", prefix=".production-", dir=self.workbook.parent)
                os.close(fd)
                temp = Path(name)
                wb.save(temp)
                wb.close()
                os.replace(temp, self.workbook)
                check = load_workbook(self.workbook, read_only=True)
                try:
                    if self._worksheet(check).cell(current.row, column).value != chip:
                        raise RuntimeError("Excel 保存回读失败；设备已写入，保留原 SN 重试")
                finally:
                    check.close()
                db.execute("UPDATE bindings SET state='COMPLETE', updated=? WHERE chip=?", (now(), chip))
            finally:
                wb.close()
                if temp and temp.exists():
                    temp.unlink()  # Only our exact, uniquely allocated temporary workbook.


class ProductionStore(Database):
    def __init__(self, path):
        super().__init__(path)
        with self.connect() as db:
            db.execute("""CREATE TABLE IF NOT EXISTS runs (
                id TEXT PRIMARY KEY, chip TEXT NOT NULL, sn TEXT NOT NULL DEFAULT '',
                started TEXT NOT NULL, ended TEXT, status TEXT NOT NULL,
                metadata TEXT NOT NULL, report TEXT NOT NULL DEFAULT '{}', error TEXT NOT NULL DEFAULT '')""")
            db.execute("""CREATE TABLE IF NOT EXISTS events (
                seq INTEGER PRIMARY KEY AUTOINCREMENT, run_id TEXT NOT NULL,
                time TEXT NOT NULL, step TEXT NOT NULL, status TEXT NOT NULL, detail TEXT NOT NULL)""")

    def recover_interrupted(self):
        # Called only after acquiring the exclusive operator-instance lease.
        with self.connect() as db:
            db.execute("UPDATE runs SET status='INTERRUPTED',ended=?,error=? WHERE status='RUNNING'",
                       (now(), "上次工具异常退出，完成状态未知。保留原授权，请重新连接同一设备重试。"))

    def start(self, chip, metadata):
        run = uuid.uuid4().hex
        with self.connect() as db:
            db.execute("INSERT INTO runs(id,chip,started,status,metadata) VALUES(?,?,?,'RUNNING',?)",
                       (run, normalize_chip_id(chip) if chip else "", now(), encode({**metadata, "tool_version": TOOL_VERSION})))
        return run

    def identify(self, run, chip):
        with self.connect() as db:
            db.execute("UPDATE runs SET chip=? WHERE id=? AND chip=''", (normalize_chip_id(chip), run))

    def event(self, run, step, status, detail=""):
        with self.connect() as db:
            db.execute("INSERT INTO events(run_id,time,step,status,detail) VALUES(?,?,?,?,?)",
                       (run, now(), step, status, detail))

    def bind(self, run, sn):
        with self.connect() as db:
            db.execute("UPDATE runs SET sn=? WHERE id=?", (sn, run))

    def finish(self, run, status, report=None, error=""):
        if status not in {"PASS", "FAIL", "PENDING", "INTERRUPTED", "FLASHED", "PROVISIONED"}:
            raise ValueError("无效量产结果")
        with self.connect() as db:
            db.execute("UPDATE runs SET status=?,ended=?,report=?,error=? WHERE id=?",
                       (status, now(), encode(report or {}), error, run))

    def runs(self, batch=""):
        with self.connect() as db:
            rows = [dict(row) for row in db.execute("SELECT * FROM runs ORDER BY rowid")]
        for row in rows:
            row["metadata"] = json.loads(row["metadata"])
            row["report"] = json.loads(row["report"])
        return [r for r in rows if not batch or r["metadata"].get("batch") == batch]

    def events(self, run):
        with self.connect() as db:
            return [dict(row) for row in db.execute("SELECT * FROM events WHERE run_id=? ORDER BY seq", (run,))]

    def yield_summary(self, batch=""):
        rows = self.runs(batch)
        groups = {}
        for row in rows:
            if not row["chip"] or row["metadata"].get("operation") in {"com_download", "adb_provision", "kv_repair", "kv_repair_verify"}:
                continue  # Unidentified COM failures are attempts, not known physical boards.
            groups.setdefault((row["metadata"].get("batch", ""), row["chip"]), []).append(row)
        total = len(groups)
        first = sum(g[0]["status"] == "PASS" for g in groups.values())
        final = sum(g[-1]["status"] == "PASS" for g in groups.values())
        return {"devices": total, "attempts": len(rows), "unidentified": sum(not r["chip"] for r in rows), "first_pass": first, "final_pass": final,
                "pending": sum(g[-1]["status"] in {"PENDING", "RUNNING", "INTERRUPTED"} for g in groups.values()),
                "first_pass_yield": first / total if total else None,
                "final_yield": final / total if total else None}

    def export(self, path, batch=""):
        """Runtime Excel export uses the application's existing openpyxl dependency."""
        rows = self.runs(batch)
        summary = self.yield_summary(batch)
        wb = Workbook()
        ws = wb.active
        ws.title = "良率汇总"
        ws.append(["量产良率报表", batch or "全部批次"])
        ws.append(["导出时间", now()])
        for key, label in (("devices", "投入设备数"), ("attempts", "运行次数（含复测）"),
                           ("first_pass", "首次通过设备数"), ("final_pass", "最终通过设备数"),
                           ("pending", "待确认或中断设备数"), ("first_pass_yield", "首次通过率"), ("final_yield", "最终通过率")):
            ws.append([label, summary[key] if summary[key] is not None else "无数据"])
            if key.endswith("yield"):
                ws.cell(ws.max_row, 2).number_format = "0.0%"
        ws.append(["未识别芯片的尝试数", summary["unidentified"]])
        ws.append(["统计口径", "按批次 + ChipID 去重；COM 下载及独立 KV 写入仅计操作次数，不计设备测试良率。失败、待确认、中断不算通过。"])
        ws.append(["范围", "独立设备测试及旧版配参/测试合并记录；阶段 1 COM 下载未读取芯片，不能证明下载与本机身份关联。不包含高级手动操作。"])
        detail = wb.create_sheet("运行明细")
        detail.append(["记录号", "批次", "工位", "操作员", "ChipID", "SN", "开始", "结束", "结果", "工具版本", "时长(s)", "模板", "固件指纹", "检测明细", "错误", "操作阶段", "所选目标", "操作员核对目标"])
        events = wb.create_sheet("步骤记录")
        events.append(["记录号", "时间", "步骤", "状态", "详情"])
        for row in rows:
            meta = row["metadata"]
            detail.append([row["id"], meta.get("batch"), meta.get("station"), meta.get("operator"), row["chip"], row["sn"],
                           row["started"], row["ended"], row["status"], meta.get("tool_version"), meta.get("duration_seconds"),
                           meta.get("template"), encode(meta.get("firmware", {})), encode(row["report"]), row["error"],
                           meta.get("operation", "legacy"), meta.get("target", ""), meta.get("operator_target_confirmed", False)])
            for event in self.events(row["id"]):
                events.append([row["id"], event["time"], event["step"], event["status"], event["detail"]])
        for sheet in wb:
            sheet.freeze_panes = "A2"
            if sheet != ws:
                sheet.auto_filter.ref = sheet.dimensions
            for column in sheet.columns:
                sheet.column_dimensions[column[0].column_letter].width = min(65, max(18, max(len(str(c.value or "")) for c in column) + 2))
            for row in sheet:
                for cell in row:
                    if isinstance(cell.value, str):
                        cell.data_type = "s"  # Operator strings must never become Excel formulas.
                    cell.alignment = Alignment(vertical="top", wrap_text=True)
            for cell in sheet[1]:
                cell.font = Font(color="FFFFFF", bold=True)
                cell.fill = PatternFill("solid", fgColor="16344A")
        wb.save(path)
        wb.close()
