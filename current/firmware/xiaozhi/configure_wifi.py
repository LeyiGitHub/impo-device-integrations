#!/usr/bin/env python3
"""Configure only the identified Cube's Wi-Fi through its existing USB console."""
import argparse
import getpass
import json
import os
import select
import subprocess
import sys
import termios
import time
import tty

from serial.tools.list_ports import comports

MAC = "30:ed:a0:ba:26:f4"


class Console:
    def __init__(self, port):
        owners = subprocess.run(["lsof", "-Fp", port], capture_output=True, text=True)
        if owners.returncode not in (0, 1) or owners.stdout.strip():
            raise RuntimeError("串口正被其他程序占用，请先关闭串口监视器，再运行本工具。")
        self.fd = os.open(port, os.O_RDWR | os.O_NOCTTY | os.O_NONBLOCK)
        self.pending = b""
        attrs = termios.tcgetattr(self.fd)
        attrs[2] &= ~termios.HUPCL
        termios.tcsetattr(self.fd, termios.TCSANOW, attrs)
        tty.setraw(self.fd, termios.TCSANOW)

    def close(self):
        os.close(self.fd)  # HUPCL stays disabled; do not reset the device.

    def send(self, line):
        data = (">" + line + "\n").encode("utf-8")
        if os.write(self.fd, data) != len(data):
            raise RuntimeError("串口写入未完整完成，已停止；不会自动重发。")

    def status(self, expected_last=None):
        # Drain stale console output, then request a fresh status. Raw logs are
        # never printed or saved, including SSID command echoes.
        self.pending = b""
        while select.select([self.fd], [], [], 0)[0]:
            if not os.read(self.fd, 8192):
                break
        self.send("status")
        deadline = time.monotonic() + 5
        while time.monotonic() < deadline:
            if not select.select([self.fd], [], [], .2)[0]:
                continue
            chunk = os.read(self.fd, 8192)
            if not chunk:
                raise RuntimeError("USB 已断开。")
            self.pending += chunk
            while b"\n" in self.pending:
                line, self.pending = self.pending.split(b"\n", 1)
                pos = line.find(b"@status ")
                if pos < 0:
                    continue
                try:
                    status = json.loads(line[pos + 8:])["device"]
                except (ValueError, KeyError, TypeError):
                    continue
                if expected_last and status.get("last") != expected_last + ": ok":
                    raise RuntimeError("设备未确认配置步骤，已停止；不会自动重发。")
                return status
            if len(self.pending) > 16384:
                self.pending = b""
        raise RuntimeError("设备状态读取超时，已停止；不会重新配对或自动重发配置。")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--status", action="store_true", help="只读状态，不设置 Wi-Fi")
    args = parser.parse_args()
    ports = [p.device for p in comports() if p.vid == 0x303A and p.pid == 0x1001
             and (p.serial_number or "").lower() == MAC]
    if len(ports) != 1:
        raise RuntimeError("没有唯一找到原来的小智，请用数据线连接它。")
    console = Console(ports[0])
    try:
        before = console.status()
        paired = before.get("link", {}).get("paired")
        print("设备：ImpoGadget-BA26F4；固件：", before.get("fw"))
        print("原绑定：", "保留" if paired else "未检测到")
        print("Wi-Fi：", before.get("wifi", {}).get("state"))
        if args.status:
            print("Impo：", before.get("link", {}).get("state"))
            return
        if not paired:
            raise RuntimeError("未检测到原绑定，停止改网，请先核查设备状态。")
        if not sys.stdin.isatty():
            raise RuntimeError("请在 Mac 终端中运行，密码只在本机交互输入。")
        ssid = input("新 Wi-Fi 名称（2.4 GHz）：")
        password = getpass.getpass("Wi-Fi 密码（输入时不显示）：")
        if not 1 <= len(ssid.encode()) <= 32 or len(password.encode()) > 64:
            raise RuntimeError("Wi-Fi 名称须为1–32字节，密码不能超过64字节。")
        if any(ord(c) < 32 or ord(c) == 127 for c in ssid + password):
            raise RuntimeError("名称和密码不能包含换行或控制字符。")
        for key, value in (("wifi.ssid", ssid), ("wifi.pass", password), ("wifi.connect", "")):
            console.send(key + ("=" + value if key != "wifi.connect" else ""))
            console.status(expected_last=key)
        password = ""
        print("Wi-Fi 配置已提交，正在检查连接（最多60秒）……")
        deadline = time.monotonic() + 60
        connected = False
        while time.monotonic() < deadline:
            status = console.status()
            if status.get("link", {}).get("paired") is not True:
                raise RuntimeError("绑定状态异常，请停止操作并反馈。")
            wifi = status.get("wifi", {})
            connected = wifi.get("state") == "connected" and wifi.get("ssid") == ssid
            if connected and status.get("link", {}).get("state") == "Online":
                print("成功：已连接新 Wi-Fi，Impo 在线，原绑定保留。")
                return
            time.sleep(2)
        if connected:
            print("已连接新 Wi-Fi，但 Impo 尚未上线；请反馈此结果。")
        else:
            print("尚未连接目标 Wi-Fi。请检查名称、密码和2.4 GHz信号；未清除原绑定。")
    finally:
        console.close()


if __name__ == "__main__":
    try:
        main()
    except KeyboardInterrupt:
        print("\n已停止。")
        sys.exit(130)
    except (RuntimeError, OSError) as error:
        print(str(error), file=sys.stderr)
        sys.exit(1)
