# 设备 OTA 合并接口文档

这份文档是在 `doc/device-ota-api.md` 基础上，按**当前固件代码实际行为**补齐后的版本。

整理原则：

- 域名展示优先沿用 `device-ota-api.md` 里的设备侧域名：`http://39.108.110.91:4080`
- 接口路径按当前仓库代码真实使用的路径整理
- 对于当前代码里“真实 host 和统一文档域名不一致”的地方，会单独标注

## 1. 对比 `device-ota-api.md` 后，缺失了什么

`device-ota-api.md` 主要覆盖了系统 OTA 这 3 个接口：

- `GET /v1/ota/packages`
- `GET /v1/ota/packages/{包ID}/download`
- `POST /v1/ota/reports`

但按当前固件代码，设备 OTA 还缺了下面这些关键内容：

1. 资源配置接口
   - `/external/device/configurations`
2. 资源文件下载
   - 设备不是固定请求某个统一下载路径
   - 而是直接请求配置接口里返回的资源 `url`
3. 系统 OTA 实际下载行为
   - 代码不是写死调用 `/v1/ota/packages/{包ID}/download`
   - 实际是 `GET /v1/ota/packages` 返回的 `url`
4. 资源 OTA 是独立升级的
   - `wake_word`
   - `prompt_tone`
   - `emoji`
   不需要绑定在一个统一包里

## 2. 当前代码里的设备 OTA 接口总表

| 分类 | 方法 | 统一文档地址 | 当前代码真实行为 |
| --- | --- | --- | --- |
| 资源配置 | `GET` | `http://39.108.110.91:4080/external/device/configurations` | 代码真实 host 是 `api.listenai.com`，并会按设备模式切到 `staging-api.listenai.com` 或 `integration-api.listenai.com` |
| 系统 OTA 查包 | `GET` | `http://39.108.110.91:4080/v1/ota/packages` | 与 `device-ota-api.md` 一致 |
| 系统 OTA 下载 | `GET` | `http://39.108.110.91:4080/v1/ota/packages/{包ID}/download` | 代码真实行为是直接 `GET` 查包接口返回的 `url` |
| 系统 OTA 上报 | `POST` | `http://39.108.110.91:4080/v1/ota/reports` | 与 `device-ota-api.md` 一致 |
| 资源文件下载 | `GET` | 无固定路径 | 代码直接请求配置返回的资源 `url` |

## 3. 资源配置接口

### 3.1 接口

统一文档写法：

```text
GET http://39.108.110.91:4080/external/device/configurations
```

当前代码真实实现：

- 常量：`api.listenai.com/external/device/configurations`
- 当设备模式切换时，实际 host 可能变成：
  - `api.listenai.com`
  - `staging-api.listenai.com`
  - `integration-api.listenai.com`

也就是说，**为了和 `device-ota-api.md` 的域名保持一致，本文统一展示为 `39.108.110.91:4080`，但当前固件真实请求 host 并不是这个域名。**

### 3.2 请求方式

方法：

- `GET`

请求头：

- `Accept: application/json`

查询参数：

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `product_id` | 是 | 设备所属产品 ID |
| `device_id` | 是 | 设备 ID |
| `param` | 否 | Base64 编码 JSON，当前代码里放 `firmware_info.type/version` |
| `chip_id` | 否 | 芯片ID |

### 3.3 `param` 当前代码内容

代码里会构造：

```json
{
  "firmware_info": {
    "type": "arcs-mini",
    "version": "当前固件版本"
  }
}
```

然后再做 Base64 编码，作为 `param` 传给配置接口。

### 3.4 返回体中当前代码真正使用的字段

当前代码会解析：

- `data.wakeup_word.resources[*]`
  - 只认其中 `name == "wake_word.bin"` 的资源
- `data.wakeup_word.text`
- `data.prompt_tone`
- `data.emoji`

每个资源对象里当前代码依赖的字段是：

- `size`
- `md5`
- `url`

### 3.5 返回体示例

下面是按当前代码整理出的可用返回结构示意：

```json
{
  "data": {
    "wakeup_word": {
      "text": "你好小车",
      "resources": [
        {
          "name": "wake_word.bin",
          "size": 123456,
          "md5": "0123456789abcdef0123456789abcdef",
          "url": "http://example.com/ota/wake_word.bin"
        }
      ]
    },
    "prompt_tone": {
      "size": 234567,
      "md5": "abcdef0123456789abcdef0123456789",
      "url": "http://example.com/ota/tone.bin"
    },
    "emoji": {
      "size": 345678,
      "md5": "11111111111111111111111111111111",
      "url": "http://example.com/ota/emoji.bin"
    }
  }
}
```

### 3.6 当前代码行为

拿到配置后，设备会分别判断：

- `wake_word.bin` 是否需要更新
- `prompt_tone` 是否需要更新
- `emoji` 是否需要更新

判断依据是本地分区内容和远端 `size/md5` 是否一致。

这意味着：

- 资源可以单独升级
- 不需要把多个资源打成一个统一升级包

## 4. 资源文件下载接口

### 4.1 接口形式

资源下载没有固定路径。

当前代码行为是：

- 从资源配置接口里取到 `url`
- 然后直接 `GET url`

所以它不是 `device-ota-api.md` 那种固定 REST 路由，而是“配置返回什么 URL，设备就下载什么 URL”。

### 4.2 各资源对应关系

| 资源 | 下载来源 | 写入地址 |
| --- | --- | --- |
| `wake_word.bin` | `wakeup_word.resources[*].url` | `0x200000` |
| `prompt_tone` | `prompt_tone.url` | `0x100000` |
| `emoji` | `emoji.url` | `0x380000` |

## 5. 系统 OTA 查包接口

### 5.1 接口

```text
GET http://39.108.110.91:4080/v1/ota/packages
```

这部分与 `device-ota-api.md` 一致。

### 5.2 请求头

当前代码会带：

- `Accept: application/json`
- `x-deviceid`
- `x-firmware-version`
- `x-firmware-version-number`
- `x-hardware-variant`

### 5.3 代码依赖的返回字段

当前代码依赖：

- `package_id`
- `url`
- `version`
- `version_number`
- `md5_checksum`
- `size`
- `description`

## 6. 系统 OTA 下载接口

### 6.1 统一文档写法

```text
GET http://39.108.110.91:4080/v1/ota/packages/{包ID}/download
```

这也是 `device-ota-api.md` 里的写法。

### 6.2 当前代码真实行为

当前代码并不是自己拼这个 URL，而是：

1. 先请求 `/v1/ota/packages`
2. 取返回体里的 `url`
3. 直接 `GET url`

所以在设备代码层面，真正依赖的是：

- 查包响应里必须有合法可访问的 `url`

如果后台返回的 `url` 恰好是：

```text
http://39.108.110.91:4080/v1/ota/packages/{包ID}/download
```

那就和旧文档一致；如果以后后台改成别的下载地址，只要 `url` 可访问，当前代码仍然能工作。

## 7. 系统 OTA 上报接口

### 7.1 接口

```text
POST http://39.108.110.91:4080/v1/ota/reports
```

### 7.2 请求体

当前代码上报字段：

```json
{
  "package_id": "固件版本主键",
  "device_id": "设备标识",
  "status": "downloading",
  "progress": 42,
  "current_version": "2.5.1",
  "target_version": "2.5.2",
  "message": "可选说明"
}
```

### 7.3 当前代码会上报的状态

- `checking`
- `update_available`
- `user_confirmed`
- `user_deferred`
- `download_started`
- `downloading`
- `download_completed`
- `verify_failed`
- `upgrade_failed`
- `upgrade_success`
- `rebooting`

## 8. 资源 OTA 与系统 OTA 的关系

当前设备在 `ota_manager_check_all()` 中会按这个顺序处理：

1. 先检查系统 OTA（`/v1/ota/packages`）
2. 无论系统 OTA 是否有包，都会继续做资源 OTA 检查
3. 资源 OTA 是按资源逐个校验、逐个更新

注意点：

- 系统 OTA 主要针对 `.ota.txz`
- 资源 OTA 主要针对 `wake_word / prompt_tone / emoji`
- 两条链路共存，但接口不同、包格式也不同

## 9. 资源 OTA 如何发布

这部分是 `device-ota-api.md` 没写、但当前代码实际需要的。

### 9.1 是否必须把多个资源打成一个包

不需要。

当前代码支持：

- 只升级唤醒词
- 只升级提示音
- 只升级表情
- 也支持一次升级多项资源

### 9.2 当前代码需要的“包”是什么

资源 OTA 当前不认 `.ota.txz`，也不认多资源 ZIP/TAR 包。

它实际需要的是：

- 单个资源二进制文件
- 对应 `size`
- 对应 `md5`
- 对应 `url`

也就是说，资源 OTA 当前是“单文件发布”模式。

### 9.3 推荐发布步骤

以只升级 `wake_word.bin` 为例：

1. 生成新的 `wake_word.bin`
2. 上传到静态文件服务 / OSS / CDN
3. 记录：
   - `size`
   - `md5`
   - `url`
4. 更新资源配置接口里的 `wakeup_word.resources`
5. 保持 `prompt_tone`、`emoji` 原值不变
6. 设备下次检查时只会升级唤醒词

## 10. 与 `device-ota-api.md` 的合并建议

如果后面要把老文档正式合并，建议最少补这 4 点：

1. 增加资源配置接口 `/external/device/configurations`
2. 增加“资源下载 URL 由配置返回，不是固定路径”说明
3. 增加“系统 OTA 下载以响应 `url` 为准，不依赖写死下载路由”说明
4. 增加“资源 OTA 为单资源独立升级，不需要统一包”说明

## 11. 本工程实现补充

### 11.1 服务地址不能直接合并

设备端已经由同一个 `ota_manager_check_all()` 串起应用 OTA 和资源 OTA，但线上服务目前仍是两套：

- 应用 OTA：`CONFIG_OTA_APP_BASE_URL`，当前为 DataBerry hardware-api。
- 资源 OTA：`CONFIG_OTA_RESOURCE_BASE_URL`。配置为空时按设备模式使用聆思 `api.listenai.com`、`staging-api.listenai.com` 或 `integration-api.listenai.com`。

2026-09-07 联调时，DataBerry 的 `/v1/ota/packages` 返回 `200`，但同服务的 `/external/device/configurations` 返回 `404`。因此工程默认不能把资源接口切到 DataBerry；等后台真正部署资源配置路由后，再设置 `CONFIG_OTA_RESOURCE_BASE_URL` 覆盖即可。

### 11.2 标识关系

- `product_id`：资源配置查询条件，用于确定某产品/设备绑定的唤醒词等资源。
- `device_id`：资源配置和应用 OTA 都用于定位设备。
- `package_id`：只属于应用 `.ota.txz` 版本，用于下载跟踪、状态上报和失败包黑名单；资源 OTA 不使用它。

### 11.3 小球圈圈资源产物

聆思下载目录中的 `cae_esr.bin` 和 `wrap.json` 是 ROMFS 输入，不可直接写入唤醒词分区。本工程已将它们打包为：

```text
ota/resources/小球圈圈/wake_word.bin
```

发布到资源后台时，配置项 `name` 必须仍为 `wake_word.bin`，并填写同目录 `manifest.json` 记录的 `size`、`md5` 和实际下载 `url`。

### 11.4 应用 OTA 的设备标识

DataBerry 后台的设备是从聆思量产表导入的，其唯一标识是 `SN`。因此启用 `CONFIG_VOICE_LINK_LINGXIN` 时：

- `GET /v1/ota/packages` 的 `x-deviceid` 使用持久化的 `lingxin.sn`；
- `POST /v1/ota/reports` 的 `device_id` 使用同一个 `lingxin.sn`；
- 只有非聆思构建或 SN 为空时，才回退到 `app_datas.did`（默认为芯片 ID）。

资源 OTA 仍使用聆思资源平台的 `product_id + device_id`，不改用 SN。两类 OTA 的设备标识不是同一套。

### 11.5 持久化分区约束

旧配置中 Flash FAT 和 EasyFlash KV 都从 `0xF00000` 开始，文件系统挂载/格式化会破坏 KV 扇区头，导致量产 SN、PID/SID 等配置在重启后丢失。修正后布局为：

| 区域 | Flash 偏移 | 大小 |
| --- | --- | --- |
| EasyFlash KV | `0xF00000` | 32 KiB |
| Flash FAT | `0xF08000` | 928 KiB |
| Wi-Fi NVS | `0xFF0000` | 16 KiB |
| 保留 | `0xFF4000` | 48 KiB |

应用 OTA 只写 `0xA00000` 的暂存分区，由 boot 更新 AP/app，不应擦除上述持久化区域。

### 11.6 烧录后的手工验收步骤

本次修改不自动烧录设备。烧入新 CP app 后，旧 KV 已经被旧分区布局破坏过，因此需要用量产工具重新写入第一个设备信息一次；此后再验证重启持久化。

在 ADB shell 或 921600 波特率串口执行：

```text
lingxin config
reboot
lingxin config
```

两次输出的 `sn`、`app_id`、`app_code`、`device_code` 应一致；命令会把 license 显示为 `<configured>`，不会打印明文。若重启日志仍出现 EasyFlash 在 `0x30F00000` 连续报告 `Sector header check failed. Format this sector`，说明烧入的仍是旧分区配置。

联网后验证应用 OTA：

```text
version
ota check
ota status
```

- 当前本地基线版本是 `2.6.0`，后台给该 SN 发布 `2.6.1` 时，`ota check` 应解析到可用包。
- 应用 OTA 查询请求的 `x-deviceid` 和进度上报的 `device_id` 均来自上述 `lingxin config` 显示的 `sn`。
- 如果设备播报发现新版本但等待用户确认，执行 `ota confirm`；暂缓执行 `ota defer`。
- 下载、校验和写入过程中可反复执行 `ota status` 查看状态及字节进度。
- OTA 重启完成后再次执行 `version`，应为 `2.6.1`，再执行一次 `lingxin config`，设备信息仍应保持。

Wi-Fi 是否保存与是否连接要分开判断：`v2hw netcfg status` 的 `saved_ap=yes` 表示凭据仍在；`result=1 (NO_AP)` 表示没有扫描到目标热点，并不是凭据被清空。旧 BLE 入口会在配网前删除热点的逻辑也已移除。
