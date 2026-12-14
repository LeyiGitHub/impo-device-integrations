# 显示设备国内中继修复（2026-12-11）

## 2026-12-11T18:03:28+08:00 追加：OnePlus 已原位升级并注册

**当前总计：已安装1台（OnePlus），待安装2台（小米电视、X6）。** 下文17:26的“三台均未安装”结论为历史快照。

- 用户提供并核对无线调试地址 `172.16.8.101:40445`；mDNS广播序列号一致。既有ADB信任连接成功，未新增配对。读取确认 OnePlus / IN2010 / ff8e529b / Android13 / ARM64；安装前版本0.9.3、UID10302。
- 安装前两次只读检查应用无运行进程、无活动播放会话。已从设备拉取实际已装0.9.3 APK备份，签名与候选0.9.4相同。保留本地独立配对历史恢复副本；Android非调试包限制run-as，**未导出设备当前私有配对/账本快照**。
- 执行 `install -r` 成功，未卸载或清数据，未重新导入配对。读回版本0.9.4、versionCode22、UID仍10302；再次拉取实际安装APK，SHA256与交付包完全相同：`fecb5e7353e992e7b990a59cb55ee37633571c9fe634164c5a50fc8c191657cb`。
- 为验证维护结果启动原应用Screen；没有发送播放、显示、语音、动作或历史任务。18:00:57日志“加密通道已建立”，18:00:58收到“电视已注册 · 等待链路确认”。源码对应已收到注册响应无error、已发送heartbeat，不仅是发出注册请求。
- 启动时 `ss -ntpe` 现场证实UID10302有两条ESTAB到 `39.108.110.91:9443`，与此包共用中继的API和WS启动链一致；其他应用的公网连接不算IMPO连接。该启动流程先成功获取VM再建立认证Noise并注册，因此设备API和控制链启动通过；未强制触发真实refresh。
- 后续应用和Go worker仍在运行，日志未见本轮断链/崩溃，媒体会话不活跃。**后续IPv4 socket dump遭遇系统netlink Permission denied，不能把首次快照外推为持续稳定监测**；不以该读取限制断言已断链。
- 保留边界：外接屏实际画面/声音、强制凭据刷新、长期稳定性未验；小米电视和X6仍待可达后备份安装。未主动播放或动作。

证据 `.bridge/route-fix-displays-20261211/oneplus-followup/`，目录0700、文件0600，含实际旧包、同签名检查、安装日志、安装包读回、注册日志、带UID的启动socket、后续权限限制和`verification.private.json`。本次部署依据本会话用户授权，未改其他源码/服务。

---


完成时间：2026-12-11T17:26:25+08:00。范围：小米电视、OnePlus8 客厅屏、X6 客厅盒子。

## 交付状态

**源码修复、离线验证、原签名安装包均已完成；三台设备均未安装，实机路线/认证/显示验收未完成。** 本轮没有可读目标设备，不能判为闲置或已部署。

| 目标 | 安装包（私有证据目录内） | 当前阻塞 |
|---|---|---|
| 小米电视 MiTV4 | `impo-displays-0.9.4-domestic.apk`，版本22，API23+，ARMv7/ARM64 | 历史受信 `192.168.31.149:5555`，8秒连接超时 |
| OnePlus8 IN2010 / 客厅屏 | 同上，各自保留本机独立配对 | 历史受信 `172.16.8.192:37021`，9秒连接超时；mDNS未发现历史序列号 |
| X6 客厅盒子 | `X6-Impo-API19-0.2.1-domestic.apk`，版本6，API19+，ARMv7 | `172.16.10.196:5555` 连接拒绝 |

`adb devices -l` 初次及复查均无设备。mDNS出现其他 Android 广播，但身份不匹配已知目标，未连接这些设备、未新增配对、未操作桌面IMPO。地址结果只证明本次维护不可达，不证明设备离线。

## 改动与保留

- `tv/direct/gateway.go`、`x6/display/direct/gateway.go`：仅受限IMPO网关 TCP 拨号改为 `gadget.itoy.cn:9443`；TLS证书校验/SNI固定 `gw.itoy.cn`。保留IPv4多地址交错拨号和TLS1.2下限。
- 两套 `main.go` 的设备API客户端使用专属 `gatewayTransport`：克隆请求，HTTP Host及网络URL改为 `gw.itoy.cn`，原配对逻辑URL、路径、查询、授权头不变。VM读取和凭据刷新共用此客户端，不会只修WS漏掉refresh。
- 两套 `main.go`、`cli_chat.go`：控制/诊断WS URL使用 `gw.itoy.cn` 以生成正确HTTP Host；共用上述 `dialGateway`。配对文件及严格生产入口校验没有改动。
- `x6/gadget/src/main/python/x6_gadget.py`：`secure_connect` 限定原生产WS路径，然后改业务URL为 `gw.itoy.cn`、底层TCP覆盖为 `gadget.itoy.cn:9443`、SNI为 `gw.itoy.cn`；保留拒绝重定向。`RelayHTTPSConnection` 同样拆分TCP与TLS身份，覆盖VM读取和refresh；失败关闭原始socket。
- 版本：电视/一加 `0.9.4`；X6 Python及两种构建配置 `0.2.1`。API19实物包已构建；现代API21构建配置同步版本，但未另构建现代包。
- 采用**固定国内路线、失败关闭、不静默直连回退**。沿用官方中继地址和业务身份；没有复制官方自动地区查询/三次失败后十分钟公网fallback状态机，因此不需要地区查询决定路线。失败仍由原有重连处理，代价是中继不可用时暂时断链，避免重新绕过中继。
- 媒体图片、视频、语音资源URL和原生家庭显示功能不改。没有重新创建产品、配对、签名、设备账本，没有重放历史任务，没有主动播音、录音、动作或显示测试。
- 未修改 `impo_devices/motutu_link.py`、`impo_devices/link.py`、vendor、Reachy或其他设备服务。修改前保存116个范围内源码文件SHA256及副本，逐文件校验基线后写入；最终变化清单见私有证据。

## 验证结果与边界

1. `bash tv/check.sh` 通过：家庭状态保留、播放取消、准备保持、过期ID及翻页边界检查；Go test/vet通过。`x6/display/direct` Go test/vet通过。
2. Python3.8、现有依赖环境执行 `pytest -q x6/tests`：**101 passed**。新增测试覆盖API TCP/SNI、TLS失败关闭、WS TCP/SNI/HTTP业务URL、拒绝陌生入口与重定向；Go测试覆盖API读取/refresh相同传输、Host/授权头/路径保留、原请求不变及陌生地址拒绝。
3. 初次用unittest按类名字典序跑全目录，旧测试 `test_stop_after_network_event_loop_closed` 因前面 IsolatedAsyncio 测试清除默认loop失败；没有修改生产逻辑来适配该runner顺序。按本项目pytest运行全套101项通过，保留两份runner记录。
4. Mac上无凭据实测Go及Python正式传输：TCP peer `39.108.110.91:9443`，SNI `gw.itoy.cn`，证书验证开启，`/health` HTTP200；WS升级未带凭据返回HTTP401。未进行Noise握手、注册或设备指令。Go live测试默认skip，需显式 `IMPO_ROUTE_LIVE_TEST=1` 才联网。
5. 两包构建并经apksigner验证。电视/一加签名与原 `0.9.3` 相同；X6签名与原API19 `0.2.0` 相同，支持保留数据的覆盖升级。API19构建使用本机JDK17、Python3.8、现有Gradle缓存。首次错误JDK路径已纠正，最终BUILD SUCCESSFUL。
6. **Mac连通性和构建不能替代设备认证或实机验收。** 未触发真实refresh、没有验证设备当前TCP、配对有效性、实际屏幕和家庭显示效果，未验证长期稳定性。

## 产物校验

| 文件 | SHA256 |
|---|---|
| `impo-displays-0.9.4-domestic.apk` | `fecb5e7353e992e7b990a59cb55ee37633571c9fe634164c5a50fc8c191657cb` |
| `X6-Impo-API19-0.2.1-domestic.apk` | `4416b66465c2685a091b16c3bdde7bd2fdfb207de6dcafec614bc7c81d591ed0` |

## 继续部署时的具体步骤

先重新发现既有受信ADB，仅对核对型号/序列号/ABI后的目标继续。读取应用版本、安装签名、前台/播放状态和当前运行连接；确认闲置，备份该设备现有APK和可读配对/账本后再操作。所有ADB命令必须显式指定目标 `-s`。

- 小米/OnePlus：包名 `cn.itoy.impo.tv`，原位 `adb -s <已核实目标> install -r <impo-displays-0.9.4-domestic.apk>`。
- X6：包名 `app.x6.gadget`，原位 `adb -s <已核实目标> install -r <X6-Impo-API19-0.2.1-domestic.apk>`。

不卸载、不清数据、不重导配对。安装后在原应用正常运行时只读确认版本、注册和实际TCP peer，分别标注控制WS、API/refresh的证据强度；不要为了验收自动播放/动作或重放任务。如缺少Android运行态取证权限，明确保留缺项。回滚沿用相同签名的旧包，必要降级用 `install -r -d`，前提仍为闲置与设备备份；旧包仅是候选回滚基础，不替代目标现装版本备份。

## 私有证据

根目录 `.bridge/route-fix-displays-20261211/`：目录0700，文件0600。包括 `baseline.private.json`、`baseline/`、`changed-files.private.json`、ADB发现记录、Go/Python测试/构建记录、无凭据实测、两包及签名连续性、`rollback/` 旧包。API19默认构建输出也位于 `x6/dist/X6-Impo-API19.apk`；以本目录版本化产物及哈希交付。

报告不包含令牌、配对内容或用户家庭数据。未部署数量：3；已部署数量：0。
