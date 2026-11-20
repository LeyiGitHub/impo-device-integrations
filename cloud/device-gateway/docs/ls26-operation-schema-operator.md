# LS26 operation 表的一次性 operator

`cmd/ls26-operation-schema` 是独立编译的 test 环境命令，不被 Gateway application import，不改变现有 API，也不运行于服务 startup。它只检查当前数据库里的固定表 `device_gateway_ls26_operation`，以及在显式批准后执行现有 `deploy/sql/ls26-network-control.sql` 的唯一 CREATE 语句。没有任意 SQL、DSN、URL、文件或表名参数。

## 默认只读检查

在已有 Gateway Pod 内运行独立、已核 SHA 的 operator，沿用 Pod 环境。它不启动 HTTP listener，不建立数据库代理，不需要公网 debug。环境必须精确 `DEVICE_GATEWAY_ENV=test`。

DSN 来源按以下顺序选择；某一优先项**已设置但空或错误时立即拒绝**，不会改连另一库：

1. `DEVICE_GATEWAY_LS26_CONTROL_MYSQL_DSN`
2. `DEVICE_GATEWAY_MYSQL_DSN`
3. `AGENT_MYSQL_DSN`

后两者是当前 `config.Load` 支持的 registry DSN 环境来源。application 另支持从 `DB_URL/DB_USERNAME/DB_PASSWORD` 派生 JDBC DSN，但本 operator 刻意不接受 URL 或派生这一来源；只有 JDBC 环境时返回 `registry_jdbc_only_not_supported`。不会读取配置文件、grant、device secret 或其他服务的数据库凭据。Driver 强制关闭 multi-statements、参数插值和 local infile，并去掉任意 DSN session-variable 参数；原环境不变。

```sh
/tmp/ls26-operation-schema-REVIEWED_SHA
```

输出一条 JSON。`compatible_no_change`、退出码 0 表示 schema 完全符合；`missing_no_change`、退出码 2 表示缺表但没有执行 DDL；其他错误退出码 1。输出包括来源环境变量名、`target_sha256`、schema 状态及固定错误分类，不含 DSN、server UUID、数据库名、认证账号、SQL 错误原文或操作 payload。

目标摘要是 UTF-8 JSON 数组 `["ls26-operation-schema-target-v1", actual_server_uuid, actual_database, actual_current_user]` 的 SHA256。原值由已认证连接的 `SELECT @@server_uuid,DATABASE(),CURRENT_USER()` 获得，不能用环境估算；server_uuid 不可读、实际库与 DSN 不符时拒绝。连接被固定，metadata、摘要和 CREATE 均用同一 `sql.Conn`，避免 reconnect/load balancer 切换目标。应用 DSN 变更或认证主体变化后，旧摘要不能批准新目标。

## 显式 apply

operator 和实际 target 摘要须由操作者核准后，才可执行：

```sh
/tmp/ls26-operation-schema-REVIEWED_SHA \
  --apply=device_gateway_ls26_operation \
  --expect-target-sha256=HASH_FROM_THE_REVIEWED_CHECK
```

只有固定表缺失时执行固定 `CREATE TABLE IF NOT EXISTS`。存在且 compatible 时不执行任何 DDL；存在但异常时拒绝。没有 ALTER、DROP、TRUNCATE、UPDATE、DELETE、INSERT 或业务表读取，不能用此工具清理 unknown/completed operation，也不能为 replay 创建例外。

schema 检查精确覆盖 InnoDB BASE TABLE、四列顺序/类型/长度、ASCII binary collation、NOT NULL/无默认或生成表达式、唯一完整 action_id 主键、无额外索引/约束/foreign key/trigger。MySQL 8 元数据不完整或查询失败均拒绝。因为 `information_schema.TRIGGERS` 会隐藏无权限的记录，还要求当前认证主体有直接可见的 global/schema/table TRIGGER 权限，以证明 trigger 列表完整；仅角色间接权限暂不支持、未知即拒绝。本工具不会自行授予任何权限。

DDL 不是事务。超时、断线或 ACK 歧义不能声称回滚；工具标 `ddl_ack_unknown=true`，仅对同一连接作有期限的只读 schema 重查，绝不重试 CREATE。即使重查已 compatible，歧义 apply 仍以错误退出，交操作者保存证据并另行默认 check。若成功 ACK 后核验失败，也仅报告待核查，不做补偿或删表。

## 本地验证与交付

独立编译：

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o /tmp/ls26-operation-schema ./cmd/ls26-operation-schema
go test ./cmd/ls26-operation-schema
go vet ./cmd/ls26-operation-schema
```

opt-in 真实 SQL 测试只接受 `LS26_OPERATION_SCHEMA_TEST_DSN` 指向 loopback、固定 `ls26_operation_schema_test` 的专用空库。该变量**不被 operator 读取**。fixture 可创建/移除测试表、trigger 和测试账号；正式 binary 的行为不包含这些测试代码。不得给测试传业务 DSN。

真实 MySQL 8.4 tmpfs 验证覆盖缺表 check 零写入、固定创建和幂等、有 payload 的现表不变、异常类型/额外列/索引/trigger/FK 拒绝、错误目标摘要零 DDL、隐藏 trigger 元数据 fail closed，以及 CREATE 发生/未发生两种 ACK 丢失均只查询且不重试。tmpfs 不代表掉电耐久证明。

此命令只准备独立 operator，不部署 Gateway、不创建 grant、不修改个人归属、不发送任何设备命令。线上上传、执行默认 check 和 apply 必须分别使用实际已审 binary/hash 与目标证据；本次本地测试不代替线上授权和 schema 验收。
