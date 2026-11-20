# LeRobot 使用说明

## 1. 现在 LeRobot 在这个项目里的作用

当前仓库里的 `tools/lerobot_motutu/` 不是把 LeRobot 直接塞进固件里，而是在 **PC 侧** 做了一层桥接。

它现在的作用是：

1. 把设备网页 API 封装成一个可被 LeRobot 理解的 `Robot`
2. 定义这只 4 舵机机器狗的动作空间和观测空间
3. 通过脚本从设备读取当前状态
4. 把单帧动作或整段动作序列发给设备执行
5. 把执行过程录成 `JSONL episode`
6. 把录下来的 episode 再回放到设备上
7. 用高层模板或文本 prompt 生成动作序列 JSON

一句话理解：

**网页提示词生成** 更偏向“现场调动作、快速编排”；  
**LeRobot 桥接层** 更偏向“把设备动作变成结构化数据，方便后续录制、回放、训练和自动化处理”。

## 2. LeRobot 和网页提示词生成的区别

### 网页提示词生成

网页控制页主要解决的是：

1. 在浏览器里直接调 4 个舵机
2. 直接看关键帧列表和模型预览
3. 用文本快速生成一段动作草稿
4. 手工微调后立即发送到设备执行

优点：

1. 上手快
2. 可视化强
3. 适合边看实物边调动作

局限：

1. 主要是人工编排
2. 不适合做批量数据采集
3. 不直接形成训练数据集

### LeRobot

LeRobot 这层主要解决的是：

1. 用统一的 `Robot` 接口访问设备
2. 读取状态并发送标准化动作
3. 把动作执行过程保存成结构化数据
4. 把已有 episode 或 sequence 文件重新回放
5. 为后续 imitation learning / policy training 做准备

优点：

1. 更适合自动化脚本
2. 能把动作和状态沉淀成数据
3. 后续更容易接训练流程

局限：

1. 当前还是最小桥接层，不是完整上游 LeRobot 集成
2. 目前没有“拍一个视频直接自动生成动作”的完整链路
3. 当前观测来自设备网页状态，不是舵机编码器闭环反馈

## 3. 当前已实现的 LeRobot 能力

当前目录：`tools/lerobot_motutu/`

关键文件：

1. `motutu_web_robot.py`
   - 定义 `MotutuWebRobotConfig`
   - 定义 `MotutuWebRobot`
   - 封装 `GET /api/dog/meta`
   - 封装 `GET /api/dog/status`
   - 封装 `POST /api/dog/sequence`

2. `demo_motutu_lerobot.py`
   - 最小联通测试
   - 打印 schema
   - 下发单帧动作

3. `generate_motutu_sequence.py`
   - 用模板生成动作序列
   - 用自然语言 prompt 生成动作序列
   - 支持直接执行

4. `record_motutu_episode.py`
   - 把执行过程保存为 `JSONL`
   - 也可以直接落成官方 LeRobot dataset

5. `replay_motutu_episode.py`
   - 回放 `JSONL` episode 或 sequence JSON

6. `sequence_planner.py`
   - 把高层动作意图展开为关键帧

7. `run_motutu_policy.py`
   - 加载训练好的 policy 并直接在设备上推理执行

8. `train_motutu_policy.py`
   - 生成或启动官方 `lerobot_train.py` 训练命令

## 4. 当前不是它做的事情

目前这套 LeRobot 代码 **还不能直接做到**：

1. 拍一个视频，自动识别成 4 路舵机动作
2. 不做数据标注就直接学会新动作
3. 只凭单段普通视频就自动输出稳定步态

如果后面要做“视频生成动作”，中间还要补至少一层：

1. 视频姿态/关键点提取
2. 姿态到 4 舵机机器狗的动作重定向
3. 生成可执行的动作数据集
4. 再进入 LeRobot 训练或回放链路

所以当前 LeRobot 更准确的定位是：

**数据桥接层 + 录制回放层 + 高层动作生成入口**  
而不是“现成的视频到动作大模型”。

## 5. 使用前准备

### 5.1 先确认设备网页能访问

优先直接使用设备局域网地址，例如：

```powershell
http://192.168.31.140:8080
```

更稳的方式是直接走局域网，不建议依赖 `adb forward`。

### 5.2 使用仓库里的 LeRobot Python 环境

在仓库根目录执行：

```powershell
.\tmp\lerobot-env-py313\Scripts\python --version
```

如果你当前不在仓库根目录，命令里的相对路径会失效，需要先切到仓库目录再执行。

### 5.3 当前环境依赖状态

这套仓库自带的 `tmp/lerobot-env-py313` 里，当前已经能用的是：

1. `lerobot 0.6.0`
2. `cv2`

当前还**不一定已经装好**的是：

1. `datasets`
2. `accelerate`

所以：

1. 机器人桥接、JSONL 录制、OpenCV 相机观测、policy 推理脚手架可以先落代码
2. 真正跑官方 dataset 写入和训练前，最好先补 `lerobot[dataset]` 或 `lerobot[training]`

## 6. 最常用命令

### 6.1 最小联通测试

```powershell
.\tmp\lerobot-env-py313\Scripts\python .\tools\lerobot_motutu\demo_motutu_lerobot.py --base-url http://192.168.31.140:8080 --pose 90,90,90,90
```

作用：

1. 连接设备
2. 读取 meta
3. 把四个舵机打到指定角度

### 6.2 让设备屏幕显示控制页

```powershell
.\tmp\lerobot-env-py313\Scripts\python .\tools\lerobot_motutu\demo_motutu_lerobot.py --base-url http://192.168.31.140:8080 --show-page
```

### 6.3 查看机器人 schema

```powershell
.\tmp\lerobot-env-py313\Scripts\python .\tools\lerobot_motutu\demo_motutu_lerobot.py --base-url http://192.168.31.140:8080 --schema
```

这条命令会输出：

1. observation features
2. action features
3. joint meta

## 7. 通过 LeRobot 生成动作

这里先区分三个概念：

1. **prompt 生成**
   - 输入一段高层描述
   - 输出一份 sequence JSON
   - 本质是“规划/生成”

2. **录制 record**
   - 输入一段你准备执行的动作
   - 真的把动作发到设备执行
   - 同时把每一步 action、执行前状态、执行后状态记成 `JSONL episode`
   - 本质是“执行并采样”

3. **回放 replay**
   - 读取之前录好的 `JSONL episode` 或现成的 sequence JSON
   - 再发给设备跑一遍
   - 本质是“重放已有动作”

所以：

**录制不是按 prompt 生成 JSON 文件。**

更准确地说：

- `generate_motutu_sequence.py` 负责“生成 sequence JSON”
- `record_motutu_episode.py` 负责“执行动作并记录过程”
- `replay_motutu_episode.py` 负责“把已有动作再跑一遍”

### 7.1 按模板生成 sequence JSON

```powershell
.\tmp\lerobot-env-py313\Scripts\python .\tools\lerobot_motutu\generate_motutu_sequence.py --base-url http://192.168.31.140:8080 --kind walk --speed slow --steps 3 --amplitude 8 --append-home --out .\tmp\motutu-seq\walk-slow.json
```

适合：

1. 已知要前进/后退/转向
2. 只想快速得到一段规范的序列 JSON

### 7.2 按文本 prompt 生成 sequence JSON

```powershell
.\tmp\lerobot-env-py313\Scripts\python .\tools\lerobot_motutu\generate_motutu_sequence.py --base-url http://192.168.31.140:8080 --prompt "前进3步 慢速 小摆幅 后回正" --out .\tmp\motutu-seq\walk-prompt.json
```

现在支持的高层语义包括：

1. `前进`
2. `后退`
3. `左转`
4. `右转`
5. `点头`
6. `摆动`
7. `回正 / 回中 / 归位`
8. `几步`
9. `几秒`
10. `慢速 / 快速`
11. `小摆幅 / 大摆幅`

关于左转/右转，当前网页、固件和 LeRobot 现在统一为同一套思路：

1. 不是四条腿大幅对拉
2. 而是“主驱动侧大动作，另一侧轻微辅助”的偏置 pivot
3. 左转时以右侧主驱动为主，左前轻微辅助、左后弱跟随
4. 右转时做镜像处理
5. 左右转单帧节拍比前进/后退慢，避免看起来像“起跳”

### 7.3 生成后直接在设备上执行

```powershell
.\tmp\lerobot-env-py313\Scripts\python .\tools\lerobot_motutu\generate_motutu_sequence.py --base-url http://192.168.31.140:8080 --prompt "左转2步 慢速 后回正" --run
```

## 8. 录制和回放

### 8.1 录一个 episode

```powershell
.\tmp\lerobot-env-py313\Scripts\python .\tools\lerobot_motutu\record_motutu_episode.py --base-url http://192.168.31.140:8080 --out .\tmp\motutu-episodes\episode-001.jsonl --pose 90,90,90,90 --pose 100,80,95,85 --pose 90,90,90,90 --move-ms 180 --pause-ms 40 --home-at-end
```

生成结果是一个 `JSONL` 文件，里面会保存：

1. 每一步 action
2. 执行前 observation
3. 执行后 observation
4. 时间戳

这个 `JSONL` 不是“生成动作草稿”，而是“把你刚刚真的执行过的动作过程记下来”。

也就是说，record 的输入可以来自两种方式：

1. 你手写/已有的一份 sequence JSON
2. 你直接给几组 `--pose`

但不管哪种方式，`record` 都会真正控制设备执行一次，然后把执行过程保存成 episode。

### 8.2 回放刚才录下来的 episode

```powershell
.\tmp\lerobot-env-py313\Scripts\python .\tools\lerobot_motutu\replay_motutu_episode.py --base-url http://192.168.31.140:8080 --episode .\tmp\motutu-episodes\episode-001.jsonl --home-at-end
```

### 8.3 从 sequence JSON 录制 episode

```powershell
.\tmp\lerobot-env-py313\Scripts\python .\tools\lerobot_motutu\record_motutu_episode.py --base-url http://192.168.31.140:8080 --sequence-file .\tmp\motutu_walk.json --out .\tmp\motutu-episodes\episode-walk.jsonl
```

### 8.4 直接录成官方 LeRobot dataset

```powershell
.\tmp\lerobot-env-py313\Scripts\python .\tools\lerobot_motutu\record_motutu_episode.py --base-url http://192.168.31.140:8080 --sequence-file .\tmp\motutu_walk.json --dataset-repo-id yourname/motutu-demo --dataset-root .\tmp\motutu-dataset --dataset-task "walk demo"
```

如果还想把相机图像一起写进 observation，可以加：

```powershell
--camera front=0,640,480,30
```

格式说明：

1. `front` 是相机名字，会变成 observation 里的 `front`
2. `0` 是 OpenCV 相机索引，也可以换成视频文件路径
3. `640,480,30` 分别是宽、高、FPS

如果你想走“prompt -> 执行 -> 再录成 episode”的链路，正确顺序是：

1. 先用 `generate_motutu_sequence.py --prompt ... --out xxx.json` 生成 sequence JSON
2. 再用 `record_motutu_episode.py --sequence-file xxx.json --out episode.jsonl` 执行并录制

不是一步完成的。

## 9. 推荐使用方式

当前最推荐的工作流是：

1. 先在网页端调动作和看模型预览
2. 用网页提示词快速生成一个草稿
3. 动作方向和节奏对了以后，再用 LeRobot 命令行生成同类 sequence
4. 用 `record_motutu_episode.py` 把有效动作录成 `JSONL`
5. 后面再基于这些数据做回放、分析或训练

如果你现在要开始真正把 LeRobot 用起来，建议新工作流改成：

1. 先在网页端把动作调顺
2. 用 `record_motutu_episode.py --dataset-repo-id ... --dataset-root ...` 录成官方 dataset
3. 用 `train_motutu_policy.py --print-only` 先生成训练命令
4. 环境依赖补齐后，再 `--run` 启动官方训练
5. 最后用 `run_motutu_policy.py` 把训练好的 policy 挂回真机

也就是说：

**网页适合“人工调动作”**  
**LeRobot 适合“把动作变成可复用的数据和脚本流程”**

## 10. 如果想走到“拍视频生成动作”

当前仓库还差一层“视频到动作”的数据管线。建议的后续方向是：

1. 录制演示视频
2. 从视频提取目标姿态或关键点
3. 把目标姿态映射到 4 舵机动作空间
4. 生成 sequence JSON 或 JSONL episode
5. 再接入 LeRobot 训练/回放流程

现阶段更现实的做法，不是直接“拍视频自动出动作”，而是：

1. 先用网页或 prompt 生成一个近似动作
2. 录成 episode
3. 逐步积累数据集

## 11. 结论

当前 LeRobot 在本项目里的定位，不是替代网页，而是补网页没有的数据能力。

你可以这样理解：

1. 网页负责“看得见、改得快、现场调”
2. LeRobot 负责“结构化、可录制、可回放、可训练扩展”

两者现在是互补关系，不是二选一。
