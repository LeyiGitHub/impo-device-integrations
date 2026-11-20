## 背景

用户反馈 `test_tool/v2_test_bench.py` 拉起的网页“跑不起来”，怀疑 IMU、NFC 等外设未工作。结合设备运行结果、`develop-board/source` 参考代码和 `D:\work\mhzw\项目\mtt1.1\SCH_ARCS_MINI_V2_1_2026-08-17.pdf` 电路图做了交叉排查。

## 运行时现象

设备实测命令：

```bash
adb shell "v2hw selftest; v2hw mpu; v2hw nfc info; v2hw touch; v2hw status; v2hw netcfg status"
```

关键结果：

- `touch: 0 (ok)`，触摸正常
- `pn532: 0 (ok)`，NFC 正常
- `netcfg ... available=yes started=yes connected=yes`，配网页面相关能力正常
- `mpu6050: -3 (I/O error), who=0x00`，只有 IMU 失败

结论：`v2_test_bench.py` 本地网页服务本身可以启动，页面“跑不起来”主要是因为它轮询的 IMU 诊断接口一直失败，导致页面 IMU 卡片持续报错，看起来像整页异常。

## 原因定位

当前仓库和 `develop-board/source` 都沿用了旧映射：

- MPU6050 挂在 `I2C1`
- MPU INT 在 `PA12`
- PN532 挂在 `I2C0`

但新版电路图 `SCH_ARCS_MINI_V2_1_2026-08-17.pdf` 对 MPU6050 的连线已变化：

- `MPU6050 SCL/SDA` 对应 `I2C0_SCL/I2C0_SDA`
- `MPU6050_INT` 标到 `A13`

这说明问题不是 NFC 没 work，也不是测试台页面逻辑坏了，而是 **IMU 的板级总线假设还停留在旧版原理图**。

## 本次修正

已修改：

- `apps/arcs-mini/services/service_v2_sensors.c`
  - `MPU6050_I2C_DEVICE` 从 `i2c1` 改为 `i2c0`
  - IMU ready log 改为 `i2c0 addr=0x68`
- `apps/arcs-mini/services/service_v2_sensors.h`
  - 更新硬件契约说明，记录新版原理图中 MPU6050 与 PN532 共用 `I2C0`
  - 说明当前驱动默认走轮询，不依赖 INT 中断
- `apps/arcs-mini/services/service_v2_shell.c`
  - `v2hw mpu` 输出改为 `mpu6050 i2c0/0x68`
  - `v2hw status` 输出改为 `mpu=i2c0/0x68 pn532=i2c0/0x24`
- `test_tool/v2_test_bench.py`
  - 页面标题改为 `IMU（MPU6050 / I2C0 0x68）`
- `test_tool/test_v2_test_bench.py`
  - 单测样例同步改为 `i2c0/0x68`

## 当前判断

1. `v2_test_bench.py` 脚本本身没有坏，Python 单测和语法检查都通过。
2. NFC、触摸、配网从设备运行结果看是正常的。
3. 目前最像根因的是 IMU 仍按旧板总线初始化，导致读 `WHO_AM_I` 失败。
4. `A13` 中断脚当前未继续切换，因为现有业务路径默认 `service_v2_mpu6050_init(false)`，先把 I2C 总线修正通常就足以恢复 `v2hw mpu` 和测试台展示。

## 后续上板验证

还需要重新编译并烧录后执行：

```bash
adb shell "v2hw selftest; v2hw mpu; v2hw status"
```

目标结果：

- `mpu6050 i2c0/0x68: status=0 (ok) who=0x68`
- `v2hw status` 显示 `mpu=i2c0/0x68 pn532=i2c0/0x24`

如果改完总线后 IMU 仍失败，再继续核对两项：

1. `boards/arcs_mini_v2_1/*` 中 `I2C0/INT(A13)` 的 pinmux/README/项目数据是否需要同步修订
2. 是否需要把 `MPU6050_INT_GPIO_PIN` 从 `PA12` 调整到 `PA13`
