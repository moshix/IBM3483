// Copyright 2026 by moshix. All rights reserved.

package board

import "ibm3483/internal/cpu"

// CPUHz is the assumed 80186 clock [G]: 16 MHz crystal / 2. It only paces
// the emulation (frame rate, vsync) and need not be exact.
const CPUHz = 8_000_000

// frameCycles is one 60 Hz video frame; vsyncCycles is how long the
// vertical-retrace status bit stays set in each frame [G].
const (
	frameCycles = CPUHz / 60
	vsyncCycles = frameCycles / 20
)

// Sys gate array (5840:xxxx) registers.
const (
	sysTone   = 0x02 // [L] tone / sound control, bit 15 = sound off (C000:8361)
	sysPOST   = 0x0A // [L] POST test number (also printer data, E000:D28A)
	sysStatus = 0x0E // [L] R: straps bits 0-1, vsync bit 2, ID pins 8-11
)

// postDone is the POST code written when all tests passed (C000:9354).
const postDone = 0xAA

// Strap bits 0-1 select the POST mode (C000:9A55): 3 = normal power-on.
const strapNormal = 0x0003

func newSysGA(b *Board) *GA {
	g := newGA(b, b.L.Sys)
	// keyboard port: interrupt 5810:000C bit 4; aux port: 5810:0020
	// bit 15 (POST tests 12/13 enable exactly these, C000:B1F0/B247) [C]
	b.Kbd = newPS2Port(g, 0x06, 0x08, func() { b.CoaxIF.setStat(stKeyboard) })
	b.Aux = newPS2Port(g, 0x10, 0x12, func() { b.CoaxIF.setStat1(st1Aux) })
	var frame int
	var framePending bool // FrameIRQLate: the interrupt waits for retrace end
	b.installSound(g)
	// The keyboard announces itself (AA and its ID) when POST has
	// finished, as a keyboard plugged in after power-on would. POST test
	// 16, which would read the announcement, is skipped (postSkip); left
	// in the port, the bytes would look like a key held at power-on
	// (C000:89DF) and put the terminal into a local test state.
	//
	// After a failed POST the firmware waits instead in C000:94EA/9510
	// for Ctrl (continue) or right Ctrl, reading keys through the same
	// check; the keyboard announces itself there too (Step, postErrWait).
	b.Kbd.dev = &Keyboard{}
	b.Kbd.dev.setDefaults()
	g.onWrite[sysPOST] = func(old, v, mask uint16) uint16 {
		if v&0xFF == postDone && b.Model.Hooks.Done == 0 {
			b.postPassed = true
			b.announceKeyboard()
		}
		return v
	}
	g.tick = func(n int) {
		b.Kbd.tick(n)
		frame += n
		if frame >= frameCycles {
			// start of vertical retrace: the frame interrupt, or at its
			// end (Hooks.FrameIRQLate)
			frame -= frameCycles
			if b.Model.Hooks.FrameIRQLate {
				framePending = true
			} else {
				b.CoaxIF.Tick()
			}
		}
		if framePending && frame >= vsyncLen(b) {
			framePending = false
			b.CoaxIF.Tick()
		}
	}
	g.onRead[sysStatus] = func(uint16) uint16 {
		v := uint16(b.Straps)
		// vertical sync, active high unless 5800:0026 bit 0 selects
		// active low (C000:CC5D picks the polarity the same way)
		inSync := frame < vsyncLen(b)
		if inSync != (b.Video.regs[0x26]&1 != 0) {
			v |= 0x0004
		}
		v |= uint16(b.monitorID()&0xF) << 8
		return v
	}
	return g
}

// vsyncLen is how long the retrace bit stays set each frame.
func vsyncLen(b *Board) int {
	if n := b.Model.Hooks.VsyncCycles; n != 0 {
		return n
	}
	return vsyncCycles
}

// monitorID returns the four monitor ID pins read in 5840:000E bits 8-11
// for the current sense-line drive in 5800:0026 (C000:B634) [G].
func (b *Board) monitorID() uint8 { return b.MonitorID }

func newVideoGA(b *Board) *GA {
	g := newGA(b, b.L.Video)
	// 5800:0026 bit 3 reads 1: no option ROM at 60000 (C000:A572, E000:DE92)
	g.onRead[0x26] = func(cur uint16) uint16 { return cur | 0x0008 }
	g.onRead[vidCounter] = func(cur uint16) uint16 { return b.videoCounter(cur) }
	return g
}

// vidCounter (5800:0020) is a video measurement counter that POST test 7
// clears, enables for one frame (5800:001A bit 5) and reads back. What it
// counts is not known [G]: the expected counts (C000:C0B3 table) depend
// on the plane bits in 5800:0021 and the test picture. The counter only
// serves this hardware self-test, so it is faked the way the 3477 video
// analyser is in ../ibm3486: when the POST measurement routines read it,
// it returns the value the test expects. C000:C7C1 restores AX right
// before the read, so AH holds the expected count; C000:C84C only needs
// a non-zero count.
const vidCounter = 0x20

func (b *Board) videoCounter(cur uint16) uint16 {
	c := b.CPU
	h := &b.Model.Hooks
	if c == nil || c.S[cpu.CS] != h.Seg {
		return cur
	}
	switch ip := c.IP; {
	case ip >= h.Counter[0][0] && ip < h.Counter[0][1]:
		return cur&0xFF00 | c.R[cpu.AX]>>8
	case ip >= h.Counter[1][0] && ip < h.Counter[1][1]:
		return cur&0xFF00 | 1
	}
	return cur
}

// Display memory [L]: a character plane at FontWin (3483: 40000-47FFF)
// and a 4-bit attribute plane fontPlane above it (3483: 48000-4FFFF; POST
// test 4, C000:A674; 3472: 10000/18000, POST test 3, E000:1D4C).
const fontPlane = 0x8000

// Video gate array register 0x21 bit 7 selects the fill write mode [G].
// POST test 4 writes word 0A5A to 40000+n in that mode and then expects
// 5A5A at 40000+n and 0A0A (masked 0F0F) at 48000+n: the even byte of a
// write fills both bytes of the character word, the odd byte both bytes
// of the attribute word.
const vidMode = 0x21

func (b *Board) vramWrite(a uint32, v uint8) {
	if b.Video.regs[vidMode]&0x80 == 0 {
		b.mem[a] = v
		return
	}
	w := a &^ 1
	if a&1 == 0 {
		b.mem[w], b.mem[w+1] = v, v
	} else {
		attr := w + fontPlane
		b.mem[attr], b.mem[attr+1] = v, v
	}
}

// announceKeyboard makes the keyboard send its power-on bytes (AA and its
// ID) once.
func (b *Board) announceKeyboard() {
	if !b.kbdAnnounced {
		b.kbdAnnounced = true
		b.Kbd.dev.powerOn()
	}
}
