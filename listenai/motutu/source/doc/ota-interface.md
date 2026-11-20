# OTA 接口与镜像说明

本文基于当前仓库代码整理，重点回答 4 个问题：

1. 现有代码里 OTA 相关接口有哪些
2. Flash 里几个镜像分区地址分别是什么、作用是什么
3. 哪些镜像当前可以 OTA
4. 不同镜像分别走哪条 OTA 接口链路

## 1. 总览

当前代码里的 OTA 实际上分成两条链路：

- 系统 OTA（`.ota.txz` 包）：
  用于升级 `app`，并且按当前分区表默认也会把 `ap` 一起打进 OTA 包。
- 资源 OTA（配置拉取 + 直链下载）：
  用于更新 `wake_word`、`prompt_tone`、`emoji`。

这两条链路在代码里是分开的：

- 系统 OTA 走 `src/middleware/ota/ota_api.c` 里的 `/v1/ota/packages`、`/v1/ota/reports`
- 资源 OTA 走 `src/middleware/ota/ota_api.c` 里的设备配置接口 `api.listenai.com/external/device/configurations`

### 系统 OTA 的电量条件

- 仅电池供电时，剩余电量至少 **35%** 才检查系统固件更新；34% 及以下跳过本次系统 OTA。
- 已插入 USB 电源，或设备报告无电池时，沿用原有豁免，不受此电量门槛限制。
- 用户确认升级后、系统包开始写入 Flash 前会再次检查供电；等待期间电量下降或拔掉 USB 导致条件不满足时，暂缓系统升级，可充电后重新检查。
- 该条件只作用于系统固件 OTA，资源更新流程保持不变；固件升级关闭开关和 Boot 的 OTA 能力检查仍然生效。

## 2. 当前镜像分区与作用

默认板型分区表来自 `res/arcs-mini/partition_table.json`。

| 镜像/分区 | 地址 | 大小 | 作用 | 当前打包标签 |
| --- | --- | --- | --- | --- |
| `boot` | `0x000000` | 由 `boot.bin` 决定 | Boot/引导程序 | `lpk` |
| `boot_control` | `0x03E000` | `0x1000` (4KB) | Boot 控制信息 | 无 |
| `ap` | `0x040000` | 由 `ap.bin` 决定 | AP 核固件/算法侧镜像 | `lpk` `hex` `ota` |
| `tone` | `0x100000` | 由 `tone.bin` 决定 | 提示音资源包 | `lpk` `hex` |
| `wake_word` | `0x200000` | 由 `wake_word.bin` 决定 | 唤醒词资源 | `lpk` `hex` |
| `emoji` | `0x380000` | 由 `emoji.bin` 决定 | 表情资源 | `lpk` `hex` |
| `respak` | `0x440000` | 由 `respak.bin` 决定 | 其它资源包 | `lpk` `hex` |
| `app` | `0x600000` | 由 `build/arcs-mini.bin` 决定 | CP 核主业务固件 | `lpk` `hex` `ota` |
| `ota` | `0xA00000` | `0x500000` (5MB) | OTA 暂存区/staging 分区 | 无 |
| `kv` | `0xF00000` | `0x100000` (1MB) | KV 持久化数据 | 无 |

补充说明：

- `ota` 分区不是最终运行镜像，而是 OTA 包下载后的暂存区。
- 当前 `partition_table.json` 的 `ota.staging_partition` 配的是 `ota`，所以 `.ota.txz` 会先下到 `0xA00000`，再交给 boot 流程切换升级。

## 3. 当前代码里有哪些 OTA 接口

### 3.1 设备访问的 HTTP 接口

#### A. 资源配置接口

代码位置：`src/middleware/ota/ota_api.c`

- `GET http://api.listenai.com/external/device/configurations?...`

用途：

- 拉取设备资源配置
- 当前代码从返回体里解析：
  - `wakeup_word.resources[*]` 里的 `wake_word.bin`
  - `prompt_tone`
  - `emoji`

说明：

- 这个接口不是 `/v1/ota/...`
- 它更像“资源配置接口”，服务端返回资源 `size/md5/url`
- 客户端再按 `url` 逐块下载资源文件

#### B. 系统 OTA 查包接口

代码位置：`src/middleware/ota/ota_api.c`

- `GET {CONFIG_OTA_APP_BASE_URL}/v1/ota/packages`

默认基地址：

- `CONFIG_OTA_APP_BASE_URL`
- 默认值见 `src/middleware/ota/Kconfig`
- 当前默认是 `http://console.databerrypi.com:4080`

请求头：

- `x-deviceid`
- `x-firmware-version`
- `x-firmware-version-number`
- `x-hardware-variant`

用途：

- 查询当前设备是否存在可用的系统 OTA 包
- 返回字段里代码实际依赖这些关键项：
  - `package_id`
  - `url`
  - `version`
  - `version_number`
  - `md5_checksum`
  - `size`
  - `description`

#### C. 系统 OTA 下载接口

代码位置：`src/middleware/ota/ota_api.c`

- `GET pkg->url`

用途：

- 下载系统 OTA 包本体
- 这里不是写死 `/v1/ota/packages/{id}/download`
- 代码实际是直接使用查包接口返回的 `url`

说明：

- 后台当前通常会返回 `/v1/ota/packages/{包ID}/download`
- 但从设备代码角度，真正依赖的是返回的 `url` 字段

#### D. 系统 OTA 进度上报接口

代码位置：`src/middleware/ota/ota_api.c`

- `POST {CONFIG_OTA_APP_BASE_URL}/v1/ota/reports`

用途：

- 上报 OTA 过程状态和进度

当前代码会主动上报的状态包括：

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

### 3.2 代码内的 OTA 公共 C 接口

如果从“现有代码暴露了哪些 OTA 接口”这个角度看，`src/middleware/ota/ota_manager.h` 还提供了以下本地调用入口：

- `ota_manager_check_all()`
- `ota_manager_get_state()`
- `ota_manager_get_state_snapshot()`
- `ota_manager_register_resources_updated_cb()`
- `ota_manager_app_update_input_ready()`
- `ota_manager_confirm_app_update()`
- `ota_manager_skip_app_update()`

这些不是 HTTP 接口，而是固件内部模块接口。

## 4. 当前代码实际支持 OTA 的镜像

### 4.1 系统 OTA（`.ota.txz`）当前支持哪些镜像

结论：

- `ap`
- `app`

依据：

1. 分区表里只有 `ap` 和 `app` 带 `tags: ["ota"]`
2. `tools/make_package.py` 的 `collect_images(..., tag)` 会严格按 tag 过滤镜像
3. 生成 `.ota.txz` 时只会打进 `tag == "ota"` 的镜像

所以当前默认 `.ota.txz` 包内容是：

- `ap.bin` -> 最终写入 `0x040000`
- `arcs-mini.bin` -> 最终写入 `0x600000`

注意：

- 包先下载到 `ota` staging 分区 `0xA00000`
- 然后由 boot 侧 OTA 逻辑根据 manifest 拷贝到最终目标地址

### 4.2 资源 OTA 当前支持哪些镜像

结论：

- `wake_word`
- `tone`（代码里叫 `prompt_tone`）
- `emoji`

依据：

- `ota_flash.c` 当前只映射了 4 个可写 OTA 分区：
  - `OTA_PART_WAKE_WORD_BIN` -> `0x00200000`
  - `OTA_PART_PROMPT_TONE_BIN` -> `0x00100000`
  - `OTA_PART_EMOJI_BIN` -> `0x00380000`
  - `OTA_PART_APP_STAGING` -> `0x00A00000`
- `ota_manager.c` 也只实现了这 3 个资源更新函数：
  - `ota_manager_wake_word_update()`
  - `ota_manager_prompt_tone_update()`
  - `ota_manager_emoji_update()`

这意味着：

- `tone` 虽然没打 `ota` tag，但当前代码是可以 OTA 的
- 它不是通过 `.ota.txz` 升，而是通过资源配置接口 + 资源 URL 下载方式升级

### 4.2.1 资源 OTA 必须一起升级吗

不是，当前代码按资源分别判断、分别下载、分别写入。

依据：

- `ota_manager.c` 先分别校验：
  - `wake_word_need_update`
  - `prompt_tone_need_update`
  - `emoji_need_update`
- 然后只对需要更新的资源逐个执行：
  - `ota_manager_wake_word_update()`
  - `ota_manager_prompt_tone_update()`
  - `ota_manager_emoji_update()`

所以像“只升级唤醒词”这种场景，当前代码是支持的：

- 只要服务端返回的 `wake_word.bin` 的 `md5/size` 和设备当前内容不同
- 而 `prompt_tone`、`emoji` 的 `md5/size` 与设备一致
- 实际就只会升级 `wake_word`

也就是说：

- 不需要把唤醒词、表情、提示音强行打成一个统一升级包
- 当前资源 OTA 天然就是“按资源独立升级”

推荐做法：

- 服务端配置里仍然保留完整的资源字段
- 但只修改你要升级那一项的 `url/md5/size`
- 其它资源保持原值不变，这样设备端会自动跳过它们

### 4.3 当前不能 OTA 或代码未接通的镜像

当前默认代码里没有接通 OTA 升级链路的包括：

- `boot`
- `boot_control`
- `respak`
- `kv`

补充说明：

- `boot` 不在 `.ota.txz` 的 `ota` tag 里，当前设备侧资源 OTA 也不会写它
- `respak` 分区虽然存在，但当前 `ota_manager.c` 没有对应更新函数，也没有 `ota_flash` 分区映射
- `kv` 是持久化数据区，不属于固件升级镜像

## 5. 各镜像分别走什么 OTA 接口

### 5.1 `app`

链路：

1. `GET /v1/ota/packages`
2. 取返回体中的 `url`
3. `GET url` 下载 `.ota.txz`
4. 下载到 `ota` staging 分区 `0xA00000`
5. 调 `uboot_ota_start_from_flash(...)`
6. boot 按包内 manifest 把镜像写到最终分区
7. `POST /v1/ota/reports` 上报状态

注意：

- 当前这条链路名义上是 “app OTA”
- 但包内容按 manifest 决定，默认实际上会把 `ap + app` 一起升级

### 5.2 `ap`

链路：

- 不单独查包
- 跟随系统 OTA 包一起升级

也就是说：

- `ap` 当前没有单独的 OTA HTTP 接口
- 它是通过 `.ota.txz` manifest 被系统 OTA 一并升级的

### 5.3 `wake_word`

链路：

1. `GET http://api.listenai.com/external/device/configurations?...`
2. 从配置里解析 `wake_word.bin` 的 `size/md5/url`
3. `GET url` 下载资源
4. 直接写入 `0x200000`

### 5.4 `tone` / `prompt_tone`

链路：

1. `GET http://api.listenai.com/external/device/configurations?...`
2. 从配置里解析 `prompt_tone` 的 `size/md5/url`
3. `GET url` 下载资源
4. 直接写入 `0x100000`
5. 升级成功后运行时重新 `app_tone_init(...)` 刷新提示音索引

### 5.5 `emoji`

链路：

1. `GET http://api.listenai.com/external/device/configurations?...`
2. 从配置里解析 `emoji` 的 `size/md5/url`
3. `GET url` 下载资源
4. 直接写入 `0x380000`

## 6. 资源 OTA 如何“打包”

这里要特别区分：

- 系统 OTA：需要打成 `.ota.txz`
- 资源 OTA：当前代码不走 `.ota.txz`，而是“单文件直链下载”

所以资源 OTA 现有实现里没有“把多个资源打成一个升级包再下发”的步骤。

### 6.1 资源 OTA 当前实际需要准备什么

对于每一个资源，只需要准备 3 样东西：

1. 资源二进制文件本身
2. 该文件的 `size`
3. 该文件的 `md5`
4. 该文件的可访问下载 `url`

对应关系：

| 资源 | 设备写入分区 | 建议上传文件名 |
| --- | --- | --- |
| 唤醒词 | `0x200000` | `wake_word.bin` |
| 提示音 | `0x100000` | `tone.bin` 或服务端字段里的 `prompt_tone` 对应文件 |
| 表情 | `0x380000` | `emoji.bin` |

### 6.2 资源 OTA 的推荐发布方式

1. 在本地生成或准备好单个资源文件
2. 上传到 HTTP/OSS/对象存储，保证设备能直接 `GET url`
3. 计算文件大小与 MD5
4. 在资源配置接口返回体里填写该资源的：
   - `size`
   - `md5`
   - `url`
5. 设备检查 OTA 时会自动比较本地分区和远端配置，只有不一致的资源才会升级

### 6.3 资源 OTA 不是统一包

当前代码下：

- 升级唤醒词，不需要再顺带打一个“表情 + 提示音”的总包
- 升级表情，也不需要和唤醒词绑在一起
- 每个资源都是独立文件、独立下载、独立写分区

如果后面想改成“资源统一包”模式，需要额外实现：

- 资源包格式
- 解包逻辑
- 包内 manifest
- 资源子项到分区的分发逻辑

当前仓库里这些都没有实现。

### 6.4 资源 OTA 发布示例

以“只升级唤醒词”为例：

1. 准备新的 `wake_word.bin`
2. 上传到例如：
   - `http://your-cdn.example.com/ota/wake_word.bin`
3. 计算：
   - `size`
   - `md5`
4. 资源配置接口里只更新 `wakeup_word.resources` 中 `wake_word.bin` 这一项
5. `prompt_tone` 和 `emoji` 保持原来的 `size/md5/url`
6. 设备下一次执行 `ota_manager_check_all()` 时，只会下载并写入 `wake_word`

### 6.5 本地计算资源文件 MD5/大小的方法

PowerShell 示例：

```powershell
Get-FileHash .\res\arcs-mini\wake_word.bin -Algorithm MD5
Get-Item .\res\arcs-mini\wake_word.bin | Select-Object Name,Length
```

`tone.bin`、`emoji.bin` 同理。

## 7. 当前代码里的关键结论

### 6.1 当前“可 OTA”的镜像清单

按“代码实际支持升级”来算：

- `app`
- `ap`
- `wake_word`
- `tone` / `prompt_tone`
- `emoji`

### 6.2 当前“.ota.txz 默认会包含哪些镜像”

按分区表 tag 和打包脚本来算：

- `ap`
- `app`

### 6.3 当前“存在分区但没接 OTA 逻辑”的镜像

- `boot`
- `boot_control`
- `respak`
- `kv`

## 8. 建议怎么理解

如果后面要继续做 OTA 设计，建议把它分成 3 类来理解：

1. 系统 OTA 包镜像
   - 当前是 `ap + app`
2. 资源 OTA 镜像
   - 当前是 `wake_word + tone + emoji`
3. 非 OTA 镜像
   - 当前是 `boot + respak + kv`

如果后面想把 `respak`、`tone` 也纳入统一 `.ota.txz`，需要同时改：

- 分区表 `tags`
- 打包产物策略
- boot 侧 OTA 包处理预期
- 版本发布后台的镜像组合方式
