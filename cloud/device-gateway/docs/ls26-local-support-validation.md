# LS26 本地客服联调检查

本流程复用既有语音、控制和播放回执协议。健康检查、文本注入、真实麦克风和产品配置继承必须分别验收。

## ICO 解码器打包

部分 LS26 固件上传 ICO。解码器缺失时，连接正常不代表 ASR 能收到有效音频。现有供应商二进制为 linux/amd64；Apple Silicon 上需要相应容器架构，不能直接混入 arm64 镜像。

```sh
python3 scripts/build-ico-overlay.py \
  --base-image YOUR_EXISTING_LINUX_AMD64_GATEWAY_IMAGE \
  --decoder /path/to/authorized/ico-decode \
  --tag YOUR_LOCAL_GATEWAY_ICO_TAG
```

脚本只接受已存在的基础镜像和显式提供的解码器；不会下载二进制、推送镜像或发布服务。临时构建上下文只含 Dockerfile 和解码器。构建与无网络容器运行各执行一次自检。部署由现有流程完成，保留配置、严格认证、挂载和数据库隔离。解码器来自另行授权的供应路径，不提交到源码仓库。

## 本地连接前检查

容器需要显式绑定已授权 LAN 地址和 loopback，例如各自指定 `-p LAN_IP:19680:19680` 与 `-p 127.0.0.1:19680:19680`。检查 Docker 实际 NetworkSettings，不能只看声明的 HostConfig。只绑定 loopback 时，本机网页正常而硬件无法连接。

```sh
python3 scripts/check-ls26-local.py \
  --container YOUR_LOCAL_GATEWAY_CONTAINER \
  --lan-address YOUR_AUTHORIZED_LAN_IP \
  --port 19680
```

只读检查容器运行、实际双地址端口绑定、两端 readyz 和 ICO 自检。它不验证设备认证、ASR、答案、播放、声学打断或 SaaS 继承。

## 执行与收尾

- 保持 registered device 严格认证；本地测试也不启用不安全认证旁路。私有配置、证书、密钥和会话日志不放入构建上下文。
- 为知识检索、生成与语音准备足够的请求期限。本轮本地 phase6_gateway.request_timeout_seconds 使用 60；这是预算上限，不是响应延迟承诺。应分别记录识别、首答、首音和完成耗时。
- 文本注入走现有受 token 保护的调试入口，仅在临时 dev 模式下使用。它不等于真实唤醒；SILENT 必须记录为门控结果，不能关闭注意力策略来凑通过率。
- 按 session/run/delivery 关联 Runtime 终态、合成终态和 playback 回执。只有 Runtime COMPLETED 不能证明用户听到声音。
- 测完恢复原 test 模式并关闭调试控制台，重新检查 LAN/loopback、自检和设备上线。

2026-09-22：overlay 构建及双重解码自检通过；运行容器仍采用同版本基础镜像加只读解码器挂载。恢复 test 后双地址检查通过，真机重新上线。没有修改云端部署、固件或设备协议。


## 分句播放结束标记（2026-09-23）

当一个答案拆成多个语音分句时，中间句必须使用设备已有的 `final_sentence=false`，最后一句使用 `true`。所有分句都写 `true` 会使固件提前关闭播放器；同一播放代次的下一句可能被拒绝为 `STALE_PLAYER_OWNERSHIP`。

canonical `TtsSynthesisRequest.final_sentence` 是新增的 optional 内部字段。Runtime 将语音投影的分句边界写入它；Gateway 保留文本分段完成语义，通过本地 `ContinuePlayback` 传给既有设备 `final_sentence` 字段。内部字段缺省时保留旧的逐请求结束行为。设备协议、播放代次和固件所有权检查不变。

验证要求：

1. 旧请求缺省、新请求中间句和末句的映射分别验证。
2. 缓冲与流式播放路径均保留边界；契约锁固定到已提交的 canonical 版本。
3. 真机使用至少两段回答，关联该 run 下全部 delivery，确认末段设备完成回执；不能仅凭第一段或 Runtime 完成就判定整段回答播放成功。
4. 日志确认中间句为 `final=0`、末句为 `final=1`，且没有播放器归属冲突。声学听感、麦克风输入及打断仍须独立验收。

这是本地联调修复记录，不表示云端已部署。


## 沉默后的对话称呼

对话称呼来自 Profile 的 `GET/PUT /internal/profile/v1/devices/{deviceId}/persona`，字段为 `primary_name` 和 `aliases`；更新使用当前 `expected_revision`，并保留其他 Persona 字段。此入口目前是设备级配置，不代表 SaaS 客服产品已有对应表单或产品级继承。

本地 Gateway 通过 `DEVICE_GATEWAY_PHASE6_PROFILE_HTTP_URL` 连接 Profile。当前 JSON 文件解码器不接受 `phase6_gateway.profile_http_url`，请使用环境变量。会话初始化应独立加载 Profile，不能依赖 Consumer 配置存在或请求成功；未配置 Consumer、404、503 均有回归覆盖。不会增加每轮对 Platform 的查询。

验收要检查真实会话的 `device_gateway.phase6.persona_identity` 主名/别名，再确认带称呼的语音提问触发 `WAKE_ALIAS_MATCH` 并收到播放完成回执。只从容器 GET 成功不代表会话已加载。设备本地硬件唤醒词与此处称呼分别配置，不能相互冒充。
