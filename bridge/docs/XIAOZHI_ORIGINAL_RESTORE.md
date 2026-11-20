# 恢复接入 Impo 前的原小智固件

2026-11-06，用户明确要求刷回接入Impo之前的状态。本次替换此前继续调试4G的目标，不再提交新的Impo问答。只操作MAC30:ed:a0:ba:26:f4；LS26、Reachy、摩突突不变。

## 恢复目标与依据

使用本设备在首次接入前读取、ROM比对通过的完整16MiB快照 original-flash-03.bin，SHA256 `11acb7068fcd7d70ae6b6df3e4866fe5a525e83a5031800d3e9123da275de513`，本轮重新计算一致。目标为xiaozhi2.5.3、SKU xingzhi-cube-1.54tft-ml307；原分区表0x8000，原NVS0x9000，配置和assets随完整快照一起恢复，不能仅回刷app或保留Impo分区布局。原固件源码commit未知，不下载相近板型包。

## 操作边界

写前通过USB标识和ROM read-mac再次确认精确设备，检查Secure Boot/Flash Encryption禁用。先只读保存当前Impo0.1.8完整16MiB快照并ROM校验，0600私有保存；然后关闭自动写入重试，以esptool5.1 --no-stub、明确压缩及flash-mode/freq/size keep，从偏移0写入原始完整快照。由该明确目标写入所需扇区，不额外执行erase-all，不写eFuse，不刷ML307模块。写后在启动前ROM比对完整原镜像，再硬件复位捕获原固件启动。

这是恢复设备Flash快照，不删除Impo云端产品/账号/Gadget记录，也不替用户修改原小智服务端账号。当前Impo配置可从本次私有备份保留供日后恢复，但不可与原小智NVS布局混用。

## 当前结果

恢复前实际读取0.1.8、paired=true、Link Online。ROM精确MAC和安全检查通过，正在读取当前完整备份；尚未写回原镜像。最终结果和现场语音听测另行追加。

## 恢复完成结果

当前Impo完整16MiB快照已读取、ROM digest比对通过，保存为私有 `impo-before-original-restore-01.bin`，摘要在 `restore-original-backup-manifest-01.json`。原始16MiB写回成功（8597842字节压缩、写入125.6秒），写入Hash通过；再独立verify-flash整个0x1000000字节，digest matched。没有erase-all/eFuse/模块刷写，也没有修改其他设备。

第一次工具复位后未取得应用日志；随后只读ROM read-mac/hard-reset后，`original-restored-boot-02.log`捕获project xiaozhi、原AfeAudioEngine和AudioService采音任务持续运行，未见panic/重启循环。原版本目标由完整匹配的快照及已验证ota_0描述符确认是2.5.3；完整版本行在本次USB启动采集中未取得，不声称该行已读到。

因此设备Flash和原程序启动恢复通过；原服务账号/联网、屏幕及实际语音回复仍待用户现场确认。已请求按原方式问“你好，你是谁”，不需要操作Impo App。Impo云端Gadget可能仍显示离线历史记录，本次未删除云端身份或产品；此前开发源码、故障样本和封存包保留。原小智服务端/手机账号及ML307模块内部状态不属于ESP Flash快照，未声称一并回滚。
