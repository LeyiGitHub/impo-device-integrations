"""Authenticated single-process Streamable HTTP endpoint for shared family events."""
import hashlib
import hmac
import json
import os
import re
import sqlite3
import uuid
from contextlib import closing
from datetime import datetime, timedelta
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from .family_calendar import Calendar, COMMANDS, field, spec

PATH = "/impo-family-calendar/mcp"
VERSIONS = ("2025-11-25", "2025-06-18", "2025-03-26")
WRITE = field("本次操作唯一编号；重试同一操作必须沿用")
REV = {"type": "integer", "minimum": 1, "description": "查询结果中的当前版本"}
TOOLS = {}
for name, item in COMMANDS.items():
    required = dict(item["required"])
    if name != "calendar.list":
        required["request_id"] = WRITE
    if name in ("calendar.update", "calendar.cancel"):
        required["version"] = REV
    TOOLS[name.replace(".", "_")] = spec(item["description"], required, dict(item["optional"]))
TOOLS["calendar_create"]["optional"].update({
    "assignee": field("受邀负责人的成员编号，可从 calendar_members 查询"),
    "weeks": {"type": "integer", "minimum": 1, "maximum": 52, "description": "连续每周次数，默认一次"},
})
TOOLS["calendar_update"]["optional"]["assignee"] = field("更换负责人并等待其本人确认")
TOOLS["calendar_respond"] = spec("本人接受或拒绝这一次分工", {
    "id": field("日程编号"), "version": REV, "request_id": WRITE,
    "answer": {"type": "string", "enum": ["accept", "decline"]},
})
TOOLS["calendar_members"] = spec("查看本家庭可邀请的成员编号", {})
TOOLS["calendar_create"]["description"] += "。返回保存结果；邀请状态仅表示等待答复，未发送个人通知。"

def schema(item):
    return {"type": "object", "properties": {**item["required"], **item["optional"]},
            "required": list(item["required"]), "additionalProperties": False}


def available_tools(members, actor):
    catalog = {name: {"description": item["description"], "inputSchema": schema(item)}
               for name, item in TOOLS.items()}
    if actor not in members:
        catalog.pop("calendar_respond")
    if not members:
        catalog.pop("calendar_members")
        for name in ("calendar_create", "calendar_update"):
            catalog[name]["inputSchema"]["properties"].pop("assignee")
        catalog["calendar_create"]["description"] = "添加一条或按周添加多条共享日程（上海时间）"
    return catalog


class Household:
    def __init__(self, path, members):
        self.calendar = Calendar(path)
        self.members = set(members)
        with closing(sqlite3.connect(self.calendar.path)) as db, db:
            db.executescript("""
              CREATE TABLE IF NOT EXISTS assignments (
                id TEXT PRIMARY KEY, version INTEGER NOT NULL, assignee TEXT,
                status TEXT NOT NULL, series TEXT);
              CREATE TABLE IF NOT EXISTS operation_receipts (
                actor TEXT, request_id TEXT, fingerprint TEXT, result TEXT,
                PRIMARY KEY(actor, request_id));
            """)

    def call(self, name, args, actor):
        tool = TOOLS[name]
        if not isinstance(args, dict) or tool["required"].keys() - args.keys():
            raise ValueError("缺少必要参数")
        properties = schema(tool)["properties"]
        for key, value in args.items():
            rule = properties.get(key, {})
            if rule.get("type") == "integer":
                if type(value) is not int or not rule["minimum"] <= value <= rule.get("maximum", 2**63-1):
                    raise ValueError("数字超出范围")
            elif rule.get("type") != "string" or not isinstance(value, str) or not value.strip() or len(value) > 512:
                raise ValueError("无效参数")
            if "enum" in rule and value not in rule["enum"]:
                raise ValueError("无效选项")
        if name == "calendar_members":
            return {"members": sorted(self.members), "identity": actor}
        args = dict(args)
        with closing(sqlite3.connect(self.calendar.path)) as db, db:
            db.row_factory = sqlite3.Row
            if name == "calendar_list":
                filters = Calendar.validate("calendar.list", args)
                rows = db.execute("""SELECT e.*, COALESCE(a.version,1) AS version, a.assignee,
                    COALESCE(a.status,'unassigned') AS status,a.series FROM events e
                    LEFT JOIN assignments a ON a.id=e.id WHERE e.start LIKE ? ORDER BY e.start,e.id""",
                    (filters.get("day","") + "%",))
                return {"events": [dict(row) for row in rows]}
            db.execute("BEGIN IMMEDIATE")
            request_id = args.pop("request_id")
            fingerprint = json.dumps([name, args], sort_keys=True)
            previous = db.execute("SELECT fingerprint,result FROM operation_receipts WHERE actor=? AND request_id=?",
                                  (actor,request_id)).fetchone()
            if previous:
                if previous[0] != fingerprint:
                    raise ValueError("请求编号已用于其他操作")
                return json.loads(previous[1])
            result = self.write(db, name, args, actor)
            db.execute("INSERT INTO operation_receipts VALUES (?,?,?,?)",
                       (actor,request_id,fingerprint,json.dumps(result)))
            return result

    def write(self, db, name, args, actor):
        assignee = args.pop("assignee", None)
        if assignee is not None and assignee not in self.members:
            raise ValueError("请选择本家庭成员")
        if name == "calendar_create":
            count = args.pop("weeks", 1)
            args = Calendar.validate("calendar.create", args)
            start = datetime.strptime(args["start"], "%Y-%m-%d %H:%M")
            series = uuid.uuid4().hex if count > 1 else None
            status = "pending" if assignee else "unassigned"
            events = []
            for week in range(count):
                event = Calendar.execute(db, "calendar.create", {
                    "title": args["title"], "start": (start + timedelta(weeks=week)).strftime("%Y-%m-%d %H:%M")})
                db.execute("INSERT INTO assignments VALUES (?,1,?,?,?)", (event["id"],assignee,status,series))
                events.append(dict(event,version=1,assignee=assignee,status=status,series=series))
            return {"events": events}
        eid = args["id"]
        if not db.execute("SELECT 1 FROM events WHERE id=?", (eid,)).fetchone():
            raise ValueError("未找到日程")
        db.execute("INSERT OR IGNORE INTO assignments VALUES (?,1,NULL,'unassigned',NULL)", (eid,))
        meta = dict(db.execute("SELECT * FROM assignments WHERE id=?", (eid,)).fetchone())
        if args.pop("version") != meta["version"]:
            raise ValueError("日程已变更，请重新查询")
        if name == "calendar_cancel":
            db.execute("DELETE FROM assignments WHERE id=?", (eid,))
            return Calendar.execute(db, "calendar.cancel", args)
        if name == "calendar_respond":
            if actor not in self.members or actor != meta["assignee"]:
                raise ValueError("只有受邀成员本人能确认或拒绝")
            meta["status"] = "accepted" if args["answer"] == "accept" else "declined"
        else:
            if len(args) > 1 or not assignee:
                values = Calendar.validate("calendar.update", args)
                Calendar.execute(db, "calendar.update", values)
            meta["assignee"] = assignee or meta["assignee"]
            if meta["assignee"] and (assignee or "start" in args or "title" in args):
                meta["status"] = "pending"
        meta["version"] += 1
        db.execute("UPDATE assignments SET version=:version,assignee=:assignee,status=:status WHERE id=:id",meta)
        event = dict(db.execute("SELECT * FROM events WHERE id=?", (eid,)).fetchone())
        return {**event, **meta}


class Handler(BaseHTTPRequestHandler):
    def reply(self, status, body=None):
        raw = json.dumps(body, ensure_ascii=False).encode() if body is not None else b""
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.send_header("Cache-Control", "no-store")
        if status == 401:
            self.send_header("WWW-Authenticate", "Bearer")
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):
        self.reply(200, {"ready": True}) if self.path == "/impo-family-calendar/healthz" else self.reply(405 if self.path == PATH else 404)

    def do_POST(self):
        if self.path != PATH:
            return self.reply(404)
        if self.headers.get("Origin") and self.headers["Origin"] != os.environ.get("CALENDAR_ORIGIN"):
            return self.reply(403)
        auth = self.headers.get("Authorization","")
        digest = hashlib.sha256(auth[7:].encode()).hexdigest() if auth.startswith("Bearer ") else ""
        identity = next((v for k,v in self.server.access.items() if hmac.compare_digest(k,digest)), None)
        if not identity:
            return self.reply(401)
        try:
            n = int(self.headers.get("Content-Length","0"))
            if not 0 < n <= 65536:
                return self.reply(413)
            req = json.loads(self.rfile.read(n))
        except (ValueError, RecursionError):
            return self.reply(400)
        if not isinstance(req,dict) or req.get("jsonrpc") != "2.0" or not isinstance(req.get("method"),str):
            return self.reply(400)
        version = self.headers.get("MCP-Protocol-Version")
        if version and version not in VERSIONS:
            return self.reply(400)
        method, params = req["method"], req.get("params",{})
        if "id" not in req:
            return self.reply(202)
        family, actor = identity
        household = self.server.families[family]
        catalog = available_tools(household.members, actor)
        response = {"jsonrpc":"2.0","id":req["id"]}
        if not isinstance(params,dict):
            response["error"] = {"code":-32602,"message":"Invalid params"}
        elif method == "initialize":
            v = params.get("protocolVersion")
            response["result"] = {"protocolVersion":v if v in VERSIONS else VERSIONS[0],
                "capabilities":{"tools":{}}, "serverInfo":{"name":"impo-family-calendar","version":"1.0"}}
        elif method == "ping":
            response["result"] = {}
        elif method == "tools/list":
            response["result"] = {"tools":[{"name":k,**v} for k,v in catalog.items()]}
        elif method == "tools/call" and isinstance(params.get("name"),str) and params["name"] in catalog:
            try:
                result = household.call(params["name"],params.get("arguments",{}),actor)
                msg, failed = json.dumps(result,ensure_ascii=False), False
            except (ValueError,OverflowError) as e:
                msg, failed = str(e), True
            except sqlite3.Error:
                msg, failed = "存储暂不可用，请用原请求编号重试", True
            response["result"] = {"content":[{"type":"text","text":msg}],"isError":failed}
        else:
            response["error"] = {"code":-32602 if method=="tools/call" else -32601,"message":"Unknown tool or method"}
        self.reply(200,response)


def serve():
    access = json.loads(os.environ["CALENDAR_ACCESS"])
    groups = {}
    for digest,(family,actor) in access.items():
        if not re.fullmatch("[a-f0-9]{64}",digest) or not re.fullmatch("[a-zA-Z0-9_-]{1,64}",family) or not actor:
            raise ValueError("invalid access configuration")
        members = groups.setdefault(family,set())
        if actor != "@shared":
            members.add(actor)
    server = ThreadingHTTPServer((os.getenv("CALENDAR_BIND","127.0.0.1"), int(os.getenv("PORT","8778"))),Handler)
    server.access = access
    server.families = {k:Household(Path(os.environ["CALENDAR_STATE"]) if k == os.getenv("CALENDAR_PRIMARY") else Path(os.environ["CALENDAR_STATE"])/k,v) for k,v in groups.items()}
    server.serve_forever()

if __name__ == "__main__":
    serve()
