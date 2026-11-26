"""Tests for the IBM 3483 ROM image and its disassembly listing.

Usage:
  test_disasm3483.py --listing ibm3483.listing ibm3483ROM.bin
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


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--listing", required=True)
    ap.add_argument("rom")
    args = ap.parse_args()
    img = open(args.rom, "rb").read()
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
    seg_to_block = {s: i for i, s in enumerate(SEGS)}

    # Listing lines are contiguous, cover every byte exactly once, match
    # the image, and every code line re-decodes to the same instruction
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
    # Analysis estimate: C000-F000 hold ~200K of code
    check(code_bytes > 180000, f"{code_bytes} code bytes traced (>180000)")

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
