#!/usr/bin/env python3
"""Execute the prepared Thumb shim offline; no USB/network or RTOS execution.

The real 8-byte A02 GetInstance getter executes. The existing sprintf call is
intercepted and checked for AAPCS arguments; this is not hardware acceptance.
Requires development-only unicorn, not part of the cloud image.
"""
import argparse
import json
from pathlib import Path
import struct

from unicorn import Uc, UC_ARCH_ARM, UC_MODE_THUMB, UC_HOOK_CODE, UC_HOOK_MEM_WRITE, UC_HOOK_MEM_READ
from unicorn.arm_const import (UC_ARM_REG_R0, UC_ARM_REG_R1, UC_ARM_REG_R2, UC_ARM_REG_R3,
    UC_ARM_REG_R4, UC_ARM_REG_R5, UC_ARM_REG_R6, UC_ARM_REG_R7, UC_ARM_REG_R8,
    UC_ARM_REG_R9, UC_ARM_REG_R10, UC_ARM_REG_R11, UC_ARM_REG_R12,
    UC_ARM_REG_SP, UC_ARM_REG_LR, UC_ARM_REG_PC)


def verify(directory):
    directory = Path(directory)
    candidate = (directory / "candidate-main.bin").read_bytes()
    receipt = json.loads((directory / "receipt.json").read_text())
    entry = receipt["probe_address"]
    agent, ram, stack, dst, end = 0x7e420440, 0x7e420000, 0x1000f000, 0x10000100, 0x20000000
    preserved = [UC_ARM_REG_R4, UC_ARM_REG_R5, UC_ARM_REG_R6, UC_ARM_REG_R7,
                 UC_ARM_REG_R8, UC_ARM_REG_R9, UC_ARM_REG_R10, UC_ARM_REG_R11]
    results = []
    # Includes invalid state and volume extremes to bound output and ABI.
    for fsm, playing, volume in [(f, p, v) for f in (0, 3, 4, 5, 6, 7, 255)
                                for p in (0, 1, 2) for v in (-2147483648, 0, 70, 2147483647)]:
        uc = Uc(UC_ARCH_ARM, UC_MODE_THUMB)
        uc.mem_map(0x80000000, 0x800000)
        uc.mem_write(0x80000000, candidate)
        uc.mem_map(ram, 0x4000)
        uc.mem_map(0x10000000, 0x10000)
        uc.mem_map(end, 0x1000)
        uc.mem_write(agent + 680, struct.pack("<I", fsm))
        uc.mem_write(agent + 880, bytes([playing]))
        uc.reg_write(UC_ARM_REG_R0, dst)
        uc.reg_write(UC_ARM_REG_R1, 0)
        uc.reg_write(UC_ARM_REG_R2, volume & 0xffffffff)
        uc.reg_write(UC_ARM_REG_SP, stack)
        uc.reg_write(UC_ARM_REG_LR, end | 1)
        for n, reg in enumerate(preserved):
            uc.reg_write(reg, 0x11110000 + n)
        calls, reads = [], []

        def cstring(address):
            raw = bytearray()
            for offset in range(1024):
                value = bytes(uc.mem_read(address + offset, 1))
                if value == b"\0":
                    return raw.decode()
                raw.extend(value)
            raise AssertionError("unbounded_format_string")

        def execute(machine, address, size, _):
            if address != 0x8057430c:
                return
            assert machine.reg_read(UC_ARM_REG_SP) % 8 == 0
            assert machine.reg_read(UC_ARM_REG_R0) == dst
            fmt = cstring(machine.reg_read(UC_ARM_REG_R1))
            v = machine.reg_read(UC_ARM_REG_R2)
            v = v - (1 << 32) if v >= (1 << 31) else v
            args = [v, machine.reg_read(UC_ARM_REG_R3)]
            args.extend(struct.unpack("<3I", machine.mem_read(machine.reg_read(UC_ARM_REG_SP), 12)))
            assert args == [volume, fsm, playing, int(fsm == 6), int(fsm <= 7 and playing <= 1)]
            rendered = (fmt % tuple(args)).encode()
            assert len(rendered) < 1024
            payload = json.loads(rendered)
            assert payload["text"]["audio_speaker"]["volume"] == volume
            assert payload["text"]["impo_state"]["local_audio_covered"] is False
            machine.mem_write(dst, rendered + b"\0")
            calls.append(len(rendered))
            machine.reg_write(UC_ARM_REG_R0, len(rendered))
            for reg in (UC_ARM_REG_R1, UC_ARM_REG_R2, UC_ARM_REG_R3, UC_ARM_REG_R12):
                machine.reg_write(reg, 0xdeadbeef)
            machine.reg_write(UC_ARM_REG_PC, machine.reg_read(UC_ARM_REG_LR))

        def write(machine, access, address, size, value, _):
            assert stack - 256 <= address and address + size <= stack, "non_stack_write"

        def read(machine, access, address, size, value, _):
            if ram <= address < ram + 0x4000:
                assert (address, size) in {(agent + 680, 4), (agent + 880, 1)}, "unexpected_agent_read"
                reads.append((address - agent, size))

        uc.hook_add(UC_HOOK_CODE, execute)
        uc.hook_add(UC_HOOK_MEM_WRITE, write)
        uc.hook_add(UC_HOOK_MEM_READ, read)
        uc.emu_start(entry | 1, end, count=500)
        assert uc.reg_read(UC_ARM_REG_PC) == end
        assert uc.reg_read(UC_ARM_REG_SP) == stack
        assert len(calls) == 1 and uc.reg_read(UC_ARM_REG_R0) == calls[0]
        for n, reg in enumerate(preserved):
            assert uc.reg_read(reg) == 0x11110000 + n, "callee_saved_register_corrupted"
        assert (680, 4) in reads and (880, 1) in reads
        results.append({"fsm": fsm, "playing": playing, "volume": volume, "bytes": calls[0]})
    report = {"state": "passed", "cases": len(results), "max_output_bytes": max(r["bytes"] for r in results),
        "AAPCS_stack_and_callee_saved_registers": "passed", "real_A02_GetInstance_executed": True,
        "agent_reads_only": ["fsm@680", "net_playing@880"], "hardware_modified": False,
        "hardware_execution_verified": False, "all_audio_idle_verified": False}
    path = directory / "emulation.json"
    path.write_text(json.dumps(report, indent=2) + "\n")
    path.chmod(0o600)
    return report


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory")
    print(json.dumps(verify(parser.parse_args().directory), indent=2))
