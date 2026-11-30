// Copyright 2026 by moshix. All rights reserved.

package controller

import "ibm3483/internal/tn3270"

// Buffer layout of the terminal [L]: the OIA occupies the first row of
// buffer addresses (0 .. cols-1) and the presentation space follows, so
// host cell i is at buffer address cols + i (D000:2F43 places the
// cursor at row (AC - 0x4F - [004A]) / cols, i.e. address 0x50 is row 0,
// column 0 at 80 columns).
func screenAddr(cols, i int) int { return cols + i }

// sync brings the terminal's buffer up to date with the host screen: it
// writes only the cells whose character or extended attribute changed
// (as runs of WRITE DATA after a LOAD ADDRESS COUNTER), then the OIA,
// then puts the address counter (the terminal's cursor) at the host's
// cursor.
func (c *Controller) sync() {
	scr := c.host.Screen()
	if scr.Alarms != c.lastAlarms {
		c.lastAlarms = scr.Alarms
		c.alarm = true // sounds with the next POLL
	}
	if scr.Changes == c.lastChg && c.shadow != nil {
		return
	}
	c.lastChg = scr.Changes
	n := scr.Rows * scr.Cols
	if c.shadow == nil || scr.Rows != c.rows || scr.Cols != c.cols {
		if c.shadow != nil && scr.Cols != c.cols {
			// a new screen format (Erase/Write Alternate): reformat the
			// terminal first
			c.cmd(cmdLoadCtl, lcrFor(scr.Cols))
		}
		c.rows, c.cols = scr.Rows, scr.Cols
		c.shadow = make([]int32, n)
		for i := range c.shadow {
			c.shadow[i] = -1
		}
		c.oia = nil
	}
	chars := make([]uint8, n)
	eabs := make([]uint8, n)
	for i, cell := range scr.Cells[:n] {
		chars[i], eabs[i] = c.cellCodes(cell)
	}
	c.writeRuns(chars, eabs)
	c.writeOIA(scr)
	// the cursor: the terminal shows it at its address counter
	a := screenAddr(scr.Cols, scr.Cursor)
	c.cmd(cmdLoadACHi, uint8(a>>8))
	c.cmd(cmdLoadACLo, uint8(a))
}

// cellCodes returns the buffer code and EAB of a host cell.
func (c *Controller) cellCodes(cell tn3270.Cell) (uint8, uint8) {
	if cell.IsFA {
		return faCG(cell.FA), eab(cell.Ext, cell.FA)
	}
	if cell.CharExt.CharSet == tn3270.CharSetGE {
		ch, bank := geCode(cell.Char)
		return ch, eab(cell.Ext, cell.FA) | bank
	}
	return toCG(c.host.Rune(cell.Char)), eab(cell.Ext, cell.FA)
}

// writeRuns writes the changed characters, then the changed EABs, each
// as runs of consecutive addresses.
func (c *Controller) writeRuns(chars, eabs []uint8) {
	n := len(chars)
	// characters
	for i := 0; i < n; {
		if c.shadow[i] >= 0 && uint8(c.shadow[i]) == chars[i] {
			i++
			continue
		}
		j := i
		for j < n && (c.shadow[j] < 0 || uint8(c.shadow[j]) != chars[j]) {
			j++
		}
		c.write(0, screenAddr(c.cols, i), chars[i:j])
		for k := i; k < j; k++ {
			c.shadow[k] = c.shadow[k]&^0xFF | int32(chars[k])
			if c.shadow[k] < 0 {
				c.shadow[k] = int32(chars[k]) | 0x10000 // EAB still unknown
			}
		}
		i = j
	}
	// extended attributes
	eabOf := func(k int) int32 {
		if c.shadow[k]&0x10000 != 0 {
			return -1
		}
		return c.shadow[k] >> 8 & 0xFF
	}
	for i := 0; i < n; {
		if eabOf(i) == int32(eabs[i]) {
			i++
			continue
		}
		j := i
		for j < n && eabOf(j) != int32(eabs[j]) {
			j++
		}
		c.write(featEAB, screenAddr(c.cols, i), eabs[i:j])
		for k := i; k < j; k++ {
			c.shadow[k] = c.shadow[k]&0xFF | int32(eabs[k])<<8
		}
		i = j
	}
}

// write loads the address counter (of the regen buffer, or of the EAB
// with feat = featEAB) and writes data from there.
func (c *Controller) write(feat uint8, addr int, data []uint8) {
	c.cmd(cmdLoadACHi|feat, uint8(addr>>8))
	c.cmd(cmdLoadACLo|feat, uint8(addr))
	c.cmd(cmdWriteData|feat, data...)
}

// Status-line (OIA) symbols. Buffer codes C0-FF are the terminal's OIA
// glyphs; the meanings below were read off the 3483's and the 3472's
// font (both have the same glyphs there) and match the codes oec, an
// open-source 3174 replacement, writes to a real 3483 [C].
const (
	oiaReady     = 0xFC // "4" in a box: attached to a 3274/3174
	oiaOnlineA   = 0xFD // underlined "A": online, CUT mode
	oiaMyJob     = 0xFF // a person in a box: an LU-LU session is up
	oiaX         = 0xF6 // the big X: input inhibited
	oiaClockL    = 0xF4 // left half of the clock (time wait)
	oiaClockR    = 0xF5 // right half of the clock
	oiaArrowL    = 0xF8 // <- (with oiaOperator: "go elsewhere")
	oiaArrowR    = 0xD8 // ->
	oiaOperator  = 0xDB // the operator (a stick figure): operator error
	oiaInsert    = 0xD3 // the insert-mode caret
	oiaCommCheck = 0xF0 // the lightning bolt: communication check
)

// oiaCodes returns the OIA line as buffer codes: the readiness and
// connection indicators (columns 0-2, SSCP at 3), the input-inhibited
// message area from column 8 and the insert indicator at column 51, as
// a 3274 shows them. Nothing is written past column 78, so the line
// stays within the 79 usable columns.
func oiaCodes(scr tn3270.ScreenState, cols int) []uint8 {
	line := make([]uint8, cols)
	for i := range line {
		line[i] = cgSpace
	}
	// put writes buffer codes from col on, clipped to column 78; text
	// converts a string to buffer codes for it.
	put := func(col int, codes ...uint8) {
		for _, c := range codes {
			if col < len(line) && col < 79 {
				line[col] = c
			}
			col++
		}
	}
	text := func(s string) []uint8 {
		var codes []uint8
		for _, r := range s {
			codes = append(codes, toCG(r))
		}
		return codes
	}
	// sym prefixes buffer codes to more codes (for "X" + a message).
	sym := func(first []uint8, rest ...uint8) []uint8 { return append(first, rest...) }
	connected := scr.Conn == tn3270.StateTN3270 || scr.Conn == tn3270.StateTN3270E
	if connected {
		put(0, oiaReady, oiaOnlineA)
		if scr.SSCP {
			put(3, text("SSCP")...)
		} else {
			put(2, oiaMyJob)
		}
	}
	switch scr.Lock {
	case tn3270.LockSystem:
		put(8, sym([]uint8{oiaX}, text(" SYSTEM")...)...)
	case tn3270.LockClock:
		put(8, oiaX, cgSpace, oiaClockL, oiaClockR)
	case tn3270.LockWrongPlace:
		put(8, oiaX, cgSpace, oiaArrowL, oiaOperator, oiaArrowR)
	case tn3270.LockNumeric:
		put(8, sym([]uint8{oiaX, cgSpace, oiaOperator}, text("NUM")...)...)
	case tn3270.LockTooMuch:
		put(8, sym([]uint8{oiaX, cgSpace, oiaOperator}, text(">")...)...)
	case tn3270.LockMinusFunction:
		put(8, sym([]uint8{oiaX}, text(" -f")...)...)
	case tn3270.LockNotConnected:
		put(8, oiaX, cgSpace, oiaCommCheck)
	}
	if scr.Insert {
		put(51, oiaInsert)
	}
	return line
}

// writeOIA writes the status line when it changed.
func (c *Controller) writeOIA(scr tn3270.ScreenState) {
	codes := oiaCodes(scr, scr.Cols)
	if c.oia != nil && string(c.oia) == string(codes) {
		return
	}
	c.oia = codes
	c.write(0, 0, codes)
	// the status line in blue, like a 3279's (an attribute 0 is black)
	attrs := make([]uint8, len(codes))
	for i := range attrs {
		attrs[i] = colBlue << 3
	}
	c.write(featEAB, 0, attrs)
}
