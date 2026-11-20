# 板端 MCP 后台初始化不复用 RPC 拨号超时

## 现场和原因

2026-11-16，开发环境 `test` 的小优设备 `63180b1a2805d79d`：
07:45:39 UTC 建立连接，约 07:45:41 的 MCP 初始化／目录请求已超时；
板端响应到 07:45:44.756 才到达，成为 unmatched response。

只读回查 `test-gateway-config/config.json`：`agent_runtime.dial_timeout_seconds=10`，
`phase6_gateway.request_timeout_seconds=15`；Gateway 容器没有相应超时环境变量覆盖。
源码中的目录预热使用 `min(2 秒, Runtime DialTimeout)`，设备模式同步也设 2 秒上限。
因此本次实际是 2 秒硬上限提前废弃正常板端回应；并非线上 DialTimeout 设置了 200 ms。
200 ms 仅用于回归测试，确保未来收紧 RPC 拨号预算时不会再次压缩设备操作时间。

## 修改

仓库没有现成的专用板端 MCP 后台超时配置。目录预热和模式／闲置时间同步共用独立的
10 秒完整操作预算，涵盖初始化、目录和所需配置调用；不增加 ASR 等待，不调整发送节奏或音频缓存。
正常完成即返回，Session 取消优先于这项上限。

后台工作固定启动时的 Control epoch，所有配置调用和最终同步标记都使用这个 epoch。
目录发布在最终回应后再检查取消及连接 epoch，模式同步标记也受同样围栏保护。
配置缓存记录其确认 epoch，旧连接的成功标记不能使新连接跳过同步。
现有 MCP 调用权限、catalog version、取消通知和物理执行围栏保持。

## 验证边界

新增真实本地 WebSocket 回归：RPC dial 为 200 ms 时，初始化、目录和配置回应分别延迟
250 ms 仍能完成；目录未就绪时新会话输入立即发往 Runtime。
取消 Session 或替换 Control epoch 后的迟到回应不能发布目录、继续发配置或标记新连接已同步。
既有 AIUI 无目录重试用例改为显式设备初始化错误触发重试，避免通过缩短设备预算驱动测试。

本机 CGO=0 环境的定向 MCP、取消／连接围栏、恢复和 pacing 检查通过：
35 个用例及子用例重复 5 轮，共 175 条 PASS；最后补充的目录锁后 epoch 复查也重新通过定向回归。
`go vet ./internal/httpapi` 与 `git diff --check` 通过。
扩大集合时纳入的小智语音用例因 CGO=0 无 Opus，hello 阶段失败，不能记作通过；
原失败日志保留。小智及全量原生 CGO／race 验证需有 Opus 的测试环境。
源码提交、镜像部署与真机重新连接后目录成功验收分别记录；本次没有操作云端或串口。

私有测试证据：工作区 `outputs/ytdt-mcp-background-timeout-20261116/`。
