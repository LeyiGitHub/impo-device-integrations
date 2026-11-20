"""Bounded production smoke motions; never leave a raw sweep powered forever."""
import threading


def protect_bench(module):
    original = module.TestBench

    class ProductionBench(original):
        def __init__(self, *args, **kwargs):
            super().__init__(*args, **kwargs)
            self._production_lock = threading.RLock()
            self._owns_raw_motion = False

        def _checked(self, command):
            lines, timeout = self._exchange(command, module.COMMAND_TIMEOUT)
            return lines if lines is not None and not timeout and not any(
                line.startswith("v2hw command failed") for line in lines) else None

        def run_command(self, action, params):
            with self._production_lock:
                if action in module.ACTIONS_NEEDING_ARM and self.servo_armed:
                    power_lines = self._checked("v2hw power")
                    power = next((value for line in power_lines or []
                                  if (value := module.parse_power(line)) is not None), None)
                    if power is None or not power.get("present") or power.get("millivolt", 0) < 3300:
                        return {"ok": False, "error": "未取得新鲜供电读数或 VBAT <3300mV，禁止转动"}
                    if self._checked("v2hw servo watchdog 5000") is None:
                        return {"ok": False, "error": "板端 5 秒保护未确认，禁止转动"}
                    self._owns_raw_motion = True
                    params = dict(params)
                    if action == "servo_test":
                        params["hold_ms"] = min(4500, module.clamp_hold(params.get("hold_ms")))
                return super().run_command(action, params)

        def set_servo_armed(self, armed):
            with self._production_lock:
                if not armed and self._owns_raw_motion:
                    # Always attempt all-off; a lost link also expires the board lease.
                    self._checked("v2hw servo all-off")
                super().set_servo_armed(armed)

        def stop(self):
            with self._production_lock:
                try:
                    if self._owns_raw_motion:
                        self._checked("v2hw servo all-off")
                finally:
                    super().stop()

    module.TestBench = ProductionBench
    module.HTML = module.HTML.replace("<body>", "<body><p style='padding:12px;color:#e6b75b'>"
        "量产安全：单舵机/扫动每次最多通电 5 秒；退出或锁定会关闭 PWM。"
        "长时间调试请使用运动工作台。读数正常不等于实体功能验收通过。</p>")
