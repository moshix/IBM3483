package board

import ("testing";"fmt";"os"
	"ibm3483/internal/cpu")

func zzTrace(t *testing.T, m *Model, seg, ip uint16, cycles uint64) {
	def, err := DefaultNVRAMFor(m, os.DirFS("../.."))
	if err != nil { t.Skip(err) }
	b, err := New(m, os.DirFS("../.."))
	if err != nil { t.Skip(err) }
	b.LoadNVRAM(def)
	c := b.CPU
	rd := func(a uint32) uint16 { return uint16(b.mem[a]) | uint16(b.mem[a+1])<<8 }
	for c.Cycles < cycles {
		if c.S[cpu.CS] == seg && c.IP == ip {
			// far call: [sp]=ret ip, [sp+2]=ret cs, [sp+4]=src off, +6 src seg, +8 dst off, +10 dst seg
			sp := uint32(c.S[cpu.SS])<<4 + uint32(c.R[cpu.SP])
			so, ss, do, ds := rd(sp+4), rd(sp+6), rd(sp+8), rd(sp+10)
			ret := fmt.Sprintf("%04X:%04X", rd(sp+2), rd(sp))
			retCS, retIP := rd(sp+2), rd(sp)
			src := uint32(ss)<<4 + uint32(so)
			// run until return
			for !(c.S[cpu.CS] == retCS && c.IP == retIP) { b.Step() }
			end := uint32(c.S[cpu.ES])<<4 + uint32(c.R[cpu.DI])
			dst := uint32(ds)<<4 + uint32(do)
			fmt.Printf("%s from %s: src %04X:%04X (%05X) -> dst %04X:%04X (%05X) out %d\n", m.Name, ret, ss, so, src, ds, do, dst, end-dst)
			continue
		}
		b.Step()
	}
}

func TestZZDec(t *testing.T) {
	zzTrace(t, &Model3483, 0xD000, 0x7A3E, 250_000_000)
	zzTrace(t, &Model3472, 0xE000, 0xA1F2, 80_000_000)
}
