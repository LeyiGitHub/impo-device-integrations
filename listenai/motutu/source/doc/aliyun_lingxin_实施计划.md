# 阿里灵芯对接实施计划

## 当前状态

- 当前分支：`feature/aliyun-lingxin-integration`
- 已新增最小桥接目录：`apps/arcs-mini/lingxin_adapter/`
- 已完成的最小接入：
  - 构建入口已接入 `apps/arcs-mini/CMakeLists.txt`
  - `main.c` 已初始化 `lingxin_adapter_init()`
  - 新增统一配置读取：
    - `user.appid`
    - `user.appkey`（当前先作为灵芯 `license` 占位）
    - `user.token`
    - `user.pid`
    - `user.device.id`
  - 新增 Lingxin SDK -> 现有 `voice_msg` 总线的桥接接口：
    - 会话开始/结束
    - 中间 ASR / 最终 ASR
    - TTS URL
    - 在线/离线识别指令

## 目标

用最简方式先把阿里灵芯平台对进当前 ARCS 工程，尽量复用现有：

- `voice_msg`
- `voice_player.c`
- `voice_motutu_control.c`
- `app_netcfg_portal`

避免重写现有语音/动作/播放框架。

## 最小集成路线

### 第一阶段：骨架落地

目标：代码结构、配置收口、消息桥接先落地。

- [x] 创建 `lingxin_adapter` 独立目录
- [x] 接入 CMake 与主初始化入口
- [x] 收口平台配置读取
- [x] 提供 Lingxin 回调桥接函数

### 第二阶段：引入灵芯 SDK

目标：将 `AI2T_LingXinEngine` 的 `inc/` 与 `src/` 接入当前工程。

- [ ] 将灵芯 SDK 放入仓库指定目录
- [ ] 对接 `system_adapter` 所需接口
- [ ] 让工程完成首次完整编译

建议目录：

- `third_party/aliyun/AI2T_LingXinEngine/`

或

- `apps/arcs-mini/third_party/AI2T_LingXinEngine/`

二选一，优先选仓库里更符合现有第三方代码布局的位置。

### 第三阶段：适配系统能力

目标：按阿里灵芯文档补齐运行所需能力。

- [ ] HTTP
- [ ] WebSocket
- [ ] 线程/锁/定时器
- [ ] 时间戳/签名
- [ ] 录音输入
- [ ] 音频播放
- [ ] 唤醒启动连续对话
- [ ] 打断

### 第四阶段：打通业务链路

目标：灵芯平台回调直接驱动现有业务。

- [ ] ASR -> `voice_motutu_control`
- [ ] TTS -> `voice_player`
- [ ] 指令 -> `voice_msg` / `motutu_motion`
- [ ] 配网 -> `app_netcfg_portal`

## 当前配置约定

当前最小桥接里，先按以下映射使用：

- `KV_KEY_APPID` -> 灵芯 `app_id`
- `KV_KEY_APPKEY` -> 灵芯 `license` 占位
- `KV_KEY_TOKEN` -> 预留 token
- `KV_KEY_USER_PID` -> 产品 ID
- `KV_KEY_USER_DEVICE_ID` -> 设备 ID / SN

后续如果灵芯平台要求独立 `license` / `sn` 字段，再补专用 KV key。

## 验收顺序

建议按这个顺序收：

1. 编译通过
2. 板子联网和配网正常
3. 唤醒后能启动会话
4. 返回 TTS 并能播放
5. 打断正常
6. 一条动作指令正常执行
7. 录制连续对话 / 打断 / 定时任务视频

## 下一步

下一步直接做两件事：

1. 把阿里灵芯 SDK 实际放进仓库
2. 在 `lingxin_adapter.c` 里开始补 `system_adapter` 的第一批最小实现：
   - HTTP
   - WebSocket
   - 配置回调
   - 会话启动
