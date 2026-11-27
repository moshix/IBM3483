"""Disassemble the IBM 3483 or IBM 3472 (3270 coax) display ROM.

3472: two 128K halves of a 16-bit ROM pair: part1 holds the even bytes,
part2 the odd bytes (the interleaved header reads 34 72, the reset code
at FFFF0 "cli; jmp E000:0FBE"). The 256K image maps at C0000-FFFFF, four
64K segments word-summing to 1234/5678/9ABC/DEF0 like the 3477's.
Usage: disasm3483.py --model 3472 --listing ibm3472.listing \
                     --sym tools/ibm3472.sym \
                     ibm3472_part1.bin ibm3472_part2.bin


The ROM is one 512K image mapped flat at physical 80000-FFFFF, i.e. eight
64K segments 8000..F000 (file offset = physical - 0x80000).  Each segment
word-sums to 1234/5678/9ABC/DEF0 (twice), the check the firmware itself
performs from the table at C000:CFE0.

The CPU is an 80186/188 but the firmware is compiled for the 8086: code
never uses 186-only opcodes (the test script verifies this).

Usage:
  disasm3483.py --listing ibm3483.listing [--sym tools/ibm3483.sym] \
                [--seeds seeds.txt] ibm3483ROM.bin
"""
import argparse
import struct
import sys

import capstone
from capstone import x86 as cx

BLOCK = 0x10000
ROM_BASE = 0x80000
SEGS = [0x8000, 0x9000, 0xA000, 0xB000, 0xC000, 0xD000, 0xE000, 0xF000]
SEG_SUMS = [0x1234, 0x5678, 0x9ABC, 0xDEF0] * 2

# Far-pointer table at file 0x48: copied to RAM 0000:0014.. at boot
# (C000:9AC1 copies file 0x5C.. to 0:0014), so the word pair at file
# 0x48 + N is what `lcall [0:N]` / interrupt vector N/4 points to.
VEC_FILE = 0x48
VEC_LEN = 0x7EC + 0x14          # vectors 00..FF plus the far-call table

# Instructions after which execution does not fall through.  HLT is not
# one: firmware halts waiting for an interrupt and then continues.
STOP_MNEMONICS = {"ret", "retf", "iret", "jmp", "ljmp", "int3"}

# Mnemonics implausible in this firmware; a heuristic candidate that
# contains one is rejected as data.
SUSPECT = {"arpl", "lar", "lsl", "clts", "lgdt", "lidt", "sgdt", "sidt",
           "lmsw", "smsw", "ltr", "str", "lldt", "sldt", "verr", "verw",
           "bound", "into", "int1", "salc", "aaa", "aas", "daa", "das",
           "aam", "aad", "lock", "wait", "esc", "in", "insb", "insw",
           "outsb", "outsw"}

# 80186+ only opcodes: pusha/popa/bound, push imm, imul imm, ins/outs,
# shift imm, enter/leave.  Never used by the real code.
OPCODES_186 = {0x60, 0x61, 0x62, 0x68, 0x69, 0x6A, 0x6B, 0x6C, 0x6D, 0x6E,
               0x6F, 0xC0, 0xC1, 0xC8, 0xC9}
PREFIXES = {0x26, 0x2E, 0x36, 0x3E, 0xF0, 0xF2, 0xF3}

# Hardware blocks the firmware reaches through far pointers.  Used to
# comment `les bx, cs:[p]` lines with the block the pointer selects.
HW_BLOCKS = [
    (0x58000, 0x58100, "video gate array"),
    (0x58100, 0x58400, "coax/DMA gate array"),
    (0x58400, 0x58500, "system gate array (kbd, sound, POST code, straps)"),
    (0x50000, 0x58000, "coax ID/status regs and tables"),
    (0x8FF00, 0x90000, "80186 peripheral control block"),
    (0x0C000, 0x10000, "regen buffer"),
    (0x47000, 0x48000, "config / non-volatile area"),
]


def word_sum(block):
    """16-bit little-endian word sum, as the ROM's own check computes it."""
    return sum(struct.unpack(f"<{len(block) // 2}H", block)) & 0xFFFF


def configure(model):
    """Select the ROM layout of a model (globals used everywhere)."""
    global ROM_BASE, SEGS, SEG_SUMS, VEC_FILE, VEC_LEN, HW_BLOCKS, \
        CODE_FROM, MODEL
    MODEL = model
    if model == "3472":
        ROM_BASE = 0xC0000
        SEGS = [0xC000, 0xD000, 0xE000, 0xF000]
        SEG_SUMS = [0x1234, 0x5678, 0x9ABC, 0xDEF0]
        # E000:1645 copies 0x1F6 words from E000:169C (image 0x2169C)
        # to RAM 0:0014: vectors 05-FF double as the far-call table, so
        # [0:N] is the word pair at image 0x2169C + N - 0x14
        VEC_FILE = 0x2169C - 0x14
        VEC_LEN = 0x14 + 0x1F6 * 2
        HW_BLOCKS = [
            (0x28000, 0x28100, "video gate array"),
            (0x28100, 0x28200, "coax/interrupt gate array"),
            (0x30000, 0x30100, "system gate array (kbd, tone, straps)"),
            (0x20000, 0x21000, "coax ID/status regs and display lists"),
            (0x10000, 0x1C000, "font window / RAM"),
            (0x1C000, 0x20000, "config / non-volatile area"),
            (0x0C000, 0x10000, "regen buffer"),
            (0x07A00, 0x0A000, "local screen page"),
        ]
        CODE_FROM = 0     # every segment holds code


MODEL = "3483"
CODE_FROM = 4 * BLOCK     # 3483: code in C000-F000 (image 40000-)


def load_image(paths):
    if MODEL == "3472":
        if len(paths) != 2:
            sys.exit("3472: give ibm3472_part1.bin (even bytes) and "
                     "ibm3472_part2.bin (odd bytes)")
        even, odd = open(paths[0], "rb").read(), open(paths[1], "rb").read()
        if len(even) != 2 * BLOCK or len(odd) != 2 * BLOCK:
            sys.exit("3472: expected two 128K halves")
        img = bytearray(4 * BLOCK)
        img[0::2], img[1::2] = even, odd
        img = bytes(img)
    else:
        img = open(paths[0], "rb").read()
    if len(img) != len(SEGS) * BLOCK:
        sys.exit(f"expected a {len(SEGS) * 64}K image")
    for i, want in enumerate(SEG_SUMS):
        got = word_sum(img[i * BLOCK:(i + 1) * BLOCK])
        if got != want:
            sys.exit(f"segment {SEGS[i]:04X}: word sum {got:04X} != "
                     f"{want:04X} (bad dump)")
    return img


def phys_to_image(phys):
    """Physical address -> image offset, None outside the ROM."""
    phys &= 0xFFFFF
    if phys < ROM_BASE:
        return None
    return phys - ROM_BASE


def hw_name(phys):
    for lo, hi, name in HW_BLOCKS:
        if lo <= phys < hi:
            return name
    return None


def opcode_byte(raw):
    """First byte of an instruction after any prefixes."""
    for b in raw:
        if b not in PREFIXES:
            return b
    return raw[-1]


def load_symbols(path):
    """Symbol file: `SSSS:OOOO name [; comment]` per line, # comments.
    Returns {image offset: (name, comment)} for ROM addresses and
    {physical: name} for RAM/hardware addresses."""
    rom, other = {}, {}
    if not path:
        return rom, other
    for ln in open(path):
        ln = ln.split("#", 1)[0].rstrip()
        if not ln.strip():
            continue
        head, _, comment = ln.partition(";")
        parts = head.split()
        if len(parts) < 2 or ":" not in parts[0]:
            continue
        sg, of = parts[0].split(":")
        phys = (int(sg, 16) << 4) + int(of, 16)
        off = phys_to_image(phys)
        if off is None:
            other[phys] = parts[1]
        else:
            rom[off] = (parts[1], comment.strip())
    return rom, other


class Disassembler:
    def __init__(self, img):
        self.img = img
        self.md = capstone.Cs(capstone.CS_ARCH_X86, capstone.CS_MODE_16)
        self.md.detail = True
        self.insn = {}          # image offset -> capstone instruction
        self.owner = {}         # image offset of every code byte -> insn start
        self.labels = {}        # image offset -> "sub" | "loc" | "vec" | ...
        self.xref_note = {}     # insn offset -> comment text
        self.names = {}         # image offset -> symbol name (from .sym)

    def decode_at(self, off):
        """Decode one instruction at image offset `off` (within its block)."""
        blk_end = (off // BLOCK + 1) * BLOCK
        # The in-segment offset is the address, so near branch targets
        # come out relative to CS.
        for ins in self.md.disasm(self.img[off:blk_end], off % BLOCK, 1):
            return ins
        return None

    def far_ptr(self, file_off):
        """Read a seg:off far pointer stored in the ROM image."""
        o, s = struct.unpack_from("<HH", self.img, file_off)
        return s, o

    def branch_target(self, off, ins):
        """(image target, kind) of a direct branch/call, else None."""
        blk = off // BLOCK
        raw = bytes(ins.bytes)
        # Far direct call/jmp: 9A/EA off16 seg16
        if raw[0] in (0x9A, 0xEA) and len(raw) == 5:
            o, s = struct.unpack_from("<HH", raw, 1)
            tgt = phys_to_image(s * 16 + o)
            kind = "sub" if raw[0] == 0x9A else "loc"
            return (tgt, kind) if tgt is not None else None
        is_call = capstone.CS_GRP_CALL in ins.groups
        is_jump = capstone.CS_GRP_JUMP in ins.groups
        if not (is_call or is_jump):
            return None
        ops = ins.operands
        if len(ops) == 1 and ops[0].type == cx.X86_OP_IMM:
            # Near target wraps within the 64K segment
            tgt = blk * BLOCK + (ops[0].imm & 0xFFFF)
            return tgt, ("sub" if is_call else "loc")
        return None

    def indirect_note(self, off, ins):
        """Comment for memory operands we can resolve statically:
        - `les/lds r, cs:[p]` loads a far pointer from this very segment,
          so name the address it selects (often a gate array);
        - `lcall/ljmp [N]` with N inside the vector table (DS=0 in the
          firmware's call convention) shows the target and returns it."""
        ops = ins.operands
        mem = [o for o in ops if o.type == cx.X86_OP_MEM]
        if not mem:
            return None, None
        m = mem[0].mem
        if m.base or m.index:
            return None, None
        disp = m.disp & 0xFFFF
        seg_cs = m.segment == cx.X86_REG_CS
        if ins.mnemonic in ("les", "lds") and seg_cs:
            p = (off // BLOCK) * BLOCK + disp
            if p + 4 > len(self.img):
                return None, None
            s, o = self.far_ptr(p)
            phys = (s << 4) + o
            hw = hw_name(phys)
            note = f"-> {s:04X}:{o:04X}" + (f" ({hw})" if hw else "")
            return note, None
        if ins.mnemonic in ("lcall", "ljmp") and not seg_cs:
            # [0:N] lives in RAM, filled from file 0x48+N at boot
            if 0x14 <= disp < VEC_LEN and disp % 4 == 0:
                s, o = self.far_ptr(VEC_FILE + disp)
                tgt = phys_to_image((s << 4) + o)
                note = f"[0:{disp:04X}] -> {s:04X}:{o:04X} (if DS=0)"
                return note, tgt
        return None, None

    def table_call(self, ins, bx_zero):
        """The firmware's far-call idiom (about 1,240 sites):
            les bx, cs:[p]        ; the word pair at p is 0000:0000
            lcall es:[bx + N]     ; call through RAM table entry 0:N
        RAM 0:N is filled at boot from file 0x48+N, so the target is
        static.  Returns (note, image target) or (None, None)."""
        if not bx_zero or ins.mnemonic not in ("lcall", "ljmp"):
            return None, None
        mem = [o for o in ins.operands if o.type == cx.X86_OP_MEM]
        if not mem:
            return None, None
        m = mem[0].mem
        if m.segment != cx.X86_REG_ES or m.base != cx.X86_REG_BX \
                or m.index:
            return None, None
        n = m.disp & 0xFFFF
        if not (0x14 <= n < VEC_LEN):
            return None, None
        s, o = self.far_ptr(VEC_FILE + n)
        tgt = phys_to_image((s << 4) + o)
        return f"table[0:{n:04X}] -> {s:04X}:{o:04X}", tgt

    def loads_zero_bx(self, off, ins):
        """True for `les bx, cs:[p]` where the pointer at p is 0000:0000."""
        if ins.mnemonic != "les" or not ins.op_str.startswith("bx,"):
            return False
        mem = [o for o in ins.operands if o.type == cx.X86_OP_MEM]
        if not mem or mem[0].mem.segment != cx.X86_REG_CS \
                or mem[0].mem.base or mem[0].mem.index:
            return False
        p = (off // BLOCK) * BLOCK + (mem[0].mem.disp & 0xFFFF)
        return p + 4 <= len(self.img) and self.far_ptr(p) == (0, 0)

    def trace(self, seeds, kind="sub"):
        """Recursive descent from `seeds`; returns number of new insns."""
        before = len(self.insn)
        work = [(s, kind) for s in seeds]
        while work:
            off, k = work.pop()
            # Never let a weaker label kind overwrite "sub"
            if k and self.labels.get(off) != "sub":
                self.labels[off] = k
            bx_zero = False     # ES:BX = 0000:0000 (table-call idiom)
            while True:
                if off in self.insn or off in self.owner:
                    break                       # known code / mid-insn
                ins = self.decode_at(off)
                if ins is None:
                    break
                span = range(off, off + ins.size)
                if any(b in self.owner for b in span):
                    break                       # overlaps existing code
                self.insn[off] = ins
                for b in span:
                    self.owner[b] = off
                bt = self.branch_target(off, ins)
                if bt:
                    work.append(bt)
                    self.xref_note[off] = self.label_name(bt[0], bt[1])
                else:
                    note, tgt = self.table_call(ins, bx_zero)
                    if note:
                        # The idiom is certain: follow without trial
                        self.xref_note[off] = note
                        if tgt is not None:
                            work.append((tgt, "sub"))
                    else:
                        note, tgt = self.indirect_note(off, ins)
                        if note:
                            self.xref_note[off] = note
                        # [0:N] via DS is only a convention: validate
                        if tgt is not None and tgt not in self.owner \
                                and self.trial(tgt):
                            work.append((tgt, "sub"))
                bx_zero = self.loads_zero_bx(off, ins)
                if ins.mnemonic in STOP_MNEMONICS:
                    break
                nxt = off + ins.size
                if nxt % BLOCK == 0:
                    break                       # don't run off a segment
                off = nxt
        return len(self.insn) - before

    def trial(self, seed, max_insns=4000):
        """Speculatively trace from `seed` without committing anything.

        Returns {offset: insn} of the new code if it looks genuine, else
        None.  Genuine: every path decodes, never lands inside existing
        or trial code, has no SUSPECT mnemonic, no '00 00' (zero-filled
        data), no 186-only opcode, and every path ends in a terminator or
        joins known code."""
        new, owner, work = {}, {}, [seed]
        while work:
            off = work.pop()
            while True:
                if off in self.insn or off in new:
                    break
                if off in self.owner or off in owner:
                    return None
                if self.img[off] == 0xCC:
                    return None                 # ran into int3 fill
                if self.img[off:off + 2] == b"\xFF\xFF":
                    return None                 # erased (FFFF) bytes
                ins = self.decode_at(off)
                if ins is None or ins.mnemonic in SUSPECT \
                        or ins.mnemonic.startswith("f"):
                    return None
                raw = bytes(ins.bytes)
                if raw[:2] == b"\x00\x00" or opcode_byte(raw) in OPCODES_186:
                    return None
                span = range(off, off + ins.size)
                if any(b in self.owner or b in owner for b in span):
                    return None
                new[off] = ins
                for b in span:
                    owner[b] = off
                if len(new) > max_insns:
                    return None
                bt = self.branch_target(off, ins)
                if bt:
                    work.append(bt[0])
                if ins.mnemonic in STOP_MNEMONICS:
                    break
                off += ins.size
                if off % BLOCK == 0:
                    return None
        return new

    def table_seeds(self):
        """Far pointers of the vector / far-call table that point into
        code segments C000-F000 (8000-BFFF is mostly data)."""
        seeds = []
        for p in range(VEC_FILE, VEC_FILE + VEC_LEN, 4):
            s, o = self.far_ptr(p)
            if s >= 0xC000 and (s & 0x0FFF) == 0:
                t = phys_to_image((s << 4) + o)
                if t is not None:
                    seeds.append(t)
        return sorted(set(seeds))

    def prologue_seeds(self):
        """Compiled-C routine entries:
            55 83 EC nn 8B EC        push bp; sub sp,nn;   mov bp,sp
            55 81 EC nn nn 8B EC     push bp; sub sp,nnnn; mov bp,sp
        Only in the code segments C000-F000; candidates are validated
        with trial() by the caller."""
        img, seeds = self.img, []
        for i in range(CODE_FROM, len(img) - 7):
            if img[i] != 0x55 or i in self.owner:
                continue
            if img[i + 1] == 0x83 and img[i + 2] == 0xEC \
                    and img[i + 4:i + 6] == b"\x8B\xEC":
                seeds.append(i)
            elif img[i + 1] == 0x81 and img[i + 2] == 0xEC \
                    and img[i + 5:i + 7] == b"\x8B\xEC":
                seeds.append(i)
        return seeds

    def entry_idiom_seeds(self):
        """Some hand-written routines start with EB 00 (jmp $+2), as in
        the 3477/3486 ROMs: seed each EB 00 that follows a terminator
        byte (ret/retf/iret/int3 fill) and is not traced yet."""
        term = {0xC3, 0xCB, 0xCF, 0xCC}
        img = self.img
        return [i for i in range(1, len(img) - 1)
                if img[i] == 0xEB and img[i + 1] == 0x00
                and img[i - 1] in term and i not in self.owner]

    def gap_seeds(self):
        """Candidate entries: first byte after a traced terminator, or
        after an int3 fill run, that is not code or fill itself."""
        seeds = []
        for off, ins in self.insn.items():
            if ins.mnemonic in STOP_MNEMONICS:
                nxt = off + ins.size
                if nxt % BLOCK and nxt not in self.owner \
                        and self.img[nxt] != 0xCC:
                    seeds.append(nxt)
        img = self.img
        for i in range(1, len(img)):
            if img[i - 1] == 0xCC and img[i] != 0xCC and i % BLOCK \
                    and i not in self.owner:
                seeds.append(i)
        return sorted(set(seeds))

    def fill_gaps(self):
        """Accept validated gap candidates until none remain ('ent')."""
        total = 0
        while True:
            got = 0
            for seed in self.gap_seeds():
                if seed in self.owner:
                    continue
                cand = self.trial(seed)
                if cand and len(cand) >= 3:
                    got += self.trace([seed], "ent")
            total += got
            if not got:
                return total

    def label_name(self, off, kind):
        if off in self.names:
            return self.names[off]
        return f"{kind}_{SEGS[off // BLOCK]:04X}_{off % BLOCK:04X}"


def fmt_line(off, raw, text):
    return f"{SEGS[off // BLOCK]:04X}:{off % BLOCK:04X}  {raw:<20}  {text}"


def emit_data(lines, img, start, end):
    """Emit non-code bytes [start, end) as db lines.  Runs of 16+ equal
    fill bytes (CC/FF/00) collapse to one dup line; printable ASCII runs
    of 6+ are quoted; everything else 8 bytes per line."""
    i = start
    while i < end:
        if img[i] in (0xCC, 0xFF, 0x00):
            j = i
            while j < end and img[j] == img[i]:
                j += 1
            if j - i >= 16:
                lines.append(fmt_line(i, f"{img[i]:02X}*{j - i:04X}",
                                      f"db {j - i:#x} dup ({img[i]:02X}h)"))
                i = j
                continue
        j = i
        while j < end and j - i < 8 and 0x20 <= img[j] < 0x7F \
                and img[j] != 0x27:
            j += 1
        if j - i >= 6:
            s = img[i:j].decode("ascii")
            lines.append(fmt_line(i, img[i:j].hex().upper(), f"db '{s}'"))
            i = j
            continue
        j = min(end, i + 8)
        # End a hex row early where a fill run begins
        for k in range(i + 1, j):
            if img[k] in (0xCC, 0xFF, 0x00) and \
                    img[k:k + 16] == bytes([img[k]]) * 16:
                j = k
                break
        chunk = img[i:j]
        lines.append(fmt_line(i, chunk.hex().upper(),
                              "db " + ",".join(f"{b:02X}h" for b in chunk)))
        i = j


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("--listing", required=True)
    ap.add_argument("--sym", help="symbol file (SSSS:OOOO name ; comment)")
    ap.add_argument("--seeds", help="file of SSSS:OOOO addresses observed "
                    "executing (e.g. from cmd/probe -seeds); traced first")
    ap.add_argument("--model", default="3483", choices=["3483", "3472"])
    ap.add_argument("rom", nargs="+")
    args = ap.parse_args()
    configure(args.model)
    img = load_image(args.rom)
    syms, hw_syms = load_symbols(args.sym)

    d = Disassembler(img)
    d.names = {off: n for off, (n, _) in syms.items()}
    reset = phys_to_image(0xFFFF0)
    n1 = d.trace([reset])
    # Symbols are known routine entries; trace them as subroutines
    n1 += d.trace(sorted(o for o in syms if d.trial(o) or o in d.insn))
    if args.seeds:
        live = []
        for ln in open(args.seeds):
            sg, _, of = ln.strip().partition(":")
            if of:
                t = phys_to_image((int(sg, 16) << 4) + int(of, 16))
                if t is not None:
                    live.append(t)
        n1 += d.trace(sorted(set(live)), None)
    # Vector / far-call table entries that validate as code
    nv = d.trace([t for t in d.table_seeds() if d.trial(t)], "vec")
    # Compiled-C prologues, repeated until no new code appears
    while True:
        got = d.trace([t for t in d.prologue_seeds() + d.entry_idiom_seeds()
                       if d.trial(t)])
        nv += got
        if not got:
            break
    n3 = d.fill_gaps()
    code_bytes = len(d.owner)

    t = ROM_BASE + VEC_FILE + 0x14   # where the table copy starts
    tbl = f"{t >> 4 & 0xF000:04X}:{t - (t >> 4 & 0xF000) * 16:04X}"
    lines = [
        f"; IBM {MODEL} ROM -- 16-bit x86 real-mode disassembly",
        f"; source: {' + '.join(args.rom)}",
        f"; image : {len(img) // 1024}K at {ROM_BASE:05X}-FFFFF, segments "
        + " ".join(f"{sg:04X}" for sg in SEGS),
        "; sums  : " + " ".join(f"{s:04X}" for s in SEG_SUMS)
        + " (verified)",
        "; reset : F000:FFF0",
        "; method: recursive descent from the reset vector, the symbol",
        f";   file, the far-pointer table copied from {tbl} to 0:0014",
        ";   (labelled vec_*),",
        ";   the table-call idiom (les bx,cs:[p]=0:0; lcall es:[bx+N]),",
        ";   compiled-C prologues (push bp; sub sp,n; mov bp,sp), EB 00",
        ";   entries, then validated heuristic entries (ent_*) after",
        ";   ret/jmp or int3 fill.  Untraced bytes are shown as db.",
        ";   'les bx, cs:[p]' lines are commented with the far pointer",
        ";   they load; 'lcall [N]' with the [0:N] table target.",
        f"; stats : {n1} insns from reset/symbols, {nv} from table, "
        f"{n3} heuristic,",
        f";   {code_bytes} code bytes of {len(img)}",
    ]
    if hw_syms:
        lines.append(";")
        lines.append("; RAM / hardware symbols:")
        for phys in sorted(hw_syms):
            lines.append(f";   {phys:05X}  {hw_syms[phys]}")
    lines += [";", "; addr       bytes                 instruction"]
    off = 0
    data_start = None
    while off < len(img):
        if off % BLOCK == 0:
            if data_start is not None:
                emit_data(lines, img, data_start, off)
                data_start = None
            lines.append("")
            lines.append(f"; ===== segment {SEGS[off // BLOCK]:04X} "
                         f"(file {off:05X}) =====")
        if off in d.insn:
            if data_start is not None:
                emit_data(lines, img, data_start, off)
                data_start = None
            ins = d.insn[off]
            if off in d.labels or off in syms:
                lines.append("")
                if off in syms and syms[off][1]:
                    lines.append(f"; {syms[off][1]}")
                lines.append(d.label_name(off, d.labels.get(off, "sub"))
                             + ":")
            text = f"{ins.mnemonic} {ins.op_str}".rstrip()
            if off in d.xref_note:
                text = f"{text:<40} ; {d.xref_note[off]}"
            lines.append(fmt_line(off, bytes(ins.bytes).hex().upper(),
                                  text))
            off += ins.size
        else:
            if data_start is None:
                data_start = off
            off += 1
    if data_start is not None:
        emit_data(lines, img, data_start, off)
    open(args.listing, "w").write("\n".join(lines) + "\n")
    print(f"reset/sym insns={n1} table insns={nv} heur insns={n3} "
          f"code={code_bytes}/{len(img)} ({100 * code_bytes / len(img):.1f}%)"
          f" lines={len(lines)}")


if __name__ == "__main__":
    main()
