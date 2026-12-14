# EchoEar-2ST → Impo

精确设备：MAC `3c:dc:75:f9:96:58`，ESP32-S3 rev0.2，16 MiB Flash，8 MiB octal PSRAM。原固件 xiaozhi 2.2.6 / ESP-IDF 5.5.2，启动 SKU `echoear-2st`。不是 Xingzhi Cube，也不是小蜘蛛。

使用固定 Impo SDK `90d1fbd5939f00eadd3f867d9cf7c15f779a7065`，ESP-IDF 6.0.1。板级 GPIO、ST77916 360×360 QSPI 初始化表来自本机 2026-10-16 的 `xiaozhi-9658/official-adapted/main/boards/echoear-2st` 源码；音频适配基于 SDK VN ES8311/ES7210 实现，选 MIC1/MIC2 两通道标准 I2S，不宣称回声消除。BOOT GPIO0 按住说话，KEY GPIO48 菜单，CST816S 触摸。原小智唤醒词、动画资源、原云端会话不包含在此次移植中。电池读数未标定，未注册。设备自行连接 Wi-Fi 与 Impo；Mac 只用于构建与维护。

私有构建、原始备份、配网资料与证据均在 `.impo-devices/echoear/`。不要提交备份或设备凭据。独立产品 `6eec17ec-e9cc-4c44-967a-b7caab290207`，开发配置见 `manifest.dev.json`。仅本板兼容原有 custom product 注册字段；其他板的注册保持 SDK 原样。

首次迁移使用新分区布局：原表 0x8000，新表 0x10000，新 NVS 0x11000/0xC000，新应用 0x20000/4MiB。先取得本设备完整 16MiB 备份并经 ROM digest 校验，才能刷写。新 NVS 清空，旧小智配对不可复用。Secure Boot、Flash/NVS 加密、eFuse 配对写入与自动 OTA 均关闭。仅开发软件签名开启，不烧 eFuse。

恢复原固件必须写回本设备完整备份，并验证；不能只恢复旧 app 或旧 NVS。刷写期间串口必须独占；快速 stub 读取本机出现中断，采用 `--no-stub -b 115200`。备份耗时以私有日志为准。

检查：`python3 firmware/echoear/verify_build.py .impo-devices/echoear/impo-gadget-sdk-main/esp32/build-echoear`。

配对：手机 Impo → Gadgets → 添加设备，寻找 `ImpoGadget-F99658`，按屏幕提示确认并配置 Wi-Fi。新设备独立绑定自己的账号。按键语音、App 播放与断开 Mac 后的新问答需要分别实测，不以构建或蓝牙可见代替。

构建：`python3 firmware/echoear/build-local.py`，该入口只构建，校验固定源码包，并拒绝覆盖其他改动。

0.1.1：EchoEar 配对提示卡支持短触确认，显示 Tap screen。UI只排队，输入任务通过原 SDK 的当前配对请求确认接口处理；过期请求和 BLE 配对码界面不接受触摸确认。实体开关键不再是完成配对的必要条件。实际手机点击与最终账号绑定需现场确认。

0.1.2（喵伴）：使用 ESP-SR 2.4.6 的 `wn9_nihaomiaoban_tts2`，唤醒词固定为“你好喵伴”。设备沿用身份 `homelink-f99658`，显示名喵伴。模型只在已在线且空闲时推理；复用 SDK 的单一麦克风读者，将过滤后的16kHz单声道样本送入4块有界队列，推理使用独立内部RAM栈。识别产生原SDK的PTT按下事件，随后按语音能量/900ms静音释放，最长录音14秒、未说话8秒结束，不额外发送speaker.say。播放时不识别唤醒，因此不宣称播放中语音打断。

模型数据位于新增 `model` 分区 `0x830000/0x300000`；原NVS、应用槽、制造数据偏移及大小保持。升级只写分区表、应用和模型，不刷bootloader或NVS。该路径需要持续麦克风采样；录音仍由SDK原有机制发送云端。USB诊断 `>echoear.wake=status` / `on` / `off` 只读计数或修改本次运行的唤醒开关，不修改账号配对。

检查补充：`python3 firmware/echoear/test_wake_policy.py` 验证录音端点与时限。是否实际喊醒、问答出声及长期稳定，见验收记录；加载成功或模型计数增长不替代声学测试。

内存配置：0.1.2首候选曾因ESP_ERR_NO_MEM未启动推理；当前修正为4行双绘图缓冲，释放约11.5KB内部RAM，保留16KB内部推理栈。最终封存镜像在私有releases/0.1.2-memory1，不要使用首候选0.1.2目录回退为“已验唤醒”。8346次推理、Mac声学唤醒及一轮云端回复/音频输出有日志；首轮Noise接收校验失败尚未定位，用户现场听感和长期稳定待验。

云端新版本说明为 `manifest.0.1.2.dev.json`（dev revision1），已独立读回；`manifest.dev.json`保留0.1.0的喵伴命名版本用于旧固件。

## 喵伴接收米家温湿度计 2（0.1.3）

喵伴继续运行原有 Impo 语音和唤醒模型。测试固件在已配网、已完成设置的状态下，用 NimBLE Observer 每 100 ms 被动扫描 10 ms，按目标 MAC、FE95 服务和 0x055B 产品号筛选广播。配对连接期间暂停扫描。指定的 HA 主机通过 UDP 33195 接收原始 MiBeacon 服务数据。转发报文带 HMAC、接收端随机挑战和序号，日常无需 Mac 在线。HA 的 Xiaomi BLE 集成负责识别设备和解密温湿度值。

从工作区根目录构建，指定米家里的传感器地址和 HA 的局域网 IPv4 地址：

```sh
python3 firmware/echoear/build-sensor.py --sensor-mac <传感器MAC> --ha-address <盒子IPv4>
```

构建保存在私有目录 `.impo-devices/echoear/sensor-pilot/`。该目录中的 `relay.key` 是喵伴与 HA 的转发认证密钥，和小米设备的 bindkey 用途不同。保留经过实机校验的 0.1.2 应用作为回退镜像。对于本次已核实布局的喵伴，只更新 0x20000 应用分区；写入其他设备前需核对设备身份、当前启动槽和分区表。

HA 自定义组件位于 `deploy/echoear_mibeacon/`，安装到 HA 的 `custom_components/echoear_mibeacon/`。本次使用 `configuration.yaml` 中的 `echoear_mibeacon: !include echoear_mibeacon.yaml`。独立配置文件包含 `receiver_mac`、`sensor_mac`、`relay_key` 三个字符串；最后一项是转发密钥的 十六进制表示（32 字节，64 个字符）。HA 配置检查通过后重启 Core。HA 会将收到的合法广播交给 Xiaomi BLE，在设备与服务中完成绑定密钥配置后验证温度和湿度。盒子局域网 IPv4 改变后需更新喵伴的转发目标。
