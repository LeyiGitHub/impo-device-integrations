# Databerrypi 实物设备接入

合作方的设备注册、预激活、正式激活及个性化接口管理云端设备，不能代替硬件凭据开通。LS26 仍上报不可变的 16 位芯片 ID；不要把 `DBPI-...` 外部注册号或 `dbpi_...` 内部 ID 写成芯片 ID。

Gateway 支持运维侧显式关联：设置 `DEVICE_GATEWAY_DATABERRYPI_DEVICE_IDENTITIES_FILE` 指向只读 Secret 文件。默认未配置时不启用。文件必须为普通文件、最多 1 MiB、不允许其他用户权限位；Kubernetes 可用 `defaultMode: 0440` 和现有 `fsGroup`。

```json
[
  {
    "tenant_id": "tenant-test",
    "product_id": "published-product-id",
    "device_id": "dbpi_0123456789abcdef0123456789abcdef",
    "robot_device_id": "0123456789abcdef",
    "secrets": ["a5ca4d32-d37f-4d3f-af9e-ea8fc5ace24f"]
  }
]
```

同时必须配置现有的 `DEVICE_GATEWAY_DATABERRYPI_PLATFORM_URL` 和 `DEVICE_GATEWAY_DATABERRYPI_INTERNAL_TOKEN`。身份文件仅由可信运维开通，不能接受合作方请求直接修改；内部 Token 和设备 Secret 不得放入 ConfigMap、公开文档或日志。示例 SID 仅演示格式；LS26 `device set_sid` 要求 36 字符，可逐台生成随机 UUIDv4，绝不可使用文档中的示例值。设备只写入本机产品 PID 和单机 SID。

每次鉴权均查询 Platform 当前归属与授权，核对租户、产品及 canonical ID。设备继续调用 `/v1/auth/tokens`，用芯片 ID、当前时间和独立 SID 生成原有签名；即使普通开发设备开启兼容鉴权，合作方设备仍强制验证签名及已发布产品归属。会话使用 canonical ID 读取合作方人设与音色，同时保留真实芯片 ID。授权过期或撤销继续由现有会话检查拒绝。

这是一条需运维参与的开通路径，不是自动量产注册接口。更新身份材料后需要滚动重启；单次联调应仅添加目标设备，保留原设备配置和部署快照以便恢复。回退时恢复原镜像、移除新增挂载及环境变量，并恢复设备原 PID/SID 和资源。不要用服务端生成的临时 JWT 代替实机验收。
