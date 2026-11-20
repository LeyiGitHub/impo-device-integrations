# OTA 接口说明

按职责分为两类：

| 分类 | 服务 | 线上地址 | 谁调用 | 职责 |
|------|------|----------|--------|------|
| **设备侧** | `packages/hardware-api` | `http://39.108.110.91:4080` | 设备固件 | 查包、下载、上报升级状态 |
| **管理侧** | `packages/api` | [https://console.databerrypi.com](https://console.databerrypi.com/) | 控制台 / 前台 | 固件与版本管理、关联设备、查升级记录 |

```text
管理端（console.databerrypi.com）：创建固件 → 上传 .ota.txz → 建版本 → 关联产品与设备
                ↓
设备端（39.108.110.91:4080）：查最新包 → 下载 → 多次上报进度 / 终态
```

---

# 一、设备侧（hardware-api）

实现目录：`packages/hardware-api/src/modules/ota/`

线上基址：`http://39.108.110.91:4080`  
无全局路由前缀，当前未挂鉴权。路径前缀：`/v1/ota/...`

## 1.1 接口地址

| 用途 | 方法 | 完整地址 |
|------|------|----------|
| 查最新包 | `GET` | `http://39.108.110.91:4080/v1/ota/packages` |
| 下载包 | `GET` | `http://39.108.110.91:4080/v1/ota/packages/{包ID}/download` |
| 上报进度 | `POST` | `http://39.108.110.91:4080/v1/ota/reports` |

## 1.2 设备怎么识别

靠请求头 / 请求体里的设备标识，**不是 URL 参数**。

可匹配库中任一字段：

- 设备主键
- 注册号
- 网卡地址

| 场景 | 传参位置 |
|------|----------|
| 查包 | 请求头 `x-deviceid` |
| 上报 | 请求体 `device_id` |

浏览器直接打开查包地址、不带请求头时，一般返回空对象 `{}`。

## 1.3 查最新包 `GET /v1/ota/packages`

### 请求头

| 请求头 | 必填 | 说明 |
|--------|------|------|
| `x-deviceid` | 是 | 设备标识；缺省返回 `{}` |
| `x-firmware-version` | 否 | 当前版本字符串，写回设备 |
| `x-firmware-version-number` | 否 | 当前数字版本（须为纯数字） |
| `x-hardware-variant` | 否 | 硬件变体，写回设备 |

### 处理逻辑

1. 用 `x-deviceid` 找设备；找不到 → `{}`
2. 可选把头里的版本、变体写回设备，并更新固件上报时间
3. 在「产品固件关联」里找：设备在关联列表中，且目标数字版本 **大于** 当前版本
4. 取数字版本最高的一条；**不校验**版本是否已发布
5. 首次发现更新时，写一条升级记录，状态为「有可用更新」

### 响应

无更新：

```json
{}
```

有更新：

```json
{
  "package_id": "固件版本主键",
  "version": "2.5.2",
  "version_number": 2005002,
  "description": "说明",
  "size": 3245678,
  "md5_checksum": "32位校验和",
  "url": "http://39.108.110.91:4080/v1/ota/packages/<包ID>/download"
}
```

## 1.4 下载包 `GET /v1/ota/packages/{包ID}/download`

| 项 | 说明 |
|----|------|
| 路径参数 | 固件版本主键（与查包返回的 `package_id` 相同） |
| 成功 | `302` 跳转到实际文件地址 |
| 失败 | `404`，`OTA 固件包不存在` |

当前**不校验**调用方是否绑定该设备；知道包 ID 即可下载。设备应跟随跳转，并用返回的大小、校验和做本地校验。

## 1.5 上报进度 `POST /v1/ota/reports`

### 请求体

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

| 字段 | 必填 | 说明 |
|------|------|------|
| `package_id` | 是 | 目标固件版本主键 |
| `device_id` | 是 | 设备标识 |
| `status` | 是 | 见下方状态表 |
| `progress` | 否 | 0～100 整数，默认 0 |
| `current_version` | 否 | 当前版本 |
| `target_version` | 否 | 目标版本；缺省用库中版本 |
| `message` | 否 | 说明或失败原因 |

### 成功 / 失败

成功：`{ "success": true }`

| 条件 | 状态码 | 消息 |
|------|--------|------|
| 缺字段 / 非法主键 / 未知状态 | 400 | `OTA 状态上报参数无效` |
| 进度非法 | 400 | `OTA 下载进度必须是 0 到 100 的整数` |
| 设备不存在 | 404 | `设备不存在` |
| 设备未关联该包 | 404 | `设备未关联该 OTA 固件包` |

上报「升级成功」时，会把设备当前固件版本同步为目标版本。

## 1.6 上报状态

| 状态值 | 含义 |
|--------|------|
| `checking` | 正在检查更新 |
| `update_available` | 有可用更新 |
| `user_confirmed` | 用户确认升级 |
| `user_deferred` | 用户推迟升级 |
| `download_started` | 开始下载 |
| `downloading` | 下载中 |
| `download_completed` | 下载完成 |
| `verify_failed` | 校验失败 |
| `rebooting` | 重启中 |
| `upgrade_success` | 升级成功 |
| `upgrade_failed` | 升级失败 |

推荐流转：

```text
检查 → 有可用更新 → 确认 / 推迟
  → 开始下载 → 下载中 → 下载完成
  → 校验失败 / 重启
  → 升级成功 / 升级失败
```

设备侧典型调用顺序：

```text
GET  http://39.108.110.91:4080/v1/ota/packages
GET  http://39.108.110.91:4080/v1/ota/packages/{包ID}/download
POST http://39.108.110.91:4080/v1/ota/reports   （多次）
```

---

# 二、管理侧（packages/api）

实现目录：

- `packages/api/src/modules/firmware/`
- `packages/api/src/modules/firmware-version/`
- `packages/api/src/modules/product/product-firmware/`
- `packages/api/src/modules/device/`（升级记录查询）

线上基址：[https://console.databerrypi.com](https://console.databerrypi.com/)

路由前缀：

| 端 | 前缀 | 基址示例 |
|----|------|----------|
| 控制台 | `/consoleapi` | `https://console.databerrypi.com/consoleapi/...` |
| 前台 | `/api` | `https://console.databerrypi.com/api/...` |

下表路径均省略前缀；控制台与前台同名路径行为基本一致，差异单独注明。

## 2.1 固件（Firmware）

先建固件元数据，再挂版本。

| 操作 | 方法 | 路径 | 控制台 | 前台 |
|------|------|------|--------|------|
| 创建 | `POST` | `/firmwares` | 有 | 有 |
| 列表 | `GET` | `/firmwares` | 有 | 有 |
| 详情 | `GET` | `/firmwares/:id` | 有 | 无 |
| 更新 | `PATCH` | `/firmwares/:id` | 有 | 无 |

创建字段：`firmwareKey`、`name`、`type`（必填），`remark`（可选）。  
`type`：`1` 蓝牙 / `2` 无线。

## 2.2 固件版本（FirmwareVersion）

上传包文件后创建版本；服务端自动算数字版本、包大小、校验和。

| 操作 | 方法 | 路径 | 控制台 | 前台 |
|------|------|------|--------|------|
| 创建 | `POST` | `/firmware-versions` | 有 | 有 |
| 列表 | `GET` | `/firmware-versions` | 有 | 有 |
| 更新 | `PATCH` | `/firmware-versions/:id` | 有 | 无 |
| 改状态 | `PATCH` | `/firmware-versions/:id/status` | 有 | 无 |

创建字段：`firmwareId`、`version`、`packageUrl`（必填），`packageFileId`、`isCritical`、`description`（可选）。

版本状态：`0` 草稿 / `1` 已发布 / `2` 已暂停。

### 版本号规则

字符串格式：`主.次.构建`，例如 `2.5.2`。  
次版本、构建号均不得超过 `999`。

```text
数字版本 = 主版本 × 1000000 + 次版本 × 1000 + 构建号
```

例：`2.5.2` → `2005002`。

### 包约束与发布校验

| 项 | 要求 |
|----|------|
| 扩展名 | 必须以 `.ota.txz` 结尾 |
| 大小 | 大于 0，且不超过 5 MB |
| 校验和 | 32 位十六进制 |
| 关联 | 至少一条产品固件关联，且设备列表非空 |

> 注意：设备侧查包**不看**发布状态。管理端「发布」主要约束后台流程；只要设备被写入关联列表且版本号更高，设备就能拿到包。

## 2.3 产品固件关联（ProductFirmware）

把某个固件版本挂到产品，并指定可升级的设备列表。

| 操作 | 方法 | 路径 |
|------|------|------|
| 列表 | `GET` | `/product-firmwares` |
| 创建 | `POST` | `/product-firmwares` |
| 更新 | `PATCH` | `/product-firmwares/:id` |
| 删除 | `DELETE` | `/product-firmwares/:id` |
| 查该关联下升级记录 | `GET` | `/product-firmwares/:id/ota-records` |

创建字段：`productId`、`firmwareId`、`firmwareVersionId`。  
更新可改：`firmwareVersionId`、`deviceIds`（设备主键数组，须属于该产品）。

**设备能否收到更新，取决于这里的 `deviceIds` 是否包含该设备。**

## 2.4 设备升级记录

| 端 | 方法 | 路径 |
|----|------|------|
| 控制台 | `GET` | `/consoleapi/devices/:id/ota-records` |
| 前台 | `GET` | `/api/devices/:id/ota-records` |

按设备查升级记录，含关联的设备、固件版本、产品固件信息。

---

# 三、数据关系

```text
固件 Firmware
  └── 固件版本 FirmwareVersion（包地址、数字版本、校验和、发布状态）
        └── 产品固件关联 ProductFirmware（产品 + 版本 + deviceIds）
              └── 升级记录 OtaUpgradeRecord（设备进度与终态）

设备 Device
  └── 当前固件版本 / 数字版本 / 硬件变体 / 上报时间
```

| 表 / 实体 | 要点 |
|-----------|------|
| 固件 | 固件标识、名称、类型 |
| 固件版本 | 版本串、数字版本、包地址、大小、校验和、状态 |
| 产品固件关联 | 产品、固件版本、可升级设备列表 |
| 升级记录 | 设备、目标版本、状态、进度、起止时间 |
| 设备 | 当前版本信息、硬件变体、最近上报时间 |

---

# 四、端到端流程

```text
【管理端 · packages/api · console.databerrypi.com】
  1. 创建固件
  2. 上传 .ota.txz，创建固件版本（自动算数字版本与校验和）
  3. 创建产品固件关联，写入可升级设备列表
  4.（可选）将版本状态改为已发布

【设备端 · hardware-api · 39.108.110.91:4080】
  1. GET  http://39.108.110.91:4080/v1/ota/packages
       请求头：x-deviceid、版本、硬件变体
     ← 空对象，或包元数据（含下载地址）
  2. GET  http://39.108.110.91:4080/v1/ota/packages/{包ID}/download
     ← 302 跳转到文件
  3. POST http://39.108.110.91:4080/v1/ota/reports（多次）
     ← { "success": true }
       升级成功时回写设备当前版本
```

---

# 五、相关配置

| 变量 | 用途 |
|------|------|
| `HARDWARE_PUBLIC_BASE_URL` / `PUBLIC_BASE_URL` | 设备查包返回的下载地址基址，线上应对齐 `http://39.108.110.91:4080` |
| `HARDWARE_API_PORT` / `SERVER_PORT` | hardware-api 端口，默认 4080 |

---

# 六、代码索引

### 设备侧

| 路径 | 职责 |
|------|------|
| `packages/hardware-api/src/modules/ota/ota.module.ts` | 模块注册 |
| `packages/hardware-api/src/modules/ota/controllers/ota.controller.ts` | 路由 |
| `packages/hardware-api/src/modules/ota/services/ota.service.ts` | 业务逻辑 |
| `packages/hardware-api/src/modules/ota/services/ota.service.spec.ts` | 单测 |

### 管理侧

| 路径 | 职责 |
|------|------|
| `packages/api/src/modules/firmware/` | 固件 |
| `packages/api/src/modules/firmware-version/` | 固件版本 |
| `packages/api/src/modules/product/product-firmware/` | 产品关联与升级记录 |
| `packages/api/src/modules/device/` | 设备维度升级记录 |

### 实体

| 路径 | 职责 |
|------|------|
| `packages/@buildingai/db/src/entities/firmware.entity.ts` | 固件 |
| `packages/@buildingai/db/src/entities/firmware-version.entity.ts` | 固件版本 |
| `packages/@buildingai/db/src/entities/product-firmware.entity.ts` | 产品固件关联 |
| `packages/@buildingai/db/src/entities/ota-upgrade-record.entity.ts` | 升级记录 |
