// Copyright 2026 by moshix. All rights reserved.

package tn3270

// screen.go is the presentation space: the character buffer, the field
// attributes and the extended attributes, plus the field navigation the
// orders and the keyboard share (next/previous unprotected field, field
// bounds).

// ExtAttr holds the extended attributes of a cell or a field. Zero means
// "default" (for a cell: inherit from its field).
type ExtAttr struct {
	Fg        byte // foreground colour, ColorBlue..ColorWhite (0xF1-0xF7)
	Bg        byte // background colour
	Highlight byte // HighlightBlink/Reverse/Underscore/Intensify
	CharSet   byte // CharSetGE (0xF1) for graphic-escape characters
}

// set stores one attribute pair (SFE/SA/MF type, value); unknown types
// are ignored.
func (x *ExtAttr) set(typ, val byte) {
	switch typ {
	case xaHighlight:
		x.Highlight = val
	case xaForeground:
		x.Fg = val
	case xaCharSet:
		x.CharSet = val
	case xaBackground:
		x.Bg = val
	}
}

// get returns the value of attribute type typ.
func (x ExtAttr) get(typ byte) byte {
	switch typ {
	case xaHighlight:
		return x.Highlight
	case xaForeground:
		return x.Fg
	case xaCharSet:
		return x.CharSet
	case xaBackground:
		return x.Bg
	}
	return 0
}

// over returns x with every default (zero) attribute taken from field.
func (x ExtAttr) over(field ExtAttr) ExtAttr {
	if x.Fg == 0 {
		x.Fg = field.Fg
	}
	if x.Bg == 0 {
		x.Bg = field.Bg
	}
	if x.Highlight == 0 {
		x.Highlight = field.Highlight
	}
	if x.CharSet == 0 {
		x.CharSet = field.CharSet
	}
	return x
}

// cell is one buffer position. At a field attribute position ch is unused
// and ext holds the field's extended attributes; elsewhere ext holds the
// character attributes set with SA (zero = inherit from the field).
type cell struct {
	ch   byte
	fa   byte // FA (low six bits) when isFA
	isFA bool
	ext  ExtAttr
}

// screen is the 3270 buffer. rows/cols is the current size, one of the
// default size (Erase/Write) and the alternate size (Erase/Write
// Alternate).
type screen struct {
	rows, cols       int
	defRows, defCols int
	altRows, altCols int
	cells            []cell
	cursor           int
	alt              bool // the alternate size is in effect
}

func newScreen(defRows, defCols, altRows, altCols int) *screen {
	s := &screen{defRows: defRows, defCols: defCols, altRows: altRows, altCols: altCols}
	s.erase(false)
	return s
}

// size is the number of buffer positions.
func (s *screen) size() int { return s.rows * s.cols }

// inc / dec step a buffer address with wrap-around.
func (s *screen) inc(a int) int { return (a + 1) % s.size() }
func (s *screen) dec(a int) int { return (a + s.size() - 1) % s.size() }

// valid reports whether a is inside the buffer.
func (s *screen) valid(a int) bool { return a >= 0 && a < s.size() }

// erase clears the buffer to nulls with no fields, in the default or the
// alternate size, and homes the cursor.
func (s *screen) erase(alt bool) {
	s.alt = alt
	if alt {
		s.rows, s.cols = s.altRows, s.altCols
	} else {
		s.rows, s.cols = s.defRows, s.defCols
	}
	s.cells = make([]cell, s.rows*s.cols)
	s.cursor = 0
}

// formatted reports whether the buffer holds at least one field.
func (s *screen) formatted() bool {
	for i := range s.cells {
		if s.cells[i].isFA {
			return true
		}
	}
	return false
}

// fieldStart returns the address of the field attribute that governs a
// (a itself when it is an FA), or -1 on an unformatted screen. Fields wrap
// from the end of the buffer to its start, so the search does too.
func (s *screen) fieldStart(a int) int {
	n := s.size()
	for i := 0; i < n; i++ {
		p := (a - i + n) % n
		if s.cells[p].isFA {
			return p
		}
	}
	return -1
}

// fieldFA returns the FA governing a and whether the screen is formatted.
func (s *screen) fieldFA(a int) (byte, bool) {
	p := s.fieldStart(a)
	if p < 0 {
		return 0, false
	}
	return s.cells[p].fa, true
}

// protectedAt reports whether a is an FA or lies in a protected field.
// On an unformatted screen every position is unprotected.
func (s *screen) protectedAt(a int) bool {
	if s.cells[a].isFA {
		return true
	}
	fa, ok := s.fieldFA(a)
	return ok && faProtected(fa)
}

// fieldEnd returns the last data position of the field holding a (the
// position before the next FA). On an unformatted screen it is the last
// buffer position.
func (s *screen) fieldEnd(a int) int {
	if s.fieldStart(a) < 0 {
		return s.size() - 1
	}
	p := a
	for {
		n := s.inc(p)
		if s.cells[n].isFA {
			return p
		}
		p = n
	}
}

// nextUnprotected returns the first data position of the next unprotected
// field after a (the FA at a itself counts), or 0 when there is none.
// Like a 3274 it skips an unprotected FA immediately followed by another
// FA (a zero-length field).
func (s *screen) nextUnprotected(a int) int {
	next := a
	for {
		p := next
		next = s.inc(next)
		if s.cells[p].isFA && !faProtected(s.cells[p].fa) && !s.cells[next].isFA {
			return next
		}
		if next == a {
			return 0
		}
	}
}

// prevUnprotected implements Back Tab: the start of the current
// unprotected field when the cursor is inside it past its first position,
// otherwise the start of the previous unprotected field; 0 when there is
// none.
func (s *screen) prevUnprotected(a int) int {
	p := s.dec(a)
	if s.cells[p].isFA { // the cursor is on a field's first position
		p = s.dec(p)
	}
	start := p
	for {
		n := s.inc(p)
		if s.cells[p].isFA && !faProtected(s.cells[p].fa) && !s.cells[n].isFA {
			return n
		}
		p = s.dec(p)
		if p == start {
			return 0
		}
	}
}

// home returns the Home position: the first unprotected field's first
// data position, or 0.
func (s *screen) home() int {
	if !s.formatted() {
		return 0
	}
	return s.nextUnprotected(s.size() - 1)
}

// setMDT sets the modified data tag of the field holding a.
func (s *screen) setMDT(a int) {
	if p := s.fieldStart(a); p >= 0 {
		s.cells[p].fa |= FAMDT
	}
}

// resetAllMDT clears every modified data tag (WCC reset MDT).
func (s *screen) resetAllMDT() {
	for i := range s.cells {
		if s.cells[i].isFA {
			s.cells[i].fa &^= FAMDT
		}
	}
}

// putChar stores a data character with its character attributes; a field
// attribute at a is overwritten (the field disappears), as on a 3274.
func (s *screen) putChar(a int, ch byte, ext ExtAttr) {
	s.cells[a] = cell{ch: ch, ext: ext}
}

// putFA starts a field at a.
func (s *screen) putFA(a int, fa byte, ext ExtAttr) {
	s.cells[a] = cell{fa: fa & faMask, isFA: true, ext: ext}
}

// eraseUnprotected nulls every unprotected data position and clears the
// MDTs of the unprotected fields (Erase All Unprotected, Erase Input).
// It returns false on an unformatted screen (nothing done).
func (s *screen) eraseUnprotected() bool {
	if !s.formatted() {
		return false
	}
	fa := s.cells[s.fieldStart(s.size()-1)].fa
	for i := range s.cells {
		c := &s.cells[i]
		if c.isFA {
			if !faProtected(c.fa) {
				c.fa &^= FAMDT
			}
			fa = c.fa
			continue
		}
		if !faProtected(fa) {
			c.ch = ebcNull
			c.ext = ExtAttr{}
		}
	}
	return true
}
