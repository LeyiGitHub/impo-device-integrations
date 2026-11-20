# LS26 接口部署准备（未执行）

合同与验收限制见 `../../docs/ls26-network-control.md`。本目录不含真实目标、token、账号key或业务DSN。

1. 在当前有效 Gateway 的私网/集群环境确认目标唯一账号绑定、租户/产品/固件ID/canonical ID和持有控制连接的实例。SLS线索不能直接填grant。没有权限/受保护入口则保持关闭。当前verifier仅支持已有Consumer有效绑定；客服/SaaS产品账号模型尚待核实，不能把管理员/产品所有者当consumer_user；用户授权的个人绑定修正须走Consumer正式流程，不使用ensure-binding、演示身份或直写SQL。
2. 审查并在批准的持久库运行 `../sql/ls26-network-control.sql`。应用不自动迁移。所有副本共享该表；授予应用新表 SELECT/INSERT/UPDATE；保留未知操作，不定期删除以重新执行。
3. 新增独立单设备随机 bearer grant；服务端保存其SHA256，适配器保存原token。授予读权限先验 health/catalog，不打开 setter。验证时间和到期时间必须真实、有效期不超过24小时；文件0400/0600，Kubernetes Secret卷需明确 `defaultMode:0400`，确保服务UID可读，不能依赖group可读。
4. 通过既有受保护配置挂载 grant 文件并设置 `DEVICE_GATEWAY_LS26_CONTROL_GRANT_FILE`，必要时设置独立持久库DSN。不要修改当前public ingress的路径允许表，也不要把debug/internal开放公网。只允许已核实适配器网络通过受保护Service访问这三个接口；现有设备入口/其他服务网络规则须保持，不使用独立默认拒绝策略覆盖既有网络。
5. 配套发布Consumer只读authority `POST /internal/gateway/v1/devices/{id}/ownership/verify`。Gateway通过既有私网 `DEVICE_GATEWAY_CONSUMER_SERVICE_URL` 和显式 `DEVICE_GATEWAY_CONSUMER_INTERNAL_TOKEN` 调用，凭据仅由既有Consumer内部Secret注入；与Gateway/Debug/integration token分离。Consumer使用自己的DB，不修改Gateway registry DSN/跨库授权。无authority/凭据/真实DB/当前唯一active绑定时拒绝，不用同库/静态身份回退。
6. 使用真实设备 context 验证 user/tenant/product/device/robot/source/session/epoch/catalog 与独立产品映射一致。只有正式网络路径、当前状态和真实目录核实后，由授权操作员修改 `allow_volume_set`，不是程序自动开写。
7. 重启应用按既有发布规范，记录源码SHA、镜像及真实namespace；本分支没有构建推送或部署。单设备适配身份迁移由Impo工程执行：停旧Mac实例后才开新实例，保留一致性备份及最新ledger。此接口的未知操作不能通过USB或另一ActionID重做。

回滚：先停止相关适配器的新请求，撤销/移除grant或清空功能开关，再按既有流程回退应用镜像。保留新增操作表与全部最新记录；删表或恢复旧快照会丢失去重依据。已发出的效果不因回滚而被撤销。不要将本目录示例直接当作已批准部署资源。
