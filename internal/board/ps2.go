// Copyright 2026 by moshix. All rights reserved.

package board

// ps2Port is one of the system gate array's two PS/2-style serial ports
// (keyboard at 5840:0006/0008, auxiliary at 5840:0010/0012) [C].
//
// Register layout, from POST tests 12/13 (C000:B1B2-B4A0):
//
//	ctl  (port+0)  bit 7 receive hold/enable, bit 6 data line out,
//	               bit 5 clock line out, bits 2-3 set in POST (0x8C) [L]
//	data (port+2)  received frame without its start bit: data bits 0-7,
//	               parity bit 8, stop bit 9; writing FFFF re-arms [C];
//	               bit 10 written also drives the data line [C]
//
// The receiver samples the data line on every falling clock edge, so a
// frame the CPU bit-bangs onto its own lines (the POST loopback) is
// received like one from the device: after 11 bits the frame >> 1 is
// latched and the port's interrupt status bit is raised.
type ps2Port struct {
	g        *GA
	ctl, dat uint32 // register offsets in the system gate array
	// irq raises the port's interrupt status bit
	irq   func()
	frame uint16
	nbits int
	// dev is the device on the cable (nil: nothing attached)
	dev *Keyboard
	// rxFull: a received frame waits in the data register until the
	// firmware re-arms the port (data = FFFF)
	rxFull bool
	// busy counts down the cycles of the frame on the line; txActive
	// tells a transmission to the device from a reception
	busy     int
	txActive bool
	txByte   uint8
	// think counts down the device's processing time after a command
	// before it may answer (ps2ThinkCycles)
	think int
}

// frameCycles is one serial frame on the keyboard line (11 bits at
// about 10 kHz).
const ps2FrameCycles = CPUHz / 1000

// ps2ThinkCycles is how long the device takes to process a command
// before its answer starts (a few ms on a real keyboard). The 3472's send
// routine (E000:E7B3) polls for the end of its own transmission and then
// reads the data register for the line acknowledgement (E000:E832); an
// answer that arrived meanwhile would have been re-armed to FFFF by the
// receive interrupt (E000:E92D) and the send counted as failed [C].
const ps2ThinkCycles = 3 * ps2FrameCycles

// PS/2 control bits.
const (
	psHold  = 0x80
	psData  = 0x40
	psClock = 0x20
	psSend  = 0x08 // transmit request (D000:3116)
	psDone  = 0x04 // R: transmission done; W: receive enabled [C]
	// psDataDrive is the data register bit that also drives the data line
	psDataDrive = 0x0400
)

func newPS2Port(g *GA, ctl, dat uint32, irq func()) *ps2Port {
	p := &ps2Port{g: g, ctl: ctl, dat: dat, irq: irq}
	g.onWrite[ctl] = func(old, v, mask uint16) uint16 {
		if old&psClock != 0 && v&psClock == 0 { // falling clock edge
			p.clockIn(v&psData != 0)
		}
		// hardware transmitter (D000:3116): ctl bit 3, the byte in the
		// data register, then ctl = 0 starts the frame [C]
		if old&psSend != 0 && v == 0 && p.busy == 0 {
			p.txByte = uint8(g.W(dat))
			p.txActive = true
			p.busy = ps2FrameCycles
		}
		return v
	}
	// reading ctl returns the line states: the data line is driven by
	// ctl bit 6 or data register bit 10 (POST test 14, C000:B534) [C]
	g.onRead[ctl] = func(cur uint16) uint16 {
		if g.W(dat)&psDataDrive != 0 {
			cur |= psData
		}
		return cur
	}
	g.onWrite[dat] = func(old, v, mask uint16) uint16 {
		p.frame, p.nbits = 0, 0 // re-arm the receiver
		if v == 0xFFFF {
			p.rxFull = false
		}
		return v
	}
	return p
}

// clockIn shifts one received bit in, LSB first.
func (p *ps2Port) clockIn(bit bool) {
	if bit {
		p.frame |= 1 << p.nbits
	}
	p.nbits++
	if p.nbits == 11 {
		p.latch(p.frame)
	}
}

// latch stores a complete 11-bit frame (start, 8 data, parity, stop) and
// raises the interrupt.
func (p *ps2Port) latch(frame uint16) {
	p.g.SetW(p.dat, frame>>1&0x3FF)
	p.frame, p.nbits = 0, 0
	p.rxFull = true
	p.irq()
}

// tick advances the line by n cycles: it finishes a transmission to the
// device (done bit, data register 0 = acknowledged by the line [C]) and
// delivers the device's next byte once the receiver is enabled (ctl bit
// 2, set by the re-arm D000:3288) and empty.
func (p *ps2Port) tick(n int) {
	if p.busy > 0 {
		if p.busy -= n; p.busy > 0 {
			return
		}
		p.busy = 0
		if p.txActive {
			p.txActive = false
			p.g.SetW(p.ctl, p.g.W(p.ctl)|psDone)
			p.g.SetW(p.dat, 0)
			if p.dev != nil {
				p.dev.Command(p.txByte)
				p.think = ps2ThinkCycles
			}
			return
		}
		if b, ok := p.dev.next(); ok {
			p.receive(b)
		}
		return
	}
	if p.think > 0 {
		p.think -= n
		return
	}
	if p.dev == nil || p.rxFull || p.g.W(p.ctl) != psDone || !p.dev.pending() {
		return
	}
	p.busy = ps2FrameCycles // the device starts sending its next byte
}

// receive delivers a byte from the attached device as a complete frame.
func (p *ps2Port) receive(b uint8) {
	f := uint16(b) << 1 // start bit 0
	if parityEven(b) {
		f |= 1 << 9 // odd parity
	}
	f |= 1 << 10 // stop bit
	p.latch(f)
}

// parityEven reports whether b has an even number of one bits.
func parityEven(b uint8) bool {
	n := 0
	for ; b != 0; b &= b - 1 {
		n++
	}
	return n%2 == 0
}
