"""Behavior tests for cskburn 2.0.9 progress replay and production UI state."""
import unittest

from test_tool.mass_tool_support import CskburnProgressParser, LpkImage


IMAGES = (
    LpkImage("boot", "0x000000", "boot.bin", 4096),
    LpkImage("app", "0x600000", "app.bin", 8192),
)


class CskburnProgressParserTest(unittest.TestCase):
    def test_real_md5_records_count_each_verified_image_before_exit(self):
        images = [LpkImage(i.name, i.addr, i.file, i.size, 'a' * 32) for i in IMAGES]
        events = []
        parser = CskburnProgressParser(images, events.append)
        parser.start()
        parser.feed('128.00 KB / 383.78 KB (33.35%)\n')
        parser.feed('md5 (0x00000000-0x00001000): ' + 'a' * 32 + '\n')
        self.assertEqual(events[-1]['completed'], 1)
        parser.feed('md5 (0x00600000-0x00602000): ' + 'b' * 32 + '\n')
        self.assertTrue(parser.failed)
        self.assertEqual(events[-1]['completed'], 1)

    def make_parser(self):
        self.events = []
        parser = CskburnProgressParser(IMAGES, self.events.append)
        parser.start()
        return parser

    def test_verified_partition_increments_completed_before_second_partition(self):
        parser = self.make_parser()

        parser.feed(
            "Burning partition 1/2... (0x00000000, 4.00 KB)\r"
            "Writing 37%\rWriting 100%\rVerifying 20%\r"
        )
        self.assertEqual(self.events[-1]["stage"], "校验")
        self.assertEqual(self.events[-1]["percent"], 20)
        self.assertEqual(self.events[-1]["completed"], 0)

        parser.feed(
            "Verifying 100%\r"
            "Burning partition 2/2... (0x00600000, 8.00 KB)\r"
        )

        first_done = next(event for event in self.events if event["name"] == "boot" and event["stage"] == "完成")
        self.assertEqual(first_done["completed"], 1)
        self.assertEqual(self.events[-1]["name"], "app")
        self.assertEqual(self.events[-1]["addr"], "0x600000")
        self.assertEqual(self.events[-1]["completed"], 1)
        self.assertIsNone(self.events[-1]["percent"])

        parser.feed("Writing 100%\rVerifying 100%\rFinished\n")
        self.assertEqual(self.events[-1]["completed"], 1)
        parser.finish()
        self.assertEqual(self.events[-1]["stage"], "完成")
        self.assertEqual(self.events[-1]["completed"], 2)

    def test_failure_reports_current_partition_without_claiming_all_complete(self):
        parser = self.make_parser()
        parser.feed(
            "Burning partition 1/2... (0x00000000, 4.00 KB)\r"
            "Writing 100%\rVerifying 100%\r"
            "Burning partition 2/2... (0x00600000, 8.00 KB)\r"
            "Writing 41%\rERROR: Failed burning partition 2: device disconnected\n"
        )
        parser.fail("command exited with code 1")

        self.assertEqual(self.events[-1]["stage"], "失败")
        self.assertEqual(self.events[-1]["name"], "app")
        self.assertEqual(self.events[-1]["index"], 2)
        self.assertEqual(self.events[-1]["completed"], 1)
        self.assertIn("device disconnected", self.events[-1]["detail"])
        self.assertFalse(any(event["completed"] == 2 for event in self.events))

    def test_verifying_100_then_md5_mismatch_never_marks_partition_complete(self):
        parser = self.make_parser()
        parser.feed(
            "Burning partition 1/2... (0x00000000, 4.00 KB)\r"
            "Writing 100%\rVerifying 100%\rERROR: MD5 mismatch\n"
        )

        self.assertEqual(self.events[-1]["stage"], "失败")
        self.assertEqual(self.events[-1]["name"], "boot")
        self.assertEqual(self.events[-1]["completed"], 0)
        self.assertFalse(any(event["stage"] == "完成" for event in self.events))

    def test_failure_is_terminal_when_later_records_share_the_same_chunk(self):
        parser = self.make_parser()
        parser.feed(
            "Burning partition 1/2... (0x00000000, 4.00 KB)\r"
            "ERROR: MD5 mismatch\r"
            "Burning partition 2/2... (0x00600000, 8.00 KB)\rWriting 99%\r"
        )
        failed_events = [event for event in self.events if event["stage"] == "失败"]
        count_at_failure = len(self.events)

        parser.feed("Finished\rBurning partition 2/2... (0x00600000, 8.00 KB)\r")
        parser.fail("later wrapper error")

        self.assertEqual(len(failed_events), 1)
        self.assertEqual(len(self.events), count_at_failure)
        self.assertEqual(self.events[-1]["stage"], "失败")
        self.assertEqual(self.events[-1]["name"], "boot")
        self.assertEqual(self.events[-1]["detail"], "ERROR: MD5 mismatch")
        self.assertTrue(parser.failed)
        self.assertEqual(parser.error_detail, "ERROR: MD5 mismatch")

    def test_failure_discards_partial_later_record_without_reattributing_partition(self):
        parser = self.make_parser()
        parser.feed(
            "Burning partition 1/2... (0x00000000, 4.00 KB)\r"
            "ERROR: device rejected image\r"
            "Burning partition 2/2... (0x00600000, 8.00 KB)"
        )

        parser.fail("process exited with code 0")

        self.assertEqual(parser.current_image.name, "boot")
        self.assertEqual(parser.error_detail, "ERROR: device rejected image")
        self.assertEqual(self.events[-1]["stage"], "失败")
        self.assertEqual(self.events[-1]["name"], "boot")
        self.assertFalse(any(event["name"] == "app" for event in self.events))

    def test_interruption_keeps_current_partition_and_verified_count(self):
        parser = self.make_parser()
        parser.feed("Burning partition 1/2... (0x00000000, 4.00 KB)\rWriting 18%\r")
        parser.interrupt("operator cancelled")

        self.assertEqual(self.events[-1]["stage"], "中断")
        self.assertEqual(self.events[-1]["name"], "boot")
        self.assertEqual(self.events[-1]["completed"], 0)
        self.assertEqual(self.events[-1]["detail"], "operator cancelled")

    def test_cr_refresh_and_fragmented_chunks_are_parsed_incrementally(self):
        parser = self.make_parser()
        chunks = (
            "Burning parti",
            "tion 1/2... (0x00000000, 4.00 KB)\rWrit",
            "ing 7",
            "5%\rVer",
            "ifying 4",
            "0%\r",
        )
        for chunk in chunks:
            parser.feed(chunk)

        self.assertEqual(self.events[-2]["stage"], "写入")
        self.assertEqual(self.events[-2]["percent"], 75)
        self.assertEqual(self.events[-1]["stage"], "校验")
        self.assertEqual(self.events[-1]["percent"], 40)
        self.assertEqual(self.events[-1]["completed"], 0)

    def test_no_percentage_output_uses_unknown_progress_until_successful_exit(self):
        parser = self.make_parser()
        self.assertEqual(len(self.events), 1, "startup must not mark every BIN as active")
        self.assertEqual(self.events[0]["name"], "boot")
        self.assertIsNone(self.events[0]["percent"])

        parser.feed(
            "Burning partition 1/2... (0x00000000, 4.00 KB)\n"
            "Burning partition 2/2... (0x00600000, 8.00 KB)\nFinished\n"
        )
        self.assertFalse(any(event["stage"] == "完成" for event in self.events))

        parser.finish()
        self.assertEqual(
            [(event["name"], event["completed"]) for event in self.events if event["stage"] == "完成"],
            [("boot", 1), ("app", 2)],
        )


if __name__ == "__main__":
    unittest.main()
