"""Undeployed core for per-turn routing and fresh device-idle evidence.

No USB, network, credential access or current-mode changes. Transport adapters
must authenticate device telemetry and supply side-effect-free transcription.
Never use an agent reply as transcription: that already executes a task.
"""
from dataclasses import dataclass
from .xiaoxin_names import normalize_impo_name
import re
import hashlib
import json
import sqlite3
import time


@dataclass(frozen=True)
class Decision:
    target: str
    reason: str


class TurnPolicy:
    def __init__(self, *, clock=time.monotonic, followup_seconds=45):
        self.clock = clock
        self.followup_seconds = followup_seconds
        self.impo_until = 0.0

    def decide(self, text):
        if not isinstance(text, str) or not text.strip():
            return Decision("unavailable", "transcription_required")
        text = re.sub(r"[\s，。！？、,:;!?（）()]", "", text).lower()
        # Verified ACK SenseVoice transcription of the product invocation.
        text = normalize_impo_name(text)
        if re.fullmatch(r"(?:你好小新|小新|请|麻烦你|帮我)?(?:退出(?:当前)?(?:聊天|对话)?|结束(?:聊天|对话)|停止(?:说话|聊天|对话)|再见|退下|拜拜)", text):
            self.impo_until = 0
            return Decision("device", "explicit_chat_exit")
        # A name inside a factual question, quotation or negation is not an
        # instruction to dispatch a task to that service.
        if any(s in text for s in ("不要找impo", "别找impo", "不要找应诺", "别找应诺",
                                    "不用impo", "不用应诺", "回到小新", "用原来的服务")):
            self.impo_until = 0
            return Decision("native", "explicit_native")
        if re.match(r"(?:不要|别|不用|不需要|无需).*(?:应诺|impo)", text):
            self.impo_until = 0
            return Decision("native", "explicit_native")
        invocation = re.search(r"^(?:你好)?(?:小新|你|请|麻烦|帮我)*(?:去找|去|找一下|找|问问|问一下|问|叫|让|看看|看下|查一下|到|在)(?:一下)?(?:应诺|impo)(?:那边|里面|那里)?.+", text)
        direct = re.match(r"(?:你好)?(?:小新|你|请|麻烦|帮我)*(?:应诺|impo)(?:帮我|帮忙|看看|查看|查询|查一下|打开|关闭|播放|哪些|多少台|有几台)", text)
        if invocation or direct:
            self.impo_until = self.clock() + self.followup_seconds
            return Decision("impo", "explicit_impo_invocation")
        # Only related followups inherit IMPO ownership. A new story/chat
        # request must not go to IMPO merely because it follows a device query.
        ordinary = re.search(r"讲.*故事|说.*笑话|唱.*歌|陪.*聊天|现在几点", text)
        followup = re.match(r"那|那么|它|他们|它们|刚才|刚刚|继续|还有|哪些设备|有几台|一共有|多少台|在线的|离线的|第[一二三四五六七八九十0-9]+|打开|关闭|关掉|开启|调大|调小", text)
        if not ordinary and followup and self.clock() < self.impo_until:
            self.impo_until = self.clock() + self.followup_seconds
            return Decision("impo", "bounded_impo_followup")
        self.impo_until = 0
        return Decision("native", "native_default")

    def finish(self):
        self.impo_until = 0


class IdleEvidence:
    """Only current-connection, increasing-sequence, fresh hardware reports.

    A server TTS stop or a gateway 'ready' phase cannot establish hardware idle.
    The firmware adapter must report its actual capture/player/FSM state.
    """
    def __init__(self, *, clock=time.monotonic, max_age=5):
        self.clock, self.max_age = clock, max_age
        self.connection = None
        self.seq = -1
        self.report = None
        self.received_at = None

    def connect(self, connection):
        self.connection, self.seq = connection, -1
        self.report = self.received_at = None

    def disconnect(self):
        self.connect(None)

    def invalidate(self):
        self.report = self.received_at = None

    def update(self, connection, report):
        if not isinstance(report, dict) or self.connection is None or connection != self.connection:
            return False
        seq = report.get("seq")
        if type(seq) is not int or seq <= self.seq:
            return False
        if (report.get("fsm") not in {"idle", "listening", "thinking", "speaking", "sleep"}
                or type(report.get("recording")) is not bool
                or type(report.get("playing")) is not bool):
            return False
        self.seq, self.report, self.received_at = seq, dict(report), self.clock()
        return True

    def status(self):
        if (self.connection is None or self.report is None
                or self.clock() - self.received_at > self.max_age):
            return "unknown"
        if (self.report["fsm"] == "idle" and not self.report["recording"]
                and not self.report["playing"]):
            return "idle"
        return "busy"


class TurnRouter:
    """Transcribe before invoking exactly one task backend; no task fallback."""
    def __init__(self, transcribe, native, impo, *, policy=None, local=None):
        self.transcribe, self.native, self.impo = transcribe, native, impo
        self.policy = policy or TurnPolicy()
        self.local = local

    async def run(self, audio):
        text = await self.transcribe(audio)
        decision = self.policy.decide(text)
        if decision.target == "unavailable":
            return {"ok": False, "error": "route_unavailable", "task_dispatched": False}
        if decision.target == "device":
            if self.local is None:
                return {"ok": False, "error": "local_exit_handler_required", "task_dispatched": False}
            return {"target": "device", "reason": decision.reason, "result": await self.local(text)}
        backend = self.native if decision.target == "native" else self.impo
        # Native adapters replay the original Opus/control stream and retain
        # native display/emotion/MCP messages. IMPO adapters use its own pairing.
        result = await backend(audio, text)
        return {"target": decision.target, "reason": decision.reason, "result": result}


class PushQueue:
    """Durable acceptance; no dispatch without fresh authenticated device idle.

    A claimed command is never automatically replayed after a process restart.
    Written-to-socket is deliberately not labelled physical completion.
    """
    def __init__(self, path, idle, *, allowed_commands, clock=time.time, capacity=16):
        self.db = sqlite3.connect(path)
        self.idle, self.allowed, self.clock, self.capacity = idle, set(allowed_commands), clock, capacity
        self.db.execute("CREATE TABLE IF NOT EXISTS pushes (id TEXT PRIMARY KEY, digest TEXT, kind TEXT, payload TEXT, deadline REAL, state TEXT)")
        self.db.execute("UPDATE pushes SET state='unknown' WHERE state='claimed'")
        self.db.commit()

    def enqueue(self, key, kind, payload, *, ttl=30):
        if kind not in self.allowed or not 0 < ttl <= 300:
            raise ValueError("unsupported_push_or_deadline")
        raw = json.dumps(payload, sort_keys=True, separators=(",", ":"), allow_nan=False)
        if len(raw.encode()) > 8192:
            raise ValueError("push_payload_too_large")
        digest = hashlib.sha256((kind + "\0" + raw).encode()).hexdigest()
        previous = self.db.execute("SELECT digest,state FROM pushes WHERE id=?", (key,)).fetchone()
        if previous:
            if previous[0] != digest:
                raise ValueError("push_id_conflict")
            return {"id": key, "state": previous[1], "duplicate": True}
        self.db.execute("UPDATE pushes SET state='expired' WHERE state='queued' AND deadline<=?", (self.clock(),))
        count = self.db.execute("SELECT count(*) FROM pushes WHERE state IN ('queued','claimed')").fetchone()[0]
        if count >= self.capacity:
            raise ValueError("push_queue_full")
        self.db.execute("INSERT INTO pushes VALUES (?,?,?,?,?,?)", (key, digest, kind, raw, self.clock() + ttl, "queued"))
        self.db.commit()
        return {"id": key, "state": "queued", "executed": False}

    def claim(self, *, foreground_busy):
        self.db.execute("UPDATE pushes SET state='expired' WHERE state='queued' AND deadline<=?", (self.clock(),))
        self.db.commit()
        if foreground_busy or self.idle.status() != "idle":
            return None
        if self.db.execute("SELECT 1 FROM pushes WHERE state='claimed'").fetchone():
            return None
        row = self.db.execute("SELECT id,kind,payload FROM pushes WHERE state='queued' ORDER BY rowid LIMIT 1").fetchone()
        if row is None:
            return None
        self.db.execute("UPDATE pushes SET state='claimed' WHERE id=? AND state='queued'", (row[0],))
        self.db.commit()
        return {"id": row[0], "kind": row[1], "payload": json.loads(row[2])}

    def finish(self, key, state):
        if state not in {"written_to_socket", "device_acknowledged", "unknown", "interrupted", "failed"}:
            raise ValueError("unsupported_push_receipt")
        self.db.execute("UPDATE pushes SET state=? WHERE id=? AND state='claimed'", (state, key))
        self.db.commit()

    def close(self):
        self.db.close()
