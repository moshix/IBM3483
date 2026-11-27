// Copyright 2026 by moshix. All rights reserved.

package controller

import (
	"ibm3483/internal/board"
	"ibm3483/internal/tn3270"
)

// Buffer codes the control unit uses.
const (
	cgNull  = 0x00
	cgSpace = 0x10
	cgQuery = 0x18 // '?' for characters the terminal cannot show
)

// toCG returns the buffer code of a character.
func toCG(r rune) uint8 {
	if r == 0 {
		return cgNull
	}
	if c, ok := board.CGChars[r]; ok {
		return c
	}
	return cgQuery
}

// faCG encodes a 3270 field attribute for the regen buffer: bits 7-6
// set mark a field attribute (the firmware tests (byte & C0) == C0,
// F000:5A28); the low six bits are the 3270 FA (protected 20, numeric
// 10, display 0C, MDT 01) [L].
func faCG(fa byte) uint8 { return 0xC0 | fa&0x3F }

// eab encodes a cell's extended attributes for the regen buffer's
// attribute byte, which the terminal's display uses as it is [C]:
// bits 5-3 colour (3279 code: 1 blue, 2 red, 3 pink, 4 green,
// 5 turquoise, 6 yellow, 7 white; 0 would be black, invisible), bits
// 7-6 highlighting (01 blink, 10 reverse, 11 underscore) [G]. A cell
// without an explicit colour gets the 3279 base colour of its field:
// unprotected green, unprotected intensified red, protected blue,
// protected intensified white.
func eab(x tn3270.ExtAttr, fa byte) uint8 {
	var v uint8
	switch x.Highlight {
	case tn3270.HighlightBlink:
		v = 0x40
	case tn3270.HighlightReverse:
		v = 0x80
	case tn3270.HighlightUnderscore:
		v = 0xC0
	}
	if fa&tn3270.FADisplay == tn3270.FANonDisplay {
		// a non-display field (passwords): colour 0 draws black on
		// black, so what is typed there is never shown
		return colNone
	}
	col := baseColour(fa)
	if x.Fg >= tn3270.ColorBlue && x.Fg <= tn3270.ColorWhite {
		col = x.Fg - 0xF0
	}
	return v | col<<3
}

// 3279 colour codes (colNone: invisible, for non-display fields).
const (
	colNone  = 0
	colBlue  = 1
	colRed   = 2
	colGreen = 4
	colWhite = 7
)

// baseColour is the 3279 base colour of a field attribute.
func baseColour(fa byte) uint8 {
	prot := fa&tn3270.FAProtected != 0
	intens := fa&tn3270.FADisplay == tn3270.FAIntensified
	switch {
	case prot && intens:
		return colWhite
	case prot:
		return colBlue
	case intens:
		return colRed
	}
	return colGreen
}

// Graphic escape (GE) characters come from the APL character set. The
// host's box drawing (APL code page 310) is drawn with the terminal's
// second font bank, which holds the line-drawing glyphs; an attribute
// with bit 0 set selects that bank, as for the IBM logo (attribute 39)
// [C]. Glyph positions read off the font (cmd/probe, bank 1).
var aplBox = map[byte]rune{
	0x85: '│', 0xA2: '─', 0xC5: '┌', 0xD5: '┐', 0xC4: '└', 0xD4: '┘',
	0xC6: '├', 0xD6: '┤', 0xC7: '┴', 0xD7: '┬', 0xD3: '┼',
}

// fontBank2 is the attribute bit that selects the second font bank.
const fontBank2 = 0x01

// geCode returns the buffer code and attribute bits of a graphic escape
// character: a box piece from the second font bank, or '?'.
func geCode(e byte) (uint8, uint8) {
	if r, ok := aplBox[e]; ok {
		return board.BoxGlyphs[r], fontBank2
	}
	return cgQuery, 0
}
