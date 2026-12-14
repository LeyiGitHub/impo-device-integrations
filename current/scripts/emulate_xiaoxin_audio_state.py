#!/usr/bin/env python3
"""Offline A02 audio hooks: real boot BSS clear and AAPCS/driver-event tests."""
import argparse
import json
from pathlib import Path
import re
import struct
from unicorn import Uc, UC_ARCH_ARM, UC_MODE_THUMB, UC_HOOK_CODE, UC_HOOK_MEM_WRITE
from unicorn.arm_const import (UC_ARM_REG_R0, UC_ARM_REG_R1, UC_ARM_REG_R2, UC_ARM_REG_R3,
    UC_ARM_REG_R4, UC_ARM_REG_R5, UC_ARM_REG_R6, UC_ARM_REG_R7, UC_ARM_REG_R8,
    UC_ARM_REG_R9, UC_ARM_REG_R10, UC_ARM_REG_R11, UC_ARM_REG_R12,
    UC_ARM_REG_SP, UC_ARM_REG_LR, UC_ARM_REG_PC, UC_ARM_REG_CPSR)


class Emulator:
    state, sp, end, dest = 0x7e4613a0, 0x1000e000, 0x20000000, 0x10000100
    regs = [UC_ARM_REG_R0, UC_ARM_REG_R1, UC_ARM_REG_R2, UC_ARM_REG_R3]
    saved = [UC_ARM_REG_R4, UC_ARM_REG_R5, UC_ARM_REG_R6, UC_ARM_REG_R7,
             UC_ARM_REG_R8, UC_ARM_REG_R9, UC_ARM_REG_R10, UC_ARM_REG_R11]

    def __init__(self, directory):
        self.directory = Path(directory)
        self.receipt = json.loads((self.directory / "receipt.json").read_text())
        self.symbols = self.receipt["symbols"]
        self.uc = Uc(UC_ARCH_ARM, UC_MODE_THUMB)
        self.uc.mem_map(0x80000000, 0x800000)
        self.uc.mem_write(0x80000000, (self.directory / "candidate-main.bin").read_bytes())
        self.uc.mem_map(0x7e420000, 0x100000)
        self.uc.mem_map(0x10000000, 0x10000)
        self.uc.mem_map(self.end, 4096)
        self.uc.hook_add(UC_HOOK_CODE, self.execute)
        self.uc.hook_add(UC_HOOK_MEM_WRITE, self.write)
        self.boot = False
        self.open_result, self.write_result, self.control_result = 42, 1920, 0
        self.calls, self.outputs = [], []

    def write(self, uc, access, address, size, value, _):
        assert (self.sp - 256 <= address and address + size <= self.sp + 64
                or self.state <= address and address + size <= self.state + 32), "unexpected_RAM_write"

    def string(self, address):
        output = bytearray()
        for n in range(1024):
            value = bytes(self.uc.mem_read(address + n, 1))
            if value == b"\0": return output.decode()
            output.extend(value)
        raise AssertionError("unbounded_string")

    def finish(self, result):
        self.uc.reg_write(UC_ARM_REG_R0, result & 0xffffffff)
        for reg in (UC_ARM_REG_R1, UC_ARM_REG_R2, UC_ARM_REG_R3, UC_ARM_REG_R12):
            self.uc.reg_write(reg, 0xdeadbeef)
        self.uc.reg_write(UC_ARM_REG_PC, self.uc.reg_read(UC_ARM_REG_LR))

    def execute(self, uc, address, size, _):
        if self.boot and address == 0x8056dc00:
            uc.emu_stop(); return
        args = [uc.reg_read(r) for r in self.regs]
        if address == 0x8057418c and self.boot:  # Real A02 boot's memset.
            assert args[:3] == [0x7e421840, 0, 0x7e4613c0 - 0x7e421840]
            uc.mem_write(args[0], b"\0" * args[2])
            self.finish(args[0])
        elif address == 0x8056df6c:
            self.calls.append(("record", args[:3]))
            self.finish(self.control_result)
        elif address == 0x8056de1c:
            callback = struct.unpack("<I", uc.mem_read(uc.reg_read(UC_ARM_REG_SP), 4))[0]
            self.calls.append(("open", args + [callback]))
            self.finish(self.open_result)
        elif address == 0x8056de68:
            assert struct.unpack("<I", uc.mem_read(self.state + 16, 4))[0] == 1
            self.calls.append(("write", args[:3]))
            self.finish(self.write_result)
        elif address == 0x8057430c:
            assert uc.reg_read(UC_ARM_REG_SP) % 8 == 0
            assert args[0] == self.dest
            fmt = self.string(args[1])
            specs = re.findall(r"%[dus]", fmt)
            values = iter(args[2:4] + list(struct.unpack("<" + "I" * (len(specs) - 2),
                uc.mem_read(uc.reg_read(UC_ARM_REG_SP), 4 * (len(specs) - 2)))))
            def render(match):
                value = next(values)
                if match[0] == "%s": return self.string(value)
                if match[0] == "%d" and value >= 1 << 31: value -= 1 << 32
                return str(value)
            rendered = re.sub(r"%[dus]", render, fmt).encode()
            assert len(rendered) < 1024
            self.outputs.append(json.loads(rendered))
            uc.mem_write(self.dest, rendered + b"\0")
            self.finish(len(rendered))

    def call(self, name, args=()):
        # Each test starts at a normal caller boundary, outside an IT block.
        # Unicorn can stop at our sentinel before retiring an IT-conditioned
        # return, so do not inherit that test-runner state into a new call.
        self.uc.reg_write(UC_ARM_REG_CPSR,
                         (self.uc.reg_read(UC_ARM_REG_CPSR) & ~0x0600fc00) | 0x20)
        for reg in self.regs: self.uc.reg_write(reg, 0)
        for i, value in enumerate(args):
            if i < 4: self.uc.reg_write(self.regs[i], value & 0xffffffff)
            else: self.uc.mem_write(self.sp + 4 * (i - 4), struct.pack("<I", value))
        for i, reg in enumerate(self.saved): self.uc.reg_write(reg, 0x11110000 + i)
        self.uc.reg_write(UC_ARM_REG_SP, self.sp)
        self.uc.reg_write(UC_ARM_REG_LR, self.end | 1)
        self.uc.emu_start(self.symbols[name], self.end, count=3000)
        assert self.uc.reg_read(UC_ARM_REG_PC) == self.end
        assert self.uc.reg_read(UC_ARM_REG_SP) == self.sp
        for i, reg in enumerate(self.saved): assert self.uc.reg_read(reg) == 0x11110000 + i
        return self.uc.reg_read(UC_ARM_REG_R0)

    def status(self, **expected):
        self.call("xiaoxin_audio_status_format", [self.dest, 0, 70])
        data = self.outputs[-1]["text"]["impo_state"]
        for key, value in expected.items(): assert data[key] == value, (key, data)
        return data


def verify(directory):
    e = Emulator(directory)
    # Execute the real boot prefix, stopping before platform initialization.
    e.uc.mem_write(e.state, b"\xaa" * 32)
    e.uc.reg_write(UC_ARM_REG_SP, e.sp)
    e.boot = True
    e.uc.emu_start(0x8056dbed, 0x8056dc00, count=100)
    assert bytes(e.uc.mem_read(e.state, 32)) == b"\0" * 32
    e.boot = False
    e.uc.mem_write(0x7e43bcec, struct.pack("<I", 17))
    e.uc.mem_write(0x7e420440 + 680, struct.pack("<I", 3))
    e.status(local_audio_covered=False, recording_known=0, pcm_known=0)
    assert e.call("xiaoxin_track_open", [16000, 1, 0x100, 0, 0]) == 42
    assert e.calls[-1] == ("open", [16000, 1, 0x100, 0, e.symbols["xiaoxin_track_event"]])
    assert e.call("xiaoxin_record_control", [17, 0, 0]) == 0
    assert e.calls[-1] == ("record", [17, 0, 0])
    e.status(local_audio_covered=False, recording=0)
    e.call("xiaoxin_track_event", [42, 2])
    e.status(local_audio_covered=True, pcm_playing=1)
    e.call("xiaoxin_track_event", [42, 7])
    e.status(pcm_playing=1)  # Nearly-underrun does not prove empty.
    e.call("xiaoxin_track_event", [42, 5])
    e.status(local_audio_covered=True, pcm_playing=0, recording=0)
    e.call("xiaoxin_record_control", [17, 1, 0])
    e.status(recording=1)
    e.call("xiaoxin_record_control", [17, 0, 0])
    e.call("xiaoxin_track_write", [42, 0x10001000, 1920])
    assert e.calls[-1] == ("write", [42, 0x10001000, 1920])
    e.status(pcm_playing=1, pcm_write_seq=1)
    e.call("xiaoxin_track_event", [99, 5])
    e.status(pcm_playing=1)  # Another track cannot mark ours empty.
    e.call("xiaoxin_track_event", [42, 5])
    e.status(pcm_playing=0)
    e.control_result = -1
    assert e.call("xiaoxin_record_control", [17, 0, 0]) == 0xffffffff
    e.status(local_audio_covered=False, recording_known=0)
    e.control_result = 0
    e.call("xiaoxin_record_control", [17, 0, 0])
    e.write_result = -3
    assert e.call("xiaoxin_track_write", [42, 0x10001000, 1920]) == 0xfffffffd
    e.status(local_audio_covered=False, pcm_known=0, pcm_write_seq=1)
    e.call("xiaoxin_track_event", [42, 5])
    e.status(local_audio_covered=True)
    e.call("xiaoxin_track_open", [16000, 1, 0x100, 0, 0x11223345])
    assert e.calls[-1][1][-1] == 0x11223345
    e.status(local_audio_covered=False, pcm_known=0)
    sequences = [x["text"]["impo_state"]["seq"] for x in e.outputs]
    assert sequences == list(range(1, len(sequences) + 1))
    result = {"state": "passed", "status_checks": len(e.outputs), "driver_calls": len(e.calls),
        "actual_boot_BSS_clear_verified": True, "state_RAM_only_new_32_bytes": True,
        "AAPCS_registers_stack_and_original_parameters": "passed",
        "unknown_or_failed_driver_state_never_idle": True,
        "nearly_underrun_never_idle": True, "other_track_event_ignored": True,
        "existing_callback_preserved": True, "hardware_modified": False,
        "hardware_driver_events_verified": False}
    p = Path(directory) / "emulation.json"
    p.write_text(json.dumps(result, indent=2) + "\n"); p.chmod(0o600)
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory")
    print(json.dumps(verify(parser.parse_args().directory), indent=2))
