// Copyright 2026 by moshix. All rights reserved.

package board

// GA is one 256-byte gate-array register block. Registers not modelled
// yet behave as plain storage, and every access to an offset that is not
// marked known is traced, so cmd/probe can show what the firmware still
// expects. Model-specific behaviour is added through the read/write
// hooks, keyed by the even (word) offset.
type GA struct {
	b    *Board
	base uint32
	regs [gaBlockSz]uint8
	// known marks offsets whose behaviour is understood (not traced)
	known [gaBlockSz]bool
	// onRead may replace a register value before it is returned (whole
	// word, so both bytes of a word register agree)
	onRead map[uint32]func(cur uint16) uint16
	// onWrite runs once per CPU write to a word register, with the old
	// value, the merged new value and the mask of the bytes written
	// (00FF, FF00 or FFFF); it returns the value to store.
	onWrite map[uint32]func(old, v, mask uint16) uint16
	// pendLow is the word offset+1 whose low byte was written by the
	// current instruction without its high byte yet (0 = none); see Write.
	pendLow uint32
	pendOld uint16
	tick    func(n int)
}

func newGA(b *Board, base uint32) *GA {
	return &GA{b: b, base: base,
		onRead:  map[uint32]func(uint16) uint16{},
		onWrite: map[uint32]func(uint16, uint16, uint16) uint16{}}
}

// W returns the word register at off.
func (g *GA) W(off uint32) uint16 {
	return uint16(g.regs[off&^1]) | uint16(g.regs[off|1])<<8
}

// SetW stores the word register at off without side effects.
func (g *GA) SetW(off uint32, v uint16) {
	g.regs[off&^1] = uint8(v)
	g.regs[off|1] = uint8(v >> 8)
}

// Read returns one byte of the block.
func (g *GA) Read(off uint32) uint8 {
	if !g.known[off] {
		g.b.trace(g.base+off, false, 0)
	}
	if h := g.onRead[off&^1]; h != nil {
		v := h(g.W(off))
		if off&1 == 0 {
			return uint8(v)
		}
		return uint8(v >> 8)
	}
	return g.regs[off]
}

// Write stores one byte of the block and runs the register's write hook.
//
// The CPU core writes a word as two byte writes, low byte first, so a
// low-byte write alone cannot tell "MOV word" from "MOV byte". The hook
// therefore runs on the high byte (a word write, mask FFFF, when the low
// byte was just written), and a low byte that is not followed by its
// high byte is committed as a byte write at the end of the instruction
// (Tick) or when another register is written first.
func (g *GA) Write(off uint32, v uint8) {
	if !g.known[off] {
		g.b.trace(g.base+off, true, v)
	}
	w := off &^ 1
	h := g.onWrite[w]
	if h == nil {
		g.flush()
		g.regs[off] = v
		return
	}
	if off&1 == 0 {
		g.flush()
		g.pendOld = g.W(w)
		g.regs[off] = v
		g.pendLow = w + 1
		return
	}
	if g.pendLow == w+1 {
		g.pendLow = 0
		old := g.pendOld
		g.regs[off] = v
		g.SetW(w, h(old, g.W(w), 0xFFFF))
		return
	}
	g.flush()
	old := g.W(w)
	g.regs[off] = v
	g.SetW(w, h(old, g.W(w), 0xFF00))
}

// flush commits a pending low-byte write as a byte write.
func (g *GA) flush() {
	if g.pendLow == 0 {
		return
	}
	w := g.pendLow - 1
	g.pendLow = 0
	g.SetW(w, g.onWrite[w](g.pendOld, g.W(w), 0x00FF))
}

// Tick advances the block's time-dependent state by n CPU cycles.
func (g *GA) Tick(n int) {
	g.flush()
	if g.tick != nil {
		g.tick(n)
	}
}

// markKnown stops tracing the given offsets (both bytes of each word).
func (g *GA) markKnown(offs ...uint32) {
	for _, o := range offs {
		g.known[o&^1] = true
		g.known[o|1] = true
	}
}
