# IMPO 家庭日历 MCP 测试接入

IMPO 群组中的家庭成员通过对话共用一份日程。服务以 HTTPS Streamable HTTP 接受工具调用，以独立家庭凭据选定日历。上海时间，原日历编号、标题、时间与持久卷继续使用。

## 实施顺序与验收状态

1. 保留原 test Deployment 和读写卷，将执行入口切换到 impo_devices.calendar_mcp。部署清单由 deploy/family_calendar_mcp_test.py 生成。集群 Secret impo-family-calendar-mcp 的 access 字段保存凭据 SHA-256 到家庭和身份的映射。启动时加载，轮换后需要重新滚动部署。
2. 群组连接只使用共享日程的查询、创建、修改、取消。写操作带请求编号；重复请求返回原结果。修改和取消需要读取当前版本。按周创建 1–52 次，每一次均有独立编号。共享身份没有成员代签权限。
3. 2026-12-07 已验证 test 外网入口的认证、工具发现、增查改删和取消后读回。本地验证旧数据、重复请求、成员确认、改期重确认、过期写入和两个家庭隔离。
4. 2026-12-07 13:01 手机测试显示 connected、4 个工具。13:14–13:17 在桌面端确认「美景科技 → 更多 → 群组智能体设置 → 外部服务」列出了已连接的家庭日历，并在该群主聊天启用“召唤应诺”。自然语言查询没有到达 MCP。第二轮明确指定 calendar_create、测试标题“联调-青禾-7319”和请求编号 check-qh7319-create，智能体报告目录检索零匹配。同期服务端没有 MCP POST，按标题和请求编号只读回查均为空。群聊工具发现未通过，尚未产生可供群内改期、取消的测试日程。目录加载、过滤或检索的具体原因须由 IMPO 运行侧进一步确认。

## 群组接入

进入 IMPO「美景科技」空间，在「连接 → 添加自定义连接」填写名称“家庭日历”、地址 `https://gateway-test.dbpi.cloud/impo-family-calendar/mcp`，认证选 Bearer Token。测试群组专用令牌保存在本机权限 0600 的 `.impo-devices/family-calendar/mcp-group-token`。仅粘贴至连接认证字段。测试并保存后应发现四个工具。

群内验收依次请 IMPO 创建一条带唯一标题的临时日程、按日期查询、改到次日、再次查询、取消并回查。核对同一日程 ID 及修改后的版本，同时确认群成员可以查询同一份数据。若所在群组没有添加权限或工具不可见，记录当前空间、角色和界面返回。个人空间的连接不能代替该验证。

测试部署当前只有群组共享身份；按成员授权的分工逻辑已做本地验证。主动提醒、通知投递、锁屏送达不属于本次基础日历版本。

## 本地验证

`python3 -m unittest discover -s tests -p test_calendar_mcp.py`

`python3 deploy/family_calendar_mcp_test.py` 输出可复核的 ConfigMap、Deployment、Service、Ingress；要求 test 中已有同名 PVC、集群拉取凭据和上述 Secret。数据目录为 /state，主家庭沿用 /state/calendar.sqlite3。回滚代码时保留持久卷。
