# main.py - K230 人脸识别 + 舵机追踪 + UART 通信
# 基于 Yahboom CanMV 例程 06.2_face_recognition.py 扩展
# 对接 ESP32 小智语音助手 (xiaozhi-esp32)
#
# 上传到 K230:
#   CanMV IDE 菜单 -> 工具 -> Save open script to CanMV board (as main.py)
# 重启 K230 后自动运行

from libs.PipeLine import PipeLine, ScopedTiming
from libs.AIBase import AIBase
from libs.AI2D import Ai2d
from libs.YbProtocol import YbProtocol
from ybUtils.YbUart import YbUart
from media.media import *
from machine import PWM
import os, time, math, gc
import nncase_runtime as nn
import ulab.numpy as np
import image
import aidemo

# ============================================================
# 配置
# ============================================================
FACE_DET_KMODEL = "/sdcard/kmodel/face_detection_320.kmodel"
FACE_REG_KMODEL = "/sdcard/kmodel/face_recognition.kmodel"
ANCHORS_PATH    = "/sdcard/utils/prior_data_320.bin"
# 候选库路径; 实际选哪个由 pick_db_dir() 在启动时决定
DATABASE_DIR_CANDIDATES = (
    "/data/face_database/default/",
    "/sdcard/face_database/default/",
)
DATABASE_DIR    = ""   # 会在 main() 里设置
RGB888P_SIZE    = [640, 480]
DISPLAY_SIZE    = [640, 480]
CAMERA_HMIRROR  = True    # 左右镜像; 如果画面左右反了就改这里
CAMERA_VFLIP    = True    # 上下翻转; 摄像头倒装一般 hmirror/vflip 都设 True
CONFIDENCE_TH   = 0.5
NMS_TH          = 0.2
RECG_TH         = 0.65   # 识别相似度阈值 (0~1)

# ============================================================
# UART (IO9 TXD / IO10 RXD, 115200, 8N1)
# ============================================================
uart = YbUart(baudrate=115200)
pto  = YbProtocol()

# ============================================================
# 文件系统诊断 (一次性, 开机打印, 查清哪些路径可写)
# ============================================================
def fs_diag():
    print("[FS] / ->", end=' ')
    try: print(os.listdir('/'))
    except Exception as e: print("ERR", e)
    for p in ('/sdcard', '/data', '/flash'):
        print("[FS] {} -> ".format(p), end='')
        try: print(os.listdir(p))
        except Exception as e: print("ERR", e)

fs_diag()

def pick_db_dir():
    """逐个尝试候选目录, 谁能写入就用谁."""
    global DATABASE_DIR
    for path in DATABASE_DIR_CANDIDATES:
        if not ensure_dir(path):
            continue
        # 实测能否写入
        test = path + ".__write_test"
        try:
            with open(test, "wb") as f:
                f.write(b"x")
            os.remove(test)
            DATABASE_DIR = path
            print("[FS] DATABASE_DIR =", DATABASE_DIR)
            return
        except OSError as e:
            print("[FS] write test fail on", path, ":", e)
    DATABASE_DIR = DATABASE_DIR_CANDIDATES[-1]
    print("[FS] WARN no writable db path, fallback to", DATABASE_DIR)

# ============================================================
# 舵机 (IO43 / PWM1, 50Hz)
# 50Hz 周期 20ms; 0.5/1.5/2.5ms 脉宽对应 0/90/180 度
# 整数 duty 百分比分辨率太差 (1% ≈ 18°), 优先用 duty_u16 / duty_ns
# ============================================================
class Servo:
    def __init__(self, pin=43, freq=50):
        self.pwm = PWM(pin, freq=freq, duty=8)  # 启动到中位
        # 探测高精度 API: duty_u16 / duty_ns (按 MicroPython 标准)
        self._mode = "duty"   # 兜底: 整数 duty 百分比
        if hasattr(self.pwm, "duty_u16"):
            self._mode = "u16"
            print("[Servo] using duty_u16 (high resolution)")
        elif hasattr(self.pwm, "duty_ns"):
            self._mode = "ns"
            print("[Servo] using duty_ns (high resolution)")
        else:
            print("[Servo] WARN only integer duty% available, low resolution")

        self.cur_deg        = 90.0
        self.last_update_ms = time.ticks_ms()
        self.last_seen_ms   = time.ticks_ms()
        self.servo_moved_ms = 0
        self.fase_lost=False
        # 调激进, 优先响应速度
        self.START_DZ  = 0.2   # 偏离 15% 就启动 (原 20%)
        self.STOP_DZ   = 0.10   # 进入 10% 才停 (原 14%)
        self.STEP_MAX  = 8.0   # 单步最大 15 度 (原 8)
        self.UPDATE_MS = 50     # 控制周期 50ms (原 80)
        self.SETTLE_MS = 40     # 动完只等 40ms (原 90)
        self.SIGN      = -1
        # 初始化到 90 度中位
        self._write(90.0)

    def _write(self, deg):
        deg = max(0.0, min(180.0, deg))
        # 脉宽 0.5 ms ~ 2.5 ms 线性映射
        pulse_us = 500 + int((deg / 180.0) * 2000)   # 500..2500 us
        period_us = 20000  # 50Hz 周期
        if self._mode == "u16":
            # duty_u16: 0..65535 表示 0%..100%
            u16 = int(pulse_us * 65535 / period_us)
            try:
                self.pwm.duty_u16(u16)
            except Exception as e:
                print("[Servo] duty_u16 err:", e); self._mode = "duty"
        elif self._mode == "ns":
            try:
                self.pwm.duty_ns(pulse_us * 1000)
            except Exception as e:
                print("[Servo] duty_ns err:", e); self._mode = "duty"
        if self._mode == "duty":
            # 整数百分比兜底
            pct = max(3, min(12, int(round(pulse_us / period_us * 100))))
            try:
                self.pwm.duty(pct)
            except Exception as e:
                print("[Servo] duty err:", e)
        self.cur_deg = deg

    def sweep_test(self):
        """开机扫描测试: 90 -> 0 -> 180 -> 90, 2 秒一档, 让用户能看到动作"""
        print("[Servo] sweep test start")
        for tgt in (90, 0, 180, 90):
            print("[Servo] -> {} deg".format(tgt))
            self._write(float(tgt))
            time.sleep_ms(1500)
        print("[Servo] sweep test done, back to 90")

    def update(self, face_visible, face_cx_px, frame_w_px):
        now = time.ticks_ms()
        # 刚动完, 画面没稳, 跳过本帧
        if time.ticks_diff(now, self.servo_moved_ms) < self.SETTLE_MS:
            return

        if not face_visible:
            # 2 秒无人脸, 缓慢回中
            if time.ticks_diff(now, self.last_seen_ms) > 2000:
                if abs(self.cur_deg - 90.0) > 1.0:
                    new_d = self.cur_deg + (1.0 if self.cur_deg < 90 else -1.0)
                    self._write(new_d)
                    self.servo_moved_ms = now
                    if   self.face_lost:
                        send_frame("95")
                    self.face_lost=False
            return
        else :
            self.face_lost=True
        self.last_seen_ms = now
        half = frame_w_px * 0.5
        err  = (face_cx_px - half) / half   # -1..+1

        if abs(err) < self.STOP_DZ:
            return
        if time.ticks_diff(now, self.last_update_ms) < self.UPDATE_MS:
            return

        step = self.SIGN * err * self.STEP_MAX
        if step >  self.STEP_MAX: step =  self.STEP_MAX
        if step < -self.STEP_MAX: step = -self.STEP_MAX
        new_d = max(0.0, min(180.0, self.cur_deg + step))
        if abs(new_d - self.cur_deg) < 0.3:
            return

        self._write(new_d)
        self.last_update_ms = now
        self.servo_moved_ms = now

servo = Servo()

# ============================================================
# 文件系统辅助 (loud errors, easier to debug)
# ============================================================
def ensure_dir(d):
    if not d or d == '/':
        return True
    d = d.rstrip('/')
    try:
        os.stat(d)
        return True
    except OSError:
        pass
    # 递归建父
    if '/' in d:
        parent = d[:d.rindex('/')]
        if parent and parent != d:
            if not ensure_dir(parent):
                return False
    # 建自己
    try:
        os.mkdir(d)
        print("[FS] mkdir", d, "OK")
        return True
    except OSError as e:
        print("[FS] mkdir", d, "FAIL:", e)
        return False

# ============================================================
# 协议帧发送
# ============================================================
def send_frame(id_, *fields):
    """
    构造并发送 Yahboom 标准帧: $<len>,<id>,<f1>,<f2>,...,#\n
    $ 后直接跟长度数字, 没有逗号
    长度 = 整帧字节数 (含 $ 和 #, 不含 \n)
    含中文按 UTF-8 字节数算
    """
    parts = [str(id_)]
    for f in fields:
        parts.append(str(f))
    body = ",".join(parts)
    body_len = len(body.encode('utf-8'))
    # 帧总字节 = 1('$') + len(len_str) + 1(',') + body_len + 1('#')
    # len_str 自身位数 N 满足 N == len(str(2 + N + body_len))
    for n_digits in (1, 2, 3):
        L = 2 + n_digits + 1 + body_len
        if len(str(L)) == n_digits:
            uart.send("${},{},#\n".format(L, body))
            return
    # 兜底
    L = 2 + 3 + 1 + body_len
    uart.send("${},{},#\n".format(L, body))

# ============================================================
# 命令解析 (按 \n 断帧, 缓冲 UART 字节)
# ============================================================
class CmdParser:
    def __init__(self):
        self.buf = ""

    def feed(self, data):
        if not data:
            return []
        try:
            if isinstance(data, bytes):
                self.buf += data.decode('utf-8')
            else:
                self.buf += data
        except Exception:
            self.buf = ""
            return []
        lines = []
        while '\n' in self.buf:
            line, self.buf = self.buf.split('\n', 1)
            line = line.strip('\r\n ')
            if line:
                lines.append(line)
        if len(self.buf) > 256:
            self.buf = ""
        return lines

# ============================================================
# 人脸检测类 (复制自 06.2 例程)
# ============================================================
class FaceDetApp(AIBase):
    def __init__(self, kmodel_path, model_input_size, anchors, confidence_threshold=0.25,
                 nms_threshold=0.3, rgb888p_size=[640,480], display_size=[640,480], debug_mode=0):
        super().__init__(kmodel_path, model_input_size, rgb888p_size, debug_mode)
        self.kmodel_path = kmodel_path
        self.model_input_size = model_input_size
        self.confidence_threshold = confidence_threshold
        self.nms_threshold = nms_threshold
        self.anchors = anchors
        self.rgb888p_size = [ALIGN_UP(rgb888p_size[0], 16), rgb888p_size[1]]
        self.display_size = [ALIGN_UP(display_size[0], 16), display_size[1]]
        self.debug_mode = debug_mode
        self.ai2d = Ai2d(debug_mode)
        self.ai2d.set_ai2d_dtype(nn.ai2d_format.NCHW_FMT, nn.ai2d_format.NCHW_FMT,
                                 np.uint8, np.uint8)

    def config_preprocess(self, input_image_size=None):
        with ScopedTiming("set preprocess config", self.debug_mode > 0):
            ai2d_input_size = input_image_size if input_image_size else self.rgb888p_size
            self.ai2d.pad(self.get_pad_param(), 0, [104, 117, 123])
            self.ai2d.resize(nn.interp_method.tf_bilinear, nn.interp_mode.half_pixel)
            self.ai2d.build([1, 3, ai2d_input_size[1], ai2d_input_size[0]],
                            [1, 3, self.model_input_size[1], self.model_input_size[0]])

    def postprocess(self, results):
        with ScopedTiming("postprocess", self.debug_mode > 0):
            res = aidemo.face_det_post_process(self.confidence_threshold,
                                               self.nms_threshold,
                                               self.model_input_size[0],
                                               self.anchors,
                                               self.rgb888p_size,
                                               results)
            if len(res) == 0:
                return res, res
            else:
                return res[0], res[1]

    def get_pad_param(self):
        dst_w = self.model_input_size[0]
        dst_h = self.model_input_size[1]
        ratio_w = dst_w / self.rgb888p_size[0]
        ratio_h = dst_h / self.rgb888p_size[1]
        ratio = min(ratio_w, ratio_h)
        new_w = int(ratio * self.rgb888p_size[0])
        new_h = int(ratio * self.rgb888p_size[1])
        dw = (dst_w - new_w) / 2
        dh = (dst_h - new_h) / 2
        top    = int(round(0))
        bottom = int(round(dh * 2 + 0.1))
        left   = int(round(0))
        right  = int(round(dw * 2 - 0.1))
        return [0, 0, 0, 0, top, bottom, left, right]

# ============================================================
# 人脸特征提取类 (复制自 06.2 例程)
# ============================================================
class FaceRegistrationApp(AIBase):
    def __init__(self, kmodel_path, model_input_size, rgb888p_size=[640,360],
                 display_size=[640,360], debug_mode=0):
        super().__init__(kmodel_path, model_input_size, rgb888p_size, debug_mode)
        self.kmodel_path = kmodel_path
        self.model_input_size = model_input_size
        self.rgb888p_size = [ALIGN_UP(rgb888p_size[0], 16), rgb888p_size[1]]
        self.display_size = [ALIGN_UP(display_size[0], 16), display_size[1]]
        self.debug_mode = debug_mode
        self.umeyama_args_112 = [
            38.2946, 51.6963,
            73.5318, 51.5014,
            56.0252, 71.7366,
            41.5493, 92.3655,
            70.7299, 92.2041
        ]
        self.ai2d = Ai2d(debug_mode)
        self.ai2d.set_ai2d_dtype(nn.ai2d_format.NCHW_FMT, nn.ai2d_format.NCHW_FMT,
                                 np.uint8, np.uint8)

    def config_preprocess(self, landm, input_image_size=None):
        with ScopedTiming("set preprocess config", self.debug_mode > 0):
            ai2d_input_size = input_image_size if input_image_size else self.rgb888p_size
            affine_matrix = self.get_affine_matrix(landm)
            self.ai2d.affine(nn.interp_method.cv2_bilinear, 0, 0, 127, 1, affine_matrix)
            self.ai2d.build([1, 3, ai2d_input_size[1], ai2d_input_size[0]],
                            [1, 3, self.model_input_size[1], self.model_input_size[0]])

    def postprocess(self, results):
        with ScopedTiming("postprocess", self.debug_mode > 0):
            return results[0][0]

    def svd22(self, a):
        s = [0.0, 0.0]
        u = [0.0, 0.0, 0.0, 0.0]
        v = [0.0, 0.0, 0.0, 0.0]
        s[0] = (math.sqrt((a[0]-a[3])**2 + (a[1]+a[2])**2) +
                math.sqrt((a[0]+a[3])**2 + (a[1]-a[2])**2)) / 2
        s[1] = abs(s[0] - math.sqrt((a[0]-a[3])**2 + (a[1]+a[2])**2))
        v[2] = (math.sin((math.atan2(2 * (a[0]*a[1] + a[2]*a[3]),
                a[0]**2 - a[1]**2 + a[2]**2 - a[3]**2)) / 2)
                if s[0] > s[1] else 0)
        v[0] = math.sqrt(1 - v[2]**2)
        v[1] = -v[2]
        v[3] = v[0]
        u[0] = -(a[0]*v[0] + a[1]*v[2]) / s[0] if s[0] != 0 else 1
        u[2] = -(a[2]*v[0] + a[3]*v[2]) / s[0] if s[0] != 0 else 0
        u[1] = (a[0]*v[1] + a[1]*v[3]) / s[1] if s[1] != 0 else -u[2]
        u[3] = (a[2]*v[1] + a[3]*v[3]) / s[1] if s[1] != 0 else u[0]
        v[0] = -v[0]
        v[2] = -v[2]
        return u, s, v

    def image_umeyama_112(self, src):
        SRC_NUM = 5
        SRC_DIM = 2
        src_mean = [0.0, 0.0]
        dst_mean = [0.0, 0.0]
        for i in range(0, SRC_NUM * 2, 2):
            src_mean[0] += src[i]
            src_mean[1] += src[i + 1]
            dst_mean[0] += self.umeyama_args_112[i]
            dst_mean[1] += self.umeyama_args_112[i + 1]
        src_mean[0] /= SRC_NUM; src_mean[1] /= SRC_NUM
        dst_mean[0] /= SRC_NUM; dst_mean[1] /= SRC_NUM

        src_demean = [[0.0, 0.0] for _ in range(SRC_NUM)]
        dst_demean = [[0.0, 0.0] for _ in range(SRC_NUM)]
        for i in range(SRC_NUM):
            src_demean[i][0] = src[2*i]   - src_mean[0]
            src_demean[i][1] = src[2*i+1] - src_mean[1]
            dst_demean[i][0] = self.umeyama_args_112[2*i]   - dst_mean[0]
            dst_demean[i][1] = self.umeyama_args_112[2*i+1] - dst_mean[1]

        A = [[0.0, 0.0], [0.0, 0.0]]
        for i in range(SRC_DIM):
            for k in range(SRC_DIM):
                for j in range(SRC_NUM):
                    A[i][k] += dst_demean[j][i] * src_demean[j][k]
                A[i][k] /= SRC_NUM

        T = [[1, 0, 0], [0, 1, 0], [0, 0, 1]]
        U, S, V = self.svd22([A[0][0], A[0][1], A[1][0], A[1][1]])
        T[0][0] = U[0]*V[0] + U[1]*V[2]
        T[0][1] = U[0]*V[1] + U[1]*V[3]
        T[1][0] = U[2]*V[0] + U[3]*V[2]
        T[1][1] = U[2]*V[1] + U[3]*V[3]

        scale = 1.0
        src_demean_mean = [0.0, 0.0]
        src_demean_var  = [0.0, 0.0]
        for i in range(SRC_NUM):
            src_demean_mean[0] += src_demean[i][0]
            src_demean_mean[1] += src_demean[i][1]
        src_demean_mean[0] /= SRC_NUM
        src_demean_mean[1] /= SRC_NUM
        for i in range(SRC_NUM):
            src_demean_var[0] += (src_demean_mean[0] - src_demean[i][0])**2
            src_demean_var[1] += (src_demean_mean[1] - src_demean[i][1])**2
        src_demean_var[0] /= SRC_NUM
        src_demean_var[1] /= SRC_NUM
        scale = 1.0 / (src_demean_var[0] + src_demean_var[1]) * (S[0] + S[1])

        T[0][2] = dst_mean[0] - scale * (T[0][0]*src_mean[0] + T[0][1]*src_mean[1])
        T[1][2] = dst_mean[1] - scale * (T[1][0]*src_mean[0] + T[1][1]*src_mean[1])
        T[0][0] *= scale; T[0][1] *= scale
        T[1][0] *= scale; T[1][1] *= scale
        return T

    def get_affine_matrix(self, sparse_points):
        with ScopedTiming("get_affine_matrix", self.debug_mode > 1):
            matrix_dst = self.image_umeyama_112(sparse_points)
            matrix_dst = [matrix_dst[0][0], matrix_dst[0][1], matrix_dst[0][2],
                          matrix_dst[1][0], matrix_dst[1][1], matrix_dst[1][2]]
            return matrix_dst

# ============================================================
# 人脸识别系统 (扩展版: 加注册/删除/上报)
# ============================================================
class FaceSystem:
    def __init__(self, pl):
        self.pl = pl
        self.display_size = pl.display_size
        self.rgb888p_size = pl.rgb888p_size

        anchors = np.fromfile(ANCHORS_PATH, dtype=np.float).reshape((4200, 4))
        self.face_det = FaceDetApp(FACE_DET_KMODEL,
                                   model_input_size=[320, 320],
                                   anchors=anchors,
                                   confidence_threshold=CONFIDENCE_TH,
                                   nms_threshold=NMS_TH,
                                   rgb888p_size=self.rgb888p_size,
                                   display_size=self.display_size)
        self.face_reg = FaceRegistrationApp(FACE_REG_KMODEL,
                                            model_input_size=[112, 112],
                                            rgb888p_size=self.rgb888p_size,
                                            display_size=self.display_size)
        self.face_det.config_preprocess()

        ensure_dir(DATABASE_DIR)
        self.db_name = []
        self.db_data = []
        self._load_db()

        # 主动 HELLO: "消失够久再回来" 才打招呼
        # 每个人独立计时: last_present_time[name] = 最后一次被识别到的 ms 戳
        # 触发条件: 当前帧识别到 name AND (从未见过 OR 距上次见过 >= ABSENCE_MS)
        # 这样: 一直在画面里 -> 不重复 HELLO; 走开 10s 再回来 -> 触发 HELLO
        self.last_present_time = {}
        # 消失 5 秒就算"重新回来", K230 端保持敏感.
        # 真正避免打断对话的逻辑放在 ESP32 端: 看 device_state 是否 idle, 不是就丢.
        self.ABSENCE_MS = 5000

    def _load_db(self):
        self.db_name = []
        self.db_data = []
        # 先确保目录存在 (FaceSystem.__init__ 里已 ensure 过, 这里双保险)
        ensure_dir(DATABASE_DIR)
        try:
            files = os.listdir(DATABASE_DIR)
        except OSError as e:
            print("[DB] listdir fail:", DATABASE_DIR, e, "-> empty db, will create on register")
            return
        for f in files:
            if not f.endswith('.bin'):
                continue
            try:
                with open(DATABASE_DIR + f, 'rb') as fp:
                    data = fp.read()
                self.db_data.append(np.frombuffer(data, dtype=np.float))
                self.db_name.append(f[:-4])
            except Exception as e:
                print("[DB] skip", f, "err:", e)
        print("[DB] loaded", len(self.db_name), "faces")

    def register(self, name, input_np):
        """注册当前帧人脸. 要求画面中只有 1 张脸."""
        dets, landms = self.face_det.run(input_np)
        n_faces = len(dets) if dets else 0
        if n_faces == 0:
            return False, "NOFACE"
        if n_faces > 1:
            return False, "MULTI"
        self.face_reg.config_preprocess(landms[0])
        feat = self.face_reg.run(input_np)
        # 写文件前确保目录在 (首次注册时可能还没建)
        if not ensure_dir(DATABASE_DIR):
            return False, "DIRFAIL"
        try:
            with open(DATABASE_DIR + name + ".bin", "wb") as f:
                f.write(feat.tobytes())
        except OSError as e:
            print("[REG] write fail:", e)
            return False, "WRITEFAIL"
        self.db_name.append(name)
        self.db_data.append(feat)
        # 关键: 注册成功的瞬间把 last_present_time 设为现在.
        # 否则下一帧识别到这个新注册的人, 由于 dict 里 last_t=0, 会立即触发 HELLO,
        # 而 ESP32 那边刚结束 LLM 的"好的, 记住你了"TTS, 状态在切换, HELLO 容易丢音频.
        # 这样改后, HELLO 至少要等 ABSENCE_MS (5s) 之后 — 用户走开再回来才触发, 时机自然.
        self.last_present_time[name] = time.ticks_ms()
        print("[REG] saved", name, "feat_bytes=", len(feat.tobytes()))
        return True, name

    def delete(self, name):
        try:
            os.remove(DATABASE_DIR + name + ".bin")
        except OSError:
            return False
        if name in self.db_name:
            idx = self.db_name.index(name)
            self.db_name.pop(idx)
            self.db_data.pop(idx)
        return True

    def reset(self):
        try:
            for f in os.listdir(DATABASE_DIR):
                if f.endswith('.bin'):
                    os.remove(DATABASE_DIR + f)
        except OSError:
            pass
        self.db_name = []
        self.db_data = []
        return True

    def _search(self, feat):
        """返回 (name, score×100). 未匹配返回 ('unknown', 0)"""
        if not self.db_data:
            return "unknown", 0
        feat = feat / np.linalg.norm(feat)
        best_id, best_score = -1, 0.0
        for i, db in enumerate(self.db_data):
            dbn = db / np.linalg.norm(db)
            s = np.dot(feat, dbn) / 2 + 0.5
            if s > best_score:
                best_score = s
                best_id = i
        if best_id < 0 or best_score < RECG_TH:
            return "unknown", 0
        return self.db_name[best_id], int(best_score * 100)

    # ---------- 每帧: 检测 + 识别 (返回结果, 不画图) ----------
    def run_frame(self, input_np):
        """每帧调用: face_det 检测 + 对每张脸跑 face_reg 识别 + 查库.
        返回 (dets, [(name, score), ...]).
        - 检测到人脸但库为空 / 不匹配 → ("unknown", 0)
        - 检测到匹配的注册人脸 → ("张三", 87)
        """
        dets, landms = self.face_det.run(input_np)
        results = []
        if dets and len(dets) > 0:
            for lm in landms:
                self.face_reg.config_preprocess(lm)
                feat = self.face_reg.run(input_np)
                results.append(self._search(feat))
        return dets, results

    # ---------- 每帧: 画框 (带姓名) + 驱动舵机 + 主动 HELLO ----------
    def draw_track_and_hello(self, dets, results):
        self.pl.osd_img.clear()
        face_visible = False
        biggest_cx   = 0.0
        biggest_area = -1

        if dets and len(dets) > 0:
            for i, det in enumerate(dets):
                # 缩放到显示坐标
                x = int(det[0] * self.display_size[0] / self.rgb888p_size[0])
                y = int(det[1] * self.display_size[1] / self.rgb888p_size[1])
                w = int(det[2] * self.display_size[0] / self.rgb888p_size[0])
                h = int(det[3] * self.display_size[1] / self.rgb888p_size[1])

                name, score = results[i] if i < len(results) else ("unknown", 0)
                if name != "unknown":
                    # 已注册: 绿框 + 姓名 + 相似度
                    self.pl.osd_img.draw_rectangle(x, y, w, h,
                        color=(255, 0, 255, 0), thickness=4)
                    label = "{}:{}".format(name, score)
                    self.pl.osd_img.draw_string_advanced(x, max(y - 32, 0), 32,
                        label, color=(255, 0, 255, 0))
                else:
                    # 未注册: 红框 + unknown
                    self.pl.osd_img.draw_rectangle(x, y, w, h,
                        color=(255, 255, 255, 0), thickness=4)
                    self.pl.osd_img.draw_string_advanced(x, max(y - 32, 0), 32,
                        "unknown", color=(255, 255, 255, 0))

                # 最大人脸用于舵机追踪 (用原始 rgb888 坐标)
                area = w * h
                if area > biggest_area:
                    biggest_area = area
                    biggest_cx   = det[0] + det[2] * 0.5
                    face_visible = True

                # 主动 HELLO: 仅在"消失 >= 10s 后再次出现"时触发
                # 持续在画面里时 last_present_time[name] 每帧都更新, 不会重复触发
                if name != "unknown":
                    now = time.ticks_ms()
                    last_t = self.last_present_time.get(name, 0)
                    # last_t == 0 表示首次见到 (启动后还没识别到过)
                    if last_t == 0 or time.ticks_diff(now, last_t) >= self.ABSENCE_MS:
                        send_frame("93", name)
                        print("[HELLO]", name, "absence>=", self.ABSENCE_MS, "ms")
                    self.last_present_time[name] = now

        # 舵机追踪 (每帧驱动一次, 内部有死区/步进/冷却)
        servo.update(face_visible, biggest_cx, self.rgb888p_size[0])

# ============================================================
# 命令处理 (复用本帧主循环已经跑好的 dets / results, 不重复 inference)
# ============================================================
def handle_cmd(line, sysf, current_frame, current_dets, current_results):
    print("[K230] cmd:", line)

    # 防御: ESP32 偶尔会发出来路不明的 ASCII 字节 (比如 'S' 是 K210 时代的拍照请求,
    # 现在 K230 不该响应它). 这些垃圾会和后续 REG/DEL 等命令粘在同一行, 比如收到
    # "SDEL:小旭". 这里扫描已知前缀, 从前缀开始截取实际命令.
    for known in ("REG:", "DEL:", "QUERY", "RESET", "PING"):
        idx = line.find(known)
        if idx > 0:
            print("[K230] strip junk prefix:", repr(line[:idx]))
            line = line[idx:]
            break

    if line.startswith("REG:"):
        name = line[4:].strip()
        if not name:
            send_frame("90", "FAIL", "EMPTY"); return
        # 注册: 用本帧重新跑, 严格要求 1 张脸
        ok, info = sysf.register(name, current_frame)
        send_frame("90", "OK" if ok else "FAIL", info)

    elif line.startswith("DEL:"):
        name = line[4:].strip()
        ok = sysf.delete(name)
        send_frame("91", "OK" if ok else "FAIL", name if ok else "NOFOUND")

    elif line == "RESET":
        sysf.reset()
        send_frame("92", "OK")

    elif line == "QUERY":
        # 复用本帧主循环已经识别好的结果, 不重新 inference
        if not current_results or len(current_results) == 0:
            send_frame("94", "NOFACE")
        else:
            # 选最大脸的结果
            best, best_area = 0, -1
            for i, det in enumerate(current_dets):
                a = det[2] * det[3]
                if a > best_area:
                    best_area = a; best = i
            name, score = current_results[best]
            send_frame("94", name, score)

    elif line == "PING":
        send_frame("98", "PONG")

# ============================================================
# 主循环
# ============================================================
def main():
    # 选定一个可写的人脸库目录 (会设全局 DATABASE_DIR)
    pick_db_dir()

    pl = PipeLine(rgb888p_size=RGB888P_SIZE,
                  display_size=DISPLAY_SIZE,
                  display_mode="lcd")
    pl.create(hmirror=CAMERA_HMIRROR, vflip=CAMERA_VFLIP)

    sysf   = FaceSystem(pl)
    parser = CmdParser()

    # 舵机 PWM 已验证通过, 正常启动时不再扫动, 避免每次开机乱转.
    # 如需重新检查接线/方向, 临时打开下一行。
    # servo.sweep_test()

    # 启动通知 ESP32
    send_frame("99")
    print("[K230] READY")

    try:
        while True:
            with ScopedTiming("total", 0):
                # 1. 抓帧 + 检测 + 识别 (每帧都跑) + 画框 + 驱动舵机 + 主动 HELLO
                img = pl.get_frame()
                dets, results = sysf.run_frame(img)
                sysf.draw_track_and_hello(dets, results)
                pl.show_image()

                # 2. 处理累积的 UART 命令 (复用本帧已识别的 dets/results)
                data = uart.read()
                if data:
                    for ln in parser.feed(data):
                        handle_cmd(ln, sysf, img, dets, results)

                gc.collect()
    except KeyboardInterrupt:
        print("[K230] KeyboardInterrupt")
    except Exception as e:
        print("[K230] exit:", e)
    finally:
        sysf.face_det.deinit()
        sysf.face_reg.deinit()
        print("[K230] cleanup done")

if __name__ == "__main__":
    main()
