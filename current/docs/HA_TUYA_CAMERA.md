# 卧室涂鸦摄像机

HA 通过 Tuya 集成读取 `camera.ke_ting_zhi_neng_she_xiang_ji`。2026-12-08 用户将其位置指定为卧室；保留原实体 ID，同步更新 HA 房间、网关返回的位置与 IMPO 场景。个人网关从 0.2.1 开始支持涂鸦命令，同时支持小米云台的版本为 0.3.1。

| IMPO 调用 | 作用 |
| --- | --- |
| `camera.capture({"camera":"tuya"})` | 从 HA 摄像机请求一张 JPEG。返回源实体、收帧时间和图片。 |
| `tuya.move({"direction":"left"})` | 向 left、right、up、down 短步转动，由盒子随后发送停止指令。单独发送 stop 可以停止。 |
| `tuya.observations({})` | 读取识别状态、最后收帧时间和最近 12 条事件。 |

不指定摄像机的旧拍照调用继续使用小米。Tuya 的运动追踪、警笛和录像分别使用独立开关。HA 自定义集成提供 `impo_tuya.move` 服务，实体 `sensor.impo_tuya_observations` 显示识别状态。自动化可以监听 `impo_tuya_observation`，用事件字段 `kind` 选择类型。IMPO 个人聊天的自动转发开关独立于检测。

## 识别与运行

盒子通过涂鸦授权的视频源持续采样，每秒两帧、灰度 192×108。相邻帧中足够多区域改变会记录 `scene_change`。变化窗口内，Visual Wake Words 分类器检查画面和运动区域附近的裁剪图，连续两帧达到阈值会记录 `person_in_motion_scene`。该事件表示变化期间看到了人形，不能据此判断身份、轨迹或人数。遮挡、距离、快速经过、光照和镜头运动会影响结果。

每类事件的记录间隔至少 12 秒。近期事件及时间保存在 HA，分析帧只留在内存。隐私模式打开或不可用时暂停处理。断流后自动重连，检查传感器状态和最后收帧时间判断数据是否新鲜。HA Core 启动时加载识别组件，IMPO 网关遵循既有的应用启动设置。

## 模型来源

`person_weights.npz` 来自 TensorFlow Lite Micro 的 Visual Wake Words person_detect 模型，原模型 SHA-256 为 `808cfdfc0cf3a6fa6f6fa26bfa379ea97c16d5db7334637766e39c3408502e9d`。模型参数采用 NumPy 压缩格式，许可证位于组件目录的 MODEL_LICENSE。转换脚本放在 scripts/convert_tuya_person_model.py，使用 tflite 和 NumPy。HA 运行时使用 NumPy 和 Pillow。

[TensorFlow Lite Micro 模型与参考测试](https://github.com/tensorflow/tflite-micro/tree/main/tensorflow/lite/micro/examples/person_detection) · [涂鸦摄像机云台方向定义](https://developer.tuya.com/cn/docs/iot/f?id=K9gf47qbzhnj3)
