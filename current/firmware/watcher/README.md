# SenseCAP Watcher → IMPO

本机为 Seeed SenseCAP Watcher，USB 序列号 `56D5020723`，ESP32-S3 MAC `8c:bf:ea:8f:3a:2c`，32 MiB Flash / 8 MiB PSRAM。ESP32 串口为 `/dev/cu.usbmodem56D50207233`；尾号 `1` 的另一通道连接 Himax，本次没有写入它。

## 当前交付

已完成原固件完整双份备份、原生 IMPO 0.1.2 刷写、手机本人账号配对，并在重启后确认 `paired=true`、Link `Online`、chat `Connected`。设备使用 Wi-Fi 直接连接 IMPO，经官方中国大陆入口 `gadget.itoy.cn:9443`，TLS 名称为 `gw.itoy.cn`，不需要 Mac 运行中转服务。尚未完成拔掉 Mac 后的独立供电实测。

当前使用官方 SDK `90d1fbd5939f00eadd3f867d9cf7c15f779a7065`，独立源码目录 `.impo-devices/watcher/impo-gadget-sdk-current`，ESP-IDF 6.0.1。当前应用 SHA256 为 `8f554555a278eb40e38f2b1ea48da38a75ad134bbcd7c5c42c151e025b6c4ac5`。目标构建/配置检查通过，SDK 主机测试 269 项，268 通过、1 跳过。

用户已确认“现在可以开始对话了”播报完整清楚，按住滚轮录音并松开后能清楚回复，屏幕“IMPO 已连接”中文正常。对应日志确认 4.06 秒录音、17,060 bytes AAC 请求、1 条完整回复及 21.00 秒回复音频，首次回复音频在松开后约 11.4 秒开始。这是单轮功能验收，不是延迟或长期稳定性基准。音量已设为 60%。触摸、图片直链和动画切换尚未逐项验收；启动阶段出现过触摸 I2C 读失败，尚未做触摸排查。摄像头在原小智固件中出现 `Failed to set sensor`，在 IMPO 0.1.0 中返回 `Himax camera did not respond`，所以 0.1.1 明确关闭摄像头并从可用清单移除。没有刷写 Himax 或声称视觉识别已可用。

## 能力与版本边界

当前板级描述声明 9 条设备命令：`display.show_text`、`avatar.cheer`、`speaker.set_volume`、`speaker.stop`、`speaker.status`、`speaker.play`、`speaker.play_url`、`display.draw_url`、`display.show_animation`；加上平台的 `device.health` 为 10 条。声明和构建支持不代表每条已实物验收。

当前固件通过设备描述注册自己，不嵌入产品 UUID。早期开发 API 产品记录 `276dbbc1-82f6-45b5-b5c3-a8c0153a7b8a` 保留，0.1.1 dev 清单已独立读回核对 10 条命令；它不替代当前设备自描述或手机绑定。没有发布生产产品。

网关提供虚拟 `speaker.say`，准备好音频后调用设备 `speaker.play`。当前固件没有旧版的 `speaker.say`、`speaker.beep`、`voice.configure` 或拍照命令。不能用旧版 `/tts` 请求失败来判断新版播放结果。语音输入采用 AAC-LC；按住滚轮说话再释放，原小智“你好小鑫”唤醒词不保留。已关闭离线/未确认录音自动重发，避免旧录音恢复网络后占用语音任务。

本机没有电机，不能转头或环视；Himax 端侧模型、SD/Grove 和环境传感器未接入。续航未测。

## 完整备份与恢复

两份完整原小智备份均为 33,554,432 bytes：

- `.impo-devices/watcher/backups/stock-20261127-01/full-flash.bin`
- `/Users/wyg/Documents/ChatGPT/device-inspections/20261127-56D5020723/original-backup/full-flash.bin`

SHA256：`7a06de7d2102260d4ef97b2a86569ebed39b378a243c8c0aea0b9622485afd2a`。设备与本机全片 MD5：`2e52ca66baf008cbf3532c5f32ec1ce1`。128 个 256 KiB 块逐一用设备摘要验证，另做独立全片设备 MD5 和原配置分区比对；两份均设为只读。备份包含原配置与凭据，存放于 Git 忽略的私有目录，不应上传。

原分区表位于 `0x8000`：nvs `0x9000/0x4000`、otadata `0xd000/0x2000`、phy_init `0xf000/0x1000`、ota_0 `0x20000/0x3f0000`、ota_1 `0x410000/0x3f0000`、assets `0x800000/0x800000`。本机没有通用文档示例中的 nvsfactory 条目；全片备份覆盖未分区的 16–32 MiB 区域。原镜像头声明 16 MiB，物理芯片实际 32 MiB。

完整恢复尚未演练，恢复会覆盖当前 IMPO 设置。先核对文件哈希、设备 MAC、供电和串口无人占用，再以备份时使用的 esptool 5.1 和 CH342 pacing 恢复：

```sh
.impo-devices/xiaozhi/tooling/venv/bin/python \
  .impo-devices/watcher/impo-gadget-sdk-current/esp32/tools/impo/paced_esptool.py \
  --chip esp32s3 -p /dev/cu.usbmodem56D50207233 -b 115200 \
  --before default-reset --after hard-reset write-flash \
  --flash-mode keep --flash-freq keep --flash-size keep \
  0x0 .impo-devices/watcher/backups/stock-20261127-01/full-flash.bin
```

恢复后须独立检查设备全片 MD5、原版本、启动和真实功能。备份验证通过不等于恢复已实测。

## 可复现构建与后续升级

```sh
bash firmware/watcher/build-local.sh
bash firmware/watcher/run-host-tests.sh
```

`install_runtime.py` 核验源压缩包哈希与 commit，应用 `runtime.patch` 中的 Watcher 描述嵌入及可选录音重发配置。板级引脚沿用官方实现。配置启用中文字体，关闭摄像头、OTA、网络隧道及不可逆 eFuse 加密写入；云链路仍使用 TLS 与 Noise 加密。配置检查拒绝错误芯片、Flash 容量、分区或缺少设备描述的镜像。

0.1.0 → 0.1.1 已采用应用区单独升级，只写 `0x20000`。升级前保存了已配对的 NVS、otadata、product-data，写入后分别比较设备 MD5，三者均未变化，并捕获了 60 秒启动，未见 panic 或反复重启。`upgrade.py` 固定核对上述目标与备份，拒绝覆盖已有证据目录。将来改动版本须先更新它的版本/构建门禁；不要直接重用旧证据目录。

`flash.py` 是首次从小智迁移到 0.1.0 的历史脚本，会迁移分区并清理初始化区域，不能在已配对设备上再次执行。`backup.py` 是原小智布局的只读归档工具，也不应在当前 IMPO 布局上当作“原厂备份”重跑。已配对快照另存 `backups/paired-0.1.0-01/`。

## 证据索引

以下相对路径均位于 `.impo-devices/watcher/`：

- `backups/stock-20261127-01/backup-manifest.json`、`backup-copy-gate.json`：完整备份和双份比对。
- `evidence/flash-01/flash-report.json`：首次迁移、各文件独立读回与启动。
- `evidence/upgrade-0.1.1-01/upgrade-report.json`、`boot.log`：保留配对的升级及 Link/chat 连接。
- `host-tests-0.1.1-gate.json`、`host-tests-0.1.1.log`：261 项主机测试。
- `manifest-0.1.1-gate.json`：开发 API 清单独立读回。
- `evidence/console-0.1.1-03/serial.log`、`console-0.1.1-04/serial.log`：当前版本状态、网关播放完成、中文显示及真实滚轮问答。
- `evidence/acceptance-0.1.1.json`：机器可读实物验收及未验收项目；公开交接副本在 `outputs/watcher-20261127/acceptance.json`。
- `releases/watcher-0.1.1-01/`：已写入镜像、配置、依赖锁和构建校验。

CH342 曾在高波特率时丢包，因此写入采用 115200 并独立核验。升级后还出现过屏幕正常但 USB 串口完全无返回（连 ROM 也不可读）的情况，用户拔插 USB 后恢复；此现象没有证明云端或音频故障。`console_session.py` 用单一持有者保留日志与命令队列，`--sync-reset` 仅识别芯片并重启，不写 Flash。

## GitHub 源码

已上传到 [LeyiGitHub/impo-gadget-sdk](https://github.com/LeyiGitHub/impo-gadget-sdk/tree/codex/watcher-impo-0.1.1-20261127) 的独立分支 `codex/watcher-impo-0.1.1-20261127`，提交 `9f18a3200c7659c343730f2fefd2265ec47349c0`。构建入口为 `watcher/README.md`；完整 SDK 源码直接保留在该分支根目录。远端分支及关键文件已独立核对。公开内容不含 Flash/NVS 备份、开发者密钥、配对凭据或原始设备日志。上传过程没有再刷写设备。

## 2026-12-04：按住说话最长三分钟

0.1.2 以 `CONFIG_IMPO_PTT_MAX_SECONDS=180` 配置 Watcher。松手发送，达到上限自动结束；预录音不占用180秒按住预算。AAC 分段上传沿用固定小缓冲，不分配完整三分钟PCM，不保留或重发离线长录音。上传上限容纳预录音，回复总时限从上传结束重新计时。其他设备的默认配置仍为15秒。

目标构建与269项主机测试通过（268通过、1跳过），包括实际上传状态机处理180秒加预录音、提前松手、超限自动结束及录满后的回复时间。应用区独立读回通过，配对/otadata/product-data摘要未改变。升级前当前0.1.1回退应用和新鲜配对快照位于 `.impo-devices/watcher/evidence/upgrade-0.1.2-20261204/`。三分钟实物上传及回复验收正在单独核对；稳定性按用户本次要求暂缓，不能把本次功能升级说成已修复旧卡死问题。
