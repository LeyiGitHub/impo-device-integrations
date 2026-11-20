# Xingzhi Cube 1.54 TFT ML307 → Impo

实验性原生 Wi-Fi 移植，固定官方 SDK `f554294432dc0af7c5aadbbfa916e5b212f5503c`。精确实机 SKU 已从启动日志读取；目标构建、安全配置门禁和首次实机启动已通过；配对、实际显示/听音和语音验收仍待完成。不能刷其他相近板型。

- `board_xingzhi_cube_154_ml307.c`：电源维持、ST7789、三按键、分离 I²S 的 board 实现；不改官方会话/网络/语音协议。
- `capture_serial.py`：精确MAC的被动私有日志捕获，支持设备重新接入；不复位、不发命令。
- `configure-wifi.command` / `configure_wifi.py`：Mac终端交互改Wi-Fi，仅接受本Cube精确MAC，密码不回显、不写本机文件；复用固件wifi.ssid/pass/connect，保留Impo绑定。`--status`只读查询，串口被占用时拒绝运行。
- `test_cube_speaker.py` / `test_cube_http_error.py`：实际写入函数及错误接收函数的主机harness，含ASan/UBSan。
- `cube_pcm.h` / `test_cube_pcm.c`：32-bit mono ↔ 官方 16-bit PCM 的转换与主机检查。
- `sdkconfig.impo-xingzhi-cube-154-ml307`：资源、独立产品、低初始音量与无 eFuse 写入配置。
- `integration.patch` / `install_port.py`：应用到独立 SDK clone，拒绝不同 HEAD 或覆盖其他改动。
- `build-local.sh` / `dependencies.lock` / `requirements-idf.lock`：本机隔离构建入口和已解析依赖版本。
- `verify_build.py`：只读检查生成配置和镜像余量，不接触设备。
- `manifest.dev.json`：独立产品 dev revision 6 的角色、场景及能力（已推送并拉回比对）；`SOURCES.json` 记录来源 commit。

完整硬件证据、构建、首次迁移/恢复与配对步骤见 [操作说明](../../docs/XIAOZHI_IMPO_PLAN.md)，实际结果见 [验收记录](../../docs/XIAOZHI_ACCEPTANCE.md)。私有备份与凭据只放 Git 忽略的 `.impo-devices/xiaozhi/`。

历史0.1.2阶段：health/独立配对与屏幕已通过；先前say和beep实物无声。0.1.2本地测试音听测与新按键诊断待反馈，完整语音和Mac关机均未验收。

当前诊断版0.1.3复用已注册的官方Link请求接口，仅本Cube启用。`cube_link_rx.h`把回调送入有界队列、用generation丢弃旧流结果；测试：`python3 firmware/xiaozhi/test_cube_link_rx.py`。0.1.2本地50/70%播放已由用户确认出声及音量变化；完整按键语音和Mac关机验收仍以 `docs/XIAOZHI_ACCEPTANCE.md` 最新记录为准。

0.1.4补充Cube的speaker.say按键打断，`python3 firmware/xiaozhi/test_cube_interrupt.py`测试实际按键消费/取消/解码停止竞争函数。只有目标镜像校验和现场听测均完成后，才把打断标为实物通过。

耗时分析：`analyze_latency.py`只读私有日志并导出脱敏CSV/JSON；`render_latency.py`在独立matplotlib环境绘图。按boot隔离设备时钟、校正物理松键起点，未知阶段保持空值。复现与人工听测见[耗时报告](../../docs/XIAOZHI_LATENCY_ANALYSIS.md)。

0.1.5加入 `cube_ws_reader.h`（有界增量WS接收，半包时让出TX）及录音便笺分块调度，`python3 firmware/xiaozhi/test_cube_latency.py`以真实TLS适配函数/record_note函数测试慢半包、取消发送机会、帧隔离、控制帧、deadline、断连和麦克风积压。测试通过不代表实物时延通过。角色只改变本产品manifest；当前TTS仍只传text，没有已核验的音色/语速控制字段。

当前已写入0.1.5并独立读回版本/绑定/Online；人设dev revision2推送及拉回比对通过，实际角色、时延改善和音质仍待听测。镜像/配置备份/失败样本见验收记录。

dev revision3补充手机文字讲故事/朗读时speaker.say的路由，与PTT固件自动播报区分；云端下发与全字段拉回通过，手机实体播放复测待反馈。

dev revision6精简Reachy显式协作规则，保留revision3角色、原有3个场景及7条命令。revision4曾出现设备语音和纯文字均HTTP502；临时恢复旧内容后输入ACK恢复，精简后完整设备文字往返恢复。派生instructions从5288字符降至3766字符；这是兼容性修复实验，未证明平台存在4000字符的Gadget派生指令硬上限。每次更新须先拉回线上配置、预览完整派生指令、保留场景并独立读回；API下发成功还须验证设备发起的新请求。实际按键语音恢复及跨设备操作以验收记录为准。本次未刷固件。

## ML307 4G 实验固件（2026-11-05）

独立适配见 [cellular/README.md](cellular/README.md) 和 [实物核验及失败恢复记录](../../docs/XIAOZHI_CELLULAR.md)。0.1.7通过4G建立Impo注册与独立会话订阅，真实语音仍按验收记录判断。该版本编译为蜂窝模式，Wi-Fi凭据保留，但configure-wifi命令不会切换传输模式；需要Wi-Fi版本时只回退已验证0.1.5应用区，保留最新NVS。4G代理全部运行于ESP，不依赖Mac进程；Mac关机实际问答仍待测。
