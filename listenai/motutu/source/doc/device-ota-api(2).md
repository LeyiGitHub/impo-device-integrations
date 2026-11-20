# 设备 OTA 接口说明

本文档描述 `hardware-api` 面向设备暴露的固件 OTA HTTP 接口，实现位于：

- `packages/hardware-api/src/modules/ota/controllers/ota.controller.ts`
- `packages/hardware-api/src/modules/ota/services/ota.service.ts`

## 服务地址

| 项 | 值 |
|----|----|
| 现网 Base URL | `http://39.108.110.91:4080` |
| 端口 | `4080`（`HARDWARE_API_PORT` / `SERVER_PORT`） |
| 路径前缀 | `/v1/ota/...` |
| 鉴权 | 当前实现未挂鉴权 Guard |

完整接口示例：

| Method | 完整 URL |
|--------|----------|
| `GET` | `http://39.108.110.91:4080/v1/ota/packages` |
| `GET` | `http://39.108.110.91:4080/v1/ota/packages/:id/download` |
| `POST` | `http://39.108.110.91:4080/v1/ota/reports` |

> 本地开发可将 Base URL 换为 `http://localhost:4080`，路径不变。

---

## 1. 接口一览

| Method | Path | 完整 URL | 作用 |
|--------|------|----------|------|
| `GET` | `/v1/ota/packages` | `http://39.108.110.91:4080/v1/ota/packages` | 查询当前设备可用的最新固件包 |
| `GET` | `/v1/ota/packages/:id/download` | `http://39.108.110.91:4080/v1/ota/packages/:id/download` | 下载固件包（302 重定向到存储 URL） |
| `POST` | `/v1/ota/reports` | `http://39.108.110.91:4080/v1/ota/reports` | 上报升级进度 / 终态 |

---

## 2. 前置约定

### 2.1 设备标识

以下字段均可作为设备标识（按 `id` / `registerId` / `macAddress` / `lingxinSn` 匹配）：

- 查包 Header：`x-deviceid`
- 上报 Body：`device_id`

### 2.2 版本号

管理端版本字符串格式：`major.minor.build`（如 `2.5.2`）。

数字版本号公式：

```text
versionNumber = major * 1_000_000 + minor * 1_000 + build
```

例：`2.5.2` → `2005002`。`minor` / `build` 均不得超过 `999`。

设备上报 `x-firmware-version-number` 时须为纯数字；否则服务端回退使用库中 `device.currentFirmwareVersionNumber`。

### 2.3 固件包约束（管理端发布校验）

| 项 | 要求 |
|----|------|
| 扩展名 | `.ota.txz` |
| 大小 | ≤ 5 MB（OTA 暂存分区限制） |
| 校验 | MD5（32 位 hex） |

> 注意：设备侧查包**不校验**固件版本 `status`（草稿 / 已发布 / 已暂停）。只要 `product_firmware.deviceIds` 包含该设备，且目标 `versionNumber` 更大，就会下发。

### 2.4 升级可达条件

设备能拿到更新包，当且仅当：

1. 能通过标识找到 `device` 记录；
2. 存在 `product_firmware` 关联，且其 `deviceIds`（JSONB）包含该设备 `id`；
3. 关联的 `firmware_version.versionNumber` **大于**设备当前数字版本号；
4. 取 `versionNumber` 最大的一条。

---

## 3. 接口详情

### 3.1 `GET /v1/ota/packages` — 查询最新可升级包

#### 请求

```http
GET http://39.108.110.91:4080/v1/ota/packages
x-deviceid: <device_uuid | registerId | mac | lingxinSn>
x-firmware-version: 2.5.1
x-firmware-version-number: 2005001
x-hardware-variant: arcs-mini
```

```bash
curl -sS "http://39.108.110.91:4080/v1/ota/packages" \
  -H "x-deviceid: 107b6fb8-a7e4-49ca-94b1-b1d30bc891e5" \
  -H "x-firmware-version: 2.5.1" \
  -H "x-firmware-version-number: 2005001"
```

#### 请求 Headers

| Header | 必填 | 说明 |
|--------|------|------|
| `x-deviceid` | 是 | 设备 UUID / registerId / MAC / 灵芯 SN；缺失则返回 `{}` |
| `x-firmware-version` | 否 | 当前版本字符串，写回设备 |
| `x-firmware-version-number` | 否 | 当前数字版本（纯数字才采纳） |
| `x-hardware-variant` | 否 | 硬件变体，写回设备 |
| `x-chipid` | 否 | 芯片ID |
#### 行为副作用

查包成功定位到设备后，会更新设备字段：

- `currentFirmwareVersion`（若带了版本字符串）
- `currentFirmwareVersionNumber`（若带了合法数字版本）
- `hardwareVariant`（若带了变体）
- `firmwareReportedAt` = 当前时间

若存在更高版本且尚无升级记录，会创建一条 `ota_upgrade_record`，`status = update_available`，`progress = 0`。

#### 响应 `200`

无更新（缺 Header、设备不存在、无更高版本）时返回空对象：

```json
{}
```

有更新时：

```json
{
  "package_id": "xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx",
  "version": "2.5.2",
  "version_number": 2005002,
  "description": "修复蓝牙断连",
  "size": 3245678,
  "md5_checksum": "7f138a09abcdef0123456789abcdef01",
  "url": "http://39.108.110.91:4080/v1/ota/packages/<package_id>/download"
}
```

| 字段 | 说明 |
|------|------|
| `package_id` | `firmware_version.id`（UUID） |
| `url` | 下载入口；基址优先 `HARDWARE_PUBLIC_BASE_URL` / `PUBLIC_BASE_URL`（现网建议设为 `http://39.108.110.91:4080`），否则按当前请求 Host 拼接 |

---

### 3.2 `GET /v1/ota/packages/:id/download` — 下载固件包

```http
GET http://39.108.110.91:4080/v1/ota/packages/<package_id>/download
```

```bash
curl -sSIL "http://39.108.110.91:4080/v1/ota/packages/<package_id>/download"
```

| 项 | 说明 |
|----|------|
| Path 参数 | `id`：UUID v4，即 `package_id` / `firmware_version.id` |
| 成功 | **302** 重定向到 `packageUrl` |
| 失败 | `404`，消息：`OTA 固件包不存在` |

URL 解析规则：

- `packageUrl` 已是 `http(s)://...` → 原样重定向；
- 相对路径 → 拼当前请求的 `proto://host` + 路径。

> 当前实现**不校验**调用方是否绑定该设备 / 该包，知道 `package_id` 即可下载。

---

### 3.3 `POST /v1/ota/reports` — 升级状态上报

#### 请求

```http
POST http://39.108.110.91:4080/v1/ota/reports
Content-Type: application/json
```

```bash
curl -sS "http://39.108.110.91:4080/v1/ota/reports" \
  -H "Content-Type: application/json" \
  -d '{
    "package_id": "xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx",
    "device_id": "107b6fb8-a7e4-49ca-94b1-b1d30bc891e5",
    "status": "downloading",
    "progress": 42,
    "current_version": "2.5.1",
    "target_version": "2.5.2",
    "message": "optional"
  }'
```

#### 请求 Body

```json
{
  "package_id": "xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx",
  "device_id": "<uuid | registerId | mac | lingxinSn>",
  "status": "downloading",
  "progress": 42,
  "current_version": "2.5.1",
  "target_version": "2.5.2",
  "message": "optional"
}
```

| 字段 | 必填 | 说明 |
|------|------|------|
| `package_id` | 是 | UUID，目标固件版本 ID |
| `device_id` | 是 | 设备标识 |
| `status` | 是 | 见下方状态白名单 |
| `progress` | 否 | 0–100 整数，默认 `0` |
| `current_version` | 否 | 当前版本字符串 |
| `target_version` | 否 | 目标版本字符串；缺省用库中版本 |
| `message` | 否 | 状态说明 / 失败原因 |

#### 成功响应 `200`

```json
{ "success": true }
```

#### 错误

| 条件 | HTTP | 消息 |
|------|------|------|
| 缺字段 / 非法 UUID / 未知 `status` | `400` | `OTA 状态上报参数无效` |
| `progress` 非 0–100 整数 | `400` | `OTA 下载进度必须是 0 到 100 的整数` |
| 设备不存在 | `404` | `设备不存在` |
| 设备未关联该固件包 | `404` | `设备未关联该 OTA 固件包` |

#### 副作用

1. 查找或创建该设备 + 该固件版本对应的最新 `ota_upgrade_record`，更新 `status` / `progress` / `message` / 版本字段。
2. 首次进入「已开始」状态时写入 `startedAt`；进入「已完成」状态时写入 `completedAt`。
3. `status === upgrade_success` 时，同步更新设备：
   - `currentFirmwareVersion` = 目标版本
   - `currentFirmwareVersionNumber` = 目标数字版本
   - `firmwareReportedAt` = 当前时间

---

## 4. 上报状态机

### 4.1 允许的 `status`（白名单）

| status | 含义 |
|--------|------|
| `checking` | 正在检查更新 |
| `update_available` | 发现可用更新 |
| `user_confirmed` | 用户确认升级 |
| `user_deferred` | 用户推迟升级 |
| `download_started` | 开始下载 |
| `downloading` | 下载中 |
| `download_completed` | 下载完成 |
| `verify_failed` | 校验失败 |
| `rebooting` | 重启中 |
| `upgrade_success` | 升级成功 |
| `upgrade_failed` | 升级失败 |

### 4.2 时间字段规则

| 集合 | 状态 | 行为 |
|------|------|------|
| 已开始 (`startedAt`) | `user_confirmed`, `download_started`, `downloading`, `download_completed`, `verify_failed`, `rebooting`, `upgrade_success`, `upgrade_failed` | 首次进入时写 `startedAt` |
| 已完成 (`completedAt`) | `user_deferred`, `verify_failed`, `upgrade_success`, `upgrade_failed` | 写入 `completedAt` |

### 4.3 推荐设备侧状态流转

```text
checking
  → update_available
  → user_confirmed | user_deferred
  → download_started → downloading → download_completed
  → (本地 MD5 校验) verify_failed | rebooting
  → upgrade_success | upgrade_failed
```

典型调用顺序：

```text
GET  http://39.108.110.91:4080/v1/ota/packages
GET  http://39.108.110.91:4080/v1/ota/packages/:id/download   # 跟随 302，本地用 md5_checksum / size 校验
POST http://39.108.110.91:4080/v1/ota/reports                 # 多次上报进度与终态
```

---

## 5. 端到端流程

```text
[管理端]
  创建 Firmware → 上传 .ota.txz → 创建 FirmwareVersion
  → ProductFirmware 关联产品并写入 deviceIds
  →（可选）发布 status=1

[设备]
  GET http://39.108.110.91:4080/v1/ota/packages
    Headers: x-deviceid, x-firmware-version, x-firmware-version-number, x-hardware-variant
  ← {} 或包元数据（含 download url）

  GET http://39.108.110.91:4080/v1/ota/packages/:id/download
  ← 302 → 存储文件

  POST http://39.108.110.91:4080/v1/ota/reports  （多次）
  ← { "success": true }
  upgrade_success → DB 更新设备当前固件版本
```

---

## 6. 数据模型（相关表）

| 实体 | 表名 | 要点 |
|------|------|------|
| `FirmwareVersion` | `firmware_version` | `version` / `versionNumber` / `packageUrl` / `packageSize` / `md5Checksum` / `status` |
| `ProductFirmware` | `product_firmware` | `productId`、`firmwareVersionId`、`deviceIds`（JSONB 数组） |
| `OtaUpgradeRecord` | `ota_upgrade_record` | 设备维度升级进度与起止时间 |
| `Device` | `device` | `currentFirmwareVersion*`、`hardwareVariant`、`firmwareReportedAt` |

---

## 7. 相关环境变量

| 变量 | 用途 | 现网建议值 |
|------|------|------------|
| `HARDWARE_PUBLIC_BASE_URL` / `PUBLIC_BASE_URL` | 查包返回的 download URL 对外基址 | `http://39.108.110.91:4080` |
| `HARDWARE_API_PORT` / `SERVER_PORT` | 服务端口 | `4080` |

---

## 8. 实现索引

| 文件 | 职责 |
|------|------|
| `packages/hardware-api/src/modules/ota/ota.module.ts` | 模块注册 |
| `packages/hardware-api/src/modules/ota/controllers/ota.controller.ts` | 路由 |
| `packages/hardware-api/src/modules/ota/services/ota.service.ts` | 业务逻辑 |
| `packages/hardware-api/src/modules/ota/services/ota.service.spec.ts` | 单测 |
| `packages/@buildingai/db/src/entities/ota-upgrade-record.entity.ts` | 升级记录实体 |

管理端固件上传、发布与 OTA 记录查询不在本服务内，分别位于 `packages/api` 的 `firmware` / `firmware-version` / `product-firmware` / `device` 模块，以及控制台前端 OTA 记录弹窗。

---

# 资源 OTA（唤醒词包）流程与接口协议

这里的“资源 OTA”指设备通过配置接口获取并更新唤醒词 ROMFS 整包 `wake_word.bin`。它与前文的固件 OTA 是两套独立流程，同样运行在 `http://39.108.110.91:4080`。

## 1. 总体流程

```text
服务端准备 wake_word.bin
  -> 校验文件名、大小和 ROMFS 结构
  -> 计算整包 size 和 MD5
  -> 关联产品及目标设备

设备请求配置
  GET http://39.108.110.91:4080/external/device/configurations?device_id=...&product_id=...
  -> 服务端识别设备及所属产品
  -> 筛选明确分配给该设备的唤醒词包
  -> 取最新且元数据完整的 wake_word.bin
  <- 返回唤醒词文案和资源的 name / size / md5 / url

设备本地处理
  -> 比较本地资源与服务端 MD5
  -> 不一致时下载 url
  -> 校验下载文件 size 和 MD5
  -> 写入或切换 wake_word 资源分区
```

当前服务端没有资源下载进度、安装结果上报接口，也没有单独的资源版本号或升级记录表。

## 2. 资源包规范

| 项目 | 约束 |
| --- | --- |
| 文件名 | 固定为 `wake_word.bin` |
| 文件格式 | Linux ROMFS 镜像，magic 为 `-rom1fs-` |
| 最大大小 | `1536 * 1024` 字节（1536 KB） |
| 根目录必需文件 | `/cae_esr.bin`、`/wrap.json` |
| 完整性校验 | 整包 MD5，32 位十六进制字符串 |
| 下发资源数 | 最多 1 个，资源名固定为 `wake_word.bin` |

服务端会校验 ROMFS superblock、目录项、文件边界和校验和，并重新计算整包大小和 MD5。裸模型文件不能直接作为资源包使用。

## 3. 设备侧接口

### 3.1 查询设备配置与资源

```http
GET http://39.108.110.91:4080/external/device/configurations?device_id={device_id}&product_id={product_id}
```

```bash
curl -sS "http://39.108.110.91:4080/external/device/configurations?device_id=107b6fb8-a7e4-49ca-94b1-b1d30bc891e5"
```

当前接口未挂接口级鉴权 Guard。

#### Query 参数

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `device_id` | 是 | 设备 UUID、`registerId`、MAC 地址或灵芯 SN |
| `product_id` | 否 | 产品 UUID；传入时校验是否与设备所属产品一致 |
| `param` | 否 | 兼容预留的 Base64 参数；当前实现不读取 |

存在可用资源时，HTTP `200` 返回：

```json
{
  "code": 0,
  "data": {
    "wakeup_word": {
      "text": "小莓同学",
      "resources": [
        {
          "name": "wake_word.bin",
          "size": 1234567,
          "md5": "7f138a09abcdef0123456789abcdef01",
          "url": "http://39.108.110.91:4080/uploads/wake_word.bin"
        }
      ]
    }
  }
}
```

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `code` | number | 业务成功固定为 `0` |
| `data.wakeup_word.text` | string | 唤醒词文案；优先使用资源名称，其次使用产品默认唤醒词 |
| `resources[].name` | string | 固定为 `wake_word.bin` |
| `resources[].size` | number | 整包字节数 |
| `resources[].md5` | string | 整包 MD5，小写 32 位十六进制字符串 |
| `resources[].url` | string | 资源绝对下载地址 |

没有可用资源时，HTTP 仍返回 `200`：

```json
{
  "code": 0,
  "data": {
    "wakeup_word": {
      "text": "",
      "resources": []
    }
  }
}
```

设备已绑定产品时，`text` 可能包含产品默认唤醒词；`resources: []` 才表示没有资源包下发。

错误响应：

| 条件 | HTTP | 消息 |
| --- | --- | --- |
| 未传或传空 `device_id` | `400` | `device_id 不能为空` |
| 设备不存在 | `404` | `设备不存在` |
| `product_id` 与设备所属产品不一致 | `400` | `product_id 与设备不匹配` |

### 3.2 资源下载

资源没有独立的固定下载路由。设备直接对 `resources[].url` 发起 HTTP GET，具体响应及鉴权取决于文件存储服务。

相对文件 URL 转为绝对地址时，服务端按以下优先级选择基址：

1. `PUBLIC_BASE_URL`
2. `HARDWARE_PUBLIC_BASE_URL`（现网建议 `http://39.108.110.91:4080`）
3. `VITE_PRODUCTION_APP_BASE_URL`
4. 当前请求的 `X-Forwarded-Proto`、`X-Forwarded-Host` 或 Host

## 4. 下发选择规则

资源会下发给设备，当且仅当：

1. `device_id` 能定位设备；
2. 设备已经绑定 `productId`；
3. 存在该产品的 `product_wake_word` 关联；
4. 关联的 `deviceIds` 明确包含设备数据库 UUID；
5. 资源满足 `0 < fileSize <= 1536 KB`、MD5 格式正确且 `fileUrl` 非空。

候选关联按 `product_wake_word.createdAt DESC` 查询，服务端取第一条元数据完整的资源。同一设备如果同时出现在多个关联中，会命中最新创建的关联。

空 `deviceIds` 表示不向任何设备下发，不表示全量下发。
