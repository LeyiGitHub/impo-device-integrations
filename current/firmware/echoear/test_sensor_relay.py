import hashlib
import hmac
import importlib.util
import unittest
from pathlib import Path

path = Path(__file__).resolve().parents[2] / "deploy/echoear_mibeacon/relay.py"
spec = importlib.util.spec_from_file_location("echoear_relay", path)
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)


class RelayTest(unittest.TestCase):
    def test_authentication_and_sequence(self):
        key = bytes(range(32))
        mac = bytes.fromhex("a4c138000001")
        payload = bytes.fromhex("58555b050100000000")
        samples = []
        replies = []
        peer = ("127.0.0.1", 10000)
        relay = module.SensorRelay(key, mac, lambda *sample: samples.append(sample))
        class Transport:
            def sendto(self, data, addr):
                replies.append((data, addr))
        relay.connection_made(Transport())
        def packet(nonce, seq):
            data = b"EE01" + nonce + seq.to_bytes(4,"big") + mac + bytes([205]) + payload
            return data + hmac.new(key,data,hashlib.sha256).digest()
        relay.datagram_received(packet(bytes(8),1), peer)
        self.assertEqual(replies, [(b"EEC1" + relay.challenge, peer)])
        valid = packet(relay.challenge,2)
        relay.datagram_received(valid[:-1] + bytes([valid[-1]^1]),peer)
        self.assertFalse(samples)
        relay.datagram_received(valid,peer)
        relay.datagram_received(valid,peer)
        self.assertEqual(samples,[(-51,payload)])
        relay.datagram_received(packet(bytes(8),1),peer)
        relay.datagram_received(valid,peer)
        self.assertEqual(len(samples),1)
        relay.datagram_received(packet(relay.challenge,1),peer)
        self.assertEqual(len(samples),2)
