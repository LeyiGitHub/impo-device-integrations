"""Receive authenticated EchoEar reports from the configured sensor."""
import asyncio
import hmac
import secrets


class SensorRelay(asyncio.DatagramProtocol):
    def __init__(self, key, mac, on_sample):
        self.key = key
        self.mac = mac
        self.on_sample = on_sample
        self.challenge = secrets.token_bytes(8)
        self.sequence = 0

    def connection_made(self, transport):
        self.transport = transport

    def datagram_received(self, packet, peer):
        if not 60 <= len(packet) <= 82 or packet[:4] != b"EE01":
            return
        body, tag = packet[:-32], packet[-32:]
        if body[16:22] != self.mac or body[25:27] != b"\x5b\x05":
            return
        if not hmac.compare_digest(hmac.digest(self.key, body, "sha256"), tag):
            return
        if body[4:12] != self.challenge:
            # A rebooting sender starts with an empty challenge and sequence.
            if self.sequence and body[4:12] == bytes(8):
                self.challenge = secrets.token_bytes(8)
                self.sequence = 0
            self.transport.sendto(b"EEC1" + self.challenge, peer)
            return
        sequence = int.from_bytes(body[12:16], "big")
        if sequence <= self.sequence:
            return
        self.sequence = sequence
        self.on_sample(int.from_bytes(body[22:23], "big", signed=True), body[23:])
