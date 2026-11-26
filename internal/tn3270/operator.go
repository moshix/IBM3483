// Copyright 2026 by moshix. All rights reserved.

package tn3270

// operator.go is the keyboard side of the emulated 3274: in CUT mode the
// terminal only reports keystrokes, and the control unit types them into
// fields, enforces the field rules, moves the cursor, locks the keyboard
// and builds the inbound records. The controller calls these methods from
// its own goroutine; they share Client.mu with the network reader.

import (
	"fmt"
	"strconv"
	"strings"
)

// LockReason is why the keyboard is inhibited (the "X" indicators of the
// operator information area).
type LockReason int

const (
	LockNone          LockReason = iota
	LockNotConnected             // no host session
	LockSystem                   // X SYSTEM: the host holds the keyboard
	LockClock                    // X clock: waiting for the host after an AID
	LockWrongPlace               // X <-*->: input in a protected field or on an FA
	LockNumeric                  // X NUM: non-numeric input in a numeric field
	LockTooMuch                  // X ->|: insert into a full field
	LockMinusFunction            // X -f: the function is not available
)

// String returns a short OIA-style name.
func (l LockReason) String() string {
	switch l {
	case LockNone:
		return "none"
	case LockNotConnected:
		return "X NOT CONNECTED"
	case LockSystem:
		return "X SYSTEM"
	case LockClock:
		return "X CLOCK"
	case LockWrongPlace:
		return "X WRONG PLACE"
	case LockNumeric:
		return "X NUM"
	case LockTooMuch:
		return "X TOO MUCH"
	case LockMinusFunction:
		return "X -F"
	}
	return "LockReason(" + strconv.Itoa(int(l)) + ")"
}

// ConnState is the state of the host connection.
type ConnState int

const (
	StateDisconnected ConnState = iota
	StateNegotiating            // connected, telnet negotiation in progress
	StateTN3270                 // classic TN3270 (RFC 1576)
	StateTN3270E                // TN3270E (RFC 2355)
)

// Cell is one buffer position as the controller sees it.
type Cell struct {
	Char byte // EBCDIC character (0 at a field attribute position)
	IsFA bool // this position holds a field attribute
	// FA is the field attribute (FAProtected, FANumeric, FADisplay bits,
	// FAMDT; graphic-conversion bits stripped): this position's own FA
	// when IsFA, else the FA of the field the cell belongs to (0 on an
	// unformatted screen).
	FA byte
	// Ext is the effective extended attributes: the cell's own (SA) where
	// set, else its field's (SFE/MF). At an FA it is the field's.
	Ext ExtAttr
	// CharExt is the cell's own character attributes only (SA, GE).
	CharExt ExtAttr
}

// ScreenState is a snapshot of the presentation space and the OIA.
type ScreenState struct {
	Rows, Cols int
	Cursor     int  // buffer address of the cursor (row*Cols + col)
	Alternate  bool // the alternate screen size is in effect
	Formatted  bool // the screen has fields
	Cells      []Cell

	Lock       LockReason
	Insert     bool
	Conn       ConnState
	SSCP       bool   // SSCP-LU mode (TN3270E before a BIND)
	Alarms     uint64 // alarms requested so far by the host's WCC
	Changes    uint64 // change counter: differs whenever anything changed
	PendingAID byte   // AID of the outstanding inbound (0x60 = none)
	HostError  string // last data-stream error seen (debugging)
}

// lockReason computes the OIA lock; c.mu must be held. An operator error
// shows first (it needs Reset), then the host locks.
func (c *Client) lockReason() LockReason {
	s := c.sess
	switch {
	case s.opErr != LockNone:
		return s.opErr
	case c.connState() == StateDisconnected:
		return LockNotConnected
	case s.lockClock:
		return LockClock
	case s.lockSystem, s.awaitingFirst:
		return LockSystem
	}
	return LockNone
}

// Screen returns a snapshot of the screen and the keyboard state.
func (c *Client) Screen() ScreenState {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.sess
	sc := s.sc
	st := ScreenState{
		Rows: sc.rows, Cols: sc.cols, Cursor: sc.cursor, Alternate: sc.alt,
		Cells:      make([]Cell, sc.size()),
		Lock:       c.lockReason(),
		Insert:     s.insert,
		Conn:       c.connState(),
		SSCP:       s.sscp,
		Alarms:     s.alarms,
		Changes:    c.changes.Load(),
		PendingAID: s.aid,
		HostError:  s.lastHostError,
	}
	// One pass in buffer order, carrying the governing field along; it
	// starts with the field that wraps around from the end of the buffer.
	fieldAt := sc.fieldStart(sc.size() - 1)
	st.Formatted = fieldAt >= 0
	var fa byte
	var fext ExtAttr
	if fieldAt >= 0 {
		fa, fext = sc.cells[fieldAt].fa, sc.cells[fieldAt].ext
	}
	for i, c := range sc.cells {
		if c.isFA {
			fa, fext = c.fa, c.ext
			st.Cells[i] = Cell{IsFA: true, FA: fa, Ext: fext}
			continue
		}
		st.Cells[i] = Cell{Char: c.ch, FA: fa, Ext: c.ext.over(fext), CharExt: c.ext}
	}
	return st
}

// ScreenText returns the screen as text, one line per row: field
// attributes, nulls and nondisplay fields show as blanks.
func (c *Client) ScreenText() string {
	st := c.Screen()
	c.mu.Lock()
	cmap := c.sess.cmap
	c.mu.Unlock()
	var b strings.Builder
	for r := 0; r < st.Rows; r++ {
		for col := 0; col < st.Cols; col++ {
			cell := st.Cells[r*st.Cols+col]
			switch {
			case cell.IsFA, cell.Char == ebcNull, faNonDisplay(cell.FA):
				b.WriteByte(' ')
			default:
				rn := cmap.toLocalRune(cell.Char)
				if rn < 0x20 || (rn >= 0x7F && rn < 0xA0) {
					rn = ' ' // other control characters
				}
				b.WriteRune(rn)
			}
		}
		if r < st.Rows-1 {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// withLock runs fn under the lock when a session is attached, then
// reports a change. A panic in fn ends the session instead of the
// process. It returns fn's result (false when not connected or on a
// panic).
func (c *Client) withLock(fn func() bool) (ok bool) {
	c.mu.Lock()
	if c.st == nil {
		c.mu.Unlock()
		return false
	}
	func() {
		defer func() {
			if r := recover(); r != nil {
				c.fault = fmt.Errorf("tn3270: recovered from panic in operator action: %v", r)
				c.closeConn()
				ok = false
			}
		}()
		ok = fn()
	}()
	c.mu.Unlock()
	c.changed()
	return ok
}

// inputAllowed reports whether keyboard input is accepted now.
func (c *Client) inputAllowed() bool { return c.lockReason() == LockNone }

// operatorError inhibits input with reason r (cleared by Reset).
func (c *Client) operatorError(r LockReason) bool {
	c.sess.opErr = r
	return false
}

// numericOK lists what a numeric field accepts (the 3278 numeric lock):
// digits, period and minus sign; DUP and Field Mark come in as keys.
func numericOK(r rune) bool {
	return (r >= '0' && r <= '9') || r == '.' || r == '-'
}

// TypeChar types r at the cursor like a 3274: it must be in an
// unprotected field (else X WRONG PLACE), numeric fields take digits, '.'
// and '-' only (else X NUM), insert mode needs a null in the field to
// shift into (else X TOO MUCH). The field's MDT is set and the cursor
// advances, skipping to the next unprotected field at the field end when
// the next field is autoskip. It returns false when the character was not
// accepted (a locked keyboard, an operator error, or a character the code
// page cannot represent).
func (c *Client) TypeChar(r rune) bool {
	return c.withLock(func() bool {
		if !c.inputAllowed() || r < 0x20 {
			return false
		}
		e := c.sess.cmap.toRemoteRune(r)
		if c.sess.cmap.toLocalRune(e) != r {
			return false // not in this code page
		}
		sc := c.sess.sc
		if fa, ok := sc.fieldFA(sc.cursor); ok && !sc.protectedAt(sc.cursor) &&
			faNumeric(fa) && !numericOK(r) {
			return c.operatorError(LockNumeric)
		}
		return c.typeEBCDIC(e)
	})
}

// typeEBCDIC stores one EBCDIC byte at the cursor (shared by TypeChar,
// Dup and FieldMark); c.mu must be held and input allowed.
func (c *Client) typeEBCDIC(e byte) bool {
	s := c.sess
	sc := s.sc
	a := sc.cursor
	if sc.protectedAt(a) {
		return c.operatorError(LockWrongPlace)
	}
	if s.insert {
		// Insert: shift from the cursor up to the first null in the
		// field one position right; no null means no room.
		end := sc.fieldEnd(a)
		null := -1
		for p := a; ; p = sc.inc(p) {
			if sc.cells[p].ch == ebcNull {
				null = p
				break
			}
			if p == end {
				break
			}
		}
		if null < 0 {
			return c.operatorError(LockTooMuch)
		}
		for p := null; p != a; {
			q := sc.dec(p)
			sc.cells[p].ch, sc.cells[p].ext = sc.cells[q].ch, sc.cells[q].ext
			p = q
		}
	}
	sc.cells[a].ch = e
	sc.cells[a].ext = ExtAttr{}
	sc.setMDT(a)
	// Advance: an autoskip FA sends the cursor on to the next unprotected
	// field; any other FA is stepped over.
	n := sc.inc(a)
	if c := sc.cells[n]; c.isFA && faSkip(c.fa) {
		n = sc.nextUnprotected(n)
	} else {
		for k := 0; sc.cells[n].isFA && k < sc.size(); k++ {
			n = sc.inc(n)
		}
	}
	sc.cursor = n
	return true
}

// keyAIDs maps key names to AIDs.
var keyAIDs = func() map[string]byte {
	m := map[string]byte{
		"Enter": aidEnter, "Clear": aidClear, "PA1": aidPA1,
		"PA2": aidPA2, "PA3": aidPA3, "SysReq": aidSysReq, "TestReq": aidSysReq,
	}
	for i, a := range pfAIDs {
		m["PF"+strconv.Itoa(i+1)] = a
	}
	return m
}()

// Key performs one keyboard function. AID keys: Enter, Clear, PF1-PF24,
// PA1-PA3, SysReq (also TestReq); Attn (telnet IAC IP). Editing: Reset,
// Insert (toggle), Delete, Backspace, EraseEOF, EraseInput, Dup,
// FieldMark, CursorSelect. Cursor: Tab, BackTab, Home, NewLine, Up, Down,
// Left, Right. It returns false when the key was not accepted (unknown
// name, locked keyboard, or an operator error it caused).
func (c *Client) Key(name string) bool {
	if aid, ok := keyAIDs[name]; ok {
		return c.withLock(func() bool { return c.aidKey(aid) })
	}
	return c.withLock(func() bool {
		s := c.sess
		sc := s.sc
		switch name {
		case "Attn":
			// works while locked: it interrupts the host
			return c.connState() != StateDisconnected && c.st.sendIP() == nil
		case "Reset":
			s.opErr = LockNone
			s.insert = false
			s.lockSystem = false // X clock stays: the host still owes a reply
			return true
		}
		if !c.inputAllowed() {
			return false
		}
		switch name {
		case "Tab":
			if sc.formatted() {
				sc.cursor = sc.nextUnprotected(sc.cursor)
			} else {
				sc.cursor = 0
			}
		case "BackTab":
			if sc.formatted() {
				sc.cursor = sc.prevUnprotected(sc.cursor)
			} else {
				sc.cursor = 0
			}
		case "Home":
			sc.cursor = sc.home()
		case "NewLine":
			// the start of the next row; on a formatted screen the first
			// unprotected position from there
			a := (sc.cursor/sc.cols + 1) % sc.rows * sc.cols
			if sc.formatted() && sc.protectedAt(a) {
				a = sc.nextUnprotected(a)
			}
			sc.cursor = a
		case "Up":
			sc.cursor = (sc.cursor - sc.cols + sc.size()) % sc.size()
		case "Down":
			sc.cursor = (sc.cursor + sc.cols) % sc.size()
		case "Left":
			sc.cursor = sc.dec(sc.cursor)
		case "Right":
			sc.cursor = sc.inc(sc.cursor)
		case "Insert":
			s.insert = !s.insert
		case "Delete":
			if sc.protectedAt(sc.cursor) {
				return c.operatorError(LockWrongPlace)
			}
			c.deleteAt(sc.cursor)
		case "Backspace":
			// destructive inside an unprotected field (left, then
			// delete); at a field start or outside fields only left
			a := sc.cursor
			p := sc.dec(a)
			if sc.protectedAt(a) || (sc.formatted() && sc.cells[p].isFA) {
				sc.cursor = p
				return true
			}
			sc.cursor = p
			c.deleteAt(p)
		case "EraseEOF":
			a := sc.cursor
			if sc.protectedAt(a) {
				return c.operatorError(LockWrongPlace)
			}
			end := sc.fieldEnd(a)
			for p := a; ; p = sc.inc(p) {
				sc.cells[p].ch, sc.cells[p].ext = ebcNull, ExtAttr{}
				if p == end {
					break
				}
			}
			sc.setMDT(a)
		case "EraseInput":
			if !sc.eraseUnprotected() {
				sc.cells = make([]cell, sc.size())
				sc.cursor = 0
			} else {
				sc.cursor = sc.home()
			}
		case "Dup":
			// DUP is stored, then the cursor tabs to the next field
			if !c.typeEBCDIC(ebcDup) {
				return false
			}
			if sc.formatted() && !sc.cells[sc.dec(sc.cursor)].isFA {
				sc.cursor = sc.nextUnprotected(sc.cursor)
			}
		case "FieldMark":
			return c.typeEBCDIC(ebcFM)
		case "CursorSelect":
			return c.cursorSelect()
		default:
			return false
		}
		return true
	})
}

// deleteAt removes the character at a from its field: the rest of the
// field shifts left and a null fills the end. The MDT is set.
func (c *Client) deleteAt(a int) {
	sc := c.sess.sc
	end := sc.fieldEnd(a)
	for p := a; p != end; {
		n := sc.inc(p)
		sc.cells[p].ch, sc.cells[p].ext = sc.cells[n].ch, sc.cells[n].ext
		p = n
	}
	sc.cells[end].ch, sc.cells[end].ext = ebcNull, ExtAttr{}
	sc.setMDT(a)
}

// cursorSelect is the selector-pen / Cursor Select key on a detectable
// field. The field's first character (its designator) decides: '?' becomes
// '>' with the MDT set, '>' becomes '?' with the MDT reset; '&' sets the
// MDT and sends Enter; a blank or null sets the MDT and sends the select
// AID (0x7E).
func (c *Client) cursorSelect() bool {
	sc := c.sess.sc
	p := sc.fieldStart(sc.cursor)
	if p < 0 || !faDetectable(sc.cells[p].fa) {
		return c.operatorError(LockWrongPlace)
	}
	d := sc.inc(p)
	switch sc.cells[d].ch {
	case ebcQuestion:
		sc.cells[d].ch = ebcGreater
		sc.cells[p].fa |= FAMDT
	case ebcGreater:
		sc.cells[d].ch = ebcQuestion
		sc.cells[p].fa &^= FAMDT
	case ebcAmp:
		sc.cells[p].fa |= FAMDT
		return c.aidKey(aidEnter)
	case ebcSpace, ebcNull:
		sc.cells[p].fa |= FAMDT
		return c.aidKey(aidSelectPen)
	default:
		return c.operatorError(LockWrongPlace)
	}
	return true
}

// aidKey sends an AID: Clear first erases the screen to its default size;
// the Read Modified record goes to the host (the AID alone for PA keys,
// Clear and SysReq) and the keyboard locks with X clock until the host
// restores it. Insert mode ends. c.mu must be held.
func (c *Client) aidKey(aid byte) bool {
	s := c.sess
	if !c.inputAllowed() {
		return false
	}
	if s.sscp {
		// SSCP-LU mode knows only Enter (send the typed text) and Clear
		switch aid {
		case aidClear:
			s.sc.erase(false)
			s.sscpStart = 0
			return true
		case aidEnter:
		default:
			return c.operatorError(LockMinusFunction)
		}
	}
	if aid == aidClear {
		s.sc.erase(false)
	}
	s.insert = false
	s.aid = aid
	s.lockClock = true
	s.send(s.readModified(aid, false))
	return true
}

// MoveCursor puts the cursor at row, col (0-based), as a 3274 does for a
// light-pen or cursor positioning; out-of-range positions are rejected.
func (c *Client) MoveCursor(row, col int) bool {
	return c.withLock(func() bool {
		sc := c.sess.sc
		if row < 0 || col < 0 || row >= sc.rows || col >= sc.cols {
			return false
		}
		sc.cursor = row*sc.cols + col
		return true
	})
}
