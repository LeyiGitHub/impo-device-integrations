# Cube ML307 4G 实验固件

仅用于已核验的 `xingzhi-cube-1.54tft-ml307` / MAC尾号BA26F4。保留原Impo产品、节点、配对和独立会话；原Wi-Fi源码与0.1.5恢复镜像保留。当前实物结论和失败样本见[4G核验记录](../../../docs/XIAOZHI_CELLULAR.md)，本文件不替代语音听测。

## 实现

`cube_cellular.cpp` 使用固定3.8.1 AT驱动，通过ESP内127.0.0.1的单连接TCP桥转发密文。SDK仍负责TLS（原远端域名/SNI/证书链）、HTTP、Noise、绑定、请求关联和语音；没有Mac桥接服务。原生TCP承载已经RAM实测，当前串口PPP进入命令拒绝，未采用PPP。

每连接有独立槽位、32KiB PSRAM接收上限，溢出或发送不确定时关闭连接，不重发应用数据。HTTP路径和Host保持原值，重定向拒绝并停止重试，避免本地转发地址影响凭据归属。原SDK的Wi-Fi状态继续报告真实Wi-Fi连接，语音及会话使用独立的可选network_ready回调；其他板型回落到原Wi-Fi判断。

此版本编译选择4G，保存Wi-Fi凭据但不关联AP，不提供自动切换菜单。Wi-Fi射频仍启动以保留SDK硬件熵源；未做省电优化。已绑定启动跳过自动BLE控制器预留；4G下重新配对未验收。health中的cellular_csq为启动/重新注册采样缓存。未增加电量、相机、运动或全双工能力。

## 构建与检查

SDK固定 `f554294432dc0af7c5aadbbfa916e5b212f5503c`；驱动3.8.1源码与作者commit `39638f2a4e514e12ef5d8afc7241db5b9b394086`的关键文件逐字节核对。依赖版本和包校验见dependencies.lock，IDF仍为隔离6.0.1。

本机独立worktree与分支 `codex/xiaozhi-cellular` 已准备。普通构建：

```sh
bash firmware/xiaozhi/cellular/build.sh
python3 firmware/xiaozhi/cellular/test_transport.py
python3 firmware/xiaozhi/cellular/test_http_boundary.py
```

新检出先在固定SDK commit的干净独立目录执行 `prepare.py --sdk <目录>`，完整integration.patch含0.1.5板级基础和本次4G改动；不叠加Wi-Fi版install_port.py。prepare拒绝未知本地修改，构建脚本不访问串口。build.sh默认本机独立worktree路径，换机器须调整隔离工具路径。

`build.sh --check-aipi` 是另一官方Wi-Fi板型的编译回归，**不是这台Cube的烧录目标**。切换profile前按SDK说明隔离managed_components和依赖锁，保留各自缓存；不要共用运行中的构建目录。SDK主机测试为229项中228通过、1项环境相关跳过；边界harness在ASan/UBSan下测试真实桥接、URL/HTTP及会话连接函数。

## 应用区写入与恢复

本次只写ota_0的 `0x20000`，使用私有releases中已封存并校验SHA256的镜像。每次写前重新核对精确MAC、固件版本、paired、ROM安全信息、当前NVS/OTA选择及恢复镜像；写后核对设备侧Hash、启动和独立状态读回。构建输出的全套flash_args不用于本次应用区升级。

完整原固件16MiB备份、0.1.5恢复镜像、最新NVS08及OTA备份均保存在私有 `.impo-devices/xiaozhi/`。常规回退只把已验证的0.1.5 app写回0x20000，保留当前NVS、绑定和分区表；凭据可能已经正常轮换，不应例行恢复旧NVS。没有全盘擦除、eFuse写入或模块固件升级。当前4G实验的完整验收仍以实物记录为准。

恢复实测：0.1.7首刷在92% USB中断，ROM入口仍可用；重新备份当前NVS08并验证CRC后，以esptool5.1压缩写入app区、关闭内部自动写入重试，设备侧Hash通过。复位后读回0.1.7/paired/Online及真实health，旧失败日志保留。实际执行证据为flash-cellular-09/10.log与cellular-runtime-04.log，不把首次失败覆盖为成功。

0.1.8为连续问答掉线的诊断构建：相对0.1.7仅打开CONFIG_MBEDTLS_DEBUG与Warning阈值1，以记录TLS fatal alert编号，不打开Info/Debug/Verbose级别，不改证书校验、不输出密钥/明文/包内容。传输算法未改变，因此不应称为掉线修复。详细失败轮次见4G核验记录；后续应先依据该诊断定位，再改动，不盲目重发无输入ACK的旧请求。
