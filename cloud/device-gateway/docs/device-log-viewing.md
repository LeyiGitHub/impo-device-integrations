# 设备日志查看与按需上传指南

本文说明 LifeLike OS / ARCS MINI 设备日志的常用查看方式，覆盖本地直连调试、Gateway
远程回收、本地 JSONL 检索以及 ACK/SLS 查询。

## 方式选择

| 场景 | 推荐方式 | 特点 |
| --- | --- | --- |
| 设备通过 USB 连接在开发机上 | ADB shell | 实时、直接，适合固件开发 |
| 需要抓设备重启后的启动日志 | ADB wait-for-device + shell | 能尽早接入重启后的输出 |
| 设备不在手边，但已在线连接 Gateway | Gateway 日志上传接口 | 远程触发设备上传日志快照 |
| 本地联调 Gateway 上传结果 | `device-gateway.jsonl` | 可按设备、命令或上传 ID 筛选 |
| 开发环境服务已部署到 ACK | SLS | 集中检索、跨设备排查 |
| 设备无法使用 ADB，但有调试串口 | picocom / SerialPort | 适合开发板或恢复场景 |

## 一、通过 ADB shell 查看设备日志

### 1. 检查设备连接

```bash
adb devices -l
```

设备状态应为 `device`。如果连接了多个设备，后续命令必须明确指定目标：

```bash
# 有稳定 serial 时
adb -s <serial> shell

# macOS 原生 USB 后端显示无 serial 时，使用 transport_id
adb -t <transport_id> shell
```

不要在多设备场景中省略 `-s` 或 `-t`，以免读取或操作错误的设备。

### 2. 实时查看日志

```bash
adb shell
```

进入后设备日志会持续输出，按 `Ctrl-C` 退出。ADB shell、串口工具和烧录工具可能争用同一
设备，同一时间只保留一个日志采集进程。

### 3. 保存日志到文件

在固件仓库根目录执行：

```bash
mkdir -p ./tmp
adb shell > ./tmp/run-log.txt 2>&1
```

采集完成后按 `Ctrl-C`，日志保存在 `./tmp/run-log.txt`。

Linux 上采集固定时长：

```bash
timeout 10 adb shell > ./tmp/run-log.txt 2>&1
```

macOS 默认可能没有 `timeout`，安装 GNU coreutils 后使用：

```bash
gtimeout 10 adb shell > ./tmp/run-log.txt 2>&1
```

不安装 coreutils 时，可以限制输出行数：

```bash
adb shell 2>&1 | head -n 500 > ./tmp/run-log.txt
```

### 4. 抓取重启后的启动日志

```bash
mkdir -p ./tmp
adb shell reboot
adb wait-for-device
gtimeout 10 adb shell > ./tmp/run-log.txt 2>&1
```

Linux 将 `gtimeout` 换成 `timeout`。当前固件 shell 的 `reboot` 执行软重启，不要追加未实现
的 `hard` 参数。

### 5. 执行设备 shell 命令

部分 ADB 版本支持 one-shot 命令：

```bash
adb shell "device get_device_id"
adb shell "heap"
adb shell "threads"
adb shell "wifi scan"
```

如果 one-shot 没有返回内容，先执行 `adb shell` 进入交互模式，再输入相同命令。发送 `help`
或 `device help` 可查看当前固件实际支持的命令。

### 6. macOS 上 ADB 找不到设备

LS26 在 macOS 上可能已正常枚举，但 ADB 默认 libusb 后端仍无法识别。遇到 `adb devices`
为空、`LIBUSB_ERROR_TIMEOUT` 或 `LIBUSB_ERROR_IO` 时，切换到 macOS 原生 USB 后端：

```bash
export ADB_LIBUSB=0
adb kill-server
adb start-server
adb devices -l
```

原生后端可能显示 `(no serial number)`，此时使用 `adb -t <transport_id> shell`。

## 二、通过 Gateway 远程请求设备上传日志

该方式适用于设备已经在线连接 Device Gateway，但无法直接使用 USB/ADB 的场景。Gateway 会：

1. 生成三分钟有效的一次性 `upload_url`。
2. 调用设备 MCP 工具 `ls.built_in.upload_log`。
3. 接收设备上传的 UTF-8 文本日志。
4. 按约 32 KB 分片写入结构化日志。
5. 在 ACK 环境中由 Logtail 采集到 SLS。

### 1. 本地请求示例

```bash
GATEWAY_TOKEN=$(</Users/me/lifelike-os/service-console/.device-gateway-internal-token)

curl --max-time 135 -X POST \
  'http://127.0.0.1:18080/internal/consumer/v1/devices/<device_id>/log-uploads' \
  -H "X-Internal-Token: ${GATEWAY_TOKEN}" \
  -H 'Content-Type: application/json' \
  --data '{
    "command_id": "device-log-20260820-001"
  }'
```

`command_id` 是本次物理操作的幂等标识和跨请求追踪字段：

- 同一次业务请求重试时复用相同的 `command_id`。
- 新的一次日志上传使用新的 `command_id`。
- 建议使用业务请求 ID 或 UUID，最大 160 字节。

成功响应示例：

```json
{
  "upload_id": "device_log_...",
  "command_id": "device-log-20260820-001",
  "device_id": "<device_id>",
  "session_id": "sess_...",
  "status": "ack_success",
  "result": {
    "mcp": {
      "content": [{"type": "text", "text": "日志上传成功。"}],
      "isError": false,
      "tool": "ls.built_in.upload_log"
    },
    "method": "tools/call"
  },
  "sls_event": "device_gateway.device_log.chunk"
}
```

接口同步等待设备 MCP 终态，最长约 130 秒。一次最多接收 512 KB，只接受合法 UTF-8
`text/plain`。

## 三、在本地 Gateway 日志中查看上传内容

开发环境的实际日志文件是：

```text
/Users/me/lifelike-os/device-gateway/logs/device-gateway.jsonl
```

注意：`logs/device-gateway.log` 是旧文件，不是当前进程的日志输出位置。

### 1. 只实时打印新上传的设备日志正文

```bash
tail -n 0 -F /Users/me/lifelike-os/device-gateway/logs/device-gateway.jsonl \
  | jq --unbuffered -r '
      select(.event == "device_gateway.device_log.chunk")
      | .device_log_text
    '
```

`-n 0` 表示只显示命令启动之后追加的日志；去掉它会先显示文件末尾已有内容。

### 2. 只查看指定设备的新日志

```bash
tail -n 0 -F /Users/me/lifelike-os/device-gateway/logs/device-gateway.jsonl \
  | jq --unbuffered -r '
      select(
        .event == "device_gateway.device_log.chunk"
        and .device_id == "<device_id>"
      )
      | .device_log_text
    '
```

### 3. 按 command_id 导出一次完整上传

```bash
jq -c --arg command_id "device-log-20260820-001" '
  select(
    .event == "device_gateway.device_log.chunk"
    and .command_id == $command_id
  )
' /Users/me/lifelike-os/device-gateway/logs/device-gateway.jsonl \
  | jq -s -r '
      sort_by(.chunk_index)
      | map(.device_log_text)
      | join("")
    ' > ./device-upload.log
```

导出的 `./device-upload.log` 是按 `chunk_index` 重组后的设备日志正文。

### 4. 只查看上传元数据，不打印大段正文

```bash
jq -c --arg upload_id "device_log_..." '
  select(.upload_id == $upload_id)
  | del(.device_log_text)
' /Users/me/lifelike-os/device-gateway/logs/device-gateway.jsonl
```

### 5. 查看上传完成汇总

```bash
jq -c --arg command_id "device-log-20260820-001" '
  select(
    .event == "device_gateway.device_log.uploaded"
    and .command_id == $command_id
  )
' /Users/me/lifelike-os/device-gateway/logs/device-gateway.jsonl
```

汇总事件包含 `received_log_bytes`、`stored_log_bytes`、`chunk_count` 和 `log_sha256`，可用于
确认整包是否完整接收。

## 四、在 SLS 中查询设备上传日志

本地运行 Gateway 时没有 ACK Logtail，日志只写入本地 JSONL；Gateway 部署到 ACK 后，容器
stdout JSON 才会由现有 `AliyunLogConfig` 采集到 SLS。

日志分片事件：

```text
event: device_gateway.device_log.chunk
```

按设备查询：

```text
event: device_gateway.device_log.chunk and device_id: <device_id>
```

按上传命令查询：

```text
event: device_gateway.device_log.chunk and command_id: device-log-20260820-001
```

上传完成汇总：

```text
event: device_gateway.device_log.uploaded and device_id: <device_id>
```

常用结构化字段包括：

- 身份：`tenant_id`、`product_id`、`device_id`、`robot_device_id`、`session_id`
- 上传：`upload_id`、`command_id`、`chunk_index`、`chunk_count`、`chunk_bytes`
- 内容：`device_log_text`、`log_sha256`
- HTTP 链路：`request_id`、`trace_id`

## 五、无 ADB 时使用串口日志

开发板带调试串口时，可以使用固定波特率 `921600`。

Linux/macOS：

```bash
mkdir -p ./tmp
script -q -c "timeout 10 picocom -b 921600 --lower-dtr --lower-rts <tty>" \
  /dev/null > ./tmp/run-log.txt
```

macOS 将 `timeout` 换成 `gtimeout`。`<tty>` 通常是 `/dev/cu.usbmodem*`；Linux 通常是
`/dev/ttyACM0` 或 `/dev/ttyUSB0`。cskburn 烧录后先等待 3～5 秒再打开串口，否则可能抓到
空文件或乱码。

Windows 原生 PowerShell：

```powershell
$port = New-Object System.IO.Ports.SerialPort COM8, 921600, None, 8, One
$port.Open()
$end = [DateTime]::Now.AddSeconds(10)
while ([DateTime]::Now -lt $end) {
    $data = $port.ReadExisting()
    if ($data) { Write-Host -NoNewline $data }
    Start-Sleep -Milliseconds 50
}
$port.Close()
```

将 `COM8` 替换为设备管理器中显示的实际串口号。

## 六、常见问题

### Gateway 返回 `device_offline`

设备没有在线连接当前 Gateway，或调用的 `device_id` 不正确。先通过设备运行状态接口或
Gateway 会话日志确认在线状态。

### Gateway 返回 `401`

`X-Internal-Token` 缺失或与 Gateway 当前配置不一致。本地通过 `service-console` 托管时，
应从 `.device-gateway-internal-token` 读取，不要把 token 写入源码或提交到 Git。

### 返回 `ack_success`，但本地看不到日志

确认查看的是 `logs/device-gateway.jsonl`，不是旧的 `logs/device-gateway.log`。然后按
`upload_id` 或 `command_id` 查询。`ack_success` 表示设备 MCP 已成功完成；对应的
`device_gateway.device_log.uploaded` 汇总事件可确认 Gateway 是否完整接收。

### 设备收到请求，但上传 URL 无法访问

检查 `DEVICE_GATEWAY_PUBLIC_BASE_URL`。它必须是设备所在网络可访问的 Gateway 地址，不能
使用设备视角下的 `127.0.0.1`。本地换网后要同步更新该地址并重启 Gateway。

### ADB shell 没有输出

1. 确认 `adb devices -l` 中设备状态为 `device`。
2. 确认没有其他 ADB shell、picocom 或烧录工具占用设备。
3. 执行 `adb kill-server` 和 `adb start-server` 后重试。
4. macOS 上切换 `ADB_LIBUSB=0` 原生 USB 后端。

### 日志内容过大或查询不方便

设备单次上传上限为 512 KB，Gateway 按约 32 KB 分片。使用 `command_id` 或 `upload_id`
筛选，并按 `chunk_index` 排序重组，不要依赖 SLS 返回结果的默认展示顺序。

## 安全注意事项

- 设备日志可能包含网络地址、设备标识和运行状态，仅上传到受控环境。
- Gateway 生成的上传票据为随机、短期、一次性 token，并会在持久化前从设备日志中脱敏。
- 不要在命令行输出、文档或 Git 中保存内部 token、设备 secret 或完整上传 URL。
- 分享日志前仍应检查业务数据和用户信息是否需要进一步脱敏。

Gateway 接口协议和字段定义详见 [device-log-upload.md](device-log-upload.md)。
