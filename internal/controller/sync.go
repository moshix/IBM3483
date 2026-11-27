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

// oiaText returns the OIA line as text: the connection indicator and the
// keyboard state, as a 3274 shows them (kept within column 79).
func oiaText(scr tn3270.ScreenState, cols int) []rune {
	line := []rune(pad("", cols))
	put := func(col int, s string) {
		for i, r := range s {
			if col+i < len(line) && col+i < 79 {
				line[col+i] = r
			}
		}
	}
	if scr.Conn == tn3270.StateTN3270 || scr.Conn == tn3270.StateTN3270E {
		put(0, "4A")
		if scr.SSCP {
			put(3, "SSCP")
		}
	}
	switch scr.Lock {
	case tn3270.LockSystem:
		put(8, "X SYSTEM")
	case tn3270.LockClock:
		put(8, "X ( )")
	case tn3270.LockWrongPlace:
		put(8, "X <-S->")
	case tn3270.LockNumeric:
		put(8, "X NUM")
	case tn3270.LockTooMuch:
		put(8, "X S>")
	case tn3270.LockMinusFunction:
		put(8, "X -f")
	case tn3270.LockNotConnected:
		put(8, "X -[]")
	}
	if scr.Insert {
		put(51, "^")
	}
	return line
}

func pad(s string, n int) string {
	for len(s) < n {
		s += " "
	}
	return s
}

// writeOIA writes the status line when it changed.
func (c *Controller) writeOIA(scr tn3270.ScreenState) {
	text := oiaText(scr, scr.Cols)
	codes := make([]uint8, len(text))
	for i, r := range text {
		codes[i] = toCG(r)
	}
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
