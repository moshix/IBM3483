// Copyright 2026 by moshix. All rights reserved.

package board

// Coax is the 3270 coax interface of the 3483 (coax gate array at
// 5810:0000). On the real board a microcoded coax chip decodes the
// control unit's commands itself, using per-command tables the firmware
// loads into RAM at 9A00-9FFF (D000:7042), and stores display data
// straight into RAM; the firmware only sees status bits and interrupts.
// This model implements the CUT command set at that level instead of
// running the microcode.
//
// Coax word format in the transmit/receive registers [C] (from the
// POST wrap test, C000:9E00-A4F0):
//
//	bit 15     odd parity over bits 0-14 (C000:A476)
//	bit 14     1 = command word, 0 = data word
//	bit 13     command: set on most commands; response: see pollResponse
//	bits 0-7   data byte, or command code (bits 0-4) plus feature
//	           address bits 6-7 (11 = extended attribute buffer, EAB)
//
// In wrap mode (control bit 12) a transmitted word loops back into the
// receiver and is executed as if the control unit had sent it; POST uses
// that to check LOAD AC, WRITE DATA, LOAD MASK, CLEAR and READ DATA.
//
// The chip's own registers are words in RAM at 50300 + 2*index, the index
// being the high byte of a command's microcode table entry [C] (e.g.
// POLL 0454: index 4 = 50308). The firmware keeps the answers to the
// READ commands there; the chip stores LOAD CONTROL / LOAD SECONDARY
// CONTROL data there and tells the firmware with a status bit.
type Coax struct {
	g *GA
	b *Board
	// pending is the command waiting for its data words (0 = none)
	pending uint8
	eab     bool // pending command addresses the EAB
	mask    uint8
	// pollAct holds the last POLL action bits (code bits 6-7)
	pollAct uint16
	// txWord returns the word the CPU last wrote to cxTx
	txWord func() uint16
	// Line receives words the terminal transmits outside wrap mode (to
	// the emulated control unit); nil = no cable.
	Line func(w uint16)
}

// Coax gate array registers (5810:xxxx).
const (
	cxCtl    = 0x00 // [C] bit 8 start transmit (C000:A2F4), bit 12 wrap mode
	cxCtl2   = 0x02 // [L] mode bits (0x80/0x81 in POST)
	cxAC     = 0x04 // [C] address counter, 13 bits
	cxEAC    = 0x06 // [C] EAB address counter, 12 bits
	cxRx     = 0x08 // [C] last received word
	cxTx     = 0x0A // [C] W: word to transmit; R: response word
	cxStat0  = 0x0C // [C] interrupt status, write 1 to clear
	cxEn0    = 0x0E // [L] interrupt enable for cxStat0
	cxDMACtl = 0x10 // [C] block engine control: bit 7 start/busy (dma)
	cxDMASeg = 0x12 // [G] block engine segment (F000:C365)
	cxDMASrc = 0x18 // [C] source / search address (offset)
	cxDMADst = 0x1A // [C] destination address (offset)
	cxDMACnt = 0x1C // [C] word count
	cxStat1  = 0x20 // [L] second interrupt status, write 1 to clear
	cxEn1    = 0x22 // [L] enable for cxStat1
)

// cxStat0 bits. The INT0 handler (F000:9560) runs one routine per bit
// from its table at F000:A824 (bit 15 first).
const (
	stDataWritten = 0x8000 // [C] display data stored; refresh (F000:9A45)
	stLoadCtl     = 0x4000 // [C] LOAD CONTROL REGISTER received (F000:9D67)
	stLoadSecCtl  = 0x2000 // [G] LOAD SECONDARY CONTROL received (F000:9FE4)
	stReset       = 0x0800 // [C] RESET received (C000:9F28)
	stClearDone   = 0x0400 // [C] CLEAR of the regen buffer done (C000:A3B5)
	stClearEAB    = 0x0200 // [C] CLEAR of the EAB done (C000:A3CB)
	stPollAck     = 0x0100 // [C] POLL/ACK received (C000:A29C, F000:A07B)
	stPollAction  = 0x0080 // [L] POLL alarm/click bits changed (F000:A0FA)
	stACLoaded    = 0x0020 // [L] address counter loaded: cursor update (F000:A3CE)
	stTick        = 0x0040 // [L] periodic tick: alarm length, typematic,
	//                          timeouts (F000:A1BE); raised every frame [G]
	stKeyboard = 0x0010 // [C] keyboard port frame received (ps2.go)
	st1Aux     = 0x8000 // [C] cxStat1: aux port frame received
)

// 3270 CUT command codes (bits 0-4 of a command word) [C]: the base
// microcode table at file 0x848 has an entry for each.
const (
	cmdPoll       = 0x01
	cmdReset      = 0x02
	cmdReadData   = 0x03
	cmdLoadACHi   = 0x04
	cmdReadACHi   = 0x05
	cmdClear      = 0x06
	cmdReadExtID  = 0x07
	cmdReadTermID = 0x09
	cmdLoadCtl    = 0x0A
	cmdReadMulti  = 0x0B
	cmdWriteData  = 0x0C
	cmdReadStatus = 0x0D
	cmdInsert     = 0x0E
	cmdSearchFwd  = 0x10
	cmdPollAck    = 0x11
	cmdSearchBwd  = 0x12
	cmdLoadACLo   = 0x14
	cmdReadACLo   = 0x15
	cmdLoadMask   = 0x16
	cmdLoadSecCtl = 0x1A
)

// The regen buffer [C]: one word per buffer address at 0C000 + 2*address,
// the character (3270 buffer code) in the low byte and the extended
// attribute (EAB) in the high byte, which the display uses as its
// attribute. The firmware clears 2000 words from 0C00:0000 (D000:CFEC)
// and reads the host fields there (F000:9EE4). Address 0 is the OIA row;
// the screen starts at address 0x50 (80 columns), matching the display
// list once the terminal is online (board/video.go).
const (
	regenBase = 0x0C000
	regenMask = 0x1FFF
	eabMask   = 0x0FFF
)

// Chip registers in RAM (50300 + 2*index) [C].
const (
	regPollStatus = 0x50308 // POLL status (index 4)
	regLoadCtl    = 0x5030A // LOAD CONTROL REGISTER data (index 5)
	regLoadSecCtl = 0x5030E // LOAD SECONDARY CONTROL data (index 7) [L]
	regStatus     = 0x50310 // READ STATUS answer (index 8)
	regTermID     = 0x5031A // READ TERMINAL ID answer (index 0D)
	regExtID      = 0x50328 // READ EXTENDED ID answer, 4 bytes (index 14)
)

// pollRespReg is the RAM word the firmware fills with the POLL status.
const pollRespReg = regPollStatus

// Offsets of the chip registers from Layout.CoaxRegs (3483: 50300,
// 3472: 20300) [C].
const (
	regPollStatusOff = regPollStatus - coaxRegs3483
	regLoadCtlOff    = regLoadCtl - coaxRegs3483
	regLoadSecCtlOff = regLoadSecCtl - coaxRegs3483
	regStatusOff     = regStatus - coaxRegs3483
	regTermIDOff     = regTermID - coaxRegs3483
	regExtIDOff      = regExtID - coaxRegs3483
	coaxRegs3483     = 0x50300
)

func newCoaxGA(b *Board) *GA {
	g := newGA(b, b.L.Coax)
	c := &Coax{g: g, b: b}
	b.CoaxIF = c
	w1c := func(old, v, mask uint16) uint16 { return old &^ (v & mask) }
	g.onWrite[cxStat0] = w1c
	g.onWrite[cxStat1] = w1c
	g.onWrite[cxCtl] = func(old, v, mask uint16) uint16 {
		// every write with bit 8 set sends the transmit register: the
		// second word of a pair is sent without clearing bit 8 first
		// (C000:A374)
		if v&0x0100 != 0 {
			c.transmit()
		}
		return v
	}
	// the transmit register reads back the chip's response word; keep
	// what the CPU writes separately so the response is not overwritten
	var tx uint16
	g.onWrite[cxTx] = func(old, v, mask uint16) uint16 {
		tx = v
		return old
	}
	c.txWord = func() uint16 { return tx }
	// the block engine runs to completion when started, so busy (bit 7)
	// never reads set
	g.onWrite[cxDMACtl] = func(old, v, mask uint16) uint16 {
		if v&dmaStart != 0 {
			c.dma(v)
		}
		return v &^ dmaStart
	}
	// 5810:0002 reads the last POLL action bits in bits 6-7 (bit 7
	// alarm, bit 6 key click) [L]
	g.onRead[cxCtl2] = func(cur uint16) uint16 { return cur&^0x00C0 | c.pollAct }
	g.SetW(cxTx, 0x2000)
	b.PCB.Int0 = func() bool {
		return g.W(cxStat0)&g.W(cxEn0) != 0 ||
			g.W(cxStat1)&g.W(cxEn1) != 0
	}
	return g
}

// transmit sends the word the CPU wrote to the transmit register.
func (c *Coax) transmit() {
	w := c.txWord()
	if c.g.W(cxCtl)&0x1000 != 0 { // wrap mode: loop back
		c.Receive(w)
		return
	}
	if c.Line != nil {
		c.Line(w)
	}
}

// Receive handles one word arriving from the control unit (or looped
// back in wrap mode).
func (c *Coax) Receive(w uint16) {
	c.g.SetW(cxRx, w)
	if w&0x4000 != 0 {
		c.command(uint8(w))
		return
	}
	c.data(uint8(w))
}

// command starts a command; commands with data wait for their data words.
func (c *Coax) command(code uint8) {
	c.eab = code&0xC0 == 0xC0
	c.pending = 0
	switch code & 0x1F {
	case cmdPoll:
		// POLL's bits 6-7 are action bits, not a feature address: they
		// reach the firmware as 5810:0002 bits 6-7 (bit 7 alarm, bit 6
		// key click) with status bit 7 (F000:A0FA) [L]
		c.eab = false
		if act := uint16(code & 0xC0); act != c.pollAct {
			c.pollAct = act
			c.setStat(stPollAction)
		}
		c.respond(c.pollResponse())
	case cmdPollAck:
		// the acknowledged status is consumed: until the firmware posts
		// the next one (D000:5B68, D000:5D1C) POLL answers "nothing
		// pending", so the control unit never sees a status twice [L]
		c.b.mem[c.b.L.CoaxRegs+regPollStatusOff], c.b.mem[c.b.L.CoaxRegs+regPollStatusOff+1] = 0, 0
		c.setStat(stPollAck)
		c.respond(ackWord)
	case cmdReset:
		c.setStat(stReset)
		c.respond(ackWord)
	case cmdReadData:
		// READ DATA returns the cell at the address counter and advances
		// it (C000:A1BC: 32 reads from 3E0 must leave AC at 400)
		c.respond(dataWord(c.read()))
		c.setAC(c.ac() + 1)
	case cmdReadMulti:
		// up to 32 cells, advancing the address counter [L]
		ws := make([]uint16, 0, 32)
		for i := 0; i < 32; i++ {
			ws = append(ws, dataWord(c.read()))
			c.setAC(c.ac() + 1)
		}
		c.respond(ws...)
	case cmdReadACHi:
		c.respond(dataWord(uint8(c.ac() >> 8)))
	case cmdReadACLo:
		c.respond(dataWord(uint8(c.ac())))
	case cmdReadTermID:
		c.respond(dataWord(c.b.mem[c.b.L.CoaxRegs+regTermIDOff]))
	case cmdReadExtID:
		ws := make([]uint16, 4)
		for i := range ws {
			ws[i] = dataWord(c.b.mem[c.b.L.CoaxRegs+regExtIDOff+uint32(i)])
		}
		c.respond(ws...)
	case cmdReadStatus:
		c.respond(dataWord(c.b.mem[c.b.L.CoaxRegs+regStatusOff]))
	case cmdLoadACHi, cmdLoadACLo, cmdWriteData, cmdLoadMask, cmdClear,
		cmdLoadCtl, cmdLoadSecCtl:
		c.pending = code & 0x1F
		c.respond(ackWord)
	default:
		c.respond(ackWord)
	}
}

// ackWord is the response to a command that returns no data [C]: POST
// expects 2000 after POLL/ACK even while the POLL status reads 0102
// (C000:A267), and after every LOAD/WRITE/CLEAR command.
const ackWord = 0x2000

// data handles a data word for the pending command.
func (c *Coax) data(d uint8) {
	switch c.pending {
	case cmdLoadACHi:
		c.setAC(c.ac()&0x00FF | uint16(d)<<8)
	case cmdLoadACLo:
		c.setAC(c.ac()&0xFF00 | uint16(d))
		// the firmware takes the cursor position from the address
		// counter when status bit 5 comes (F000:A3CE, D000:2F43) [L]
		if !c.eab {
			c.setStat(stACLoaded)
		}
	case cmdLoadMask:
		c.mask = d
	case cmdWriteData:
		// WRITE DATA stores each data word at the address counter and
		// advances it (C000:A040: 32 words move AC from 3E0 to 400)
		c.write(d)
		c.setAC(c.ac() + 1)
		if !c.eab {
			c.setStat(stDataWritten)
		}
	case cmdClear:
		// CLEAR fills the buffer with the pattern [L]
		c.clear(d)
		if c.eab {
			c.setStat(stClearEAB)
		} else {
			c.setStat(stClearDone)
		}
		c.pending = 0
	case cmdLoadCtl:
		// the firmware reads the word at 5030A and acts on the bits that
		// changed: screen format (bits 7-5), display/cursor inhibit,
		// cursor reverse and blink (F000:9D67) [C]
		c.b.mem[c.b.L.CoaxRegs+regLoadCtlOff] = d
		c.setStat(stLoadCtl)
		c.pending = 0
	case cmdLoadSecCtl:
		c.b.mem[c.b.L.CoaxRegs+regLoadSecCtlOff] = d
		c.setStat(stLoadSecCtl)
		c.pending = 0
	}
}

func (c *Coax) ac() uint16 {
	if c.eab {
		return c.g.W(cxEAC) & eabMask
	}
	return c.g.W(cxAC) & regenMask
}

func (c *Coax) setAC(v uint16) {
	if c.eab {
		c.g.SetW(cxEAC, v&eabMask)
	} else {
		c.g.SetW(cxAC, v&regenMask)
	}
}

// cell returns the RAM address of buffer address a: the character byte,
// or for the EAB the attribute byte (the odd byte) of the same word.
func (c *Coax) cell(a uint16) uint32 {
	if c.eab {
		return c.b.L.Regen + 2*uint32(a&eabMask) + 1
	}
	return c.b.L.Regen + 2*uint32(a&regenMask)
}

func (c *Coax) read() uint8       { return c.b.mem[c.cell(c.ac())] }
func (c *Coax) write(d uint8)     { c.b.mem[c.cell(c.ac())] = d }
func (c *Coax) setStat(s uint16)  { c.g.SetW(cxStat0, c.g.W(cxStat0)|s) }
func (c *Coax) setStat1(s uint16) { c.g.SetW(cxStat1, c.g.W(cxStat1)|s) }

// clear stores pattern d in every character (or, for the EAB, every
// attribute) byte of the buffer [G]: the exact range and the role of the
// mask register are not known yet.
func (c *Coax) clear(d uint8) {
	off := uint32(0)
	if c.eab {
		off = 1
	}
	for a := uint32(0); a <= regenMask; a++ {
		c.b.mem[c.b.L.Regen+2*a+off] = d
	}
}

// pollResponse builds the response to POLL from the status word the
// firmware keeps at 50308 [C]:
//
//	0000          nothing pending: the acknowledge word 2000 (TT/AR)
//	0100 | code   keystroke (D000:78C3); 0102 is the power-on reset
//	              status after RESET (D000:74B7)
//	00xx          other status (0001 after CLEAR, 0008 status changed)
//
// The response carries the low byte, with bit 13 set for the bit-8
// (keystroke-class) statuses: POST expects 0102 -> A002, 0001 -> 0001
// and 0000 -> 2000 (C000:9F4F, A17B, A24F).
func (c *Coax) pollResponse() uint16 {
	s := uint16(c.b.mem[c.b.L.CoaxRegs+regPollStatusOff]) | uint16(c.b.mem[c.b.L.CoaxRegs+regPollStatusOff+1])<<8
	if s == 0 {
		return ackWord
	}
	w := s & 0xFF
	if s&0x0100 != 0 {
		w |= 0x2000
	}
	return withParity(w)
}

// PollStatus decodes a POLL response word for the control unit: the
// firmware's status byte and whether it is keystroke-class (bit 8).
func PollStatus(w uint16) (status uint8, keyClass, none bool) {
	if w&0x7FFF == ackWord {
		return 0, false, true
	}
	return uint8(w), w&0x2000 != 0, false
}

// respond places the response words in the transmit/response register
// (the last one stays readable) and sends them to the control unit
// outside wrap mode.
func (c *Coax) respond(ws ...uint16) {
	for _, w := range ws {
		c.g.SetW(cxTx, w)
		if c.g.W(cxCtl)&0x1000 == 0 && c.Line != nil {
			c.Line(w)
		}
	}
}

// Tick raises the periodic tick status bit (once per video frame).
func (c *Coax) Tick() { c.setStat(stTick) }

// dataWord makes a data response word from a byte (READ DATA after CLEAR
// 00 must read 8000, C000:A1E8).
func dataWord(d uint8) uint16 { return withParity(uint16(d)) }

// withParity sets bit 15 so that bits 0-15 hold an odd number of ones.
func withParity(w uint16) uint16 {
	w &= 0x7FFF
	n := 0
	for v := w; v != 0; v &= v - 1 {
		n++
	}
	if n%2 == 0 {
		w |= 0x8000
	}
	return w
}

// Block engine control bits (5810:0010).
const (
	dmaStart    = 0x0080 // [C] start; reads 1 while busy
	dmaMode     = 0x0030 // [L] 00 move, 11 search backward, 01 forward [G]
	dmaCharOnly = 0x0008 // [L] move: copy only the low (character) byte
)

// dma runs the coax gate array's block engine, which the firmware uses
// to move and scan the regen buffer:
//
//   - move: copy count words from src to dst; with dmaCharOnly each
//     destination word gets the source's low byte and a zero high byte
//     (POST C000:C5D8: 38A0 x8 at C000 -> 00A0 x8 at 1000) [C];
//   - search backward: from src down by 2 until a byte with bits 7-6 set
//     (a 3270 field attribute) is found, leaving src there; when none is
//     found src ends at start - 2*count (C000:C699, F000:BB28) [C].
//
// Addresses are offsets in the segment held in 5810:0012 [G] (0 in POST).
func (c *Coax) dma(ctl uint16) {
	g := c.g
	var base uint32
	if c.b.L.DMASeg {
		base = uint32(g.W(cxDMASeg)) << 4
	}
	src, dst, n := g.W(cxDMASrc), g.W(cxDMADst), g.W(cxDMACnt)
	at := func(off uint16) uint32 { return (base + uint32(off)) & 0xFFFFF }
	switch ctl & dmaMode {
	case 0x00: // move
		for i := uint16(0); i < n; i++ {
			lo, hi := c.b.Read8(at(src)), c.b.Read8(at(src+1))
			if ctl&dmaCharOnly != 0 {
				hi = 0
			}
			c.b.Write8(at(dst), lo)
			c.b.Write8(at(dst+1), hi)
			src, dst = src+2, dst+2
		}
		g.SetW(cxDMASrc, src)
		g.SetW(cxDMADst, dst)
	case 0x30, 0x10: // search backward / forward
		step := uint16(0xFFFE)
		if ctl&dmaMode == 0x10 {
			step = 2
		}
		for i := uint16(0); i < n; i++ {
			if c.b.Read8(at(src))&0xC0 == 0xC0 {
				break
			}
			src += step
		}
		g.SetW(cxDMASrc, src)
	default:
		c.b.trace(c.b.L.Coax+cxDMACtl, true, uint8(ctl))
	}
}

// CoaxPort returns the terminal's coax port (for the control unit).
func (b *Board) CoaxPort() CoaxPort { return b.CoaxIF }

// CoaxPort is a terminal's coax port as the control unit drives it.
type CoaxPort interface {
	Exec(words ...uint16) []uint16
}

// Exec sends words from the control unit to the terminal, as on the
// cable, and returns the terminal's responses. It must not be used in
// wrap mode (POST); outside it the terminal answers every command.
//
// The terminal takes no part in line traffic until POST has passed: while
// the chip is in wrap mode (POST test 5 loops its own transmissions back
// into its receiver) a control unit's words must not reach it, or the
// test sees foreign words and POST stops with error 05 COM. A control
// unit polling that early gets no answer and keeps polling, as on a real
// cable.
func (c *Coax) Exec(words ...uint16) []uint16 {
	if !c.b.postPassed || c.g.W(cxCtl)&0x1000 != 0 {
		return nil
	}
	var out []uint16
	prev := c.Line
	c.Line = func(w uint16) { out = append(out, w) }
	for _, w := range words {
		c.Receive(w)
	}
	c.Line = prev
	return out
}

// Command builds a command word (bit 14) with parity; Data a data word.
func Command(code uint8) uint16 { return withParity(0x4000 | 0x2000 | uint16(code)) }

// Data builds a data word with parity.
func Data(d uint8) uint16 { return withParity(uint16(d)) }

// TerminalModel returns the 3270 model the terminal is set to in its own
// Setup, from the terminal ID the firmware keeps for READ TERMINAL ID
// (D000:72C0: model 2 -> 04, 3 -> 06, 4 -> 0E, 5 -> 0C) [C]. Before the
// firmware has set it up the answer is 2.
func (b *Board) TerminalModel() int {
	switch b.mem[b.L.CoaxRegs+regTermIDOff] & 0x0F {
	case 0x06:
		return 3
	case 0x0E:
		return 4
	case 0x0C:
		return 5
	}
	return 2
}
