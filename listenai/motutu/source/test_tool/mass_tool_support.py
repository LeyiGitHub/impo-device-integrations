from __future__ import annotations

import codecs
import hashlib
import importlib.util
import json
import shutil
import os
import queue
import re
import socket
import subprocess
import sys
import tempfile
import threading
import time
import webbrowser
import zipfile
from dataclasses import dataclass
from datetime import datetime
from pathlib import Path
from typing import Callable, Iterable

from openpyxl import Workbook, load_workbook
import serial
from serial.tools import list_ports


ROOT_DIR = Path(__file__).resolve().parent.parent
TOOL_DIR = Path(__file__).resolve().parent
DEFAULT_SAMPLE_RATE = 16000
DEFAULT_SERIAL_BAUD = 3_000_000
CHIP_ID_RE = re.compile(r"\b([0-9a-fA-F]{16})\b")


@dataclass(frozen=True)
class LpkImage:
    name: str
    addr: str
    file: str
    size: int = 0
    md5: str | None = None


class CskburnProgressParser:
    """Incrementally translate cskburn 2.x output into per-partition events."""

    _partition_re = re.compile(
        r"Burning\s+partition\s+(\d+)\s*/\s*(\d+).*?\(\s*(0x[0-9a-fA-F]+)",
        re.IGNORECASE,
    )
    _failed_partition_re = re.compile(r"Failed\s+burning\s+partition\s+(\d+)", re.IGNORECASE)
    _percent_re = re.compile(r"(?<!\d)(100|[1-9]?\d)\s*%")
    _ansi_re = re.compile(r"\x1b\[[0-?]*[ -/]*[@-~]")

    def __init__(self, images: Iterable[LpkImage], progress: Callable[[dict], None] | None):
        self.images = tuple(images)
        self.progress = progress
        self._buffer = ""
        self._current = 0 if self.images else None
        self._stage = "写入"
        self._completed: set[int] = set()
        self._terminal = False
        self._failed = False
        self._error_detail = ""

    @property
    def current_image(self) -> LpkImage | None:
        return None if self._current is None else self.images[self._current]

    @property
    def failed(self) -> bool:
        return self._failed

    @property
    def error_detail(self) -> str:
        return self._error_detail

    def start(self) -> None:
        if self.current_image is not None:
            self._emit("写入", None)

    def feed(self, chunk: str) -> None:
        if self._terminal or not chunk:
            return
        records = re.split(r"[\r\n]", self._buffer + str(chunk))
        self._buffer = records.pop()
        for record in records:
            self._handle_record(record)

    def finish(self) -> None:
        if self._terminal:
            self._buffer = ""
            return
        self._flush()
        if self._terminal:
            return
        # A zero exit status is the only safe fallback when cskburn emitted no
        # per-stage progress. Never infer completion from elapsed time.
        for index in range(len(self.images)):
            if index not in self._completed:
                self._current = index
                self._complete(index)
        self._terminal = True

    def fail(self, detail: str) -> None:
        if self._terminal:
            return
        self._terminate("失败", str(detail), failed=True)

    def interrupt(self, detail: str = "操作已中断") -> None:
        if self._terminal:
            return
        self._terminate("中断", str(detail), failed=False)

    def _flush(self) -> None:
        if self._buffer:
            record, self._buffer = self._buffer, ""
            self._handle_record(record)

    def _handle_record(self, raw: str) -> None:
        if self._terminal:
            return
        text = self._ansi_re.sub("", raw).strip()
        if not text:
            return
        failed = self._failed_partition_re.search(text)
        if failed:
            self._select(int(failed.group(1)))
            self._terminate("失败", text, failed=True)
            return
        if re.search(r"\bERROR\b|MD5\s+mismatch", text, re.IGNORECASE):
            self._terminate("失败", text, failed=True)
            return
        checksum = re.search(r"md5\s*\(\s*(0x[0-9a-f]+)\s*-\s*(0x[0-9a-f]+)\s*\)\s*:\s*([0-9a-f]{32})\b", text, re.IGNORECASE)
        if checksum:
            address, end = int(checksum[1], 16), int(checksum[2], 16)
            for index, image in enumerate(self.images):
                if int(image.addr, 16) != address:
                    continue
                self._current = index
                if image.md5 and checksum[3].lower() != image.md5.lower():
                    self._terminate("失败", f"{image.file} MD5 mismatch", failed=True)
                elif image.md5 and end - address == image.size:
                    self._complete(index)
                else:
                    self._emit("校验", None)
                return
        transferred = re.search(r"[\d.]+\s*[KMGT]?B\s*/\s*[\d.]+\s*[KMGT]?B\s*\(([\d.]+)%\)", text, re.IGNORECASE)
        if transferred:
            remaining = [i for i in range(len(self.images)) if i not in self._completed]
            if remaining:
                self._current = remaining[0]
                self._emit("传输 / 校验", float(transferred[1]))
            return
        partition = self._partition_re.search(text)
        if partition:
            one_based_index = int(partition.group(1))
            next_index = one_based_index - 1
            if self._current is not None and next_index != self._current and self._stage == "校验":
                self._complete(self._current)
            self._select(one_based_index)
            self._stage = "写入"
            self._emit("写入", None)
            return
        lowered = text.lower()
        stage = None
        if "verifying" in lowered:
            stage = "校验"
        elif "writing" in lowered:
            stage = "写入"
        if stage is not None:
            self._stage = stage
            matched = self._percent_re.search(text)
            percent = int(matched.group(1)) if matched else None
            self._emit(stage, percent)
            # 100% means all bytes were read, not that the following hash
            # comparison passed. Completion requires the next partition or a
            # successful process exit; MD5 mismatch can still follow here.
            return

    def _select(self, one_based_index: int) -> None:
        index = one_based_index - 1
        if 0 <= index < len(self.images):
            self._current = index

    def _complete(self, index: int) -> None:
        if index in self._completed:
            return
        self._completed.add(index)
        self._current = index
        self._emit("完成", 100)

    def _terminate(self, stage: str, detail: str, failed: bool) -> None:
        # Terminal state is sticky. Set it before callbacks or buffer cleanup so
        # recursive/error-tail records cannot move the current partition.
        self._terminal = True
        self._failed = failed
        self._error_detail = detail
        self._buffer = ""
        self._emit(stage, None, detail=detail)

    def _emit(self, stage: str, percent: int | None, detail: str = "") -> None:
        image = self.current_image
        if image is None or self.progress is None:
            return
        self.progress(
            {
                "name": image.name,
                "file": image.file,
                "addr": image.addr,
                "index": self._current + 1,
                "total": len(self.images),
                "completed": len(self._completed),
                "stage": stage,
                "status": {"写入": "烧录中", "校验": "校验中", "完成": "已完成"}.get(stage, stage),
                "percent": percent,
                "detail": detail,
            }
        )


@dataclass(frozen=True)
class AdbDevice:
    serial: str
    state: str
    transport_id: int | None
    usb: str

    @property
    def is_boot(self) -> bool:
        return self.serial.startswith("BOOT-")

    @property
    def display_name(self) -> str:
        parts = [self.serial, self.state]
        if self.transport_id is not None:
            parts.append(f"t{self.transport_id}")
        if self.usb:
            parts.append(self.usb)
        return " | ".join(parts)


@dataclass(frozen=True)
class SerialPortInfo:
    device: str
    description: str

    @property
    def display_name(self) -> str:
        if self.description:
            return f"{self.device} | {self.description}"
        return self.device


@dataclass(frozen=True)
class LingxinConfigEntry:
    row: int
    sn: str
    license_key: str
    app_code: str
    device_code: str
    app_id: str
    chip_id: str = ""


DEFAULT_LPK_LAYOUT: tuple[tuple[str, str], ...] = (
    ("boot", "0x000000"),
    ("ap", "0x040000"),
    ("tone", "0x100000"),
    ("wake_word", "0x200000"),
    ("emoji", "0x380000"),
    ("respak", "0x440000"),
    ("app", "0x600000"),
)
DEFAULT_LINGXIN_WORKBOOK_NAME = "灵芯测试产品-设备-2026-09-03.xlsx"
LINGXIN_CHIP_ID_HEADER = "ChipID"
FLASH_CAPACITY = 0x1000000
SELF_TEST_ITEM_LABELS: dict[str, str] = {
    "communication": "基础通信",
    "board": "固件版型",
    "actuators": "执行器驱动初始化",
    "servo_safe": "舵机默认安全状态",
    "touch_left": "左触摸（PA09）",
    "touch_right": "右触摸（PA13）",
    "imu": "IMU",
    "nfc": "NFC",
    "battery": "电池",
    "network": "网络",
    "mic1": "MIC1",
    "mic2": "MIC2",
    "rgb_manual": "RGB 实体显示",
    "servo_manual": "舵机实体动作",
}
DEFAULT_SELF_TEST_SELECTION: tuple[str, ...] = (
    "communication",
    "board",
    "actuators",
    "servo_safe",
    "touch_left",
    "touch_right",
    "imu",
    "nfc",
    "battery",
    "network",
)
MIC_LEVEL_MIN = 100
MIC_PEAK_MIN = 1200
SELF_TEST_DURATIONS = (5, 10, 15, 20, 25, 30)


def validate_selftest_duration(value: int) -> int:
    if isinstance(value, bool) or value not in SELF_TEST_DURATIONS:
        raise ValueError("自测时长只能选择 5、10、15、20、25、30 秒")
    return int(value)


def app_runtime_dir() -> Path:
    if getattr(sys, "frozen", False):
        return Path(sys.executable).resolve().parent
    return TOOL_DIR


def bundled_resource_root() -> Path:
    meipass = getattr(sys, "_MEIPASS", None)
    if meipass:
        return Path(meipass)
    return ROOT_DIR


def data_dir() -> Path:
    path = (Path(os.environ.get("LOCALAPPDATA", str(Path.home() / "AppData" / "Local"))) / "LifelikeCoreMassTool" / "data") if getattr(sys, "frozen", False) else app_runtime_dir() / "data"
    legacy = app_runtime_dir() / "data"
    if getattr(sys, "frozen", False) and legacy.is_dir() and (not path.exists() or not any(path.iterdir())):
        # First upgrade only: retain the originals and publish a complete copy.
        import sqlite3
        from contextlib import closing
        path.parent.mkdir(parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(prefix="migration-", dir=path.parent) as staging:
            destination = Path(staging) / "data"
            shutil.copytree(legacy, destination, ignore=shutil.ignore_patterns("*.lock", "*-wal", "*-shm", "*-journal"))
            for source in legacy.rglob("*.sqlite3"):
                target = destination / source.relative_to(legacy)
                with closing(sqlite3.connect(source.resolve().as_uri() + "?mode=ro", uri=True)) as old_db:
                    with closing(sqlite3.connect(target)) as new_db:
                        old_db.backup(new_db)
            if not path.exists():
                destination.rename(path)
            elif not any(path.iterdir()):
                shutil.copytree(destination, path, dirs_exist_ok=True)
    path.mkdir(parents=True, exist_ok=True)
    return path


def resolve_bundled_tool(relative_path: str) -> Path:
    runtime_candidate = app_runtime_dir() / relative_path
    if runtime_candidate.exists():
        return runtime_candidate
    meipass_candidate = bundled_resource_root() / relative_path
    if meipass_candidate.exists():
        return meipass_candidate
    repo_candidate = ROOT_DIR / relative_path
    if repo_candidate.exists():
        return repo_candidate
    return runtime_candidate


def bundled_adb() -> Path:
    path = resolve_bundled_tool("tools/adb/adb.exe")
    if not path.exists():
        raise FileNotFoundError(f"未找到 adb 工具：{path}")
    return path


def bundled_cskburn() -> Path:
    path = resolve_bundled_tool("tools/cskburn/cskburn.exe")
    if not path.exists():
        raise FileNotFoundError(f"未找到 cskburn 工具：{path}")
    return path


def default_lingxin_workbook() -> Path | None:
    candidates = (
        app_runtime_dir() / DEFAULT_LINGXIN_WORKBOOK_NAME,
        bundled_resource_root() / DEFAULT_LINGXIN_WORKBOOK_NAME,
        TOOL_DIR / DEFAULT_LINGXIN_WORKBOOK_NAME,
        ROOT_DIR / "test_tool" / DEFAULT_LINGXIN_WORKBOOK_NAME,
        ROOT_DIR / "dist" / "ARCSMiniMassTool" / DEFAULT_LINGXIN_WORKBOOK_NAME,
    )
    for candidate in candidates:
        if candidate.exists():
            return candidate.resolve()
    return None


def adb_environment() -> dict[str, str]:
    env = dict(os.environ)
    env.setdefault("ADB_LIBUSB", "0")
    return env


def hidden_subprocess_kwargs() -> dict[str, object]:
    if os.name != "nt":
        return {}
    startupinfo = subprocess.STARTUPINFO()
    startupinfo.dwFlags |= subprocess.STARTF_USESHOWWINDOW
    startupinfo.wShowWindow = 0
    return {
        "startupinfo": startupinfo,
        "creationflags": subprocess.CREATE_NO_WINDOW,
    }


def compute_md5(path: Path) -> str:
    digest = hashlib.md5()
    with path.open("rb") as handle:
        for chunk in iter(lambda: handle.read(8192), b""):
            digest.update(chunk)
    return digest.hexdigest()


def normalize_chip_id(value: str) -> str:
    cleaned = re.sub(r"[^0-9A-Fa-f]", "", value or "").upper()
    if len(cleaned) != 16:
        raise ValueError("ChipID 必须是 16 位十六进制字符串")
    return cleaned


def extract_chip_id(text: str) -> str:
    match = CHIP_ID_RE.search(text or "")
    if not match:
        raise ValueError("未从设备输出中解析到 ChipID")
    return normalize_chip_id(match.group(1))


def normalize_flash_addr(addr: str, image_size: int = 0) -> str:
    text = str(addr or "").strip()
    if not re.fullmatch(r"(?:0[xX])?[0-9A-Fa-f]+", text):
        raise ValueError(f"无效下载地址：{addr!r}，请输入十六进制地址，例如 0x600000")
    value = int(text, 16)
    if value < 0 or value >= FLASH_CAPACITY:
        raise ValueError(f"下载地址超出 16 MiB Flash：0x{value:X}")
    if image_size < 0 or value + image_size > FLASH_CAPACITY:
        raise ValueError(f"镜像超出 16 MiB Flash：地址 0x{value:X}，大小 {image_size} 字节")
    return f"0x{value:06X}"


def remote_path_for_addr(addr: str, image_size: int | None = None) -> str:
    canonical = normalize_flash_addr(addr, image_size or 0)
    value = canonical[2:].lstrip("0") or "0"
    path = f"/RAW/NAND/{value}"
    if image_size is not None:
        if image_size <= 0:
            raise ValueError("镜像不能为空")
        path += f"/{image_size:X}"
    return path


class SelfTestTemplateStore:
    """Persist named self-test selections beside other operator-owned data."""

    def __init__(self, path: Path | None = None) -> None:
        self.path = (path or (data_dir() / "selftest_templates.json")).resolve()

    def load(self) -> dict[str, list[str]]:
        return {name: profile["items"] for name, profile in self.load_profiles().items()}

    def load_profiles(self) -> dict[str, dict]:
        if not self.path.exists():
            return {}
        try:
            payload = json.loads(self.path.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError) as exc:
            raise ValueError(f"自测模板文件损坏：{self.path}") from exc
        templates = payload.get("templates", {}) if isinstance(payload, dict) else {}
        if not isinstance(templates, dict):
            raise ValueError(f"自测模板文件格式错误：{self.path}")
        result: dict[str, dict] = {}
        for raw_name, raw_items in templates.items():
            duration = 20
            if isinstance(raw_items, dict):
                duration = validate_selftest_duration(raw_items.get("duration_seconds", 20))
                raw_items = raw_items.get("items")
            if not isinstance(raw_name, str) or not isinstance(raw_items, list):
                raise ValueError("自测模板项目格式错误")
            if not raw_items or any(item not in SELF_TEST_ITEM_LABELS for item in raw_items):
                raise ValueError(f"模板 {raw_name} 含空白或未知项目，请重新配置")
            result[raw_name] = {"items": raw_items, "duration_seconds": duration}
        return result

    def save(self, name: str, selected: Iterable[str], duration_seconds: int = 20) -> None:
        duration_seconds = validate_selftest_duration(duration_seconds)
        name = str(name or "").strip()
        if not name:
            raise ValueError("模板名称不能为空")
        items = list(dict.fromkeys(str(item) for item in selected))
        unknown = [item for item in items if item not in SELF_TEST_ITEM_LABELS]
        if unknown:
            raise ValueError(f"未知自测项目：{', '.join(unknown)}")
        if not items:
            raise ValueError("模板至少需要一个自测项目")
        templates = self.load_profiles()
        templates[name] = {"items": items, "duration_seconds": duration_seconds}
        self.path.parent.mkdir(parents=True, exist_ok=True)
        temp_path = self.path.with_suffix(self.path.suffix + ".tmp")
        temp_path.write_text(
            json.dumps({"version": 2, "templates": templates}, ensure_ascii=False, indent=2),
            encoding="utf-8",
        )
        temp_path.replace(self.path)

    def delete(self, name: str) -> None:
        templates = self.load_profiles()
        templates.pop(str(name or "").strip(), None)
        self.path.parent.mkdir(parents=True, exist_ok=True)
        temp_path = self.path.with_suffix(self.path.suffix + ".tmp")
        temp_path.write_text(
            json.dumps({"version": 2, "templates": templates}, ensure_ascii=False, indent=2),
            encoding="utf-8",
        )
        temp_path.replace(self.path)


def bundled_recovery_boot() -> Path:
    path = resolve_bundled_tool("res/arcs-mini/boot.bin")
    if not path.exists():
        raise FileNotFoundError(f"未找到 Recovery boot 镜像：{path}")
    return path


def load_lpk_manifest(lpk_path: Path) -> list[LpkImage]:
    with zipfile.ZipFile(lpk_path, "r") as archive:
        manifest = json.loads(archive.read("manifest.json").decode("utf-8"))
        info_map = {item.filename: item for item in archive.infolist()}
    images = []
    for item in manifest.get("images", []):
        file_name = str(item["file"]).replace("./", "", 1)
        info = info_map.get(file_name)
        images.append(
            LpkImage(
                name=str(item["name"]),
                addr=str(item["addr"]),
                file=file_name,
                size=0 if info is None else int(info.file_size),
                md5=item.get("md5"),
            )
        )
    if not images:
        raise ValueError("LPK 中没有可用镜像")
    return images


def verify_lpk(lpk_path: Path) -> list[LpkImage]:
    images = load_lpk_manifest(lpk_path)
    with zipfile.ZipFile(lpk_path, "r") as archive:
        for image in images:
            if image.file not in archive.namelist():
                raise ValueError(f"LPK 缺少文件：{image.file}")
            if image.md5:
                payload = archive.read(image.file)
                md5_hex = hashlib.md5(payload).hexdigest()
                if md5_hex.lower() != image.md5.lower():
                    raise ValueError(f"{image.file} 的 MD5 校验失败")
    return images


def select_lpk_images(
    images: Iterable[LpkImage],
    selected_names: Iterable[str] | None = None,
    transport: str = "adb",
) -> list[LpkImage]:
    source = list(images)
    chosen_names = None if selected_names is None else {str(item) for item in selected_names}
    chosen = [image for image in source if chosen_names is None or image.name in chosen_names]
    if not chosen:
        raise ValueError("请至少选择一个要下载的镜像")
    for image in chosen:
        normalize_flash_addr(image.addr, image.size)
    if transport == "adb":
        unsupported = [
            image.name for image in chosen
            if int(normalize_flash_addr(image.addr, image.size), 16) == 0
        ]
        if unsupported:
            raise ValueError("ADB 模式不支持写入 0x000000 的 boot 镜像，请改用串口下载")
    return chosen


def create_lpk(image_rows: Iterable[dict[str, str]], output_path: Path) -> Path:
    images: list[dict[str, str]] = []
    archive_names: set[str] = set()
    for row in image_rows:
        file_path = Path(row["path"]).resolve()
        if not file_path.is_file():
            raise FileNotFoundError(f"镜像文件不存在：{file_path}")
        addr = normalize_flash_addr(str(row["addr"]), file_path.stat().st_size)
        name = str(row["name"]).strip()
        if not name:
            raise ValueError(f"镜像名称不能为空：{file_path.name}")
        archive_name = file_path.name
        if archive_name.casefold() in archive_names:
            safe_stem = re.sub(r"[^A-Za-z0-9_.-]+", "_", name).strip("._") or "image"
            suffix = file_path.suffix or ".bin"
            archive_name = f"{safe_stem}{suffix}"
            index = 2
            while archive_name.casefold() in archive_names:
                archive_name = f"{safe_stem}_{index}{suffix}"
                index += 1
        archive_names.add(archive_name.casefold())
        images.append(
            {
                "name": name,
                "addr": addr,
                "file": archive_name,
                "path": str(file_path),
                "md5": compute_md5(file_path),
            }
        )
    if not images:
        raise ValueError("至少需要选择一个 bin 文件")

    manifest = {
        "manifest": 2,
        "chip": "arcs",
        "images": [
            {
                "name": image["name"],
                "addr": image["addr"],
                "file": f"./{image['file']}",
                "md5": image["md5"],
            }
            for image in images
        ],
    }
    output_path.parent.mkdir(parents=True, exist_ok=True)
    with zipfile.ZipFile(output_path, "w", compression=zipfile.ZIP_DEFLATED) as archive:
        archive.writestr("manifest.json", json.dumps(manifest, ensure_ascii=False, indent=4) + "\n")
        for image in images:
            archive.write(image["path"], arcname=image["file"])
    return output_path


def materialize_download_lpk(
    source_lpk: Path | None,
    image_rows: Iterable[dict[str, str]],
    output_path: Path,
) -> Path:
    """Build the exact, operator-edited download set into a temporary LPK.

    A row may refer to an original LPK member through ``archive_file`` or replace
    it with an external ``path``. Direct BIN rows only need ``path``.
    """
    rows = [dict(row) for row in image_rows]
    if not rows:
        raise ValueError("请至少选择一个要下载的镜像")
    source = Path(source_lpk).resolve() if source_lpk else None
    if source is not None and not source.is_file():
        raise FileNotFoundError(f"LPK 文件不存在：{source}")

    with tempfile.TemporaryDirectory(prefix="mass_download_prepare_") as temp_dir:
        extract_root = Path(temp_dir)
        archive_names: set[str] = set()
        if source is not None:
            with zipfile.ZipFile(source, "r") as archive:
                archive_names = set(archive.namelist())
                archive.extractall(extract_root)

        materialized: list[dict[str, str]] = []
        for row in rows:
            external = str(row.get("path", "")).strip()
            if external:
                file_path = Path(external).expanduser().resolve()
            else:
                archive_file = str(row.get("archive_file", "")).replace("./", "", 1).strip()
                if source is None or not archive_file:
                    raise ValueError(f"镜像 {row.get('name', '')!r} 尚未选择 BIN 文件")
                if archive_file not in archive_names:
                    raise ValueError(f"LPK 缺少文件：{archive_file}")
                file_path = extract_root / archive_file
            materialized.append(
                {
                    "name": str(row.get("name", "")).strip(),
                    "addr": str(row.get("addr", "")).strip(),
                    "path": str(file_path),
                }
            )
        return create_lpk(materialized, output_path)


def list_serial_ports() -> list[SerialPortInfo]:
    ports = []
    for item in list_ports.comports():
        ports.append(SerialPortInfo(device=item.device, description=item.description or ""))
    return sorted(ports, key=lambda item: item.device)


def run_process(
    args: list[str],
    log: Callable[[str], None],
    timeout: float | None = None,
    env: dict[str, str] | None = None,
    display_args: list[str] | None = None,
    stream: bool = False,
    cancel_event: threading.Event | None = None,
) -> subprocess.CompletedProcess[str]:
    log("> " + " ".join(display_args if display_args is not None else args))
    if cancel_event is not None and cancel_event.is_set():
        raise KeyboardInterrupt("下载已取消；镜像可能不完整，请重新完整下载")
    if stream or cancel_event is not None:
        # Only burning uses this branch; KV commands retain their redacted path.
        # Read outside Tk; a queue permits timeout even if the child stops logging.
        process = subprocess.Popen(args, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                   text=False, env=env, bufsize=0,
                                   **hidden_subprocess_kwargs())
        output = queue.Queue()
        def read_output():
            try:
                while True:
                    chunk = process.stdout.read(4096)
                    if not chunk:
                        break
                    output.put(chunk)
            finally:
                output.put(None)
        reader = threading.Thread(target=read_output, daemon=True)
        reader.start()
        deadline = None if timeout is None else time.monotonic() + timeout
        lines = []
        decoder = codecs.getincrementaldecoder("utf-8")(errors="replace")
        pending = ""

        def emit_records(text: str, final: bool = False) -> None:
            nonlocal pending
            pending += text
            start = 0
            for matched in re.finditer(r"\r\n|[\r\n]", pending):
                line = pending[start:matched.start()].rstrip()
                if line:
                    lines.append(line)
                    if len(lines) > 2000:
                        del lines[:1000]
                    log(line)
                start = matched.end()
            pending = pending[start:]
            if final and pending:
                line = pending.rstrip()
                pending = ""
                if line:
                    lines.append(line)
                    if len(lines) > 2000:
                        del lines[:1000]
                    log(line)

        try:
            while True:
                if cancel_event is not None and cancel_event.is_set():
                    raise KeyboardInterrupt("下载已取消；镜像可能不完整，请重新完整下载")
                if deadline is not None and time.monotonic() >= deadline:
                    raise subprocess.TimeoutExpired(args, timeout)
                try:
                    chunk = output.get(timeout=.1)
                except queue.Empty:
                    continue
                if chunk is None:
                    break
                emit_records(decoder.decode(chunk))
            emit_records(decoder.decode(b"", final=True), final=True)
            while process.poll() is None:
                if cancel_event is not None and cancel_event.wait(.1):
                    raise KeyboardInterrupt("下载已取消；请重新完整下载")
                if deadline is not None and time.monotonic() >= deadline:
                    raise subprocess.TimeoutExpired(args, timeout)
                if cancel_event is None:
                    time.sleep(.1)
            code = process.returncode
            if code:
                detail = "\n".join(lines[-12:])[-1600:]
                raise RuntimeError(f"命令执行失败，返回码 {code}\n{detail or '设备未返回详细原因，请检查连接及供电'}")
            return subprocess.CompletedProcess(args, code, "\n".join(lines), "")
        finally:
            if process.poll() is None:
                if os.name == "nt":
                    try:
                        subprocess.run(["taskkill", "/PID", str(process.pid), "/T", "/F"], capture_output=True, timeout=5, **hidden_subprocess_kwargs())
                    except (OSError, subprocess.TimeoutExpired):
                        pass
                if process.poll() is None:
                    process.kill()
            process.wait()
            reader.join(timeout=2)
            process.stdout.close()
    completed = subprocess.run(
        args,
        capture_output=True,
        text=True,
        errors="replace",
        timeout=timeout,
        env=env,
        **hidden_subprocess_kwargs(),
    )
    stdout = completed.stdout.strip()
    stderr = completed.stderr.strip()
    if stdout:
        log(stdout)
    if stderr:
        log(stderr)
    if completed.returncode != 0:
        detail = "\n".join(filter(None, [stdout, stderr]))[-1600:]
        raise RuntimeError(f"命令执行失败，返回码 {completed.returncode}\n{detail or '设备未返回详细原因，请检查连接及供电'}")
    return completed


def _discard_log(_message: str) -> None:
    """Suppress subprocess output for read-only fields returned directly to the UI."""


def list_adb_devices(adb_path: Path) -> list[AdbDevice]:
    completed = subprocess.run(
        [str(adb_path), "devices", "-l"],
        capture_output=True,
        text=True,
        errors="replace",
        env=adb_environment(),
        timeout=15,
        **hidden_subprocess_kwargs(),
    )
    lines = completed.stdout.splitlines()
    devices: list[AdbDevice] = []
    for raw in lines[1:]:
        line = raw.strip()
        if not line:
            continue
        parts = line.split()
        if len(parts) < 2:
            continue
        serial = parts[0]
        state = parts[1]
        attrs: dict[str, str] = {}
        for token in parts[2:]:
            if ":" not in token:
                continue
            key, value = token.split(":", 1)
            attrs[key] = value
        transport_id = None
        if "transport_id" in attrs:
            try:
                transport_id = int(attrs["transport_id"])
            except ValueError:
                transport_id = None
        devices.append(
            AdbDevice(
                serial=serial,
                state=state,
                transport_id=transport_id,
                usb=attrs.get("usb", ""),
            )
        )
    return devices


def _adb_selector(device: AdbDevice) -> list[str]:
    if device.transport_id is not None:
        return ["-t", str(device.transport_id)]
    return ["-s", device.serial]


def _find_matching_boot_device(adb_path: Path, original: AdbDevice) -> AdbDevice | None:
    devices = [item for item in list_adb_devices(adb_path) if item.state == "device" and item.is_boot]
    if not devices:
        return None
    if original.usb:
        for item in devices:
            if item.usb == original.usb:
                return item
    if len(devices) == 1:
        return devices[0]
    return None


def ensure_boot_device(adb_path: Path, device: AdbDevice, log: Callable[[str], None], cancel_event=None) -> AdbDevice:
    if device.is_boot:
        return device

    selector = _adb_selector(device)
    for command in (
        [str(adb_path), *selector, "reboot", "recovery"],
        [str(adb_path), *selector, "shell", "recovery"],
    ):
        try:
            run_process(command, log, timeout=15, env=adb_environment(), cancel_event=cancel_event)
        except RuntimeError:
            continue
        else:
            log(f"已发送 recovery 命令：{' '.join(command[2:])}")
            break
    else:
        raise RuntimeError("设备进入 recovery 失败")

    deadline = time.time() + 120
    while time.time() < deadline:
        if cancel_event is not None and cancel_event.is_set():
            raise KeyboardInterrupt("下载已取消，设备可能停在 Recovery，请重新下载")
        matched = _find_matching_boot_device(adb_path, device)
        if matched is not None:
            log(f"检测到 recovery 设备：{matched.display_name}")
            return matched
        if cancel_event is not None:
            cancel_event.wait(.2)
        else:
            time.sleep(2.0)
    raise RuntimeError("等待 BOOT 设备超时")


def ensure_adb_sync_available(
    adb_path: Path,
    device: AdbDevice,
    log: Callable[[str], None],
    cancel_event=None,
) -> None:
    """Probe recovery's ADB Sync endpoint without writing flash."""
    selector = _adb_selector(device)
    with tempfile.TemporaryDirectory(prefix="mass_adb_probe_") as temp_dir:
        probe_file = Path(temp_dir) / "probe.bin"
        probe_file.write_bytes(b"L")
        if cancel_event is not None:
            try:
                run_process([str(adb_path), *selector, "push", str(probe_file), "/NULL/adb-sync-probe"],
                            log, timeout=20, env=adb_environment(), cancel_event=cancel_event)
            except RuntimeError as exc:
                raise RuntimeError("Recovery ADB Sync 探测失败；请确认 boot 支持 ADB Sync 后重试") from exc
            return
        completed = subprocess.run(
            [str(adb_path), *selector, "push", str(probe_file), "/NULL/adb-sync-probe"],
            capture_output=True,
            text=True,
            errors="replace",
            env=adb_environment(),
            timeout=20,
            **hidden_subprocess_kwargs(),
        )
    output = "\n".join(filter(None, [completed.stdout, completed.stderr])).strip()
    if output:
        log(output)
    if completed.returncode != 0:
        raise RuntimeError(
            "当前 recovery 的 boot 固件不支持 ADB Sync，无法通过 ADB 下载镜像。"
            "请先用串口把 res/arcs-mini/boot.bin 写入 0x000000；以后即可使用 ADB 下载 app/资源。"
        )
    log("Recovery ADB Sync 探测通过")


def flash_lpk_via_adb(
    lpk_path: Path,
    adb_path: Path,
    device: AdbDevice,
    log: Callable[[str], None],
    selected_names: Iterable[str] | None = None,
    progress: Callable[[dict], None] | None = None,
    cancel_event: threading.Event | None = None,
) -> None:
    if cancel_event is not None and cancel_event.is_set():
        raise KeyboardInterrupt("下载已取消")
    images = select_lpk_images(verify_lpk(lpk_path), selected_names, transport="adb")
    original_chip = extract_chip_id(device.serial) if device.is_boot else read_chip_id_via_adb(adb_path, device)
    boot_device = ensure_boot_device(adb_path, device, log, cancel_event=cancel_event)
    if extract_chip_id(boot_device.serial) != original_chip:
        raise RuntimeError("Recovery ChipID 与原设备不一致，禁止下载")
    ensure_adb_sync_available(adb_path, boot_device, log, cancel_event=cancel_event)
    selector = _adb_selector(boot_device)

    with tempfile.TemporaryDirectory(prefix="mass_lpk_") as temp_dir:
        with zipfile.ZipFile(lpk_path, "r") as archive:
            archive.extractall(temp_dir)
        total = len(images)
        for index, image in enumerate(images, start=1):
            local_path = Path(temp_dir) / image.file
            remote_path = remote_path_for_addr(image.addr, image.size)
            if progress is not None:
                progress(
                    {
                        "name": image.name,
                        "file": image.file,
                        "addr": image.addr,
                        "index": index,
                        "total": total,
                        "status": "下载中",
                        "percent": None,
                        "completed": index - 1,
                    }
                )
            run_process(
                [str(adb_path), *selector, "push", str(local_path), remote_path],
                log,
                timeout=180,
                env=adb_environment(), cancel_event=cancel_event,
            )
            verification = run_process(
                [str(adb_path), *selector, "shell", "md5sum", remote_path],
                log, timeout=120, env=adb_environment(), cancel_event=cancel_event,
            )
            hashes = re.findall(r"\b[0-9a-fA-F]{32}\b", verification.stdout or "")
            expected = compute_md5(local_path)
            if not hashes or any(value.lower() != expected for value in hashes):
                raise RuntimeError(
                    f"分区 {image.name} MD5 校验失败：本地 {expected}，设备 {', '.join(hashes) or '无有效回读'}。"
                    "已停止后续下载，设备保留 Recovery；请检查 USB/供电后重新下载，勿当作良品。"
                )
            log(f"分区 {image.name} 设备端 MD5 校验通过：{expected}")
            if progress is not None:
                progress(
                    {
                        "name": image.name,
                        "file": image.file,
                        "addr": image.addr,
                        "index": index,
                        "total": total,
                        "status": "已完成",
                        "completed": index,
                        "percent": 100,
                    }
                )

        if cancel_event is not None and cancel_event.is_set():
            raise KeyboardInterrupt("下载已取消；设备保留 Recovery，请重新完整下载")
        for reboot_cmd in (
            [str(adb_path), *selector, "shell", "reboot", "hard"],
            [str(adb_path), *selector, "reboot"],
        ):
            completed = subprocess.run(
                reboot_cmd,
                capture_output=True,
                text=True,
                errors="replace",
                env=adb_environment(),
                timeout=20,
                **hidden_subprocess_kwargs(),
            )
            if completed.returncode == 0:
                log("分区校验完成，等待同一设备应用启动")
                _, version = wait_for_application(adb_path, original_chip, log, cancel_event=cancel_event)
                log(f"应用已启动，ChipID={original_chip}，版本={version}")
                return
    raise RuntimeError("镜像已写入，但设备重启命令失败")


def read_application_version(adb_path: Path, device: AdbDevice, chip: str) -> str:
    """Read only the operator-selected normal transport, checking identity on both sides."""
    if not device or device.is_boot or device.state != "device":
        raise RuntimeError("请选择已开机的正常 ADB 设备")
    if read_chip_id_via_adb(adb_path, device) != chip:
        raise RuntimeError("版本读取前设备身份不匹配")
    response = run_process([str(adb_path), *_adb_selector(device), "shell", "version"],
                           _discard_log, timeout=10, env=adb_environment())
    match = re.search(r"\b[vV]?\d+\.\d+\.\d+(?:[.\w-]*)", response.stdout or "")
    if not match:
        raise RuntimeError("所选 ADB 应用版本回读失败")
    if read_chip_id_via_adb(adb_path, device) != chip:
        raise RuntimeError("版本读取后设备身份不匹配")
    return match.group(0)


def wait_for_application(adb_path: Path, chip: str, log: Callable[[str], None], timeout=90, cancel_event=None):
    chip = normalize_chip_id(chip)
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if cancel_event is not None and cancel_event.is_set():
            raise KeyboardInterrupt("已取消等待应用启动")
        for device in list_adb_devices(adb_path):
            if device.state != "device" or device.is_boot:
                continue
            try:
                if read_chip_id_via_adb(adb_path, device) != chip:
                    continue
                response = run_process([str(adb_path), *_adb_selector(device), "shell", "version"],
                                       _discard_log, timeout=10, env=adb_environment())
                match = re.search(r"\b[vV]?\d+\.\d+\.\d+(?:[.\w-]*)", response.stdout or "")
                if match:
                    version = match.group(0)
                    log(f"应用身份及版本回读通过：{chip} / {version}")
                    return device, version
            except (ValueError, RuntimeError, subprocess.TimeoutExpired):
                continue
        time.sleep(min(0.5, max(0, deadline - time.monotonic())))
    raise RuntimeError(f"未在时限内确认 ChipID={chip} 的应用及版本启动；请检查供电、镜像和 USB 后重试")


def flash_lpk_via_serial(
    lpk_path: Path,
    cskburn_path: Path,
    port: str,
    baudrate: int,
    log: Callable[[str], None],
    selected_names: Iterable[str] | None = None,
    progress: Callable[[dict], None] | None = None,
    cancel_event: threading.Event | None = None,
) -> None:
    if cancel_event is not None and cancel_event.is_set():
        raise KeyboardInterrupt("下载已取消")
    images = select_lpk_images(verify_lpk(lpk_path), selected_names, transport="serial")
    with tempfile.TemporaryDirectory(prefix="mass_lpk_") as temp_dir:
        with zipfile.ZipFile(lpk_path, "r") as archive:
            archive.extractall(temp_dir)
        total = len(images)
        args = [
                str(cskburn_path),
                "-C",
                "arcs",
                "-b",
                str(baudrate),
                "-s",
                port,
                "--verify-all",
            ]
        for index, image in enumerate(images, start=1):
            args.extend([image.addr, str(Path(temp_dir) / image.file)])
        # One ROM session: cskburn resets after exit, so separate processes
        # would try to handshake with the application after the first image.
        log(f"COM {port}：一次会话写入并校验 {total} 个分区，进度详见烧录输出")
        parser = CskburnProgressParser(images, progress)
        parser.start()

        def handle_output(line: str) -> None:
            log(line)
            parser.feed(line + "\n")

        try:
            run_process(args, handle_output, timeout=600 * total, stream=True, cancel_event=cancel_event)
        except KeyboardInterrupt:
            parser.interrupt("操作已中断")
            raise
        except Exception as exc:
            parser.fail(str(exc))
            current = parser.current_image
            if current is None:
                raise
            detail = parser.error_detail or str(exc)
            raise RuntimeError(f"分区 {current.name} ({current.addr}) 失败：{detail}") from exc
        parser.finish()
        if parser.failed:
            current = parser.current_image
            detail = parser.error_detail or "cskburn 报告失败"
            if current is None:
                raise RuntimeError(detail)
            raise RuntimeError(f"分区 {current.name} ({current.addr}) 失败：{detail}")
        log("串口烧录完成")


def read_chip_id_via_adb(adb_path: Path, device: AdbDevice) -> str:
    completed = subprocess.run(
        [str(adb_path), *_adb_selector(device), "shell", "device", "get_device_id"],
        capture_output=True,
        text=True,
        errors="replace",
        env=adb_environment(),
        timeout=15,
        **hidden_subprocess_kwargs(),
    )
    output = "\n".join(filter(None, [completed.stdout, completed.stderr]))
    return extract_chip_id(output)


def read_chip_id_via_serial(port: str, baudrate: int) -> str:
    # Configure before opening: the production adapter's active-low DTR/RTS
    # lines select ROM boot/reset. pyserial defaults would assert both.
    handle = serial.Serial(port=None, baudrate=baudrate, timeout=0.4, write_timeout=1.0)
    handle.dtr = False
    handle.rts = False
    handle.port = port
    with handle:
        try:
            handle.reset_input_buffer()
            handle.reset_output_buffer()
        except serial.SerialException:
            pass
        handle.write(b"\r\n")
        handle.flush()
        time.sleep(0.2)
        handle.read(handle.in_waiting or 1024)
        handle.write(b"device get_device_id\r\n")
        handle.flush()

        deadline = time.time() + 4.0
        chunks: list[str] = []
        while time.time() < deadline:
            waiting = handle.in_waiting or 256
            data = handle.read(waiting)
            if data:
                chunks.append(data.decode("utf-8", errors="replace"))
                try:
                    return extract_chip_id("".join(chunks))
                except ValueError:
                    pass
            time.sleep(0.1)
    raise ValueError("串口未返回可识别的 ChipID")


class LingxinWorkbookStore:
    HEADER_MAP = {
        "SN": "sn",
        "LicenseKey": "license_key",
        "AppCode": "app_code",
        "Device Code": "device_code",
        "AppId": "app_id",
        LINGXIN_CHIP_ID_HEADER: "chip_id",
    }
    REQUIRED_HEADERS = ("SN", "LicenseKey", "AppCode", "Device Code", "AppId")

    @staticmethod
    def _cell_text(value: object) -> str:
        return "" if value is None else str(value).strip()

    def _header_indexes(self, ws) -> dict[str, int]:
        mapping: dict[str, int] = {}
        for column_index, cell in enumerate(ws[1], start=1):
            header = self._cell_text(cell.value)
            if header:
                mapping[header] = column_index
        missing = [name for name in self.REQUIRED_HEADERS if name not in mapping]
        if missing:
            raise ValueError(f"Excel 缺少必要列：{', '.join(missing)}")
        return mapping

    def ensure_chip_id_column(self, workbook_path: Path) -> None:
        wb = load_workbook(workbook_path)
        try:
            ws = wb.active
            mapping = self._header_indexes(ws)
            if LINGXIN_CHIP_ID_HEADER not in mapping:
                ws.cell(row=1, column=ws.max_column + 1, value=LINGXIN_CHIP_ID_HEADER)
                wb.save(workbook_path)
        finally:
            wb.close()

    def load_rows(self, workbook_path: Path) -> list[dict[str, str]]:
        self.ensure_chip_id_column(workbook_path)
        wb = load_workbook(workbook_path)
        try:
            ws = wb.active
            mapping = self._header_indexes(ws)
            rows: list[dict[str, str]] = []
            for row_index in range(2, ws.max_row + 1):
                row = {
                    "row": str(row_index),
                    "sn": self._cell_text(ws.cell(row=row_index, column=mapping["SN"]).value),
                    "license_key": self._cell_text(ws.cell(row=row_index, column=mapping["LicenseKey"]).value),
                    "app_code": self._cell_text(ws.cell(row=row_index, column=mapping["AppCode"]).value),
                    "device_code": self._cell_text(ws.cell(row=row_index, column=mapping["Device Code"]).value),
                    "app_id": self._cell_text(ws.cell(row=row_index, column=mapping["AppId"]).value),
                    "chip_id": self._cell_text(
                        ws.cell(row=row_index, column=mapping[LINGXIN_CHIP_ID_HEADER]).value
                    ),
                }
                if not any(row[key] for key in ("sn", "license_key", "app_code", "device_code", "app_id")):
                    continue
                rows.append(row)
            return rows
        finally:
            wb.close()

    def next_pending_entry(self, workbook_path: Path) -> LingxinConfigEntry | None:
        for row in self.load_rows(workbook_path):
            if row["chip_id"]:
                continue
            return LingxinConfigEntry(
                row=int(row["row"]),
                sn=row["sn"],
                license_key=row["license_key"],
                app_code=row["app_code"],
                device_code=row["device_code"],
                app_id=row["app_id"],
                chip_id=row["chip_id"],
            )
        return None

    def mark_provisioned(self, workbook_path: Path, row_number: int, chip_id: str) -> None:
        normalized_chip_id = normalize_chip_id(chip_id)
        self.ensure_chip_id_column(workbook_path)
        wb = load_workbook(workbook_path)
        try:
            ws = wb.active
            mapping = self._header_indexes(ws)
            ws.cell(row=row_number, column=mapping[LINGXIN_CHIP_ID_HEADER], value=normalized_chip_id)
            wb.save(workbook_path)
        finally:
            wb.close()


def parse_lingxin_config_output(text: str) -> dict[str, str]:
    values: dict[str, str] = {}
    for raw_line in (text or "").splitlines():
        line = raw_line.strip()
        if not line or "=" not in line:
            continue
        key, value = line.split("=", 1)
        values[key.strip()] = value.strip()
    return values


def _lingxin_expected_config(entry: LingxinConfigEntry) -> dict[str, str]:
    return {
        "provisioned": "1",
        "app_id": entry.app_id,
        "license": entry.license_key,
        "sn": entry.sn,
        "app_code": entry.app_code,
        "device_code": entry.device_code,
    }


def _lingxin_config_mismatches(
    actual: dict[str, str], expected: dict[str, str]
) -> list[str]:
    return [
        f"{key}: 期望={value!r}, 实际={actual.get(key, '')!r}"
        for key, value in expected.items()
        if actual.get(key, "") != value
    ]


def _lingxin_kv_write_plan(entry: LingxinConfigEntry) -> list[tuple[str, str, str]]:
    """Build a power-loss-safe write plan for the sole factory namespace."""
    values = (
        ("app_id", entry.app_id),
        ("license", entry.license_key),
        ("sn", entry.sn),
        ("app_code", entry.app_code),
        ("device_code", entry.device_code),
    )
    plan: list[tuple[str, str, str]] = [
        ("int", "user.lingxin.provisioned", "0")
    ]
    plan.extend(("string", f"user.lingxin.{name}", value) for name, value in values)
    plan.append(("int", "user.lingxin.provisioned", "1"))
    return plan


def _parse_kv_get_output(text: str, key: str) -> str:
    match = re.search(
        rf"flash\s+get\s+{re.escape(key)}:(.*?)\s+success(?:\r?\n|$)",
        text or "",
        flags=re.DOTALL,
    )
    if match is None:
        detail = (text or "").strip()[-600:]
        raise RuntimeError(f"设备未返回 {key} 的可识别 KV 原值：{detail or '设备无输出'}")
    return match.group(1).strip()


def _read_lingxin_kv_string(
    adb_path: Path,
    device: AdbDevice,
    key: str,
    log: Callable[[str], None],
) -> str:
    completed = run_process(
        [str(adb_path), *_adb_selector(device), "shell", "kv", "get", "string", key],
        log,
        timeout=20,
        env=adb_environment(),
    )
    combined = "\n".join(filter(None, [completed.stdout, completed.stderr]))
    return _parse_kv_get_output(combined, key)


def _read_lingxin_kv_bundle(
    adb_path: Path,
    device: AdbDevice,
) -> tuple[dict[str, str], str]:
    fields = ("app_id", "license", "sn", "app_code", "device_code")
    bundle: dict[str, str] = {}
    errors: list[str] = []
    for field in fields:
        key = f"user.lingxin.{field}"
        try:
            value = _read_lingxin_kv_string(adb_path, device, key, _discard_log)
        except RuntimeError as exc:
            errors.append(str(exc))
            continue
        if not value:
            errors.append(f"{key} 为空")
            continue
        bundle[field] = value
    if not errors and len(bundle) == len(fields):
        return bundle, "factory"
    raise RuntimeError("设备灵芯工厂 KV 不完整，无法进行真实回读：\n" + "\n".join(errors))


def _verify_masked_lingxin_license(
    adb_path: Path,
    device: AdbDevice,
    expected: str,
    log: Callable[[str], None],
) -> None:
    key = "user.lingxin.license"
    actual = _read_lingxin_kv_string(adb_path, device, key, log)
    if actual != expected:
        raise RuntimeError(
            f"License 原值回读校验失败：\n{key}: 期望={expected!r}, 实际={actual!r}"
        )


def _persist_lingxin_config_via_kv(
    adb_path: Path,
    device: AdbDevice,
    entry: LingxinConfigEntry,
    log: Callable[[str], None],
) -> dict[str, str]:
    """Direct factory-KV path for firmware without ``lingxin config-set``."""
    plan = _lingxin_kv_write_plan(entry)
    for _kind, key, value in plan:
        if any(char.isspace() for char in value):
            raise RuntimeError(f"{key} 包含空白字符，KV 命令无法安全写入")

    selector = _adb_selector(device)
    for kind, key, value in plan[:-1]:
        run_process(
            [str(adb_path), *selector, "shell", "kv", "set", kind, key, value],
            log,
            timeout=20,
            env=adb_environment(),
        )

    expected_strings = {key: value for kind, key, value in plan if kind == "string"}
    raw_mismatches: list[str] = []
    for key, expected_value in expected_strings.items():
        completed = run_process(
            [str(adb_path), *selector, "shell", "kv", "get", "string", key],
            log,
            timeout=20,
            env=adb_environment(),
        )
        combined = "\n".join(filter(None, [completed.stdout, completed.stderr]))
        try:
            actual_value = _parse_kv_get_output(combined, key)
        except RuntimeError as exc:
            raw_mismatches.append(str(exc))
            continue
        if actual_value != expected_value:
            raw_mismatches.append(
                f"{key}: 期望={expected_value!r}, 实际={actual_value!r}"
            )
    if raw_mismatches:
        raise RuntimeError("工厂 KV 回读校验失败：\n" + "\n".join(raw_mismatches))

    marker_kind, marker_key, marker_value = plan[-1]
    run_process(
        [str(adb_path), *selector, "shell", "kv", "set", marker_kind, marker_key, marker_value],
        log,
        timeout=20,
        env=adb_environment(),
    )
    marker_result = run_process(
        [str(adb_path), *selector, "shell", "kv", "get", "int", marker_key],
        log,
        timeout=20,
        env=adb_environment(),
    )
    marker_output = "\n".join(filter(None, [marker_result.stdout, marker_result.stderr]))
    if _parse_kv_get_output(marker_output, marker_key) != "1":
        raise RuntimeError("工厂 KV 提交标记回读校验失败")

    chip_id = read_chip_id_via_adb(adb_path, device)
    expected = _lingxin_expected_config(entry)
    reload_result = run_process(
        [str(adb_path), *selector, "shell", "lingxin", "config-reload"],
        log,
        timeout=20,
        env=adb_environment(),
    )
    reload_output = "\n".join(filter(None, [reload_result.stdout, reload_result.stderr]))
    if "reload success" not in reload_output.lower():
        raise RuntimeError(
            "KV 原值已写入，但当前固件不支持无重启热刷新；请先升级本次生成的应用固件"
        )

    config = read_lingxin_config_via_adb(adb_path, device)
    runtime_expected = dict(expected)
    if config.get("license") == "<configured>":
        runtime_expected.pop("license")
    mismatches = _lingxin_config_mismatches(config, runtime_expected)
    if mismatches:
        raise RuntimeError("热刷新后的灵芯配置校验失败：\n" + "\n".join(mismatches))
    config["license"] = entry.license_key
    config["chip_id"] = config.get("chip_id") or chip_id

    log("工厂 KV 已逐项写入、热刷新并完成运行时回读校验")
    return config


def read_lingxin_config_via_adb(adb_path: Path, device: AdbDevice) -> dict[str, str]:
    completed = subprocess.run(
        [str(adb_path), *_adb_selector(device), "shell", "lingxin", "config"],
        capture_output=True,
        text=True,
        errors="replace",
        env=adb_environment(),
        timeout=15,
        **hidden_subprocess_kwargs(),
    )
    output = "\n".join(filter(None, [completed.stdout, completed.stderr]))
    parsed = parse_lingxin_config_output(output)
    if not parsed:
        raise RuntimeError(output.strip() or "设备未返回可识别的灵芯配置")
    if parsed.get("provisioned") == "1":
        bundle, source = _read_lingxin_kv_bundle(adb_path, device)
        parsed.update(bundle)
        parsed["storage_source"] = source
    parsed["chip_id"] = read_chip_id_via_adb(adb_path, device)
    return parsed


def inspect_factory_kv_via_adb(adb_path: Path, device: AdbDevice) -> dict:
    """Read persisted values for diagnostics, retaining individual missing-key errors."""
    if device.is_boot or device.state != "device":
        raise RuntimeError("请先开机并选择正常 ADB；Recovery 不能读取灵芯 KV")
    chip = read_chip_id_via_adb(adb_path, device)
    result = {"chip_id": chip, "storage_source": "factory", "read_errors": {}}
    for field in ("provisioned", "app_id", "sn", "app_code", "device_code", "license"):
        key = f"user.lingxin.{field}"
        try:
            response = run_process([str(adb_path), *_adb_selector(device), "shell", "kv", "get",
                                    "int" if field == "provisioned" else "string", key],
                                   _discard_log, timeout=15, env=adb_environment())
            result[field] = _parse_kv_get_output(response.stdout + "\n" + response.stderr, key)
        except RuntimeError as exc:
            result[field] = ""
            result["read_errors"][field] = str(exc)
    if read_chip_id_via_adb(adb_path, device) != chip:
        raise RuntimeError("读取期间设备发生变化，请重新选择设备并读取 KV")
    return result


def clear_factory_kv_for_device(adb_path, device, expected, log):
    current = inspect_factory_kv_via_adb(adb_path, device)
    keys = ("chip_id", "provisioned", "sn", "app_id", "app_code", "device_code", "license")
    if not expected.get("chip_id") or any(current.get(k) != expected.get(k) for k in keys):
        raise RuntimeError("设备或 KV 已变化，已停止删除；请重新读取并确认")
    cleared = clear_lingxin_config_via_adb(adb_path, device, log)
    if cleared.get("chip_id") != expected["chip_id"]:
        raise RuntimeError("删除后的设备身份不匹配，请重新读取确认")
    result = inspect_factory_kv_via_adb(adb_path, device)
    if result.get("chip_id") != expected["chip_id"]:
        raise RuntimeError("删除后回读设备发生变化，请重新读取确认")
    remaining = [key for key in ("sn", "app_id", "app_code", "device_code", "license") if result.get(key)]
    if remaining:
        raise RuntimeError("删除后仍读到 KV 字段：" + "、".join(remaining) + "，请重新读取确认")
    return result


def clear_lingxin_config_via_adb(
    adb_path: Path,
    device: AdbDevice,
    log: Callable[[str], None],
) -> dict[str, str]:
    completed = run_process(
        [str(adb_path), *_adb_selector(device), "shell", "lingxin", "config-clear"],
        log,
        timeout=20,
        env=adb_environment(),
    )
    combined = "\n".join(filter(None, [completed.stdout, completed.stderr]))
    if "success" not in combined.lower():
        raise RuntimeError("设备未确认灵芯配置删除成功：" + (combined.strip()[-1000:] or "设备无输出"))
    config = read_lingxin_config_via_adb(adb_path, device)
    if config.get("provisioned") != "0":
        raise RuntimeError("灵芯配置删除后的回读校验失败")
    log(f"灵芯配置已删除；设备 ChipID={config.get('chip_id', '')}")
    return config


def persist_lingxin_config_via_adb(
    adb_path: Path,
    device: AdbDevice,
    entry: LingxinConfigEntry,
    log: Callable[[str], None],
) -> dict[str, str]:
    command = [
            str(adb_path),
            *_adb_selector(device),
            "shell",
            "lingxin",
            "config-set",
            entry.app_id,
            entry.license_key,
            entry.sn,
            entry.app_code,
            entry.device_code,
        ]
    try:
        completed = run_process(
            command,
            log,
            timeout=20,
            env=adb_environment(),
            display_args=[
            str(adb_path), *_adb_selector(device), "shell", "lingxin", "config-set",
            entry.app_id, "<LicenseKey已脱敏>", entry.sn, "<AppCode已脱敏>",
            entry.device_code,
            ],
        )
    except (RuntimeError, subprocess.TimeoutExpired) as exc:
        log(f"固件事务接口不可用（{exc}），切换到工厂 KV 直写")
        return _persist_lingxin_config_via_kv(adb_path, device, entry, log)
    combined = "\n".join(filter(None, [completed.stdout, completed.stderr]))
    if "success" not in combined.lower():
        log("设备未返回文本确认，继续以 KV 完整回读结果为准")

    try:
        config = read_lingxin_config_via_adb(adb_path, device)
    except RuntimeError as exc:
        log(f"固件事务接口无法回读（{exc}），切换到工厂 KV 直写")
        return _persist_lingxin_config_via_kv(adb_path, device, entry, log)
    expected = _lingxin_expected_config(entry)
    masked_license = config.get("license") == "<configured>"
    comparison_expected = dict(expected)
    if masked_license:
        comparison_expected.pop("license")
    mismatches = _lingxin_config_mismatches(config, comparison_expected)
    if not mismatches and masked_license:
        _verify_masked_lingxin_license(adb_path, device, entry.license_key, log)
        config["license"] = entry.license_key
    if mismatches:
        mismatch_fields = "、".join(item.split(":", 1)[0] for item in mismatches)
        log(f"固件事务接口未更新字段（{mismatch_fields}），切换到工厂 KV 直写")
        return _persist_lingxin_config_via_kv(adb_path, device, entry, log)
    log(
        "已完成 KV 完整回读校验："
        f"app_id={config.get('app_id', '')}, "
        f"license={config.get('license', '')}, "
        f"sn={config.get('sn', '')}, "
        f"app_code={config.get('app_code', '')}, "
        f"device_code={config.get('device_code', '')}"
    )
    return config


def _mic_session_metrics(snapshot: dict, physical_mic: str) -> tuple[int, int]:
    index = 0 if physical_mic == "mic1" else 1
    peak_key = f"peak_mic{index}"
    level_key = f"level_mic{index}"
    peak = int((snapshot.get("mic_peaks") or {}).get(physical_mic, 0) or 0)
    level = int((snapshot.get("mic_levels") or {}).get(physical_mic, 0) or 0)
    records = [snapshot.get("tdoa"), snapshot.get("tdoa_last_valid")]
    records.extend(snapshot.get("history") or [])
    for record in records:
        if not isinstance(record, dict):
            continue
        peak = max(peak, int(record.get(peak_key, 0) or 0))
        level = max(level, int(record.get(level_key, 0) or 0))
    return level, peak


def evaluate_summary_snapshot(
    snapshot: dict,
    selected: Iterable[str] | None = None,
    duration_seconds: int = 20,
    manual_results: dict[str, str] | None = None,
) -> dict:
    """Unselected items are not applicable; warnings/pending can never release a unit."""
    duration_seconds = validate_selftest_duration(duration_seconds)
    selected_items = tuple(DEFAULT_SELF_TEST_SELECTION if selected is None else selected)
    unknown = [item for item in selected_items if item not in SELF_TEST_ITEM_LABELS]
    if unknown:
        raise ValueError(f"未知自测项目：{', '.join(unknown)}")
    checks: dict[str, str] = {}
    error = str(snapshot.get("error") or "").strip()
    if "communication" in selected_items:
        checks["基础通信"] = "通过" if snapshot.get("running") and not error else "失败"

    board = snapshot.get("board") or {}
    if "board" in selected_items:
        checks["固件版型"] = "通过" if board.get("board") == "arcs_mini_v2_1" else "失败"
    if "actuators" in selected_items:
        checks["执行器驱动初始化"] = "通过" if board.get("actuators") == "ready" else "失败"
    if "servo_safe" in selected_items:
        checks["舵机默认安全状态"] = (
            "通过" if board.get("servos") in {"disabled-by-default", "ready"} else "失败"
        )

    touches = snapshot.get("touches") or {}
    if "touch_left" in selected_items:
        checks["左触摸（PA09）"] = "通过" if (touches.get("PA09") or {}).get("status") == 0 else "失败"
    if "touch_right" in selected_items:
        checks["右触摸（PA13）"] = "通过" if (touches.get("PA13") or {}).get("status") == 0 else "失败"
    if "imu" in selected_items:
        checks["IMU"] = "通过" if (snapshot.get("mpu") or {}).get("status") == 0 else "失败"
    if "nfc" in selected_items:
        checks["NFC"] = "通过" if (snapshot.get("nfc") or {}).get("status") == 0 else "失败"

    power = snapshot.get("power") or {}
    no_battery = power.get("battery") == "no-battery" or int(power.get("millivolt") or 0) <= 0
    if "battery" in selected_items:
        checks["电池"] = "警告" if no_battery else "通过"
    if "network" in selected_items:
        checks["网络"] = "通过" if (snapshot.get("netcfg") or {}).get("wifi_connected") else "警告"

    for item, label in (("mic1", "MIC1"), ("mic2", "MIC2")):
        if item not in selected_items:
            continue
        level, peak = _mic_session_metrics(snapshot, item)
        signal_ok = peak >= MIC_PEAK_MIN and (level >= MIC_LEVEL_MIN or level == 0)
        checks[label] = (
            f"通过（峰值 {peak}）"
            if signal_ok
            else f"失败（峰值 {peak}，请检查电脑扬声器未静音、未使用耳机，并把 {label} 靠近扬声器）"
            if snapshot.get("mic_test_source") == "computer-speaker"
            else f"失败（峰值 {peak}，请对 {label} 说话或拍手）"
        )

    if "rgb_manual" in selected_items:
        checks["RGB 实体显示"] = "需人工确认"
    if "servo_manual" in selected_items:
        checks["舵机实体动作"] = "需人工确认"

    for item in ("rgb_manual", "servo_manual"):
        value = (manual_results or {}).get(item)
        if item in selected_items and value in {"通过", "失败"}:
            checks[SELF_TEST_ITEM_LABELS[item]] = value + "（人工确认）"
    overall = summarize_checks(checks)
    if error or not snapshot.get("running"):
        overall = "失败"
    lines = [f"{duration_seconds}秒自动检测：{overall}"] + [f"{name}：{value}" for name, value in checks.items()]
    if error:
        lines.append(f"设备错误：{error}")
    if snapshot.get("mic_test_source") == "computer-speaker":
        lines.append("MIC 声源：电脑扬声器测试音；结果仅代表收音电平，不代表音质或频响合格。")
    return {"overall": overall, "checks": checks, "lines": lines,
            "duration_seconds": duration_seconds, "selected": list(selected_items)}


def summarize_checks(checks: dict[str, str]) -> str:
    if any(value.startswith("失败") for value in checks.values()):
        return "失败"
    if not checks or any(not value.startswith("通过") for value in checks.values()):
        return "待确认"
    return "通过"


class ChipIdWorkbookStore:
    HEADER = ("时间", "ChipID", "来源")

    def __init__(self, base_dir: Path | None = None) -> None:
        self.base_dir = (base_dir or data_dir()).resolve()
        self.base_dir.mkdir(parents=True, exist_ok=True)
        self.session_file = self._create_session_file()

    def _create_session_file(self) -> Path:
        stamp = datetime.now().strftime("%Y%m%d_%H%M%S")
        path = self.base_dir / f"chip_ids_{stamp}.xlsx"
        index = 1
        while path.exists():
            path = self.base_dir / f"chip_ids_{stamp}_{index:02d}.xlsx"
            index += 1
        wb = Workbook()
        ws = wb.active
        ws.title = "ChipIDs"
        ws.append(self.HEADER)
        wb.save(path)
        return path

    def list_files(self) -> list[Path]:
        return sorted(self.base_dir.glob("*.xlsx"), key=lambda item: item.stat().st_mtime, reverse=True)

    def load_rows(self, workbook_path: Path) -> list[dict[str, str]]:
        wb = load_workbook(workbook_path)
        try:
            ws = wb.active
            rows: list[dict[str, str]] = []
            for row_index, row in enumerate(ws.iter_rows(min_row=2, values_only=True), start=2):
                if not row or not row[1]:
                    continue
                rows.append(
                    {
                        "row": str(row_index),
                        "time": str(row[0] or ""),
                        "chip_id": str(row[1] or ""),
                        "source": str(row[2] or ""),
                    }
                )
            return rows
        finally:
            wb.close()

    def add_chip_id(self, workbook_path: Path, chip_id: str, source: str) -> tuple[bool, str]:
        chip_id = normalize_chip_id(chip_id)
        wb = load_workbook(workbook_path)
        try:
            ws = wb.active
            for row in ws.iter_rows(min_row=2, values_only=False):
                cell = row[1]
                if cell.value and normalize_chip_id(str(cell.value)) == chip_id:
                    return False, "ChipID 已存在，无需重复保存"
            ws.append((datetime.now().strftime("%Y-%m-%d %H:%M:%S"), chip_id, source))
            wb.save(workbook_path)
            wb.close()
            saved_rows = self.load_rows(workbook_path)
            if not any(item["chip_id"] == chip_id for item in saved_rows):
                raise RuntimeError("Excel 保存后未能回读到新写入的 ChipID")
            return True, "ChipID 已写入 Excel"
        finally:
            try:
                wb.close()
            except Exception:
                pass

    def update_chip_id(self, workbook_path: Path, row_number: int, chip_id: str, source: str) -> None:
        chip_id = normalize_chip_id(chip_id)
        wb = load_workbook(workbook_path)
        try:
            ws = wb.active
            for row_index in range(2, ws.max_row + 1):
                if row_index == row_number:
                    continue
                value = ws.cell(row=row_index, column=2).value
                if value and normalize_chip_id(str(value)) == chip_id:
                    raise ValueError("ChipID 已存在，不能重复")
            ws.cell(row=row_number, column=1, value=datetime.now().strftime("%Y-%m-%d %H:%M:%S"))
            ws.cell(row=row_number, column=2, value=chip_id)
            ws.cell(row=row_number, column=3, value=source)
            wb.save(workbook_path)
        finally:
            wb.close()

    def delete_row(self, workbook_path: Path, row_number: int) -> None:
        wb = load_workbook(workbook_path)
        try:
            ws = wb.active
            ws.delete_rows(row_number, 1)
            wb.save(workbook_path)
        finally:
            wb.close()


_BENCH_MODULE = None
_BENCH_MODULE_LOCK = threading.Lock()


def load_v2_bench_module():
    global _BENCH_MODULE
    with _BENCH_MODULE_LOCK:
        if _BENCH_MODULE is not None:
            return _BENCH_MODULE
        module_path = bundled_resource_root() / "tools" / "v2_test_bench.py"
        if not module_path.exists():
            module_path = ROOT_DIR / "tools" / "v2_test_bench.py"
        spec = importlib.util.spec_from_file_location("mass_tool_v2_test_bench", module_path)
        if spec is None or spec.loader is None:
            raise RuntimeError("无法加载 v2_test_bench.py")
        module = importlib.util.module_from_spec(spec)
        sys.modules[spec.name] = module
        spec.loader.exec_module(module)
        from test_tool.peripheral_safety import protect_bench
        protect_bench(module)
        _BENCH_MODULE = module
        return module


class AdbMonitor:
    def __init__(self, adb_path: Path) -> None:
        self.adb_path = adb_path
        self._bench = None
        self._module = None

    def start(self, transport_id: int, sample_rate: int = DEFAULT_SAMPLE_RATE) -> None:
        self.stop()
        self._module = load_v2_bench_module()
        self._bench = self._module.TestBench(str(self.adb_path), int(transport_id), sample_rate)
        self._bench.start()

    def stop(self) -> None:
        if self._bench is not None:
            self._bench.stop()
        self._bench = None

    def snapshot(self) -> dict:
        if self._bench is None:
            return {
                "running": False,
                "error": "监控未启动",
                "events": [],
                "cloud": {"stage_label": "空闲"},
            }
        return self._bench.snapshot()


class V2BenchServer:
    def __init__(self, adb_path: Path) -> None:
        self.adb_path = adb_path
        self._module = None
        self._bench = None
        self._server = None
        self._thread = None
        self.url: str | None = None

    def start(
        self,
        device: AdbDevice,
        sample_rate: int = DEFAULT_SAMPLE_RATE,
        host: str = "127.0.0.1",
        port: int = 8770,
    ) -> str:
        self.stop()
        if device.transport_id is None:
            raise ValueError("所选设备缺少 transport_id")
        module = load_v2_bench_module()
        bench = module.TestBench(str(self.adb_path), int(device.transport_id), sample_rate)
        bench.start()
        handler = type("MassToolBenchHandler", (module.Handler,), {})
        handler.bench = bench

        server = None
        last_error = None
        for candidate in (port, *range(port + 1, port + 11)):
            try:
                server = module.ThreadingHTTPServer((host, candidate), handler)
                break
            except OSError as exc:
                last_error = exc
        if server is None:
            bench.stop()
            raise RuntimeError(f"启动网页工作台失败：{last_error}")

        server.daemon_threads = True
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()

        self._module = module
        self._bench = bench
        self._server = server
        self._thread = thread
        self.url = f"http://{host}:{server.server_address[1]}/"
        return self.url

    def open_browser(self) -> str:
        if not self.url:
            raise RuntimeError("网页工作台尚未启动")
        webbrowser.open(self.url)
        return self.url

    def snapshot(self) -> dict:
        return self._bench.snapshot() if self._bench is not None else {}

    def stop(self) -> None:
        server, self._server = self._server, None
        bench, self._bench = self._bench, None
        thread, self._thread = self._thread, None
        self.url = None
        if server is not None:
            server.shutdown()
            server.server_close()
        if bench is not None:
            bench.stop()
        if thread is not None and thread.is_alive():
            thread.join(timeout=1.0)
