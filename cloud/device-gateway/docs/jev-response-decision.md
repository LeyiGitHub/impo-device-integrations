# Jev 回答判定试运行

2026-09-18：新增 `jev` provider，原 `fastdecide` provider 保留用于回退。

## 配置

- `DEVICE_GATEWAY_RESPONSE_DECISION_PROVIDER=jev`
- `DEVICE_GATEWAY_JEV_MODEL=typesafe/jev-1.13`
- `DEVICE_GATEWAY_JEV_API_KEY`：仅通过私有环境配置提供，不入库。
- 调用 `https://openrouter.ai/api/alpha/decisions`；不能调用 chat/completions。
- 请求超时 2 秒，不自动重试；沿用调用错误默认放行，但不授予沉默唤醒权限。

## 策略

传入目标名称、别名、最近最多 16 条历史；返回 SPEAK/SILENT/UNCERTAIN。
仅 SILENT 且其概率 >= 0.8 时抑制回复；不确定或低概率时允许继续。
0.8 是试运行策略阈值，未完成中文数据集校准。设备请求（包括停止、休眠）判为 SPEAK，以便后续执行链路处理。
保留现有首轮、称呼、KWS、触摸放行，以及沉默状态下的显式唤醒约束。

## 日志

筛选 `JEV_DECIDE_TRACE`：request 为输入，response 为原始概率与 elapsed_ms，decision 为本地最终判定。
`JEV_UNAVAILABLE` / `JEV_HTTP_ERROR` / `JEV_INVALID_RESPONSE` 是降级，不是模型成功判为 SPEAK。

## 调用案例及测试

`internal/httpapi/phase6_jev.go` 包含真实请求构造和客户端。
`internal/httpapi/phase6_jev_test.go` 包含可复用的真实中文案例。
常规测试不请求远端；只有显式设置 `JEV_LIVE_TEST_KEY` 才会请求并产生费用：

```sh
GOWORK=off go test ./internal/httpapi -run '^TestJevLiveChineseCases$' -v -count=1
```

真实调用最后一轮 9/9 通过：好、嗯、换一个、对小王/妈妈/老张说话、休眠、向左转头、调音量。
耗时 735–1463 毫秒（小样本，不代表生产 P95）。初始中文指令曾把对小王说话误判为 SPEAK；改用英文规则明确不同说话对象优先级后复测，并增加妈妈/老张/嗯的案例。
这只能证明判定用例，不能证明设备已实际转头、休眠或播放。

本次 httpapi/config 测试、Go vet、编译用于部署验证；静态 scan 与 CodeGraph 因缺工具无法运行。
REG-VOICE-001 诊断缺少 live adapter，结果 UNEVALUABLE，不能称为整机端到端验收通过。

## 回退

把私有环境配置中的 provider 改回 `fastdecide`，保留原 FastDecide endpoint 并重启 Gateway。
无需回滚其他业务服务。
