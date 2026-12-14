"""Single-household calendar. Start with python -m impo_devices.family_calendar --help."""
import argparse
import asyncio
from contextlib import closing
from datetime import date, datetime
import json
import os
from pathlib import Path
import sqlite3
import uuid


def field(description):
    return {"type": "string", "description": description}


TITLE = field("日程标题")
START = field("上海时间，格式 YYYY-MM-DD HH:MM")
ID = field("calendar.list 或 create 返回的日程 id")
DAY = field("上海日期 YYYY-MM-DD，省略则列出全部")


def spec(description, required, optional=None):
    return {"description": description, "required": required, "optional": optional or {}}


COMMANDS = {
    "calendar.create": spec("添加一条家庭日程", {"title": TITLE, "start": START}),
    "calendar.list": spec("按时间顺序查看家庭日程", {}, {"day": DAY}),
    "calendar.update": spec("按编号改期或改名，至少提供一项", {"id": ID}, {"title": TITLE, "start": START}),
    "calendar.cancel": spec("取消指定日程", {"id": ID}),
}


class Calendar:
    def __init__(self, directory):
        directory.mkdir(mode=0o700, parents=True, exist_ok=True)
        self.path = directory / "calendar.sqlite3"
        with closing(sqlite3.connect(self.path)) as db, db:
            db.execute("CREATE TABLE IF NOT EXISTS events (id TEXT PRIMARY KEY, title TEXT NOT NULL, start TEXT NOT NULL)")

    def run(self, command, params, timeout_ms=None):
        try:
            args = self.validate(command, params)
            with closing(sqlite3.connect(self.path)) as db, db:
                db.row_factory = sqlite3.Row
                result = self.execute(db, command, args)
            return {"ok": True, "payload": result}
        except (ValueError, sqlite3.Error) as exc:
            return {"ok": False, "error": str(exc)}

    @staticmethod
    def validate(command, params):
        if command not in COMMANDS or not isinstance(params, dict):
            raise ValueError("无效日历命令")
        schema = COMMANDS[command]
        required = set(schema["required"])
        if required - params.keys() or params.keys() - (required | schema["optional"].keys()):
            raise ValueError("日历参数不完整或含未知字段")
        if any(not isinstance(v, str) or not v.strip() for v in params.values()):
            raise ValueError("参数必须为非空文字")
        args = {k: v.strip() for k, v in params.items()}
        if "start" in args:
            fmt = "%Y-%m-%d %H:%M"
            if datetime.strptime(args["start"], fmt).strftime(fmt) != args["start"]:
                raise ValueError("时间格式应为 YYYY-MM-DD HH:MM")
        if "day" in args:
            args["day"] = date.fromisoformat(args["day"]).isoformat()
        if command == "calendar.update" and args.keys() == {"id"}:
            raise ValueError("请提供新的标题或时间")
        return args

    @staticmethod
    def execute(db, command, args):
        if command == "calendar.list":
            rows = db.execute("SELECT * FROM events WHERE start LIKE ? ORDER BY start, id",
                              (args.get("day", "") + "%",))
            return {"events": [dict(row) for row in rows]}
        if command == "calendar.create":
            args["id"] = uuid.uuid4().hex
            db.execute("INSERT INTO events VALUES (:id, :title, :start)", args)
        elif command == "calendar.cancel":
            if not db.execute("DELETE FROM events WHERE id = :id", args).rowcount:
                raise ValueError("未找到该日程")
            return {"cancelled": args["id"]}
        else:
            db.execute("UPDATE events SET title=COALESCE(:title,title), start=COALESCE(:start,start) WHERE id=:id",
                       {"title": None, "start": None, **args})
        row = db.execute("SELECT * FROM events WHERE id=:id", args).fetchone()
        if row is None:
            raise ValueError("未找到该日程")
        return dict(row)


def main():
    parser = argparse.ArgumentParser(description="家庭日历（上海时间），每个家庭使用独立状态目录")
    parser.add_argument("--state-dir", type=Path, required=True)
    parser.add_argument("action", choices=["serve", *COMMANDS])
    parser.add_argument("params", nargs="?", default="{}", help="日历命令的 JSON 参数")
    opt = parser.parse_args()
    directory = opt.state_dir.resolve()
    calendar = Calendar(directory)
    if opt.action == "serve":
        os.environ["IMPOGADGET_STATE_DIR"] = str(directory)
        from .sdk import sdk_imports
        config, *_ = sdk_imports()
        from impogadget import service
        from impogadget.identity import Identity
        identity = config.load_json(config.IDENTITY_FILE) or {}
        if not identity.get("mac") or not config.load_json(config.PAIRING_FILE):
            parser.error("请先用独立的家庭日历 Gadget 身份完成配对，并指定其状态目录")
        service.COMMAND_SPECS = COMMANDS
        async def serve():
            await service.Service(identity=Identity(identity["mac"]), executor=calendar,
                                  sdk_token=config.sdk_token(), display_name="家庭日历").run()
        asyncio.run(serve())
    else:
        result = calendar.run(opt.action, json.loads(opt.params))
        print(json.dumps(result, ensure_ascii=False))
        return int(not result["ok"])


if __name__ == "__main__":
    raise SystemExit(main())
