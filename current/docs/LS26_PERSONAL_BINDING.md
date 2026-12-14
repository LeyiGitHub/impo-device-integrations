# 首台 LS26 个人绑定接线

2026-11-03，Asia/Shanghai。本页记录个人绑定修复；USB 80→75 的旧实机结果、原 Impo 配对与身份均不重做。

## 10:45 线上增量

Consumer 和 Platform 已发布新版本，默认关闭时先分别通过真实只读 eligibility；核实完全无历史后，才开启精确单目标 admission。10:31 使用 mj001 的正式 SSO 仅提交一次正常 bind，HTTP200；10:32 Consumer 原 operation 独立查回 `completed`、binding present/matches。10:38 Platform 原 operation 独立查回 `completed`、cloud binding_generation=1、固件 ownership_epoch=1；Consumer authority 对精确主体/scope 返回 active+unique。

首次绑定完成后，两个临时 admission 开关均已重新关闭。Consumer generation22、Platform generation80 均 observed/updated/ready；10:45 重启后再次独立查询两侧原 operation 和 Consumer authority，仍为 completed、正确绑定、active+unique。不可变 policy 和持久 operation 保留；未重复 bind、未发送设备设置或播放命令。

Platform 首次默认关闭发布曾因镜像 JAR 继承归档0600权限、运行用户不可读而启动失败，当时已立即回退原镜像恢复 ready，尚未开启或提交绑定。后续仅修正镜像 COPY 为0444，增加实际运行用户读取、哈希和真实启动验证；r2 已发布并完成上述实查。源码事务合同不变，失败制品保留为历史。

## 已核实的事实

- 用户指定账号已通过正式 Platform 登录、`admin/me` 和 Consumer SSO，同一 subject、目标租户；密码未保存。会话只在私有目录中保存，不进入源码、发布包或常驻适配器。
- 正式个人绑定逻辑及 Device Studio 页面仍存在，客服产品没有被正常绑定代码排除。原 Gateway verifier 错把 Consumer 表当作同库，现已改为受保护的 Consumer authority 调用，不加跨库权限。
- 绑定前通过该账号读取 Platform 目标登记视图：tenant/product 匹配、`registered/unbound`、无 external Consumer ref。本轮窄首绑不修改该 master 的绑定字段；个人归属由 Consumer binding/authority 证明，不能用登记视图反推失败或此刻设备在线。旧固件登记值不能替代实测固件版本。
- 维护状态真实读取显示 `maintenance_verified=true`、无 occupied attempt。旧绑定门禁按 managed 名单直接返回维护锁定；不能为绑定删除名单，也不能把只读 state 响应当作所有 pending intent 均为空。
- 10:41–10:42 复查 ACK readyz=ok、Device Studio HTTPS200/TLS 验证通过、ACR 国内 registry401 与正式 OAuth200。Consumer/Platform 发布与真实绑定已完成；Gateway v4 镜像已推送并核验 amd64，尚未发布；未发送新设备命令。

## 仅首次绑定的实现

Consumer 与 Platform 各使用自己的数据库和既有内部服务凭据。配置精确限定一个 device、user、tenant、product、原始 deadline，两个 admission 开关默认关闭。原维护名单、资源更新保护、解绑及转移保护继续生效。

Consumer 先持久化 prepared；Platform 在 OTA profile 行锁下确认真实权限、完全无绑定历史和 OTA 空闲后持有屏障；Consumer 持久化不可撤回的 commit_decided；Platform 转为 finalizing 但继续持有屏障；Consumer 同事务提交 bound、completed、ever_bound；Platform 独立取得 exact-op completed 与真实 binding 证据后才解除屏障。

固件 OTA ownership_epoch、密钥、产品、租户和资源不修改。已有归属、解绑/删除历史、旧 Studio 或空 owner 快照均不能当作首次绑定。超时保留原 operation；未知不换 ID，不清屏障、不强制转移。commit_decided 后只能继续原操作；恢复时保留原不可变 policy。

审查另外修复了 MySQL 不区分大小写/重音而旧门禁只比字符串的问题。Consumer 普通 bind/unbind/ensure 在数据库锁定后重新检查 canonical ID；Gateway 两条旧资源路径在 resolve 后也重新检查 canonical ID。变体不能绕入旧绑定或资源更新路径，HMAC 凭据仍要求精确身份。

## 验证与发布顺序

已完成本地模拟、两侧真实隔离 MySQL 事务/并发/回滚/进程恢复，以及 Go ↔ Java、独立双库的真实 HTTP 六阶段联测。联测 scope 和内部 token 为虚构，Platform SSO 权限对象为 fixture；这不是线上账号绑定或盒子实机验收。MySQL 使用一次性 tmpfs，不证明掉电耐久；测试容器已清理，原两个 BuildKit 保留。

先以 admission 关闭发布包含所有保护的新二进制，检查迁移和健康，再分别读取：

- Consumer：真实 SSO `GET /api/consumer/v1/devices/{id}/initial-claims/eligibility`。只读，不 provision 用户、不建 op/guard、不写 binding。
- Platform：既有 Consumer 服务身份 `GET /internal/ota/v1/devices/{id}/initial-claims/eligibility`。不对公网增加路由、不联系设备。

只有两边真实事实核实后，才开启精确单目标 admission，使用既有正式 SSO 执行一次原 bind 流程并独立查回归属。未知先查原 op；不通过 SQL 或 ensure-binding 补结果。pending 期间禁止回退到不认识屏障的旧二进制。

认证边界沿用现有系统：普通 bind 的 SSO 会同步、必要时恢复同一 Platform subject 的 Consumer 账号状态；不能把 Consumer 的 active 字段声称为独立于 Platform SSO 的撤销保护。上述只读 eligibility/status 路径不 provision 账号，首绑各阶段仍重核 Platform 用户、租户和权限。

## 当前验收边界

| 层级 | 状态 |
| --- | --- |
| 本地模拟与双库 HTTP/SQL | 已通过上述范围 |
| 正式账号与只读 Platform 详情 | 已通过 |
| 线上双端 eligibility、真实个人绑定 | 已通过；仅一次 bind，双端原 operation 独立查回 completed |
| Consumer 线上实时 authority | 已通过；精确主体/scope、active+unique，关闭首绑并重启后仍通过 |
| Gateway authority 接线、grant/context/catalog | 尚未部署或独立验证；不能由直接 Consumer 查询替代 |
| 网络设备音量设置及独立读回 | 尚未执行；不复用旧 USB 75 |
| 设备发声、人工听测、Mac 关机 | 尚未通过 |

Mac 原 LaunchAgent、Impo 身份/配对和原私有状态保持运行且未导出。专用持久卷有不新购资源的 LocalPV 评估草案，尚未创建或迁移；节点固定、磁盘空间声明与实际配额、离节点备份和源实例停止仍需在切换前落实。`speaker.say`、最终 ASR 和单轮 owner 接线仍未实现，不能用手工文本成功或服务健康代替这些能力。

私有证据索引：`ls26-formal-account-20261103.json`、`ls26-platform-account-target-read-20261103.json`、`ls26-formal-bind-once-result-20261103.json`、`ls26-consumer-independent-binding-readback-20261103.json`、`ls26-independent-platform-operation-20261103.json`、`ls26-independent-consumer-authority-20261103.json`、`ls26-post-closure-deployment-health-20261103.json`、`ls26-consumer-binding-after-admission-closed-20261103.json`、`ls26-platform-operation-after-admission-closed-20261103.json`、`ls26-consumer-authority-after-admission-closed-20261103.json`、`ls26-network-fresh-check-20261103-1042.json`、`gateway-authority-final-release-20261103-v4.json`，以及各服务 release 目录中的源码/二进制/镜像哈希和测试日志。
