// Copyright 2026 by moshix. All rights reserved.

package board

import (
	"os"
	"testing"
)

// needROM loads the 3483 ROM from the project directory or skips.
func needROM(t *testing.T) *Board {
	t.Helper()
	if _, err := os.Stat("../../ibm3483ROM.bin"); err != nil {
		t.Skip("ibm3483ROM.bin not found")
	}
	b, err := New(&Model3483, os.DirFS("../.."))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// need3472 loads the 3472 ROM pair from the project directory or skips.
func need3472(t *testing.T) *Board {
	t.Helper()
	if _, err := os.Stat("../../ibm3472_part1.bin"); err != nil {
		t.Skip("ibm3472_part1.bin not found")
	}
	b, err := New(&Model3472, os.DirFS("../.."))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// w16 writes a word the way the CPU core does: low byte, then high byte,
// then the end of the instruction (Step ticks the devices).
func w16(b *Board, a uint32, v uint16) {
	b.Write8(a, uint8(v))
	b.Write8(a+1, uint8(v>>8))
	b.Coax.Tick(0)
	b.Sys.Tick(0)
	b.Video.Tick(0)
}

func r16(b *Board, a uint32) uint16 {
	return uint16(b.Read8(a)) | uint16(b.Read8(a+1))<<8
}

func TestROMVerifies(t *testing.T) {
	b := needROM(t)
	if got := b.Read8(0xFFFF0); got != 0xFA {
		t.Errorf("reset vector byte %02X, want FA (cli)", got)
	}
}

// TestROMIsReadOnly: the firmware probes 9A000 for in-circuit-emulator
// RAM and must find ROM there.
func TestROMIsReadOnly(t *testing.T) {
	b := needROM(t)
	before := b.Read8(0x9A000)
	b.Write8(0x9A000, before^0xFF)
	if b.Read8(0x9A000) != before {
		t.Error("ROM accepted a write")
	}
}

// TestPCBRelocation: OUT FFFE,18FF moves the PCB to memory at 8FF00.
func TestPCBRelocation(t *testing.T) {
	b := needROM(t)
	b.Out8(0xFFFE, 0xFF)
	b.Out8(0xFFFF, 0x18)
	if !b.PCB.MemMapped() || b.PCB.Base() != 0x8FF00 {
		t.Fatalf("PCB at %05X mem=%v, want 8FF00 in memory",
			b.PCB.Base(), b.PCB.MemMapped())
	}
	w16(b, 0x8FF28, 0x00ED) // mask: only INT0 enabled
	if r16(b, 0x8FF28) != 0x00ED {
		t.Error("mask register not readable at its relocated address")
	}
}

// TestInt0Cascade: a pending, enabled coax status bit raises INT0; the
// acknowledge returns the external vector in cascade mode and blocks a
// second interrupt until the specific EOI 0C.
func TestInt0Cascade(t *testing.T) {
	b := needROM(t)
	p := b.PCB
	p.Write(pcbMask, 0xED)
	p.Write(pcbMask+1, 0)
	p.Write(pcbInt0Ctl, 0x30)
	p.Write(pcbInt0Ctl+1, 0)
	if p.INTR() {
		t.Fatal("INTR without a request")
	}
	w16(b, gaCoax+cxEn0, 0x0800)
	b.CoaxIF.setStat(stReset)
	if !p.INTR() {
		t.Fatal("no INTR for an enabled status bit")
	}
	if v := p.Ack(); v != 0x20 {
		t.Errorf("vector %02X, want 20", v)
	}
	if p.INTR() {
		t.Error("INTR while INT0 in service")
	}
	p.Write(pcbEOI, typeInt0)
	p.Write(pcbEOI+1, 0)
	if !p.INTR() {
		t.Error("no INTR after EOI with the request still pending")
	}
	w16(b, gaCoax+cxStat0, stReset) // write 1 to clear
	if p.INTR() {
		t.Error("INTR after clearing the status bit")
	}
}

// send transmits one coax word in wrap mode, as C000:A2C4 does.
func send(b *Board, w uint16) {
	w16(b, gaCoax+cxCtl, 0x7000)
	w16(b, gaCoax+cxTx, w)
	w16(b, gaCoax+cxCtl, 0x7100)
}

// TestCoaxWrap replays the POST wrap test's sequences (C000:9E00-A4F0).
func TestCoaxWrap(t *testing.T) {
	b := needROM(t)
	rx := func() uint16 { return r16(b, gaCoax+cxRx) }
	resp := func() uint16 { return r16(b, gaCoax+cxTx) & 0xE0FF }

	send(b, 0x6002) // RESET
	if rx() != 0x6002 {
		t.Fatalf("rx %04X, want 6002", rx())
	}
	if r16(b, gaCoax+cxStat0)&stReset == 0 {
		t.Error("RESET did not set status bit 11")
	}
	if resp() != 0x2000 {
		t.Errorf("idle response %04X, want 2000", resp())
	}
	b.Mem()[pollRespReg] = 0x02
	b.Mem()[pollRespReg+1] = 0x01
	send(b, 0x6001) // POLL
	if resp() != 0xA002 {
		t.Errorf("POLL response %04X, want A002", resp())
	}
	b.Mem()[pollRespReg], b.Mem()[pollRespReg+1] = 0, 0

	// LOAD AC 03E0, WRITE DATA 32 words -> AC 0400
	for _, w := range []uint16{0x6004, 0x8003, 0x4014, 0x00E0} {
		send(b, w)
	}
	if ac := r16(b, gaCoax+cxAC) & 0x1FFF; ac != 0x3E0 {
		t.Fatalf("AC %04X, want 03E0", ac)
	}
	send(b, 0x400C)
	for i := 1; i <= 0x20; i++ {
		send(b, withParity(uint16(i)))
	}
	if ac := r16(b, gaCoax+cxAC) & 0x1FFF; ac != 0x400 {
		t.Errorf("AC after WRITE DATA %04X, want 0400", ac)
	}
	if b.Mem()[regenBase+2*0x3E0] != 1 || b.Mem()[regenBase+2*0x3FF] != 0x20 {
		t.Error("WRITE DATA did not store into the regen buffer")
	}
	if r16(b, gaCoax+cxStat0)&stDataWritten == 0 {
		t.Error("WRITE DATA did not set status bit 15")
	}

	// LOAD MASK, CLEAR 00 -> status bit 10; READ DATA reads 8000
	send(b, 0x6016)
	send(b, 0x8000)
	send(b, 0x4006)
	send(b, 0x9000)
	if r16(b, gaCoax+cxStat0)&stClearDone == 0 {
		t.Error("CLEAR did not set status bit 10")
	}
	// LOAD AC 03E0 again, READ DATA 32 times -> 8000 each, AC 0400
	for _, w := range []uint16{0x6004, 0x8003, 0x4014, 0x00E0} {
		send(b, w)
	}
	for i := 0; i < 0x20; i++ {
		send(b, 0x4003)
		if resp() != 0x8000 {
			t.Fatalf("READ DATA response %04X, want 8000", resp())
		}
	}
	if ac := r16(b, gaCoax+cxAC) & 0x1FFF; ac != 0x400 {
		t.Errorf("AC after READ DATA %04X, want 0400", ac)
	}
}

// bootPOST runs a normal power-on and returns the POST code and the POST
// error flag byte [2000:04B0].
func bootPOST(b *Board, cycles uint64) (code uint16, errFlag uint8) {
	b.Run(cycles)
	return b.Sys.W(sysPOST), b.Mem()[0x204B0]
}

// TestDefaultNVRAMPassesPOST: with the firmware-made default setup a
// normal power-on completes POST (code AA) without an error, while an
// empty setup memory fails test 10 like a new terminal.
func TestDefaultNVRAMPassesPOST(t *testing.T) {
	b := needROM(t)
	def, err := DefaultNVRAM(os.DirFS("../.."))
	if err != nil {
		t.Fatal(err)
	}
	if len(def) != 0x1000 {
		t.Fatalf("default image %d bytes", len(def))
	}
	// signature and check byte of the setup (C000:BAF8)
	if def[0xE30] != 0xCD || def[0xE31] != 0xAB {
		t.Errorf("signature %02X%02X, want ABCD", def[0xE31], def[0xE30])
	}
	if err := b.LoadNVRAM(def); err != nil {
		t.Fatal(err)
	}
	if code, e := bootPOST(b, 70_000_000); code != 0xAA || e&1 != 0 {
		t.Errorf("POST code %04X error flag %02X, want 00AA and no error", code, e)
	}
	empty := needROM(t)
	if code, e := bootPOST(empty, 70_000_000); code == 0xAA && e&1 == 0 {
		t.Error("empty setup memory passed POST")
	}
}

func TestLoadNVRAMRejectsWrongSize(t *testing.T) {
	b := needROM(t)
	if err := b.LoadNVRAM(make([]uint8, 100)); err == nil {
		t.Error("100-byte image accepted")
	}
}
