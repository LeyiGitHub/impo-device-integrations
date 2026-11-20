# 设备 OTA 接口说明

本文档描述 `hardware-api` 面向设备暴露的固件 OTA HTTP 接口，实现位于：

- `packages/hardware-api/src/modules/ota/controllers/ota.controller.ts`
- `packages/hardware-api/src/modules/ota/services/ota.service.ts`

服务默认端口：`4080`（`HARDWARE_API_PORT` / `SERVER_PORT`）。接口无全局路由前缀，当前实现未挂鉴权 Guard。路径前缀：`/v1/ota/...`。

---

## 1. 接口一览

| Method | Path | 作用 |
|--------|------|------|
| `GET` | `/v1/ota/packages` | 查询当前设备可用的最新固件包 |
| `GET` | `/v1/ota/packages/:id/download` | 下载固件包（302 重定向到存储 URL） |
| `POST` | `/v1/ota/reports` | 上报升级进度 / 终态 |

---

## 2. 前置约定

### 2.1 设备标识

以下字段均可作为设备标识（按 `id` / `registerId` / `macAddress` 匹配）：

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

#### 请求 Headers

| Header | 必填 | 说明 |
|--------|------|------|
| `x-deviceid` | 是 | 设备 UUID / registerId / MAC；缺失则返回 `{}` |
| `x-firmware-version` | 否 | 当前版本字符串，写回设备 |
| `x-firmware-version-number` | 否 | 当前数字版本（纯数字才采纳） |
| `x-hardware-variant` | 否 | 硬件变体，写回设备 |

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
  "url": "https://host/v1/ota/packages/<package_id>/download"
}
```

| 字段 | 说明 |
|------|------|
| `package_id` | `firmware_version.id`（UUID） |
| `url` | 下载入口；基址优先 `PUBLIC_BASE_URL` / `HARDWARE_PUBLIC_BASE_URL`，否则按当前请求 Host 拼接 |

---

### 3.2 `GET /v1/ota/packages/:id/download` — 下载固件包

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

#### 请求 Body

```json
{
  "package_id": "xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx",
  "device_id": "<uuid | registerId | mac>",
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
GET  /v1/ota/packages
GET  /v1/ota/packages/:id/download   # 跟随 302，本地用 md5_checksum / size 校验
POST /v1/ota/reports                 # 多次上报进度与终态
```

---

## 5. 端到端流程

```text
[管理端]
  创建 Firmware → 上传 .ota.txz → 创建 FirmwareVersion
  → ProductFirmware 关联产品并写入 deviceIds
  →（可选）发布 status=1

[设备]
  GET /v1/ota/packages
    Headers: x-deviceid, x-firmware-version, x-firmware-version-number, x-hardware-variant
  ← {} 或包元数据（含 download url）

  GET /v1/ota/packages/:id/download
  ← 302 → 存储文件

  POST /v1/ota/reports  （多次）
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

| 变量 | 用途 |
|------|------|
| `HARDWARE_PUBLIC_BASE_URL` / `PUBLIC_BASE_URL` | 查包返回的 download URL 对外基址 |
| `HARDWARE_API_PORT` / `SERVER_PORT` | 服务端口，默认 `4080` |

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
