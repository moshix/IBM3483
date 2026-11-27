"""Tests for the IBM 3483 and IBM 3472 ROM images and their listings.

Usage:
  test_disasm3483.py --listing ibm3483.listing ibm3483ROM.bin
  test_disasm3483.py --model 3472 --listing ibm3472.listing \
                     ibm3472_part1.bin ibm3472_part2.bin
"""
import argparse
import re
import struct
import sys

import capstone

BLOCK = 0x10000
SEGS = [0x8000, 0x9000, 0xA000, 0xB000, 0xC000, 0xD000, 0xE000, 0xF000]
LINE = re.compile(r"^([0-9A-F]{4}):([0-9A-F]{4})  (\S+)\s+(.*)$")
FILL = re.compile(r"^([0-9A-F]{2})\*([0-9A-F]{4})$")
# 80186+ opcodes; the firmware is compiled for the 8086
OPCODES_186 = {0x60, 0x61, 0x62, 0x68, 0x69, 0x6A, 0x6B, 0x6C, 0x6D, 0x6E,
               0x6F, 0xC0, 0xC1, 0xC8, 0xC9}
PREFIXES = {0x26, 0x2E, 0x36, 0x3E, 0xF0, 0xF2, 0xF3}


def check(cond, msg):
    if not cond:
        sys.exit(f"FAIL: {msg}")
    print(f"ok  : {msg}")


def word_sum(data):
    return sum(struct.unpack(f"<{len(data) // 2}H", data)) & 0xFFFF


def check_listing(lst, img, segs, min_code):
    """The listing's lines are contiguous, cover every byte of the image
    exactly once and match it, every code line re-decodes to the same
    instruction, no 80186+ opcode is used, and at least min_code bytes
    are traced as code."""
    seg_to_block = {s: i for i, s in enumerate(segs)}
    md = capstone.Cs(capstone.CS_ARCH_X86, capstone.CS_MODE_16)
    pos = n_code = n_186 = code_bytes = 0
    for ln in lst:
        m = LINE.match(ln)
        if not m:
            continue
        seg, off, raw, text = (int(m[1], 16), int(m[2], 16), m[3], m[4])
        addr = seg_to_block[seg] * BLOCK + off
        if addr != pos:
            sys.exit(f"FAIL: gap/overlap at {ln!r} (expected {pos:05X})")
        f = FILL.match(raw)
        data = bytes([int(f[1], 16)]) * int(f[2], 16) if f \
            else bytes.fromhex(raw)
        if img[addr:addr + len(data)] != data:
            sys.exit(f"FAIL: bytes differ from image at {ln!r}")
        if not text.startswith("db "):
            ins = list(md.disasm(data, off))
            if len(ins) != 1 or ins[0].size != len(data) \
                    or not text.startswith(ins[0].mnemonic):
                sys.exit(f"FAIL: code line does not re-decode: {ln!r}")
            op = next((b for b in data if b not in PREFIXES), data[-1])
            n_186 += op in OPCODES_186
            n_code += 1
            code_bytes += len(data)
        pos += len(data)
    check(pos == len(img), f"listing covers all {len(img)} bytes once")
    check(n_code > 0, f"{n_code} code lines re-decode identically")
    check(n_186 == 0, "no 80186+ opcodes in code (firmware is 8086 code)")
    check(code_bytes > min_code,
          f"{code_bytes} code bytes traced (>{min_code})")


def main3472(args):
    """The 3472: a 16-bit ROM pair (part1 even bytes, part2 odd bytes)
    forming a 256K image at C0000-FFFFF."""
    if len(args.rom) != 2:
        sys.exit("3472: give ibm3472_part1.bin and ibm3472_part2.bin")
    even, odd = (open(r, "rb").read() for r in args.rom)
    check(len(even) == len(odd) == 2 * BLOCK, "each ROM half is 128K")
    img = bytearray(4 * BLOCK)
    img[0::2], img[1::2] = even, odd
    sums = [word_sum(img[i * BLOCK:(i + 1) * BLOCK]) for i in range(4)]
    check(sums == [0x1234, 0x5678, 0x9ABC, 0xDEF0],
          "segment word sums are 1234 5678 9ABC DEF0")
    lst = open(args.listing).read().splitlines()
    check_listing(lst, bytes(img), [0xC000, 0xD000, 0xE000, 0xF000], 100000)
    text = "\n".join(lst)
    check("F000:FFF1  EABE0F00E0" in text,
          "reset F000:FFF0 is cli; ljmp E000:0FBE")
    for name in ("reset_entry:", "post_start:", "isr_gate_array:",
                 "task_poweron:", "kbd_task:", "post_t6_vdo:"):
        check(f"\n{name}\n" in text, f"symbol {name[:-1]} is a code label")
    check("(video gate array)" in text and
          "(coax/interrupt gate array)" in text,
          "far-pointer loads are annotated with hardware blocks")
    # far calls through the table copied from E000:169C to 0:0014
    check(text.count("lcall [0x") > 500 and
          "[0:007C] -> E000:E20C" in text,
          "lcall [N] resolved through the far-call table")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--listing", required=True)
    ap.add_argument("--model", default="3483", choices=["3483", "3472"])
    ap.add_argument("rom", nargs="+")
    args = ap.parse_args()
    if args.model == "3472":
        return main3472(args)
    img = open(args.rom[0], "rb").read()
    check(len(img) == 8 * BLOCK, "ROM is 512K")
    sums = [word_sum(img[i * BLOCK:(i + 1) * BLOCK]) for i in range(8)]
    check(sums == [0x1234, 0x5678, 0x9ABC, 0xDEF0] * 2,
          "segment word sums are 1234 5678 9ABC DEF0 (twice)")
    # The firmware's own checksum table at C000:CFE0: (seg, off, words,
    # sum) entries must agree with the image
    tbl = 4 * BLOCK + 0xCFE0
    for i in range(8):
        seg, off, words, want = struct.unpack_from("<4H", img, tbl + i * 8)
        start = (seg << 4) + off - 0x80000
        got = word_sum(img[start:start + 2 * words])
        check(got == want, f"ROM table entry {seg:04X}: sum {want:04X}")
    lst = open(args.listing).read().splitlines()
    # Analysis estimate: C000-F000 hold ~200K of code
    check_listing(lst, img, SEGS, 180000)

    text = "\n".join(lst)
    check("F000:FFF1  EAFC8D00C0" in text,
          "reset F000:FFF0 is cli; ljmp C000:8DFC")
    for name in ("reset_entry:", "int0_isr:", "pcb_init:", "main_start:",
                 "ram_pretest:"):
        check(f"\n{name}\n" in text, f"symbol {name[:-1]} is a code label")
    check("mov dx, 0xfffe" in text and "out dx, ax" in text,
          "PCB relocation (OUT FFFE) is in the listing")
    check("(video gate array)" in text and "(coax/DMA gate array)" in text,
          "far-pointer loads are annotated with hardware blocks")
    check(text.count("table[0:") > 1000,
          "table-call idiom resolved at >1000 call sites")


if __name__ == "__main__":
    main()
