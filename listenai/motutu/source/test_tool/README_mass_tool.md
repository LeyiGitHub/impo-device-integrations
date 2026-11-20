# LifelikeCoreMassTool

## 1.2.7 KV 查询 / 补录

新增独立 **KV 查询 / 补录** 页，放在量产首页旁边。

1. 选择当前有效授权 Excel 所在目录，默认只查本层；需要查工位子目录时勾选“包含子目录”。不要把不同年代的旧授权表混入当前目录。支持 `.xlsx` 全部工作表；目录含旧 `.xls`、宏表 `.xlsm` 或损坏文件时会提示先处理，不能把读取失败视为未找到。
2. 手输完整 16 位 ChipID 查询，或选择正常 ADB，点击“读取设备 ChipID / KV 并查询”。结果显示文件、工作表、Excel 实际行号、SN、ChipID 和绑定状态；也会读取同名绑定库以找回 Excel 尚未回填的预留行。查询不修改原表或创建绑定库。
3. 找到原记录后，选择一条并点击“按所选原记录补录 KV”。完全相同的拷贝可以选择其一；同 ChipID 有多套历史授权时不自动选第一条，必须明确选择有效原表并在写入确认框核对。所选 SN/License 已绑定其他芯片时停止。不会拿另一空行代替，也不会清除旧历史记录。
4. 未找到时，选择“新授权 Excel”，重新查询，在下方列表选择可用行，再点击“按新授权表所选行写入”。会排除已预留/已使用及目录内冲突授权。写前独立读取设备原始和运行时配置；新授权仅允许运行时完整返回未配置、且未读到现有授权字段的设备。已有部分授权或不同 SN 时应先找回原记录。
5. 每次写入重新扫描并验证源表指纹、所选行及真实 ChipID。整套五项 KV 写入后，分别检查 Flash 原始五字段及整数 `user.lingxin.provisioned=1`、未经 Flash 值覆盖的运行时字段和身份，再回填 Excel。失败保留原行绑定；Excel 保存失败时关闭 Excel、重新查询后沿用原行重试。
6. 写入后完全断电再上电，刷新 ADB，点击“断电后复核（只读）”。工具要求操作员确认物理断电，并再次比较同一芯片、六项 KV 及运行时配置。写入成功与断电复核分别记录；工具不能自动证明已物理断电。

补录/复核记录保存到现有 `production.sqlite3`，可在“追溯与良率”按 ChipID/SN 查询，不纳入 PCB 测试良率。目录和新表偏好保存在 `kv_repair_settings.json`。界面和新增追溯不保存原始密钥。

目录完整性和来源仍需操作员保证：每文件绑定库不能替代多工位全局授权库。执行期间应关闭 Excel、停止其他工位对同一批授权的编辑。固件通用 `kv get ... failed` 可能是缺失或读取失败，因此新分配同时要求完整、空的运行时配置以及操作员明确确认；不能仅凭一条失败文本自动覆盖现有身份。

本版本新增工具功能，不修改设备固件的恢复出厂清 KV 行为，也不宣称修复所有断电后丢 KV 的原因。

`mass_production_tool.py` 是面向 Windows 量产场景的桌面工具。1.2.5 将正常开机后的操作拆为两个独立步骤：**① 写入 KV**（分配或复用授权、独立回读校验、回填 Excel，完成后停止）和 **② 设备测试 / 重测**（仅检测当前设备，不写 KV、不分配授权）。取消“已核对 ADB 是当前这块板”勾选框，仍自动校验 ChipID 和 KV 一致性。裸板先单独 COM 下载镜像、手动开机，再选择正常 ADB。

首页分别显示设备 KV、Excel 回填、测试结果；测试失败列出具体项目，不覆盖 KV 成功。授权区显示 Excel 行号、SN、绑定状态及授权值与实际回读值。`PROVISIONED` 表示写入步骤完成，`PASS` 表示所选测试通过，二者分别追溯；下载和写 KV 均不计入测试良率。

详细操作、授权恢复规则和良率口径见 [量产工具操作指南](../doc/量产工具操作指南.md)。自测提供 5/10/15/20/25/30 秒档位，与测试项目共同保存为模板。原有五个高级 Tab 保留：

1. `下载`
   - 选择 `.lpk` 后可编辑每项名称和地址，并可把自己的 `.bin` 拖到某行文件名上替换
   - 可不选 LPK，直接点击“添加 BIN”或把多个 BIN 拖到镜像清单空白处；每项必须手动填写地址
   - 每行支持替换、删除；下载前统一校验十六进制地址、16 MiB Flash 边界和重复名称
   - 选择 `ADB` 或 `串口`
   - ADB 禁止写 `0x000000` boot；串口允许。所有条目临时合成为经过 MD5 校验的 LPK 后走同一下载流程
2. `灵芯配置`
   - 选择灵芯配置 Excel（默认支持 `灵芯测试产品-设备-2026-09-03.xlsx`）
   - 新设备预留一条未绑定的授权；失败重试按 ChipID 沿用原 SN，不再简单取第一条空行
   - 支持直接读取设备当前灵芯配置及芯片 ChipID，方便导入后核对
   - 通过 `adb shell lingxin config-set ...` 写入设备 KV
   - 成功后把设备真实 ChipID 写入 Excel 的 `ChipID` 列；非空即表示已写入
   - “删除设备配置”会清除设备上的主/兼容灵芯 KV，但保留 Excel ChipID 台账，防止授权记录被误复用
3. `外设状态`
   - 复用 `v2_test_bench.py` 的轮询与解析能力
   - 展示 IMU、触摸、NFC、电池、声源定位、网络和云端对话状态
4. `ChipID`
   - 支持从 `ADB` 或 `串口` 读取 `device get_device_id`
   - 每次启动自动新建一个 Excel
   - Excel 保存在程序目录下的 `data/`
   - 每行一个 ChipID，自动去重，并支持查看、编辑、删除
5. `LPK 合成`
   - 按标准分区地址选择多个 bin
   - 生成一个量产可下发的 `.lpk`

## 1.2.6 MIC 自动测试音

量产首页和外设状态页勾选 MIC1 / MIC2 后，先等待本轮 MIC 电平数据（最多 5 秒），再由电脑默认扬声器在测试窗口内重复播放短测试音。请开启电脑扬声器、不要使用耳机，把板子靠近声源；工具不修改系统音量。未勾选 MIC 不播放。每个通道仍按实际峰值/电平独立判定，播放失败、断连或无 MIC 数据会明确报错。此功能只确认收音电平，不验证音质或频响，也不记录或上传音频。

## 直接运行

在仓库根目录执行：

```powershell
python .\test_tool\mass_production_tool.py
```

## 打包 EXE

先安装依赖：

```powershell
python -m pip install -r .\test_tool\requirements_mass_tool.txt
```

然后构建：

```powershell
powershell -ExecutionPolicy Bypass -File .\test_tool\build_mass_tool.ps1
```

输出目录：

```text
dist\LifelikeCoreMassTool\
```

这个目录里已经包含：

- 主程序 EXE
- `tools/adb/`
- `tools/cskburn/`
- `v2_test_bench.py`
- `service_motutu_web_page.inc`

把整个目录拷到新电脑即可运行。

## 生成安装包

安装 Inno Setup 后，打开：

```text
test_tool\mass_production_tool.iss
```

编译后会生成：

```text
dist\LifelikeCoreMassTool-Setup.exe
```

## 量产建议流程

1. 在 `LPK 合成` Tab 生成本次固件包
2. 切到 `下载` Tab，选择 `ADB` 或 `串口` 下发
3. 下载完成后切到 `外设状态` Tab，确认 IMU / NFC / 触摸 / 电池 / 声源定位是否正常
4. 切到 `ChipID` Tab 读取并自动归档本次设备 ID
# mtt1.1 外设量产检测补充

“外设状态”现在使用 `tools/v2_test_bench.py` 的双触摸完整测试台；原 `test_tool/v2_test_bench.py` 保留，不再作为 V2.1 默认运行入口。

- 选择 ADB 目标后启动摘要监控或网页工作台，会读取实际 ChipID。设备序列号可能相同，实际命令通过 transport_id 绑定。
- 专项入口：声源方向、双板 NFC 通用检测、四足运动工作台、样机互认/实卡测速、样机板端延迟；仅监听本机 127.0.0.1。切换会安全停止上一工作台，NFC Target 收尾可能需要约 35 秒。
- 通用双板 NFC 使用现场选择的两台设备，不要求产品 peer 白名单。样机互认/延迟仅允许固件指定的 Reader `6b3bc01b1642ccbd` 与 Target `6b3bc01b1442ccbd`。其他量产设备用通用双板或实卡扫描，不修改设备身份。
- 综合工作台的单舵机/扫动需要手动解锁、实时电池检查，并先确认 5 秒板端看门狗。扫动最多通电 5 秒；锁定、停止工作台时发送 all-off。持续编排请用运动工作台，其默认锁定及 1000 ms 租约/失联保护保留；不允许外部电源绕过。
- 配网页保留热点启动、关闭、状态查询。V2.1 不再显示无效的旧 BLE 启动按钮；手机连设备热点后在设备 IP 配网，密码不经 PC 工作台保存。
- 冒烟清单默认“未测”。芯片可读、命令 ACK、舵机脉宽不等于真实功能通过；请点触两路输入、刷实卡、左右发声、观察 RGB/舵机并听提示音后人工确认。切换 ChipID 自动清空结果；同一设备复测点“新一轮检测”。导出 JSON 带 ChipID/transport/时间，禁止覆盖已有记录，不含原始云端日志。
- 使用下载、灵芯配置或独立 ADB 工具前先停止外设工作台，避免同一设备的 shell 被并发占用。
- 如果能进入 `BOOT-*` recovery 但 ADB 下载立即失败，工具会先用 `/NULL/adb-sync-probe` 做无 Flash 写入的能力探测。提示旧 boot 时，先在串口模式添加 `res/arcs-mini/boot.bin`、地址填写 `0x000000`，只执行一次 boot 更新；之后 app/资源即可改用 ADB。

重新打包：`test_tool/build_mass_tool.ps1 -Python <python.exe>`。已有依赖时可加 `-SkipInstall`。脚本使用独立构建和暂存目录，先运行 EXE `--self-test <json路径>`（不访问设备），通过后才发布；旧目录改名为 `dist/LifelikeCoreMassTool.pre-mtt1.1-时间-标识`。原有 data 和外置 Excel 会保留，含授权信息的 Excel 不再嵌入 EXE。

本次固件升级请使用 `build-mtt1.1/mtt1.1-app-tone.lpk`（仅 app 和 tone，不含 boot/AP/KV）。仅升级现有 OTA 包不会更新 tone，可能导致新增开关机音缺失。完整迁移和验证记录见 `doc/merge.md`。
# 1.2.4 更新说明（2026-09-18）

- 首页简化为左侧生产操作、右侧状态及 KV 对照表；失败原因、读取和删除当前板子 KV 的按钮与参数同屏可见。
- 待写 Excel 与当前回读逐字段并排显示；批次设置和执行明细按需展开。
- EXE 文件属性、窗口标题、首页及安装包统一显示 1.2.4，默认构建直接更新 `dist/LifelikeCoreMassTool/LifelikeCoreMassTool.exe`。

# 1.2.3 更新说明（2026-09-18）

- 量产首页左侧新增“读取当前 KV”“删除当前 KV”，使用左侧所选正常 ADB，无需先选择授权 Excel。
- 当前设备 KV 与待写 Excel 授权分开显示，读取后自动滚动到当前值，可选择复制；部分字段缺失仍保留其它字段及逐项错误。
- KV 失败原因在顶部红色文本框完整展示并可复制，保留设备返回的详细错误。
- 删除前展示设备、ChipID、当前 SN；确认后再次校验身份及 KV 未变化。删除只清空设备灵芯配置，Excel/本机绑定保留，重试沿用原授权。
- 旧版正在使用时，可用 `build_mass_tool.ps1 -SkipInstall -StageOnly` 只生成并自检独立暂存目录，再向 ISCC 传入 `/DDistDir=<暂存目录>` 生成安装包；安装前关闭旧工具。

# 1.2.2 更新说明（2026-09-18）

- 首页和高级下载均可取消；取消后先等待设备释放，再重新完整下载，不能将中断的板当作已下载完成。
- 总进度按已校验 BIN 数量推进，当前分区另显示传输进度。串口 MD5 回读与 LPK 校验值匹配后即时计数。
- 下载结束突出提示：长按电源键开机 → 刷新并选择正常 ADB → 核对当前板 → 写 KV 并测试。
- 待写 SN、AppId、AppCode、Device Code、License 默认展开，可复制。失败原因直接展示并展开日志；已有不同 SN 仍禁止覆盖。
- 填写 `2.6.6` 可匹配 `2.6.6-<Git哈希>`；填写完整构建版本则要求完全一致。
- 安装包目标为 **Windows 10/11 x64**，内置 Python/Tk/ADB/cskburn，目标机不需安装 Python；不支持 Windows 10 32 位。
- 安装版生产数据位于 `%LOCALAPPDATA%\LifelikeCoreMassTool\data`。首次升级会复制旧 EXE 旁的 `data`，保留原文件；已有用户数据不覆盖。授权 Excel 保留在操作员所选位置。
- 安装包只包含程序与运行依赖，不分发本机授权表、生产数据库或日志。

构建目录版：`powershell -File test_tool/build_mass_tool.ps1 -SkipInstall`（Python 3.12 x64）。
构建安装包：使用 Inno Setup 6 的 `ISCC.exe test_tool/mass_production_tool.iss`。
