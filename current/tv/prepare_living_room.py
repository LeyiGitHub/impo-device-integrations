"""Prepare the dedicated display product; device pairing requires verified ADB identity."""
from pathlib import Path
import json
import subprocess
import os

from impo_devices.authorize import DEFAULT_API, save_private

ROOT = Path(__file__).resolve().parents[1]
STATE = ROOT / ".impo-devices/oneplus-living-room"
PRODUCT_NAME = "Impo OnePlus Living Room Display"


def call(method, path, body=None):
    key = json.loads((ROOT / ".impo-devices/ls26-developer-key.json").read_text())["token"]
    args = ["curl", "-sS", "--compressed", "--connect-timeout", "8", "--max-time", "60",
            "--proxy", os.environ.get("IMPO_SETUP_PROXY", "http://127.0.0.1:7897"), "-K", "-", "-X", method,
            DEFAULT_API + path, "-w", "\n%{http_code}"]
    config = 'header = "Authorization: Bearer ' + key + '"\n'
    # Credentials use stdin; a private temporary file keeps the body off argv.
    if body is not None:
        args += ["-H", "Content-Type: application/json", "--data-binary", "@-"]
        # curl config and request body need separate streams: a private file carries the body.
        import tempfile
        with tempfile.TemporaryDirectory() as temp:
            data = Path(temp) / "body.json"
            data.write_text(json.dumps(body, ensure_ascii=False))
            data.chmod(0o600)
            args[-1] = "@" + str(data)
            result = subprocess.run(args, input=config, text=True, capture_output=True)
    else:
        result = subprocess.run(args, input=config, text=True, capture_output=True)
    raw, _, status = result.stdout.rpartition("\n")
    if result.returncode or not status.isdigit():
        raise RuntimeError("Cloud result uncertain; inspect saved state before retrying")
    value = json.loads(raw)
    save_private(STATE / "last-api-response.json", {"method": method, "path": path,
                                                  "status": int(status), "response": value})
    if int(status) not in {200, 201}:
        raise RuntimeError("Cloud API HTTP " + status)
    return value


def main():
    rows = call("GET", "/gadget-products")["products"]
    found = [p for p in rows if p["name"] == PRODUCT_NAME]
    if not found:
        call("POST", "/gadget-products", {"name": PRODUCT_NAME})
        rows = call("GET", "/gadget-products")["products"]
        found = [p for p in rows if p["name"] == PRODUCT_NAME]
    if len(found) != 1:
        raise RuntimeError("Dedicated product must be unique")
    product = found[0].get("id") or found[0]["productId"]
    manifest = json.loads((ROOT / "config/mitv-direct.manifest.json").read_text())
    manifest.pop("product")
    manifest["minFirmware"] = "0.9.3"
    manifest["commands"].extend(json.loads((ROOT / "tv/direct/capabilities.json").read_text()))
    manifest["systemPrompt"] = (
        "客厅电视，由 OnePlus 8 Android 手机运行 IMPO 大屏并向外接显示器输出画面。"
        "优先用 device.health 确认实际型号、Android 版本及在线状态。"
        "命令控制大屏应用，不提供显示器物理电源、输入源、电视调谐器或付费平台控制。"
        "仅在用户要求时显示图片。display.show_url 使用公开 HTTPS 图片直链；"
        "downloading 仅表示受理，用 device.health 核对同一 last_url_request_id 和 last_url_state。"
        "image_assigned 表示应用已设置图片，外接屏实际效果需现场确认；"
        "queued_for_display 表示需要打开 IMPO 大屏；dismissed 后不自动重投。"
        "超时先查询原请求，不重复投送或播报。speaker.say 播放短句，声音由手机当前音频路由输出。"
        "播报前可用speaker.status检查系统媒体音量；audio_muted明确表示没有开始播放，不是执行未知。speaker.volume改变手机系统媒体音量，必须先有用户明确要求或授权，不擅自取消静音。"
        "speaker.say返回playback_started只表示起播，speaker.status以同一request_id回读playing/completed/failed/interrupted。未知结果先查状态，不重复播报。"
        "video.play_url 支持公开 HTTPS MP4 短片，最大32 MiB；不支持任意视频网站页面或直播。"
        "video.status 核对同一 playback_id，playing 表示播放器开始呈现，completed 才能衔接后续设备。"
        "stopped 或 failed 时停止联动。"
        "家庭首页使用 home.update 写入最多8张信息卡片，home.status 读回内容和更新时间；"
        "首页只展示用户的真实留言或有来源的信息；不自动创建功能介绍、使用教程、欢迎卡或重复IMPO操作提示。空首页可以留空，不编造内容来填充。"
        "日常交互全部通过IMPO，不要求用户点击这台安卓主机。手机只负责执行、显示和音频输出。"
        "用户只修改一张卡片时，先读取home.status并保留其他卡片，再完整更新。home.control可翻动首页内容，无需手机触控。"
        "天气或日程必须有实际数据来源，不编造用户安排。home.show 返回首页。"
        "首页卡片只负责展示信息，home.update不等于创建定时提醒或日程自动化。"
        "gallery.start 轮播最多30张公开HTTPS图片或已导入照片，省略items可使用已保存的相册；"
        "gallery.control 支持暂停、继续、前后翻页、指定页和停止；页码从1开始。"
        "私人照片使用gallery.add_photo传入当前任务中真实JPEG字节，返回的asset:来源可用于相册和故事；gallery.assets列出已保存照片。"
        "无法取得用户提供照片的字节时如实说明，不能编造base64或把私有照片伪装成公开URL，也不以要求用户点击手机来代替IMPO操作。"
        "story.load 保存带标题、文字及可选图片的图文故事，story.control 翻页，story.status 核对图片加载结果。"
        "长文字使用story.control的text_next/text_previous/text_top滚动当前页，story.status回读text_scroll_y和text_scroll_max；不要求触屏。"
        "故事图片与文字必须对应：先理解用户给定图片再编配文字，或先写故事再查找并实际验证合适图片。没有匹配图片时保留纯文字页，不用不相关照片凑数。"
        "图文故事不自动发声或控制其他设备；明确要求旁白时才调度已授权的真实设备，确认当前页已就绪再叙述。"
        "媒体优先使用 media.play 播放公开HTTPS音频或MP4队列，每项最大32MiB；"
        "media.status 保存的 playback_id 必须原样交给 media.control，支持暂停、继续、停止、前后切换、进度和播放器音量。"
        "已有播放先查询，必要时明确停止再启动新的；不补发未知播放。"
        "针对客厅电视的问答需要打断其媒体时，先读media.status并用原编号pause，再回答；回答后保持暂停，用户明确要求继续时才resume。"
        "此设备收到speaker.say会暂停自己的媒体，但不监听所有账号对话，也不因无关聊天自行行动。"
        "音频播放不切换当前画面，保留已推送图片、首页或图文页；音频中推送新图不停止音频。用户未要求换图或切屏时不自动清空图片或回首页。"
        "media.show对音频保留当前画面，对视频显示视频页，不恢复播放。视频需要应用前台，音频可在前台服务下运行；media.status的display_mode可回读实际画面模式。"
        "不把手机界面按钮当作正常流程；需要继续、翻页、退出、调整进度时调用对应正式命令。"
        "单张图片成功、相册image_assigned、播放器playing和最终completed分别确认，不把软件回执当作外接屏或声音的现场确认。"
    )
    path = "/gadget-products/" + product
    output = {"product": product, **manifest}
    (ROOT / "config/oneplus-living-room.manifest.json").write_text(
        json.dumps(output, ensure_ascii=False, indent=2) + "\n")
    preview = call("POST", path + "/manifests/preview", manifest)
    if not preview.get("instructions"):
        raise RuntimeError("Missing manifest preview")
    existing = call("GET", path)["manifests"]["dev"]
    if not any(all(m.get(k) == v for k, v in manifest.items()) for m in existing):
        call("PUT", path + "/manifests/dev", manifest)
    existing = call("GET", path)["manifests"]["dev"]
    verified = [m for m in existing if all(m.get(k) == v for k, v in manifest.items())]
    if not verified:
        raise RuntimeError("Manifest readback mismatch")
    state_path=STATE / "prepared.json"
    prepared=json.loads(state_path.read_text()) if state_path.exists() else {"paired":False}
    if prepared.get("product_id",product)!=product:raise RuntimeError("Prepared identity belongs to another product")
    prepared.update(product_id=product,display_name="客厅电视",manifest_revision=verified[-1].get("revision"))
    save_private(state_path, prepared)
    print(json.dumps({"product_id": product, "manifest_verified": True,
                      "commands": len(manifest["commands"]), "paired": prepared["paired"]}))


if __name__ == "__main__":
    main()
