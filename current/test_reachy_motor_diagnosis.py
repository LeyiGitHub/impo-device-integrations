import unittest
from diagnose_reachy_motors import READ_FIELDS, read_motor


class ReadOnlyController:
    def __init__(self):
        self.calls = []

    def ping(self, motor_id):
        self.calls.append(("ping", motor_id))
        return True

    def __getattr__(self, name):
        if not name.startswith("read_") or name[5:] not in READ_FIELDS:
            raise AssertionError("Forbidden controller operation: " + name)
        def read(motor_id):
            self.calls.append((name, motor_id))
            if name == "read_goal_position":
                return [0.3]
            if name == "read_present_position":
                return [0.2]
            return [0]
        return read


class MotorDiagnosisTests(unittest.TestCase):
    def test_diagnosis_uses_only_ping_and_fixed_reads(self):
        controller = ReadOnlyController()
        result = read_motor(controller, 11, "head_1", {})
        self.assertTrue(result["responding"])
        self.assertAlmostEqual(result["goal_minus_present_degrees"], 5.729577951)
        self.assertEqual({name for name, _ in controller.calls}, {"ping", *("read_" + x for x in READ_FIELDS)})

    def test_unresponsive_motor_gets_no_other_commands(self):
        controller = ReadOnlyController()
        controller.ping = lambda _: False
        self.assertFalse(read_motor(controller, 11, "head_1", {})["responding"])
        self.assertEqual(controller.calls, [])


if __name__ == "__main__":
    unittest.main()
