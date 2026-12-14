# Reachy 双唤醒词实施记录

2026-12-08 状态变更：用户要求安静待命，当前已设置持久化 `dispatch_only`，机械保持awake但不响应两个唤醒词、不上传自由对话。指定播报使用新增 `speaker.say`，恢复本页声控流程需显式将 `speaker.policy` 设为interactive。设备暂连JH-AI-304，IP为172.16.9.79；下方YXCJ与旧地址为历史时点。[当前接口与验收](REACHY_SPEECH_DISPATCH_20261208.md)。

更新：2026-11-30。设备 `5bfd120f0ecde5f5`，YXCJ，`192.168.31.136`。本次只修改机器人端语音分流、IMPO适配和开发产品指引；固件、SDK、daemon、Wi-Fi和既有配对保持不变。

## 2026-12-01 启动离线排查

设备本机日志显示开机时DNS解析失败、TLS握手超时，随后自动恢复；12:52:12、15、19的“瑞奇”检测发生在IMPO尚未就绪时，12:52:27才完成注册。13:04:02用户重新唤醒，实际选路IMPO，13:04:25关联回复完成原生输出；用户确认“能完整回答”，当前错误为空。本次没有更换配对、修改程序/网络配置或人工重启服务。此项补齐IMPO实际听感，不将其推广为两路全部人工听感验收。

Reachy仍连YXCJ，IPv4为192.168.31.136；这次Mac为172.16.8.229/22，IPv4互访失败，但通过reachy-mini.local的IPv6链路本地地址成功连接，原SSH主机密钥和硬件ID均匹配。因此IPv4/IPv4 mDNS失败不等于设备关机；后续发现应同时尝试AAAA记录，不能只扫旧IPv4。IPv6地址及scope可能变化，须重新发现并核验主机密钥。私有证据`.bridge/reachy-offline-20261201/`。

## 使用方式

| 待机时说 | 选择的链路 | 后续处理 |
| --- | --- | --- |
| 悟空悟空 | 原 LifeLike | 保留原生实时语音、原有工具与故事链路 |
| 瑞奇 | IMPO | 本地录音端点 → IMPO语音消息识别与聊天 → IMPO TTS → 原生播放器 |

听到“我在”结束后再说请求。连续对话固定使用本次选择的服务；退出或静置约60秒回到待机后，再用另一个唤醒词。播报中切换服务与跨服务打断暂未开放。所选服务不可用时反馈错误，不自动转投其他服务。

IMPO第一版为一句话一答：本地1.2秒静音结束录音，每段最多20秒，录音过长整段丢弃，不执行尾句。等待和播放时不再次提交录音；播放结束后保留250毫秒回声保护。尚不承诺边说边识别、边生成边播、嘈杂环境下准确端点或持续多人对话。

## 实际结构

```mermaid
flowchart TD
    MIC[唯一麦克风 Capture] --> KWS[本地双关键词检测]
    KWS -->|悟空悟空| LF[原 LifeLike Gateway]
    KWS -->|瑞奇| ROUTE[VoiceRoutes 本地分句与轮次控制]
    LF --> LFC[LifeLike 云端]
    LFC --> PLAYER[原生唯一 Player / Stream]
    ROUTE --> IPC[同用户私有 voice.sock]
    IPC --> WORKER[机器人 IMPO Gadget / 同一配对 Noise 连接]
    WORKER --> CHAT[IMPO 语音消息 /chat/stream]
    CHAT --> TTS[关联回复 /tts]
    TTS --> ROUTE
    ROUTE --> PLAYER
    CHAT --> TOOLS[按当前平台授权调用其他设备能力]
```

机器人独立工作，不经过Mac语音网关。LifeLike的网关连接可以保持在线，但选择IMPO时不向LifeLike上传麦克风音频。IMPO复用 `homelink-c7e273` 的现有账户和连接，使用独立会话 `reachy-impo-voice-v1`；它与原LifeLike及 `reachy-impo-tasks-v1` 的设备委托上下文分别保存，不合并历史。

IMPO bridge升级为 `reachy-bridge-17`，48条既有命令保留，`speaker=true`、`microphone=true`；后者表示有界语音消息输入，不能解释为环境音持续上传。开发清单已从revision8更新到revision9，48命令、14场景；官方preview和独立全字段GET核对一致，production未改。新增“双唤醒词选择对话”指引并更新 `reachy.voice` 说明；没有注册虚构的通用 `speaker.say` 或实时音频接口。

## 实现和边界

- `reachy_voice_routes.py`：原生采集侧选路、静音端点、输出回声保护、当前轮次和原生播放。原LifeLike wake方法正文保留，外层按KWS标签分发。只有一个硬件所有者。
- `reachy_impo_voice.py`：同用户0600 Unix套接字；校验和规范化PCM16/16k/单声道WAV；复用原Noise连接的聊天订阅、有限请求和TTS。请求ID与音频指纹先于提交持久记录，完成或未知ID不重投、不重播；重启时在途变为unknown。
- `reachy_gadget.py`：将现有任务worker和语音worker接在同一已鉴权连接上；原委托、故事、动作和播放处理保留。`update_reachy_gadget_remote.py`包含新worker文件。
- `reachy.voice status`新增 `active_voice_route`、`wake_phrases`、`impo_voice`；IMPO选路时原LifeLike的 `capture_started=false` 是隔离结果。`start`仍默认LifeLike，不用于切换活跃IMPO会话；`stop`结束本地当前会话。
- 本地退出会取消等待、丢弃迟到回复并停止本轮声音，不能证明IMPO云端已派发的工具动作被撤销。没有新增全局取消、跨设备权限或统一发言权服务。
- `story.*`继续使用既有LifeLike链路；不能把故事起播当作IMPO聊天切换。Reachy自身活跃对话仍会阻止独立scan/search/emote等需要空闲的动作；本次没有绕开运动所有权保护。其他设备的可见性和可调用范围仍按IMPO实际授权验收。

## 验收记录

1. 最终相关回归124项全部通过，其中双唤醒词专项15项通过，包含原采集与回调的两项实际方法集成检查。新增隔离测试验证原采集方法只向所选服务送PCM、原LifeLike状态回调不结束IMPO会话、未知不重投、结束后不补播、过长录音连同尾句丢弃、输出回声抑制和WAV规范化。
2. 在机器人实际离线KWS模型中，普通话合成样本“悟空悟空”“瑞奇”各被识别；另一种合成女声“瑞奇”漏检，4条普通话负例均无误触发。此项不替代真人唤醒验收。电脑扬声器播放“瑞奇”的一次声学测试未观察到唤醒，随后改由用户真人测试。
3. 用户真人测试“瑞奇”反馈“有回应或抬头”；同轮读回 `wake_count=1`、`active_voice_route=impo`、LifeLike `capture_started=false`。随后原生录音回合 `b5a72b04-fc12-4de7-8f84-1653c740853f` 收到44字符云端关联回复 `08afb3e3-8a3e-4a7e-85f3-a1291711fa4c`，原生输出完成。该输出完成不等于用户确认听清全部云端回答；最后两条链路的人工听测另记。
4. 标准WAV语音测试 `8ada1a05-79e3-4aa8-8806-594974027042` 实际得到“链路正常。”及64,828字节TTS，解码为24kHz单声道WAV、1.19秒，提交到TTS共12.62秒；此测试未单独播放。真人原生回合覆盖了原生播放路径。
5. 早期电脑合成WAV带有afconvert的4KB `FLLR`块；数次提交返回空体HTTP502。相同问题句在改成最小PCM WAV头后成功，已在worker边界统一规范化并加回归测试。规范化修正后的原带填充块合成录音再次经同一worker提交成功（请求19adec04-f8b9-405f-98f6-3ba0d62923db），返回17字符问候及3.56秒TTS，共15.64秒，未重复物理播放。最早开放body分块请求等待回执超时，现按官方Linux SDK的有限完整请求封装发送；没有重发未知ID，失败测试保留为历史证据。不要把这些旧502直接报告为当前IMPO服务故障。
6. 真人唤醒后的早期环境录音曾返回422，后续回合成功；新增播放尾部保护，并在新回合开始和成功后清除旧错误。安静、近场正常语音和嘈杂场景仍需区分，不声称误识别问题全部解决。
7. 最终程序上，电脑扬声器播放一次“悟空悟空”及短问候的实机补测成功：`wake_count=1`、`active_voice_route=lifelike`、`capture_started=true`；观察到云端说话和 `local=false/state=completed` 的原生输出记录。与前述用户真人“瑞奇”选路及IMPO原生回合分别形成两条链路证据。最终两条完整回答的人工听感问题已发送，尚未收到该项反馈；不将软件输出完成写成人工听感已通过。

## 部署、复现与回退

活动原生包：`/home/pollen/reachy_game_trial-20260929/app-v11/reachy_gateway`，由系统 `reachy-gateway.service` 的PYTHONPATH加载；桥接位于 `/home/pollen/.local/share/impo-reachy/gadget`，用户单元 `impo-reachy-gadget.service`。

部署逐文件核对原SHA、设备ID和空闲状态，保存受影响文件及配置，重启后检查两条连接与语音套接字；失败自动恢复。首次网络握手超时触发过自动回退，旧桥接也记录相同超时并随后自行重连；第二次在保留原网络路径的情况下成功。没有关闭SSH主机校验或TLS证书校验，没有替换共享核心的其他已更新模块。

原始可回退备份在机器人 `.bridge/backups/dual-wake-20261130T091856Z`；最早失败尝试及后续精确文件补丁也各留备份；最终两个文件修正另存于dual-wake-20261130T093426Z，仅回退该增量会恢复到双唤醒词的前一版。要整体回到单唤醒词版，停双服务后按该备份plan恢复所有原文件、原词表和原配置，再启动；只回退本次触及文件，不还原整个工作区或旧设备凭据。只把配置开关改false不会移除“瑞奇”词表，须同时恢复原词表，避免它被旧单路逻辑当LifeLike唤醒。

仓库的 `deploy/reachy-dual-voice/native.patch` 与 `baseline.json` 保存原生三个文件的最小修改及精确基线；`scripts/prepare_reachy_dual_voice.py <baseline目录> <新candidate目录>` 只离线生成并编译候选，不连机器人、不部署。基线不符必须重新审阅。测试时设置 `REACHY_NATIVE_RUNTIME=<candidate/runtime.py>`，才会执行原采集方法的两项集成检查；未设置时明确跳过，不虚报覆盖。

本地私有证据目录：`.bridge/reachy-dual-wake-20261130/`。其中配置、录音、账户状态及回复不用于公开分发。
