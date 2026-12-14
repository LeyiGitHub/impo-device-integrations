# 云宝能力对齐与验收状态

2026-11-23，用户确认芯片 f17c0a1a033ed4ad 为“云宝”，要求改名并至少对齐王道长。保留 LifeLike 对话，不刷成王道长的官方对话固件，不改变其他设备实现。

## 本轮已落地

- 云端配置 display_name 已改为“云宝”，加入“云宝”“云宝聆思盒子”别名，独立读回一致。Impo 页面显示名尚未核实：电脑锁定，且新入口仍等候受保护的真实设备握手。
- 原 Impo 节点 impo-device-c6c87c84841844b98d72135b3a4dfcae、产品 a6a6c96d-f18d-4ab8-9fd5-6e43ea6cfc43、配对与 PVC 保留。部署后 identity SHA256 与部署前一致。没有删除、重建或重放历史操作。
- USB 唯一身份读回为 f17c0a1a033ed4ad，固件 2.5.1-，持久 KV 音量 80。Wi-Fi 状态 connected=1、媒体诊断 connected=1。KV 音量不是硬件增益或声音听感。
- 新代码在 codex/yunbao-parity-20261123。Python 独立源码副本提交 76b4b6b（功能 415fd4a），Gateway 基于 origin/dev_v2 的 b181eb4，停止接口提交 87edafc。根工作区仍为原来的 unborn Git/未跟踪文件，没有 reset/clean 或覆盖原 untracked 源码。SDK 保持 f554294432dc0af7c5aadbbfa916e5b212f5503c；原 vendor 未修改。
- ACK test/device-gateway 已受控停旧单实例、确认退出，再切换到 generation112；两个容器 ready。没有修改公网 Ingress、其他设备 Deployment、云宝固件、PID/SID、唤醒资源或个人绑定。
- Gateway 新增私有 POST /internal/integrations/v1/ls26/voice/cancellations：当前授权、原 say/会话/epoch/归属核验，先持久 reservation，再仅停止原外部播放代次；重复/未知不重发。传输写入不作物理静音回执。

## 下行实现与当前开放状态

13 项已经实现并部署到候选运行代码，但**尚未取得当前真实设备握手、未发布完整 Dev 清单，也未完成实机验收**。当前正式产品 Dev revision4 仍仅 health，production 未改。

| 能力组 | 已实现命令 | 实机状态 |
| --- | --- | --- |
| 状态与音量 | device.health、speaker.set_volume | 新版本未通过；旧接口关联错了正式设备记录 |
| 短句 | speaker.say、speaker.stop、speaker.playback_status | 新版本未派发，无新起播/完成/听测 |
| 稿件 | story.publish、story.status、story.read | 本地持久化/摘要/重启验证通过；未向真实云宝发布稿件 |
| 故事播放 | story.play、story.pause、story.resume、story.stop、story.playback_status | 分段、原回执、暂停/续讲/未知去重模拟通过；实机未验收 |

稿件发布只表示云端存稿。播放仅照读确认的 text，暂停后显式继续从该段开头开始；新稿不替换已加载快照，服务重启/掉线/未知不自动续播。LifeLike 原生取稿工具尚未接入，不冒称盒子可以用原生对话读取新稿。

## 已定位的正式身份与账号缺口

同一物理芯片目前存在两套后端记录：

| 身份来源 | tenant / product / canonical device |
| --- | --- |
| 旧 Impo 集成授权 | 历史客服产品；canonical device=f17c0a1a033ed4ad |
| 当前硬件认证材料 | tenant-test / product_yunbao_product_20261028110425 / dbpi_eb3d8609484448efbf33667cd5c37cb8 |

旧控制 grant 的 token 哈希、来源节点和物理芯片均匹配，但已经在11月3日到期。重新核实旧记录 Consumer active/unique/scope 后，按原24小时上限恢复控制访问，关闭全量 ASR 上行；当前截止为2026-11-24 12:37:47（北京时间），不自动续期。此 grant 只覆盖旧记录，不能授权当前正式记录。

旧记录 context 从401恢复为200，但 online=false/say_supported=false，**不能据此断言盒子云端离线**。同一硬件已连 Wi-Fi/媒体，当前认证映射指向“云宝产品”的另一条正式记录；旧 mj001 对该正式记录的 Consumer ownership/verify 返回403。403本身不证明已经属于他人，也可能尚无对应个人绑定；不能猜测当前所有者或自动转移归属。已请用户确认当前管理云宝的账号，或在管理页登录；不要发送密码。

正式身份核对、账号/租户/产品一致性和绑定授权完成前，不调整 PID/SID，不把 grant 直接指向新 device_id，不开放调试路由，不伪造 getter。若需迁移后端 scope，必须先设计独立历史分代与原请求查询；不能改写原 network-operations.sqlite3 行的作用域，原 Controller 全局去重和未知记录必须继续保留。

## LifeLike 语音与 Impo 上行

仍保留“LifeLike 主对话，需要跨设备时才委托 Impo，结果接回原轮”的方向。13 项下行代码不等于语音上行已完成。旧全量 ASR→Impo 关闭；此前独立任务入口的正式目标授权/注册未完成，不能把 target_authorizer=None 改成常量 True。新的真实语音控制瑞奇、原轮结果播报、原生故事读取均待接入和验收；没有新增拍照、机器人动作或播放。

## 验证与实际边界

- 模拟/源码：Python 相关回归90项（2跳过）通过；真实 Linux amd64 CGO 的 LS26 voice、停止 race 与 vet 通过。停止活跃原 owner、重复 reservation、授权撤回、会话变化、稿件冻结、未知不发下一段均有相应验证。
- 更广的3项旧上行 Runtime 试验超时，在未改动 b181eb4 基线同样复现；不称全仓全绿。首轮 Python shared 测试缺 Reachy 参考模块路径，补正确 PYTHONPATH 后通过；没有改 Reachy 实现。首次 Docker 构建源码权限失败已修复，Docker Hub EOF 通过已有 Linux 构建环境和原运行镜像解决，没有修复/清理 Docker。
- 真实平台协议：原凭据从Mac fetch_vms=200（1 VM）、官方产品 GET=200；原记录 Consumer归属=200、当前正式记录归属=403；部署及原身份读回通过。完整13命令 manifest preview 网络超时（HTTP000），未 PUT、未发布。
- 新版设备设置及读回实机：未通过。仅做身份/固件/KV/Wi-Fi只读检查，没有新音量设置、播报或故事操作。
- 新版现场物理效果：未通过。没有声音、照片或机器人动作的新增确认。

## 后续最少输入与一次性验收

1. 用户确认当前管理“正式云宝记录”的 LifeLike 账号，或在管理页登录。查清绑定后完成原身份到正式 canonical scope 的受保护迁移，不重建 Gadget 或挪用王道长凭据。
2. Mac 解锁后核对 Impo 原节点与“云宝”显示名。先只读真实 health/当前音量/会话/目录，再通过真实 Impo 首次发一条短句，独立查询原回执并由用户听测；未确认不重发。
3. 短句通过后再逐项测小幅音量设置及独立 getter、确认稿发布及摘要、故事起播/暂停/同稿续讲/停止、重启不自动播放。分开验收 LifeLike 主对话不受影响、语音委托其他设备及原轮结果。
4. 当前已请用户按平时方式仅问一次“现在几点”，以核对现有 LifeLike 可用性；结果待反馈，不重复唤醒或重启。

## 制品、部署与回退

证据目录：`.impo-devices/access/yunbao-alignment-20261123/`。含只读USB预检、正式归属响应、原/后 Deployment与配置、rollout意图、不可变源码包、镜像元数据及独立身份读回。私有文件0600，不含于发布镜像。

Gateway 镜像 sha256:bbf225825315eea55597f733d3da7d6ed50ffdcc46fc9223c5dd4f14c8a85343；适配器 sha256:5516ae8edfb6a8298a6e705d08209387c006ef0c4aa4c2fc7a2b73f54d685448。源码包 v2 SHA256 8ef59a63cc3735e6096f80a1c79a17b6f06b321e013801306f278797661151cd；SDK固定版本完整性核验通过，包不含凭据和设备状态。

回退先只读核对当前 UID/generation/images，受控停旧实例，CAS恢复 rollout-deployment-before 中两个镜像和兼容的旧命令配置（名称继续云宝）；保留当前 PVC、配对最新 token 和新旧所有账本。不得恢复冻结旧配对副本，不覆盖整个Deployment，不删或重放 unknown。Grant时间与权限单独核对，不能借回退自动扩大授权。实际回退未执行。
