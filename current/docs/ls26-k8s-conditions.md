# LS26 在 ACK test 的部署条件与两案影响

2026-11-02（Asia/Shanghai）初检，2026-11-03 当前增量如下。context：`206120986962036105-c5e4af67ae52f413d8f875b0a354278e6`；namespace：`test`。初检只查询元数据、配额、网络正式配置，并在既有 Python 容器执行无凭据 DNS/TLS/HEAD 和版本读取；下文早期数值均保留其采样时间。本次仅离线更新文档，后续实际发布/存储结果引用独立证据。

个人绑定已通过 Consumer 正式权威核实 active + unique；Gateway 以显式 Consumer tokenRef 调用该权威，不再使用错误的同库绑定推断。发声版 Gateway 已部署为 generation80、ready1，实际 grant 为 UID100:GID101 的0600普通文件，speech=false，尚未附加适配器。专用 `test/impo-ls26-state` 已 Bound，操作表经单次创建和独立只读 `compatible_no_change` 核验；适配器 v6 的 Linux amd64 固定依赖和离线模拟已通过。**源 Mac 仍运行，身份迁移、真实 Impo 播报、人工听测与 Mac 关机均未验收。** 最新边界见[首台 LS26 精确播报验收](LS26_SPEECH_ACCEPTANCE.md)。

## 实际观察

| 项目 | 已确认结果 | 对本 LS26 的影响 |
| --- | --- | --- |
| 节点 | 唯一节点 `cn-hangzhou.10.20.2.164`，Ready、可调度、无 taint；amd64，Alibaba Cloud Linux4.0.5，containerd2.1.9，kubelet1.36.2-aliyun.1 | 需要 Linux amd64 镜像；先前 Lima arm64 测试不能代替它 |
| 节点可分配 | CPU7910m、memory30938308Ki、pods48；活动已调度42，requests约4081m/9622Mi；采样实际CPU296m、memory9769Mi | 节点层面有空间；请求合计为调度快照，非未来资源保证 |
| test 配额（初检历史） | pods29/29，limits.cpu27950m/28000m，limits.memory23200Mi/24576Mi，requests.cpu2441m/4000m，requests.memory7176Mi/10240Mi；LoadBalancer额度0 | 当时新增1 Pod被配额阻断；此快照已被下列末检覆盖，不能据此声称当前仍满 |
| test 配额（2026-11-03 00:12:53历史复核） | pods27/29，limits.cpu26250m/28000m，limits.memory21536Mi/24576Mi，requests.cpu2321m/4000m，requests.memory6888Mi/10240Mi；LoadBalancer额度仍0 | 该次采样下A/B预算均可容纳；不是新增资源后的当前值，激活前重核 |
| LimitRange | 默认request100m/128Mi、limit1CPU/512Mi | 草稿显式设置资源，避免默认1CPU进一步超额 |
| StorageClass | `alicloud-disk-essd/ssd/efficiency` 为Immediate，`alicloud-disk-topology-alltype` 为WaitForFirstConsumer；均disk CSI、可扩容、回收Delete | 有动态盘机制，但不等于已有空盘，也不代表ReadWriteOncePod已验证 |
| 专用持久盘（当前） | `test/impo-ls26-state` local PVC 已 Bound，Retain，固定既有节点；目录 UID/GID10001、0700，身份未导入 | 不复用 `test-infra-data`；仍需源停止、最新状态导入与备份。local PV 不提供节点故障迁移，1Gi 声明不是硬配额 |
| 镜像通道 | test使用VPC ACR；新发声版Gateway已实际拉取并部署Ready，适配器v6镜像已发布并核对Linux amd64制品 | 不读取或复制拉取凭据；适配器正式启动和Noise仍待切换 |
| Python可用性 | 初检既有turn-detector的依赖不满足要求；随后独立适配器v6完成固定Python/Linux amd64依赖安装及离线QA | 使用已核验v6制品，不复用ML应用镜像或Mac venv；原生目标预算与正式Noise效果另验 |
| 网络策略 | Terway1.17.6含policy容器；`eni-config`明确`disable_network_policy=false`、provider=ebpf；有K8s NetworkPolicy及Cilium CRD，初检为3条原生策略 | 配置和条数均为历史采样，激活前重核；未以新策略验证deny生效，CRD存在不等于FQDN策略已验证 |
| Impo出口 | 从test既有turn-detector容器直接DNS + 默认CA校验TLS成功；无凭据HEAD `impo.ai`返回200、`gadgets.impo.ai`返回404 | 证明该现有Pod当时DNS/TCP443/TLS可达；不代表新Pod策略、正式Noise鉴权、WebSocket长连或全部未来端点已通过 |
| Gateway传输 | Service `device-gateway.test.svc` 为ClusterIP172.20.59.53、HTTP18080，容器只声明18080；现有TLS变量指向Agent/语音出站mTLS | 未发现供adapter使用的私有入站HTTPS listener；出站mTLS不能代替此缺口 |
| 公网Ingress | 现ALB仅放行设备公开路径，未放行`/internal/integrations/v1/ls26` | 保持不变，不将internal/debug加到公网 |
| Gateway与操作持久性（当前） | generation80、ready1，发声版固定镜像已上线；speech=false、无adapter；固定四列operation表独立核验compatible | 仅完成服务端准备，不能据此宣称Impo迁移、设备播放或听测通过 |

Impo DNS当时地址：`impo.ai → 172.66.44.246、172.66.47.10`；`gadgets.impo.ai → 104.21.12.79、172.67.151.233`。这是采样，不是永久IP合同。正式pairing可能给出其他API/Noise hostname：激活前只提取其hostname进行核实，不输出token，再更新策略。没有把该既有Pod的Secret或环境变量值带到新实例。

## 案 A：独立 adapter Pod，Gateway 增加私有入站 TLS

`deploy/ls26-network-k8s.example.yaml` 是本案的可审查草稿：独立ServiceAccount且不挂K8s token、无Role/RoleBinding、1副本Recreate、amd64、只读根文件系统、专用PVC、仅单LS26配置。没有Service/Ingress暴露适配器。该旧草稿仅含Secret引用占位，不代表当前B案已准备的实际资源；账号developer key不进入常驻Pod。

adapter预算：request50m/64Mi，limit250m/256Mi。Gateway私有TLS sidecar初始预算：request10m/16Mi、limit100m/64Mi（待实际测量）。初检时两者合计使test `limits.cpu` 为 `27950+250+100=28300m`，Pod为30/29，当时需增加300m和1 Pod配额；这是保留的历史判断。00:12:53配额快照已释放空间，按相同预算为limits.cpu26600m/28000m、pods28/29、requests2381m/6968Mi、limits.memory21856Mi，当时预算可容纳；实际激活前仍须新查。专用PVC现已为本次单实例准备，但案A新增私有入站TLS和独立Pod尚未部署，B仍是当前最小候选。不要降低其他应用限额或停止不相关Pod腾资源。

最小可用TLS落法：在**既有Gateway Pod**新增入站TLS sidecar（或由Gateway实现等价私有TLS listener），只监听18443；独立私有ClusterIP Service `ls26-gateway-private.test.svc.cluster.local:18443` 选择该Gateway Pod，转发到sidecar18443；sidecar解密后只转发到同Pod `127.0.0.1:18080`。证书SAN必须匹配此私有DNS，服务器证书/私钥存入新专用Secret，adapter只持信任CA。证书链验证和hostname验证保持开启；信任bundle须包含公共系统CA和私有CA，不能只装私有CA使Impo TLS失效。

sidecar只允许GET/POST和`/internal/integrations/v1/ls26/`前缀，拒绝其他路径，禁用携带Authorization/请求内容的访问日志。正式grant仍由Gateway校验，TLS proxy不替代账号/设备/session/epoch/catalog授权。已在本集群运行的HAProxy3.2镜像可以作为待评估实现来源，但未经新配置/证书验证不能称此listener已可用。

只在adapter Pod增加TLS客户端/反向代理，**不会让远端现有HTTP Gateway链路自动获得TLS**；TLS终止必须位于Gateway侧或等价受控私有入口。sidecar加入Gateway会重建Gateway Pod，影响其现有设备连接，应与Gateway版本更新由root统一审查；本草稿不擅自包含会替换现Gateway Deployment的片段。

NetworkPolicy只选本adapter：无入站，只允许CoreDNS TCP/UDP53、test Gateway label的18443、当前采样Impo地址TCP443。原生NetworkPolicy不能表示域名；当前/32列表须激活前重核，并在地址变动时重新审核更新。不能放宽为0.0.0.0/0冒充域名最小权限。长期可评估已批准的FQDN出口/代理，但本轮不新增代理平台，也不凭Cilium CRD就声称FQDN受控。**不对整个Gateway Pod新建deny-ingress策略**，避免破坏其现有18080设备/ALB连接；Gateway新入口由TLS和窄grant保护，adapter出口策略限制本调用路径。

案A旧存储示例仍显式使用`storageClassName:""` + 待批准的静态PV名，20Gi是早期待评审量，不是当前落地卷或获准购买。当前B候选已使用专用local PV/PVC、Retain；不要套用旧示例替换它或复用既有应用卷。若以后另选动态盘，须重新确认费用、可用区、备份/回收策略和用户授权。操作流程不得删除PVC/PV；RWOP和驱动版本兼容性仍未验证。

迁入后state必须归UID/GID10001、目录0700、设备tokens文件0600；不设置fsGroup自动扩大文件权限。独立离线迁移/卷预置须安排在切换窗口，不能从仍在线Mac裸拷DB。草稿不自动init新身份、配对或取账号key，也不新增迁移Job占用集群资源。

## 案 B：adapter 放入既有 Gateway Pod（当前切换候选）

把相同adapter镜像、专用grant、配置和专用PVC作为Gateway普通sidecar，`base_url`使用 `http://127.0.0.1:18080`。这是明确的同Pod回环通信，符合现provider只允许loopback HTTP的规则，不关闭证书校验，也不把远端HTTP伪装TLS。Impo仍通过验证证书的HTTPS/WSS出站。

该案不增加Pod数，不需要新入站TLS listener/Service/证书。早期因仅余50m CPU limit，曾用request25m/64Mi、limit50m/256Mi作为离线试验起点，后尝试250m；两者均不能用作已验证发布预算。当前模板采用已通过离线QA的adapter request50m/64Mi、limit1CPU/256Mi：按00:12:53历史快照计算，namespace limits.cpu为 `26250+1000=27250m/28000m`，requests2371m/6952Mi、limits.memory21792Mi、pods27/29，当时预算足够；实际切换前仍须最新配额。1CPU离线模拟不证明原生目标预算性能或正式Noise重连、文本转发与延迟合格，仍待实测。ASR/TTS仍由原服务承担。专用卷和v6镜像已准备，最新状态导入仍不可省。

Gateway保持replicas1，RollingUpdate maxSurge0/maxUnavailable1；`deploy/ls26-gateway-sidecar.patch.example.yaml` 是早期战略合并示例，实际切换须按最新对象做CAS，不能直接替换完整Deployment。**RollingUpdate即使maxSurge0也可能出现旧Pod terminating与新Pod重叠，不能凭该参数证明单实例**。首次迁移及未来同身份更新都须先停接单、显式scale0、核实旧Pod/进程/连接退出并完成源fencing，再启动1副本。该身份切换窗口尚未执行；已完成的generation80发布仅更新Gateway和grant接线，未启动第二个Gadget。adapter使用专用UID10001和独占挂载，Pod仍共用原SA，不能套用案A独立SA。PVC只挂adapter，不能把配对token挂给Gateway容器。

代价：Gateway重启、升级、节点重建都会同时中断Impo适配；引入adapter/PVC故障可能影响Gateway Pod启动和整个服务的可用性；同Pod共享网络，NetworkPolicy无法分别约束两个容器，不能把案A的窄egress策略贴到Gateway Pod上导致其下游访问断开。对现有服务的耦合和切换重启影响仍需控制。adapter尚未附加；实际后续CAS应保留原gateway容器全部env、command、config/mTLS/OTA挂载，以及现有Pod SA、镜像拉取引用和卷。

现Gateway使用default SA、`automountServiceAccountToken=false`，Pod `fsGroup=101/OnRootMismatch`。同Pod无法给adapter分配独立ServiceAccount；保持既有SA不动，原token只通过adapter的SecretRef注入，state卷只挂adapter，账号developer key不进入Pod。不能把案A专用SA或窄NetworkPolicy直接套给整个Gateway。B方案继承原`acr-pull-secret`引用，不复制拉取凭据；发声版Gateway已实际拉取并Ready，适配器实际启动仍待切换。Gateway服务端grant已由UID100/GID101的init从独立Secret仅复制grant.json到私有emptyDir，目录0700、文件0600；Consumer authority凭据通过显式tokenRef注入，原env/TLS/OTA保留。

CSI/fsGroup可能把新state卷权限扩大，v6镜像ENTRYPOINT已实现并验证最小启动检查，patch不内联第二套代码：要求激活marker、既有identity/pairing/core ledger齐全、只有本设备state，检查全树均为UID10001拥有的常规目录/文件且无软/硬链接，再只对adapter自己的卷恢复0700/0600并exec原runtime；模板只透传`--config /etc/impo-ls26/device.json run arcs-mini`。它不chown、不访问Gateway已有config/mTLS/OTA卷、不新建身份或数据库。目标卷已准备UID10001，但真实身份和最新ledger尚未导入；不符时fail closed。该检查也可能使Pod未Ready，故不能先附加adapter再补状态。marker只代表操作人批准，不证明跨主机旧实例已死。

实际侧车候选从已核验的单设备配置准备：base_url=`http://127.0.0.1:18080`、原身份映射、health-only、writes_enabled=false；device.json与独立activation-approved配置投射到同目录，避免继承旧的not-approved marker。只有旧实例停稳及最新state核验后，才批准`source-stopped-and-state-verified`。专用grant Secrets和PVC已准备，Gateway服务端接线已部署；adapter配置激活、真实状态迁移和启动尚未执行。旧示例全0digest仍不可发布，已核验v6制品为`sha256:0d1800b6fde449a03dc08912a2a4d9d655da5f25e0b2a2bbba67fde50150291d`。侧车上线仍会重建Gateway Pod，需控制设备重连影响；源码/产品manifest更新由root统一执行。

## 激活与回滚的共同门槛

案A旧草稿仍有`impo.ai/ls26-source-stop-verified` schedulingGate、关闭配置与不可用digest占位，不是当前可直接上线文件。当前B候选已有真实v6镜像、专用PVC和grant，但源端停止/禁自启、最新账本/墓碑导出导入、正式Noise及真实health仍未执行。只有映射、状态、目标权限、网络与最新配额都核实后，才由同一操作者批准唯一身份激活；Gateway generation80 Ready不能代替这些门槛。

切换前还须用已授权管理入口将**原产品**manifest改成health-only，使只读network注册与产品合同一致；真实health和播放能力通过后，本次精确播报再按[发声验收流程](LS26_SPEECH_ACCEPTANCE.md)切为health+say。当前grant禁止volume set，不能顺带恢复setter。均不重建身份/配对，不把账号developer key放Pod；线上manifest变更尚未执行。

操作人/管理平台必须证明：旧Mac LaunchAgent已停止且禁自启、手动副本和独立聊天探针退出、旧PID/子进程和Noise连接退出；再由迁移工具持有原`run.lock`制作一致副本，保留所有unknown、prepared、取消和回复去重。**一台节点上的ReadWriteOnce、Recreate、单机flock或schedulingGate都不是跨主机global fencing**；RWO允许同节点多个Pod挂载同卷。共享专用PVC中的runtime flock是同一状态文件系统上的本节点防线，不是跨节点lease。节点失联时不能仅凭Pod Terminating或卷可挂载就宣称旧实例已死，须先完成节点/实例fencing证据。无法确认就不启新实例。

回滚先停止并禁用云端当前实例，取回最新核心/网络ledger、轮换后tokens和turn墓碑到Mac全新state根；禁止直接启动旧Mac旧DB。未知网络动作不得改新ActionID或切USB重做。案B还要核对当前产品manifest与回滚能力一致，并承认Gateway生命周期影响。

## 核实命令与边界

初检使用只读命令：`kubectl get nodes/pods/resourcequota/limitrange/storageclasses/csidrivers/pv/pvc/service/ingress/networkpolicy/serviceaccount`；只挑选元数据输出，当时没有Secret API请求。Terway正式配置仅读取网络开关/keys。无凭据探测在既有 `test/turn-detector-service` 容器执行Python标准库DNS、默认CA校验TLS和HEAD `/`，未调用设备控制接口，未导入正式配对。后续实际资源和Gateway-only发布由root按独立审查执行，本次文档更新没有集群操作。

案A早期草稿通过客户端dry-run；案B早期仅做过本地合并核验。随后实际Gateway-only CAS已部署generation80，保留原env、config/mTLS/OTA、既有init、SA、fsGroup、imagePullSecret和更新策略，不附adapter且speech=false。当前专用PVC与grant已落地；v6固定Linux依赖/离线QA已通过，正式Noise与设备效果仍待验收。私有证据：`ls26-consumer-authority-prespeech-20261103.json`（active/unique与scope匹配）、`ls26-gateway-voice-stage-applied-20261103.json`（generation/image/speech_enabled/adapter_attached）、`ls26-dedicated-local-storage-binding-20261103.json`（phase/application_state_migrated）、`ls26-operation-schema-independent-read-result-20261103.json`（schema_state/ddl_attempted），均在`.impo-devices/evidence/`。不在文档复制主体ID、token或DSN。

规则依据（2026-11-02核对）：[Kubernetes NetworkPolicy](https://kubernetes.io/docs/concepts/services-networking/network-policies/)、[PV访问模式](https://kubernetes.io/docs/concepts/storage/persistent-volumes/#access-modes)、[ACK Terway NetworkPolicy条件](https://www.alibabacloud.com/help/en/ack/ack-managed-and-ack-dedicated/user-guide/use-network-policies)。

## 镜像资源QA与v6增量（2026-11-03）

固定依赖/SDK的Linux amd64镜像已构建并在1CPU/256Mi、无网络、只读根文件系统、UID10001下通过离线模拟；最新v6依赖制品和模拟验证也已通过。私有release `ls26-speech-v6-20261103-f4e0a768/` 的 `runtime-installed-wheels.json`、`verification.json`、`image-offline-qa.log` 保留安装和QA证据。较早Mac arm64上amd64仿真的50m试验180秒超时；250m试验约69秒，出现4个断言失败和2个异常，部分涉及短deadline，未弱化测试或记成通过。50m和250m均不能作为已验证发布预算，当前review预算为1CPU。离线Linux验证不等于目标ACK同预算的正式Noise长连、请求时限或设备听测通过。未改集群quota、未停其他服务腾额度。

## 配额历史复核（2026-11-03 00:12:53 Asia/Shanghai）

root于 `2026-11-02T16:12:53Z` 只读复核，readyz正常，Gateway当时为1副本且Ready。私有证据为 `.impo-devices/evidence/ls26-ack-current-20261103-final.json`。当时`test-budget`使用量为pods27/29、limits.cpu26250m/28000m、limits.memory21536Mi/24576Mi、requests.cpu2321m/4000m、requests.memory6888Mi/10240Mi；B的1CPU预算使总量为27250m/28000m，A的备选预算也可容纳。这是该次历史采样，不能代替新增资源后的最新额度；实际切换前重核。早期29/29与仅余50m不再是当前断言，释放也不是靠停止其他服务或改配额。B保持当前最小候选，专用PVC已经落地；A新增TLS/独立Pod仍未部署。50m/250m不能用作已验证发布预算，1CPU离线QA不替代原生及正式Noise实测。
