#!/usr/bin/env python3
"""Read motor configuration with the official Testbench controller, daemon OFF.

Default mode inspects availability only and never opens the motor serial port.
--read requires an already stopped backend. This script never stops/starts a
service, changes torque, writes registers, flashes firmware, or moves a motor.
Run on the robot with /venvs/mini_daemon/bin/python.
"""
import argparse
from dataclasses import asdict
from datetime import datetime, timezone
import json
import math
from pathlib import Path
import urllib.request


READ_FIELDS = (
    "model_number", "firmware_version", "operating_mode", "torque_enable",
    "min_voltage_limit", "max_voltage_limit", "shutdown",
    "position_p_gain", "position_i_gain", "position_d_gain", "current_limit",
    "goal_current", "present_current", "goal_position", "present_position",
    "moving", "moving_threshold", "hardware_error_status", "present_temperature",
    "present_input_voltage", "homing_offset", "raw_min_position_limit",
    "raw_max_position_limit", "return_delay_time",
)


def scalar(value):
    if isinstance(value, (list, tuple)) and len(value) == 1:
        return value[0]
    return value


def read_motor(controller, motor_id, name, expected):
    result = {"id": motor_id, "name": name, "expected_configuration": expected}
    try:
        result["responding"] = bool(controller.ping(motor_id))
    except Exception as error:
        return {**result, "responding": False, "error_type": type(error).__name__}
    if not result["responding"]:
        return result
    values, errors = {}, {}
    for field in READ_FIELDS:
        method = getattr(controller, "read_" + field, None)
        if method is None:
            errors[field] = "unsupported_read"
            continue
        try:
            values[field] = scalar(method(motor_id))
        except Exception as error:
            errors[field] = type(error).__name__
    result.update(values=values, read_errors=errors)
    goal, actual = values.get("goal_position"), values.get("present_position")
    if all(isinstance(x, (int, float)) and math.isfinite(x) for x in (goal, actual)):
        result["goal_minus_present_degrees"] = math.degrees(goal - actual)
    return result


def get_daemon_state():
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    with opener.open("http://127.0.0.1:8000/api/daemon/status", timeout=3) as response:
        status = json.load(response)
    return status.get("state")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--read", action="store_true", help="Read registers only if daemon backend is stopped")
    args = parser.parse_args()
    import reachy_mini
    from reachy_mini.daemon.utils import find_serial_port
    from reachy_mini.utils.hardware_config.parser import parse_yaml_config

    config_path = Path(reachy_mini.__file__).parent / "assets/config/hardware_config.yaml"
    config = parse_yaml_config(str(config_path))
    ports = find_serial_port(wireless_version=True)
    daemon_state = get_daemon_state()
    report = {"checked_at": datetime.now(timezone.utc).isoformat(), "read_only": True,
              "daemon_state": daemon_state, "serial_ports": ports,
              "mode": "read_registers" if args.read else "inspect_only",
              "expected_motors": {name: asdict(motor) for name, motor in config.motors.items()}}
    if args.read:
        if daemon_state != "stopped":
            raise RuntimeError("Backend must already be stopped; serial port was NOT opened")
        if len(ports) != 1:
            raise RuntimeError("Expected exactly one detected robot serial port")
        # Same read controller as the official Reachy Mini Testbench. Unlike
        # ReachyMiniPyControlLoop, it does not start a motion/control loop.
        from rustypot import Xl330PyController
        controller = Xl330PyController(ports[0], config.serial.baudrate, 0.1)
        try:
            report["motors"] = [read_motor(controller, motor.id, name, asdict(motor))
                                for name, motor in config.motors.items()]
            report["all_responding"] = all(m["responding"] for m in report["motors"])
        finally:
            del controller
    print(json.dumps(report, ensure_ascii=False, allow_nan=False, default=str))


if __name__ == "__main__":
    main()
