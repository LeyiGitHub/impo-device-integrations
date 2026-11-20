# arcs-mini ADB 开发调试命令手册

本机为 **Windows + WSL** 混合环境：固件在 WSL 里用 Linux 工具链编译，adb 用
Windows 侧的 `adb.exe`（WSL 内未装 linux adb，也看不到 USB）。板子是 ListenAI
LS26，通过 adb 进 RTOS shell 调试、通过 recovery 烧录。

- 项目根：`E:\work\zhiwan\arcs-mini\arcs_mini_duoji`（WSL 内 `/mnt/e/work/zhiwan/arcs-mini/arcs_mini_duoji`）
- 项目自带 adb：`tools/adb/adb.exe`

---

## 0. 快速上手（最常用三条）

```bash
# 在 Windows Git Bash / CMD 下, 项目根目录:
tools\adb\adb.exe devices                      # 确认设备在线
tools\adb\adb.exe shell "car cfg show"         # 进板子 shell 跑一条命令

# 编译 + 烧录 app(在 WSL 内, 见第 3/4 节)
```

---

## 1. 设备连接

```bash
adb devices                 # 列出设备; 有一行 "xxxxx    device" 即在线
adb kill-server             # 设备状态乱了先杀
adb start-server            # 再起
adb reboot                  # 重启板子
adb get-state               # 查看状态(device/recovery/offline)
```

- 板子正常运行时是普通模式（`device`）。
- 烧录时脚本会把它切到 recovery（显示为 `BOOT-xxxx`）。
- **设备掉线排查**：USB 线是否松、板子/舵机外部供电是否在、重连后等约 15s 启动。

---

## 2. 板子 Shell 调试（RTOS letter-shell）

板子跑的是 letter-shell，`adb shell "命令"` 可直接下发一条命令。

```bash
# 舵机层(L1)
adb shell "servo 1 400"          # 1 号舵机(左前)转 400 dps(±1000, 正=逆时针)
adb shell "servo us 1 1000"      # 直接输出 1000us 脉宽(500-2500, 1500=停)
adb shell "servo stop"           # 停全部舵机

# 小车运动(L2) —— 即时动作(默认 low)
adb shell "car fwd"              # 前进
adb shell "car back high"        # 后退高速
adb shell "car strafel"          # 左平移
adb shell "car spinl"            # 原地左转
adb shell "car fl 30 low"        # 斜向左前 30度 低速
adb shell "car stop"

# 小车运动(L2) —— 定距(mm) / 定角(度), 到时自动停
adb shell "car fwdmm 200 low"        # 前进 200mm
adb shell "car strafelmm 150 low"    # 左平移 150mm
adb shell "car flmm 200 45 low"      # 斜向左前 45度 走 200mm
adb shell "car spinldeg 90 low"      # 原地左转 90度

# 标定(运行期临时, 重启复位为源码默认值)
adb shell "car cfg show"                 # 打印全部标定值
adb shell "car cfg strafe_low 51"        # 平移低速 mm/s
adb shell "car cfg diag_low 68"          # 斜向低速 mm/s
adb shell "car cfg diag_yaw 100"         # 斜向偏航补偿(千分比)
adb shell "car cfg strafe_yaw 100"       # 平移偏航补偿
```

> **要点**：`car cfg` 改的值只在 RAM，**重启就丢**。标定收敛后必须写回
> `apps/arcs-mini/services/car_motion.c` 顶部的 `*_DEFAULT` 宏，再重新编译烧录。
> shell 命令全集见 `xiaoche_car_api.md`。

**抓日志/看回显**（Windows 终端有时把长行截断或混入启动日志缓冲）：

```bash
# 过滤关心的行
adb shell "car cfg show" | grep "car cfg:"
# 去掉 NUL、把 \r 转 \n 再看(WSL/Git Bash)
adb shell "car cfg show" | tr -d '\000' | tr '\r' '\n' | tail -5
```

---

## 3. 编译固件（WSL 内）

Windows 版工具链缺失，用 WSL 里的 Linux 工具链。**增量编译**用 ninja 最快：

```bash
wsl -e bash -lc "cd /mnt/e/work/zhiwan/arcs-mini/arcs_mini_duoji && \
  ~/.listenai/listenai-tools/ninja/ninja -C build"
```

**全量/首次构建**（`build.sh` 是 CRLF，需先转 LF，并手动指定 SDK 路径）：

```bash
wsl -e bash -lc '
  export LISTENAI_TOOLS_PATH=~/.listenai/listenai-tools
  export NUCLEI_TOOLCHAIN_PATH=~/.listenai/gcc
  export ARCS_BASE=/mnt/e/work/zhiwan/arcs-mini/arcs_mini_duoji/arcs-sdk
  cd /mnt/e/work/zhiwan/arcs-mini/arcs_mini_duoji
  sed "s/\r$//" build.sh > /tmp/build_lf.sh
  bash /tmp/build_lf.sh -S ./apps/arcs-mini -C
'
```

- 产物在 `build/`：`arcs-mini.bin`（app 分区）、`arcs-mini.combined.hex`、`arcs-mini-vX.Y.Z.ota.txz`。
- 编译成功标志：末尾出现 `Generating combined hex: .../arcs-mini.combined.hex`。
- **两个坑**：① `build.sh` CRLF → 必须 `sed 's/\r$//'` 转 LF；② 临时脚本在 `/tmp`
  找不到 SDK → 必须 `export ARCS_BASE` 指向项目内 `arcs-sdk`。
- PSRAM/SRAM/WIFI_RAM 已接近上限，加功能留意空间。

---

## 4. 烧录固件（WSL 内跑脚本，借 Windows adb）

app 迭代（只改了 app、没动 boot/资源分区）用 **app 模式**最快，只推
`build/arcs-mini.bin` → app 分区 `/RAW/NAND/600000`：

```bash
wsl -e bash -lc "cd /mnt/e/work/zhiwan/arcs-mini/arcs_mini_duoji && \
  sed 's/\r$//' adb_download.sh > adb_download.lf.sh && chmod +x adb_download.lf.sh && \
  ADB_CMD='/mnt/c/Windows/adb.exe' bash adb_download.lf.sh app; \
  rm -f adb_download.lf.sh"
```

烧录模式（脚本第一个位置参数）：

| 模式 | 范围 | 用途 |
|------|------|------|
| `app` | 只烧 `arcs-mini.bin` → app 分区 | 日常改代码迭代（最快最安全） |
| `default` | 资源 + app | 改了 tone/emoji/respak 等资源 |
| `boot` | 全量 + `upgrade enter` | 首刷或改了 boot |

- 成功标志：`全部设备烧录完成`，每台显示 `[OK] BOOT-xxxx`。
- app 烧录约 40 余秒（3MB @ 0.1MB/s），完成后设备自动重启。
- **三个坑**：
  1. `adb_download.sh` CRLF → 必须 `sed 's/\r$//'` 转 LF 再 `bash` 跑。
  2. 脚本靠**自身目录**向上找仓库根 → 转出的 LF 脚本必须放**仓库根目录**（不能放 `/tmp`，否则报「无法定位仓库根目录」）。
  3. WSL 无 linux adb → 用 `ADB_CMD` 指向 Windows adb.exe（脚本也会自动去借）。
- 烧录地址由 `res/arcs-mini/partition_table.json` 决定，app 固定 `0x600000`。

---

## 5. 常见问题

| 现象 | 原因 / 处理 |
|------|-------------|
| `adb devices` 为空 | USB 松 / 断电 / 未装驱动；`adb kill-server && adb start-server` 重来 |
| `servo`/`car` 变 `Command not Found` | 联网触发 OTA 覆盖了自定义固件；**重烧 app 即可**（不用重编） |
| WSL 跑 `.sh` 报 `$'\r'` | CRLF 行尾，先 `sed 's/\r$//'` 转 LF |
| 烧录报「无法定位仓库根目录」 | LF 临时脚本放错位置，必须放仓库根 |
| shell 回显混入大段启动日志 | letter-shell 特性；用 `tr -d '\000' | tr '\r' '\n'` 过滤 |
| 长配置行被截断看不到末尾 | 终端宽度限制；`car cfg show` 分字段 grep（如 `grep -o "diag_yaw=[0-9]*"`） |

---

## 6. 相关文档

- `xiaoche_car_api.md` — 小车三层接口与全部 shell 命令
- `adb_download.sh --help` — 烧录脚本完整参数与环境变量
- `lianxian.txt` — 舵机接线色对照
