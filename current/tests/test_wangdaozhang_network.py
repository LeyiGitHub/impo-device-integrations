import http.client
import json
from pathlib import Path
import tempfile
import threading
import time
import unittest

from impo_devices.core import DeviceError
from impo_devices.wangdaozhang_network import NetworkTransport, PREFIX, unique_object

CHIP="f17c0a1a322ed2ad"
BOOT="a"*32

class NetworkTests(unittest.TestCase):
    def setUp(self):
        self.tmp=tempfile.TemporaryDirectory();self.addCleanup(self.tmp.cleanup)
        token=Path(self.tmp.name)/"token";token.write_text("a"*64);token.chmod(0o600)
        self.t=NetworkTransport({"network_token_file":str(token),"media_origin":"https://gateway-test.dbpi.cloud"+PREFIX+"/media",
                                 "listen_host":"127.0.0.1","listen_port":0},CHIP,self.tmp.name)
        self.addCleanup(self.t.close)
        self.hello=dict(id="network-heartbeat",chip=CHIP,protocol=1,boot=BOOT,ok=True,
                        extension="wangdaozhang-native/0.2.4",transport="https_outbound",media_origin=self.t.origin)

    def beat(self,response=None,**changes):
        return self.t.exchange(dict(hello=dict(self.hello,**changes),tick=100,response=response))

    def request_in_thread(self,timeout=1,**fields):
        outcome={}
        def run():
            try:outcome["reply"]=self.t.request("play",deadline=time.time()+timeout,**fields)
            except DeviceError as e:outcome["error"]=e.code
        thread=threading.Thread(target=run);thread.start()
        until=time.monotonic()+0.5
        while self.t.pending is None and time.monotonic()<until:time.sleep(0.001)
        return thread,outcome

    def test_authentication_identity_and_duplicate_json_cannot_enqueue_work(self):
        self.t.start()
        c=http.client.HTTPConnection("127.0.0.1",self.t.server.server_port,timeout=2)
        c.request("POST",PREFIX+"/exchange",json.dumps(dict(hello=self.hello,tick=100)),{"Authorization":"Bearer wrong"})
        r=c.getresponse();self.assertEqual(r.status,403);r.read();c.close()
        self.assertIsNone(self.t.hello)
        for changes in ({"chip":"0"*16},{"protocol":True},{"extension":"old"},
                        {"extension":[]},{"extension":"wangdaozhang-native/0.2.3"}):
            with self.subTest(changes=changes),self.assertRaises(DeviceError):self.beat(**changes)
        with self.assertRaises(ValueError):json.loads('{"op":"play","op":"stop"}',object_pairs_hook=unique_object)

    def test_clock_fix_firmware_and_previous_network_version_can_migrate(self):
        from impo_devices.wangdaozhang import VERSION
        self.beat(extension="wangdaozhang-native/"+VERSION)
        self.assertEqual(self.t.request("hello",deadline=time.time()+1)["extension"],
                         "wangdaozhang-native/"+VERSION)
        self.beat(extension="wangdaozhang-native/0.3.1")
        self.assertEqual(self.t.request("hello",deadline=time.time()+1)["extension"],"wangdaozhang-native/0.3.1")
        self.beat(extension="wangdaozhang-native/0.2.5")
        self.assertEqual(self.t.request("hello",deadline=time.time()+1)["extension"],
                         "wangdaozhang-native/0.2.5")
        self.beat(extension="wangdaozhang-native/0.2.4")
        self.assertEqual(self.t.request("hello",deadline=time.time()+1)["extension"],
                         "wangdaozhang-native/0.2.4")

    def test_private_heartbeat_status_never_uses_prior_process_as_live_proof(self):
        path=Path(self.tmp.name)/"network-device-status.json"
        path.write_text(json.dumps({"boot":"old-boot","state":"authenticated_heartbeat"}))
        self.t.start()
        self.assertEqual(json.loads(path.read_text())["state"],"waiting_for_authenticated_heartbeat")
        self.beat(extension="wangdaozhang-native/0.2.5")
        status=json.loads(path.read_text())
        self.assertEqual(status["boot"],BOOT)
        self.assertEqual(status["extension"],"wangdaozhang-native/0.2.5")
        self.assertEqual(path.stat().st_mode & 0o777,0o600)
        self.assertFalse({"token","text","peer_ip"} & status.keys())

    def test_consumed_command_is_never_replayed_even_when_response_is_lost(self):
        self.beat()
        thread,out=self.request_in_thread(timeout=0.15,request_id="once")
        first=self.beat()
        self.assertEqual(first["command"]["id"],"once")
        self.assertNotIn("command",self.beat())
        thread.join(1)
        self.assertEqual(out["error"],"network_result_unknown")
        self.assertNotIn("command",self.beat())

    def test_response_matches_current_id_and_boot_and_ack_is_read_only(self):
        self.beat()
        thread,out=self.request_in_thread(request_id="once")
        self.beat()
        stale=dict(self.hello,id="different")
        self.beat(stale);self.assertTrue(thread.is_alive())
        actual=dict(self.hello,id="once",playback_state="accepted")
        self.assertEqual(self.beat(actual)["ack_id"],"once")
        thread.join(1);self.assertEqual(out["reply"]["playback_state"],"accepted")
        self.assertEqual(self.beat(actual),{"ack_id":"once"})

    def test_device_reboot_fences_pending_effect_and_old_boot_request(self):
        self.beat()
        thread,out=self.request_in_thread(request_id="once")
        self.beat();self.beat(boot="b"*32)
        thread.join(1);self.assertEqual(out["error"],"boot_changed")
        with self.assertRaises(DeviceError):self.t.request("play",expected_boot=BOOT,deadline=time.time()+1)

    def test_expiry_offline_and_close_never_send_a_late_command(self):
        with self.assertRaises(DeviceError):self.t.request("play",deadline=time.time()+1)
        self.beat()
        with self.assertRaises(DeviceError):self.t.request("play",deadline=time.time()-1)
        thread,out=self.request_in_thread(timeout=0.05)
        thread.join(1);self.assertEqual(out["error"],"network_not_dispatched")
        self.assertNotIn("command",self.beat())

    def test_https_capability_media_range_and_expiration_over_http_backend(self):
        self.t.start();url=self.t.add(b"RIFF"+b"x"*100)
        path=url[url.index(PREFIX):]
        c=http.client.HTTPConnection("127.0.0.1",self.t.server.server_port,timeout=2)
        c.request("GET",path,headers={"Range":"bytes=4-1000"})
        r=c.getresponse();self.assertEqual(r.status,206);self.assertEqual(len(r.read()),100)
        with self.t.condition:self.t.assets[path]["expires"]=0
        c.request("GET",path);r=c.getresponse();self.assertEqual(r.status,404);r.read();c.close()

if __name__=="__main__":unittest.main()
