# tone 资源 OTA 排查（2026-09-15）

## 本次已确认的证据

- 设备通过 `lingxin config` 返回 `provisioned=1`，本机 SN 与用户 ApiPost 使用的 SN 不同（归档文档省略实际设备身份）。
- 但本次在电脑分别用这两个 SN 查询资源接口，**均返回相同的 prompt_tone**。因此不能仅凭 SN 不同断言本次资源升级失败由 SN 引起。
- 下载 URL 在电脑端返回 HTTP 200，实际长度 879616，MD5 `ab38cb030e87f5b6050083887e423b4a`，文件头 `-rom1fs-`；与本地 `res/arcs-mini/tone.bin` 一致。
- 板子返回的缓存启动日志显示 tone ROMFS 大小 376832。该日志只能证明那次启动加载的是旧资源，不能代替当前 Flash MD5 回读。
- 随后设备 ADB 从在线变为 offline，之后离线。尚未完成实际 OTA HTTP 请求、跳过开关及 Flash MD5 核对；未重写设备 KV、未重新配网、未烧录。
- 证据日志：`tmp/ota-tone-identity-20260915-a.log`。它含本机配置明文，请勿公开上传。

## 协议和判断规则

首次网络探测成功后检查一次 OTA。应用升级优先，资源检查后续执行；应用升级成功会重启，资源可能在下次开机检查。

```http
GET http://39.108.110.91:4080/external/device/configurations?device_id=<SN>
Accept: application/json
```

读取 JSON 的 `data.prompt_tone.size/md5/url`，不是 `version` 或 `version_number`。按服务器 size 计算本地 tone 分区 MD5，不一致才进入下载。`wakeup_word.resources=[]` 或没有 emoji 不会阻止合法的 prompt_tone 被解析。

- 请求和解析：`src/middleware/ota/ota_api.c`：`app_ota_device_id`、`conf_get`、`ota_api_get_dev_conf`。
- 跳过规则、比较、更新：`src/middleware/ota/ota_manager.c`：`_ota_manager_check_all`、`ota_manager_prompt_tone_update`。
- Flash MD5：`src/middleware/ota/ota_flash.c`：`ota_flash_verify`。
- tone 区间：Flash 偏移 `0x100000`，容量 `0x100000`；资源为 ROMFS，不是前两字节音频条目数格式。
- 当前构建未定义 `CONFIG_OTA_DISABLE_TONE_UPDATE`，设备仍可能通过 KV `user.disable_tone_update` 禁用；该键缺失视为不禁用。

## 设备上线后的只读检查

先 `adb devices` 确认唯一目标。以下在设备 shell 执行（或用当前 ADB 支持的单条 shell 命令方式）：

```text
lingxin config
kv get string user.lingxin.sn
ota status
kv get int user.disable_tone_update
kv get int wifi-kv-count
kv get string wifi-kv-item-0-ssid
```

`lingxin config` 是运行时参数；`kv get ...` 为持久化字段。比较这两者与量产 Excel，不能直接把任意 SN 覆盖上去，否则可能导致授权串号。

可用 ADB RAW 读接口时，以下命令按服务器实际大小 `879616 = 0xD6C00` 读取 MD5，不写 Flash：

```powershell
adb -s <设备序列号> shell md5sum /RAW/NAND/100000/d6c00
```

检查启动/升级日志中的 `Get config`、`Found prompt_tone resource`、`prompt_tone.bin need update`、`Downloading prompt_tone.bin`、`Download MD5 mismatch`、`All resources up-to-date`，按时间顺序判断卡在哪一步。`All resources up-to-date` 不能单独作为成功证据：当前资源请求失败也会经过该收尾路径，必须看前面的错误。

**注意：`ota check` 并非只读诊断。** 它可能自动下载资源并重启；仅在已保存日志、确认供电稳定并准备升级时执行。不要为了排查直接使用 `ota confirm`、`kv clear` 或六连击清空热点。

## 配网数据保留

当前 Wi-Fi 的 SSID/密码通过 EasyFlash KV 保存（`0xF00000`，32 KiB），不是只看分区表里 `wifi_nvs` 的名字。正常应用 OTA 暂存区止于 `0xF00000` 之前，tone 资源分区也不与 KV 重叠。本次生成的应用 OTA 清单仅有 AP/CP，未包含 KV。

启动时 KV 读取失败会使用空热点缓存，表现像丢失配置；必须区分 Flash 数据删除、KV 读取失败、保存热点仍在但重连失败。不能仅凭升级后播放配网提示认定 OTA 清空了热点。

## 自动化验证

```powershell
python -m unittest tools.test_ota_resource_contract -v
```

测试使用固件的真实资源 JSON 解析函数和 SDK cJSON，在 RISC-V 模拟器执行用户提供的返回体，并确认非法 MD5 不会成为下载候选。它不代替设备联网、TLS 和 Flash 写入实测。
