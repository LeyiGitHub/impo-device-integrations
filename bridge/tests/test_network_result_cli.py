"""Original-operation lookup must stay read-only at the operational CLI."""
import contextlib
import io
import json
from pathlib import Path
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from impo_devices.__main__ import main


class NetworkResultCLITests(unittest.TestCase):
    def test_queries_original_without_controller_or_new_dispatch(self):
        device = {"id": "arcs-mini", "enabled": True, "route": "lifelike_network"}
        provider = SimpleNamespace(query_operation=Mock(return_value=("unknown", {
            "gateway_action_id": "original-action", "read_only_result_query": True})))
        stdout = io.StringIO()
        with patch("sys.argv", ["impo_devices", "network-result", "arcs-mini", "original-invoke"]), \
                patch("impo_devices.__main__.load", return_value=({}, SimpleNamespace(devices={"arcs-mini": device}), Path("unused"))), \
                patch("impo_devices.__main__.providers_for", return_value={"arcs-mini": provider}) as providers, \
                patch("impo_devices.__main__.Controller") as controller, \
                patch("impo_devices.__main__.Journal") as journal, contextlib.redirect_stdout(stdout):
            self.assertEqual(main(), 1)
        self.assertEqual(provider.query_operation.call_args.args[0], "original-invoke")
        self.assertTrue(providers.call_args.kwargs["for_original_result"])
        controller.assert_not_called()
        journal.assert_not_called()
        result = json.loads(stdout.getvalue())
        self.assertFalse(result["local_controller_journal_modified"])
        self.assertEqual(result["check_kind"], "read_only_original_operation_query")
        self.assertEqual(result["evidence"]["gateway_action_id"], "original-action")


if __name__ == "__main__":
    unittest.main()
