# 单台 LS26：离线状态迁移和 Linux 单实例运行

本文件针对当前 `arcs-mini`，延续已有产品、node、正式单设备 tokens、操作去重和聊天墓碑。显示名 `LS26 USB` 可保留。2026-11-03 当前已通过 Consumer 正式权威核实个人绑定，发声版 Gateway 已部署为 generation80、ready1，播报开关仍为 false；专用 PVC 已 Bound，操作表经独立只读核验匹配，适配器 v6 的 Linux amd64 固定依赖和离线模拟已验证。**源 Mac 仍运行，没有停止、导出真实 tokens、迁移身份或启动云端 Gadget。** 真实 Impo 播报、人工听测与 Mac 关机均未验收；最新分层结果见[首台 LS26 精确播报验收](../docs/LS26_SPEECH_ACCEPTANCE.md)。

## 已有工具与严格范围

```sh
python -m impo_devices.migration export --help
python -m impo_devices.migration verify --help
```

`export` 需要 `--source-stopped`，并非代替操作人实际停止源进程。工具尝试非阻塞持有现有 `state/arcs-mini/run.lock`（与 `runtime.process_lock` 同文件）；被占用立即拒绝，导出期间始终持有。文件锁只保护**同一主机、同一状态目录、遵守此锁的进程**，不能证明另一主机/副本没有活动 Noise 连接，也不能阻止导出后旧实例被人重新启动。独立聊天探针、诊断脚本和其他可能写本设备状态的进程也必须先停止。

输出是新建的私有目录，目标必须不存在、父目录必须已存在且私有，不覆盖任何已有文件；失败可能留下没有 `manifest.json` 的不完整私有目录，该目录不能启动。它不是完整工作区备份，不会打包源码或 macOS 虚拟环境。

| 输出 | 范围与语义 |
| --- | --- |
| `device-map.json` | 原 id/owner/physical chip/product/node/别名、原 route 和能力；网络源另保留已核实 canonical cloud scope，不含 service token |
| `state/arcs-mini/identity.json` | 原稳定身份，必须与配置逐项一致 |
| `state/arcs-mini/pairing.json` | 只允许当前正式 device-token schema，原 node 和 tokens 保留；不重新配对 |
| `state/operations.sqlite3` | SQLite backup API 先读一致快照，再从空库重建仅 `source=target=arcs-mini` 的所有记录；完成、unknown、expired 和未定 dispatch intent 均保留 |
| `state/arcs-mini/network-operations.sqlite3`（存在时） | 同样经 backup API 和空库重建；19 列 schema、原 owner/physical/node、canonical cloud mapping、request/invoke/ActionID、原 body 与 SHA256、phase/command/arguments 全部校验；保留 prepared/unknown，绝不补 POST |
| 设备目录内通过 schema 校验的 TurnReducer JSON | 保留 session scope、requests、parents、emitted 去重和取消墓碑；导出副本的活跃轮次本地标为 cancelled，并丢弃 pending 回复文本；**不修改源文件，也不证明远端 Agent/工具已取消** |
| `manifest.json` | 明确 scope、记录数/状态、排除项、SDK/配对依据版本、每文件大小和 SHA256；最后写入，作为完整性标记 |

源共享 SQLite/WAL 不裸拷贝。已提交但尚在 WAL 的内容会进入一致性快照；其他设备行不会进入新库或残留页。发现本 LS26 与其他设备交叉的操作历史、未知设备状态文件、身份冲突、新增持久表/列或缺失墓碑时会拒绝，要求先明确处理，不能丢弃历史继续迁移。snapshot 不会把未提交事务当作已提交记录。

明确排除账号级 developer key、账号配对准备文件、Reachy、HA、其他设备、日志、进程锁、socket、活动连接、USB/ADB 配置、旧回复文本和 Mac venv。文件 0600、目录 0700；CLI 只输出核验状态、文件数和 manifest digest，不输出 token 或原始状态内容。配对 token 本身仍是敏感数据，传输应使用已经核实主机身份的 SSH/SFTP 等受保护路径，并保留私有权限。SHA256 是完整性校验，**不是签名或来源认证**；目标核验得到的 manifest digest 还须与源端单独记录的值比对。

## 新环境先准备，不启动第二实例

2026-11-03已恢复ACK受保护访问，并确认目标节点是amd64。当前按同Gateway Pod侧车准备切换，经`127.0.0.1:18080`调用，详见[实际部署条件](../docs/ls26-k8s-conditions.md)。个人绑定已走正式 Consumer/Platform 流程，并由 Consumer 自己数据库中的当前权威再次确认 active + unique；Gateway 通过显式 Consumer 内部凭据实时核验，不能从 Gateway 库缺 Consumer 表推断绑定不存在，也不能仅配置 grant 绕过。Gateway generation80 已 Ready，实际 grant 文件为 UID100:GID101、0600 普通文件，speech=false，尚未附加适配器。专用 `test/impo-ls26-state` local PVC 已 Bound、Retain，目录 UID/GID10001、0700，尚未导入身份；不复用 `test-infra-data`。固定操作表只创建一次，随后独立只读进程返回 `compatible_no_change`。

私有证据字段可在 `.impo-devices/evidence/` 核对：`ls26-consumer-authority-prespeech-20261103.json` 的 active/unique 与 scope 匹配结果；`ls26-gateway-voice-stage-applied-20261103.json` 的 generation/image/speech_enabled/adapter_attached；`ls26-dedicated-local-storage-binding-20261103.json` 的 phase/application_state_migrated；`ls26-operation-schema-independent-read-result-20261103.json` 的 schema_state/ddl_attempted。文档不复制主体 ID、token 或 DSN。local PV 仍依赖该节点磁盘，Retain 不代替离机备份，1Gi 声明不等于文件系统硬配额。

`deploy/Dockerfile.ls26-network`只使用经过`release verify`的无凭据源码包解出的独立context；不要把整个当前工作区传给Docker。固定Python官方index含amd64，Linux依赖版本保持不变并保存pip制品报告，vendor完整性检查不变。镜像默认以UID10001运行启动检查，要求既有单设备identity、pairing、完整core ledger及可选network ledger；不创建身份或缺失库。它只恢复该UID自有state的0700/0600，拒绝软/硬链接、错owner、错scope/schema/body hash以及未批准marker，再执行原runtime。此marker不证明旧主机或旧Pod已停止；必须另外取得停止和fencing证据。

当前切换候选为Gateway Pod侧车，systemd保留为备用落法，不可同时启用。侧车会耦合Gateway生命周期，首次发布及后续更新需显式停止旧身份并确认旧进程退出；replicas1、RollingUpdate maxSurge0、RWO和flock均不能单独当作跨主机单实例证明。旧/新Pod可能在终止期间重叠，不得据策略字段就直接启动第二份身份。

当前使用既有 ACK 常开节点准备目标环境，不新增购买主机。独立于 Mac 的网络必须能到 Impo、受保护 Gateway 和既有 TTS 路径；不要用 Mac SSH 转发、热点、音频服务器、Wi-Fi ADB 或 HA VM 充当运行条件。不开放 Gateway internal/debug 到公网。

目录约定：

- `/opt/impo-ls26/app`：经 `impo_devices.release` 校验的无凭据源码包；vendor 保持 SDK `f554294432dc0af7c5aadbbfa916e5b212f5503c`。
- `/opt/impo-ls26/venv`：Linux 上新建 Python 3.12 环境，禁止复制 `.venv-impo`。
- `/etc/impo-ls26/device.json`：仅此设备配置，从 `config/devices.ls26-network.example.json` 准备；top-level product/node/owner/physical 必须来自原映射，不重新生成。
- `/etc/impo-ls26/device.env`：仅 `REPLACE_WITH_PRIVATE_CREDENTIAL`，token 必须是经过服务端授权的窄作用域 grant。禁止加入账号 developer key、HA token 或 debug token。
- `/var/lib/impo-ls26/state`：新迁入的唯一运行状态，专用 `impo-ls26` 用户拥有，目录 0700。

依赖版本固定在 `deploy/ls26-linux.requirements.txt`。适配器 v6 Linux amd64 镜像的固定依赖安装、安装制品与离线模拟验证已通过，镜像 digest 为 `sha256:0d1800b6fde449a03dc08912a2a4d9d655da5f25e0b2a2bbba67fde50150291d`；私有 release 的 `runtime-installed-wheels.json`、`verification.json` 和 `image-offline-qa.log` 保留版本及 QA 证据。这不证明目标 ACK 上正式 Noise 长连、真实 Impo 请求或设备效果已通过。若采用 systemd 路线，仍须在该实际主机重建环境并记录版本/制品，不能复制 Mac venv。环境安装命令不启动正式身份：

```sh
python3.12 -m venv /opt/impo-ls26/venv
/opt/impo-ls26/venv/bin/python -m pip install --only-binary=:all: -r /opt/impo-ls26/app/deploy/ls26-linux.requirements.txt
```

运行源码发布包不含测试、状态或凭据。验证测试须使用独立的无凭据 QA 包，从该包的工作目录运行 `python -m unittest`；不得假定发布包内存在 `tests`。安装源码时将文件权限设置为专用服务用户可读，代码和依赖不放入私有状态包；解包保留的0600文件若由root拥有，必须先明确调整所有权/读取权限再启动。目标Linux的新依赖环境和模拟检查分别记录；不要把测试通过写成实机验收。

配置先保持 `enabled=false`、`commands=["device.health"]`、`writes_enabled=false`、`allowed_targets=[]`；健康能力需要真实设备 getter，不能把旧 USB 值75填成网络读回。源 USB 配置中的 `usb_serial` / `adb_path` 不进入新服务配置。provider 的 `source_node_id`、`owner_ref` 和 side-ledger 路径由 runtime 从原 identity 和状态目录注入；云端 `user_id/tenant_id/product_id/device_id/robot_device_id` 必须另由受保护服务证据核实，不能用芯片 ID 猜 canonical device ID。

`deploy/impo-ls26-network.service.example` 是专用单设备 systemd 单元。创建专用 Linux 用户，安装为 `impo-ls26-network.service`，配置文件/环境文件归该用户可读且 0600，配置目录 0700。单元隔离 USB 设备，只允许持久状态目录写入，使用 `KillMode=control-group`，并由当前 runtime 持有本节点 `run.lock`。在阶段准备时**不要 enable/start，不创建 activation-approved**。有关单元语义参见 [systemd 官方服务文档](https://www.freedesktop.org/software/systemd/man/latest/systemd.service.html)（2026-11-02核对）。

## 经确认后执行的一次切换

以下是未来现场切换步骤，**本轮未执行**。

1. 新环境的源码、Linux 依赖、单设备配置、grant、受保护入口和持久卷准备完成；使用无正式身份的方式验证网络/TLS/权限。保留只读默认，不先启动正式 Noise 连接。
2. 停止旧实例接收新请求，等待可确认的在途操作结束；未知结果按原请求/ActionID只读查询，不能新建ID重做。停止独立聊天探针，处理活跃轮次的本地取消；本地停止不等于远端工具取消。
3. 在 Mac 停止 `ai.impo.ls26-usb`，禁用其自动启动，确认旧 PID/子进程均退出、旧 Noise 连接关闭，且没有手动 `scripts/run-ls26-gadget.sh` 或其他副本。由操作人/管理平台保存停止和禁用证据。**无法证明旧主机停止时，不启用新实例。**

   现有线上产品manifest包含health和setter，而只读network实例只注册health；直接启动会出现 `manifest_mismatch`。因此旧实例停稳后，由管理端使用**现有**账号key，按已验证正式产品API把**同一产品**的dev manifest暂改为health-only，保留原产品、配对与节点。只有管理端操作，账号key不分发到云实例。网络health实测通过并核实真实播放能力后，本次播报按[发声验收流程](../docs/LS26_SPEECH_ACCEPTANCE.md)切换为health+say，与实例commands和各权限开关保持一致；当前独立grant禁止volume set，不能顺带恢复setter。以后若需要音量写入，须另行核实授权、目录和独立读回。当前旧USB仍运行，**本轮没有执行线上manifest更改**。
4. 在旧主机由操作人运行一次导出，目标选全新、非源状态子目录的私有路径。例如已创建 0700 的 `/PRIVATE/TRANSFER` 后：

   ```sh
   .venv-impo/bin/python -m impo_devices.migration export --config impo-devices.local.json --device arcs-mini --destination /PRIVATE/TRANSFER/ls26-cutover-UNIQUE --source-stopped
   ```

   保存 CLI 的 manifest digest。源状态保留作证据；停止的旧主机仍不可自动恢复运行。工具没有自动移动或删除源密钥。
5. 使用受保护传输发送这个**单设备目录**，Linux 端在不启动服务的条件下核验：

   ```sh
   /opt/impo-ls26/venv/bin/python -m impo_devices.migration verify --bundle /PRIVATE/RECEIVED/ls26-cutover-UNIQUE
   ```

   比对源/目标 manifest digest，核实相同 product/node/physical、ledger 记录数和已保留的取消/回复去重。不要把源 shared DB 整体覆盖到目标。
6. 经 verify 后，将 bundle 的 `state` 复制到**尚不存在**的 `/var/lib/impo-ls26/state`，而不是合并或覆盖已有 state；如目标已存在状态，先停止并明确核对其代际，不能替换丢弃。设置专用用户权限。verify 针对离线包；运行后的数据库变化会使原 digest 失效，不能把变化中的 state 当原离线包继续验签。
7. 对照原映射完成 `/etc/impo-ls26/device.json`，只切换到 `lifelike_network`，仍保留 health 和 `writes_enabled=false`。操作人再次确认源停用，核对身份和云scope后才将此唯一设备设为 `enabled=true`；记录来源停止证据和 bundle digest 后，才建立 `/etc/impo-ls26/activation-approved`（0600）并允许新服务启动。这个文件只表示批准，不能提供跨主机防双活。
8. 启动唯一服务后，先核实原产品/节点/token身份稳定，做真实 Impo 平台连接及只读 network health。桌面与 iPhone/另一客户端分别记录，然后按受保护接口和真实 catalog 开放必要物理写入；不在只读验收前自动加入 `speaker.say`。
9. 现场才验证独立供电、自身网络、没有 Mac 数据线/转发/热点，最后在另一观察客户端可用的前提下关 Mac。网络设置/独立读回、播放事件、人工听测、Mac关机通过分别记录。

如果部署到现有集群，至少 `replicas: 1`、`strategy.type: Recreate`，所有更新和重建都等待旧 Pod/连接退出，同一个持久卷保存 ledger，并使用存储支持的单写约束。`ReadWriteOnce` 仅限制单节点，仍可被该节点的多个 Pod 挂载；支持时优先 `ReadWriteOncePod`，并保留同状态目录进程锁。不得使用普通 RollingUpdate、空临时盘、两份复制状态或多主机各自的本地锁声称单实例。节点失联时须先完成旧节点 fencing/终止证明；不能仅凭新 Pod Ready 或旧 Pod Terminating 就启用同身份。依据：[Kubernetes PV访问模式](https://kubernetes.io/docs/concepts/storage/persistent-volumes/#access-modes)、[Recreate更新策略](https://kubernetes.io/docs/concepts/workloads/controllers/deployment/#recreate-deployment)（2026-11-02核对）。此处只给运行约束，不新增第二套集群模板。

## 回滚必须带回最新状态

**禁止直接启动保留旧数据库的 Mac 实例。** 云端只要可能已处理请求，原 Mac DB 和 tokens 就可能已经过时，refresh token 也可能已轮换。

先在当前 Linux 端停止接收新请求、处理/记录在途未知，停止并禁用服务、移除 activation-approved，确认进程和连接退出。再用同一 export 工具导出**最新 Linux state**（包括 network-operations、核心ledger、最新 pairing tokens 和全部取消/回复去重），校验并安全传回 Mac 的全新状态根。Mac配置保留原身份，指向这个新状态根；旧 Mac state 保留而不覆盖。继续网络路线时重核受保护入口，管理端按实际只读/写入注册能力核对同一产品manifest；任何改回 USB 的决定另行审查，未知网络动作不能因回滚而用 USB 重做。完成这些步骤和单实例证明后才能启用 Mac。无法取得最新 ledger 或无法确认新实例已停止时，回滚保持停止，不能用陈旧库“先恢复再说”。

## 模拟验证

```sh
.venv-impo/bin/python -m unittest tests.test_migration -v
```

测试仅操作临时夹具，覆盖被占用的实际同名进程锁、显式停止声明、WAL已提交记录、单设备数据筛选与无残留页、全部结果/未知去重、原身份/token不变、TurnReducer本地隔离且源文件不变、network原body/hash/ActionID迁移、错scope/schema拒绝、禁止覆盖、权限、digest/异常文件检查及无秘密输出。它们不证明旧主机真的停止、跨主机fencing、Linux部署成功或任何设备物理效果。
