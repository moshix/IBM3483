// Copyright 2026 by moshix. All rights reserved.

package board

// PCB is the 80186's integrated peripheral control block: 256 bytes of
// registers for the interrupt controller, timers, chip selects and DMA.
// It starts I/O-mapped at port FF00; the firmware moves it into memory at
// 8FF00 by writing 18FF to the relocation register (C000:800C) [C].
//
// Only the interrupt controller (master mode) is modelled: the firmware
// never programs the timers or DMA (all delays are software loops), so
// those registers are plain storage.
type PCB struct {
	b    *Board
	regs [0x100]uint8
	// base is the physical (memory) or port (I/O) address of offset 0
	base      uint32
	memMapped bool
	// inService holds the in-service bits (same layout as the mask
	// register: bit 0 timer, 2/3 DMA0/1, 4-7 INT0-3)
	inService uint16
	// ExtVector is the vector the external device returns on INTA when
	// INT0 runs in cascade mode. The firmware points vectors 20h and 21h
	// at the INT0 handler F000:9560 [C], so 20h is used [L].
	ExtVector uint8
	// Int0 reports the level of the INT0 pin (the gate arrays' combined
	// interrupt output).
	Int0 func() bool
}

// PCB register offsets (Intel 80186 data sheet).
const (
	pcbEOI      = 0x22
	pcbMask     = 0x28
	pcbPriMask  = 0x2A
	pcbInServ   = 0x2C
	pcbRequest  = 0x2E
	pcbIntStat  = 0x30
	pcbInt0Ctl  = 0x38
	pcbRelocReg = 0xFE
)

// In-service / mask bit of INT0, and the interrupt type the 186 assigns
// to INT0 in master mode (used by specific EOI).
const (
	bitInt0  = 0x10
	typeInt0 = 0x0C
)

func newPCB(b *Board) *PCB {
	p := &PCB{b: b, base: 0xFF00, ExtVector: 0x20}
	p.reset()
	return p
}

// reset applies the 186's register reset values: everything masked,
// relocation register 20FF (I/O space at FF00).
func (p *PCB) reset() {
	p.setW(pcbMask, 0x00FD)
	p.setW(pcbPriMask, 0x0007)
	p.setW(pcbInt0Ctl, 0x000F)
	p.setW(pcbRelocReg, 0x20FF)
	p.inService = 0
}

func (p *PCB) w(off uint32) uint16 {
	return uint16(p.regs[off&^1]) | uint16(p.regs[off|1])<<8
}

func (p *PCB) setW(off uint32, v uint16) {
	p.regs[off&^1] = uint8(v)
	p.regs[off|1] = uint8(v >> 8)
}

// Read returns one byte of the PCB.
func (p *PCB) Read(off uint32) uint8 {
	switch off &^ 1 {
	case pcbInServ:
		p.setW(pcbInServ, p.inService)
	case pcbRequest:
		var r uint16
		if p.int0() {
			r |= bitInt0
		}
		p.setW(pcbRequest, r)
	}
	return p.regs[off]
}

// Write stores one byte of the PCB. Word registers act when their high
// byte is written (the CPU writes words low byte first).
func (p *PCB) Write(off uint32, v uint8) {
	p.regs[off] = v
	if off&1 == 0 {
		return
	}
	reg := off &^ 1
	val := p.w(reg)
	switch reg {
	case pcbEOI:
		p.eoi(val)
	case pcbInServ:
		p.inService = val
	case pcbRelocReg:
		// bits 0-11: base address bits 8-19; bit 12: memory-mapped
		p.memMapped = val&0x1000 != 0
		p.base = uint32(val&0x0FFF) << 8
		if !p.memMapped {
			p.base &= 0xFFFF
		}
	}
}

// eoi handles a write to the EOI register: bit 15 = non-specific (clear
// the highest-priority in-service bit), otherwise bits 0-4 name the
// interrupt type whose in-service bit is cleared.
func (p *PCB) eoi(v uint16) {
	if v&0x8000 != 0 {
		// only INT0 can be in service in this design
		p.inService &^= bitInt0
		return
	}
	switch t := v & 0x1F; {
	case t == 0x08:
		p.inService &^= 0x01 // timers
	case t == 0x0A || t == 0x0B:
		p.inService &^= 1 << (t - 0x0A + 2) // DMA 0/1
	case t >= 0x0C && t <= 0x0F:
		p.inService &^= 1 << (t - 0x0C + 4) // INT0-3
	}
}

func (p *PCB) int0() bool { return p.Int0 != nil && p.Int0() }

// INTR implements cpu.Interrupts: INT0 is requested, not masked, its
// priority is within the priority mask and it is not already in service
// (fully nested mode: an in-service source blocks itself).
func (p *PCB) INTR() bool {
	if !p.int0() || p.w(pcbMask)&bitInt0 != 0 {
		return false
	}
	ctl := p.w(pcbInt0Ctl)
	if ctl&0x08 != 0 { // per-source mask bit
		return false
	}
	if ctl&7 > p.w(pcbPriMask)&7 {
		return false
	}
	return p.inService&bitInt0 == 0
}

// Ack implements cpu.Interrupts: mark INT0 in service and return the
// vector. In cascade mode (control bit 5) the external device supplies
// it; otherwise the 186 uses its internal type 0Ch.
func (p *PCB) Ack() uint8 {
	p.inService |= bitInt0
	if p.w(pcbInt0Ctl)&0x20 != 0 {
		return p.ExtVector
	}
	return typeInt0
}

// Base returns the PCB's current address (memory or I/O port).
func (p *PCB) Base() uint32 { return p.base }

// MemMapped reports whether the PCB has been relocated into memory.
func (p *PCB) MemMapped() bool { return p.memMapped }

// gateArrayIntr is the interrupt path of a board without an 80186 (the
// 3472's 8086): the gate array raises INTR while an enabled status bit
// is pending (the same status/mask pairs as the 3483's INT0 input) and
// hands the CPU its single vector on acknowledge (3472: 20h, the only
// vector the firmware sets, E000:2B5E) [C]. The handler clears the
// status bits itself.
type gateArrayIntr struct{ b *Board }

// INTR implements cpu.Interrupts.
func (g gateArrayIntr) INTR() bool { return g.b.PCB.Int0 != nil && g.b.PCB.Int0() }

// Ack implements cpu.Interrupts.
func (g gateArrayIntr) Ack() uint8 { return g.b.L.Vector }
