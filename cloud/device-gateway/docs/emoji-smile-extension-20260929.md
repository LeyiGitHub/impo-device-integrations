# 新增 😄 随句标记

- 输入：Runtime同句段的`EmojiExpression.emoji=😄`。
- 输出：已有prepare/schedule保留`😄`，仍由设备本地选择录制；Reachy选择`cheerful1`，表达开心、开怀微笑。
- 修改：`internal/robot/emoji_catalog.go`，对应phase6接纳/预算/重放及httpapi真实Control/Media测试。白名单由40增至41；未知emoji、旧代次及重复执行的隔离不变。
- 协议：沿用`emoji-direct.v1`字符串标记，不新增字段/错误码/数据库迁移，不把本地动作名下发给模型。
- 验收：设置`AGENT_CONTRACTS_ROOT`指向本机Agent Contracts，执行`GOWORK=off go test ./internal/robot ./internal/phase6 ./internal/httpapi`和这些包的`go vet`。
- 不做：不调整调度窗口/动作强度，不改鉴权；本批不部署、不运行真机动作。

设备需先升级以识别😄；旧设备可以拒绝未知emoji并继续语音。原53组81动作目录不新增资源，Reachy本地将😄作为😊组的渲染别名；wire身份仍保留😄。三端词表应一致为41项。

2026-09-29：设置本机 `AGENT_CONTRACTS_ROOT` 后，上述三个包的测试及 go vet 通过；三端 41 项词表完全一致。首次未设置该变量时，两项契约测试因默认路径属于其他开发机而失败，未修改测试绕过检查。未部署、未进行真机执行验证。
