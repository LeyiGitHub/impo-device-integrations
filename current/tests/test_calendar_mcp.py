import json
import tempfile
import unittest
from pathlib import Path
from impo_devices.calendar_mcp import Household
from impo_devices.family_calendar import Calendar


class CalendarTest(unittest.TestCase):
    def test_reopen_old_calendar_and_collaborate(self):
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)
            old = Calendar(directory).run("calendar.create", {"title":"old","start":"2026-12-07 12:00"})
            self.assertTrue(old["ok"])
            household = Household(directory, {"A","B"})
            def call(tool, actor, **args):
                return household.call("calendar_"+tool,args,actor)
            self.assertEqual(call("list","A")["events"][0]["version"],1)
            params = dict(title="接送",start="2026-12-07 16:00",weeks=2,assignee="B",request_id="001")
            created = call("create","A",**params)
            self.assertEqual(created, call("create","A",**params))
            first, second = created["events"]
            eid = first["id"]
            with self.assertRaises(ValueError):
                call("respond","@shared",id=eid,version=1,answer="accept",request_id="002")
            self.assertEqual(call("respond","B",id=eid,version=1,answer="accept",request_id="002")["status"],"accepted")
            with self.assertRaises(ValueError):
                call("update","A",id=eid,version=1,start="2026-12-07 17:00",request_id="003")
            self.assertEqual(call("update","A",id=eid,version=2,start="2026-12-07 17:00",request_id="003")["status"],"pending")
            self.assertEqual(call("list","B",day="2026-12-14")["events"],[second])
            other = Household(directory/"other",{"A"})
            self.assertEqual(other.call("calendar_list",{},"A")["events"],[])
            self.assertEqual(call("cancel","A",id=eid,version=3,request_id="004")["cancelled"],eid)
