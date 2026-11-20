# Platform 凭据引用注册表适配

日期：2026-09-23。用于接入 Platform 当前设备表结构，不修改 LS26 的 Token、checksum、WebSocket、语音或控制协议。不增加 Runtime 到 Platform 的调用。

## 责任划分

- SaaS 设备导入继续保存 device、device_credential、device_auth_snapshot。设备当前产品归属决定客服模式，客户名称、设备型号不参与判断。
- Gateway 直接读取既有可信注册数据库，要求设备、产品、认证投影的 tenant/product 一致，并且凭据与设备认证状态为 active，设备、产品、凭据未删除。
- 原有 secret_hash 不用于还原设备密钥。部署方提供仅 Gateway 可读的凭据材料文件，按 tenant_id、device_id、key_id、auth_material_ref 四元组精确匹配原有认证材料。
- auth_material_ref 是不透明键，不按设备或数据库提供的路径/URL读取资源。材料文件中不提供产品身份或客服权限，不能覆盖 SaaS 的产品归属。
- 当前实现是本地及受控部署的文件供应适配，不是已上线的 KMS/密钥管理服务，也不负责生产设备密钥生成与分发。

## 显式启用

沿用 `DEVICE_GATEWAY_MYSQL_DSN`，新增 `DEVICE_GATEWAY_AUTH_MATERIAL_FILE`；或配置 JSON 的 `device_registry.auth_material_file`。不配置此文件时完全沿用旧 device.secret 路径，不自动猜测数据库版本，不尝试新旧路径混用。

私密文件格式如下，仅为虚构示例，真实密钥不应提交源码或放进命令行：

```json
[
  {
    "tenant_id": "example-tenant",
    "device_id": "example-device",
    "key_id": "example-key",
    "auth_material_ref": "auth-material:example-device:example-key",
    "secrets": ["EXAMPLE-ONLY-NOT-A-REAL-KEY"]
  }
]
```

文件最大 1 MiB，建议权限 0600；支持 0640 等受控组读取，禁止其他用户访问。Secret volume 不能采用默认的全局可读权限。文件只读挂载；Kubernetes 投影文件可通过受控符号链接更新。每次认证重新读取，部署更新应采用原子文件替换；容器单文件 bind mount 的 inode 替换行为需由部署方确认，必要时重建容器。不在本次变更中自动创建、上传或发布真实材料。

重复四元组、未知字段、空密钥、不正确 JSON、过大文件或不可读文件均拒绝。材料删除后不复用旧密钥。多个不同 key_id 可存放于文件，但实际使用的 key_id 由数据库当前认证投影选择。

必须使用严格设备认证；配置同时开启不安全注册设备旁路会启动失败。新模式数据库错误或材料错误不会使用原有短期 binding cache 继续签发 Token。旧模式保留既有行为。

## 安全与生效边界

检查发生在获取新 Token 时。已签发 Token 及已建立会话仍遵守原有过期和会话规则；本变更不宣称凭据撤销可立即中断现有连接。产品客服授权撤销由已有 Control/Runtime 授权检查处理，不能用凭据轮换代替客服产品下线。

## 验证记录

- 真实本地 MySQL 8 临时表：新结构没有 device.secret；正常解析、跨租户拒绝、旧产品投影拒绝、设备停用、凭据撤销、产品删除、密钥不匹配、引用不匹配、材料轮换、重复材料拒绝和材料删除均通过。
- 既有旧表注册与产品继承测试通过，默认路径保留。
- HTTP 聚焦测试通过：新模式注册表错误禁止旧缓存签发 Token；旧模式缓存行为保持；客服产品身份继承/防伪造测试通过。
- Config 和 Registry 单测通过。本机缺少 pkg-config/Opus 开发依赖，HTTP 测试使用已有带依赖的构建镜像，以只读方式挂载本次源码、禁用外网执行。
- 这些是数据库与协议验证，不是真机完整发布链路验收。当前正在运行的本地 Gateway 和云端部署均未切换本适配。

## 后续联调顺序

1. 在隔离 SaaS 将真机登记到真实客服产品；核对设备、凭据引用与产品归属，使用已授权的原有密钥供应材料文件，不改设备密钥。
2. 为该产品准备真实 Control 模板、模型路由与知识库授权。通过 SaaS 正式发布取得产品快照，不能用本地固定配置替代。
3. 本地 Gateway 显式启用本适配，保持固件产品标识兼容映射和严格认证。先验证 Token、可信产品身份，再验证 Runtime 固定的是该产品的发布快照。
4. 真机问答并核对知识 release 和播放回执，再做产品改版、撤销、重新发布，以及产品下新增设备继承。
5. 完整链路通过后再评估云端发布；真实声学打断仍需单独验收，舵机最后实施。
