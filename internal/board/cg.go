// Copyright 2026 by moshix. All rights reserved.

package board

// The terminal's character set is the 3270 character-generator ("buffer")
// code, not EBCDIC: the control unit translates every character it
// writes. The table below was read off the 3483's own font (glyph g of
// the first bank shows character g; rendered from display memory with
// cmd/probe) [C]. Rows 4-7 hold accented letters; where two glyphs look
// alike the first is used. C0-FF are status-line (OIA) symbols.
var CGChars = func() map[rune]uint8 {
	m := map[rune]uint8{
		'>': 0x08, '<': 0x09, '[': 0x0A, ']': 0x0B, ')': 0x0C, '(': 0x0D, '}': 0x0E, '{': 0x0F,
		' ': 0x10, '=': 0x11, '\'': 0x12, '"': 0x13, '/': 0x14, '\\': 0x15, '|': 0x16, '¦': 0x17,
		'?': 0x18, '!': 0x19, '$': 0x1A, '¢': 0x1B, '£': 0x1C, '¥': 0x1D, '₧': 0x1E, '¤': 0x1F,
		'ß': 0x2A, '§': 0x2B, '#': 0x2C, '@': 0x2D, '%': 0x2E, '_': 0x2F,
		'&': 0x30, '-': 0x31, '.': 0x32, ',': 0x33, ':': 0x34, '+': 0x35, '¬': 0x36, '¯': 0x37,
		'°': 0x38, '^': 0x3A, '~': 0x3B, '¨': 0x3C, '`': 0x3D, '´': 0x3E, '¸': 0x3F,
		'à': 0x40, 'è': 0x41, 'ì': 0x42, 'ò': 0x43, 'ù': 0x44, 'ã': 0x45, 'õ': 0x46, 'ÿ': 0x47,
		'é': 0x4A, 'ç': 0x4F,
		'ä': 0x50, 'ë': 0x51, 'ï': 0x52, 'ö': 0x53, 'ü': 0x54, 'â': 0x55, 'ê': 0x56, 'î': 0x57,
		'ô': 0x58, 'û': 0x59, 'á': 0x5A, 'í': 0x5C, 'ó': 0x5D, 'ú': 0x5E, 'ñ': 0x5F,
		'À': 0x60, 'È': 0x61, 'Ì': 0x62, 'Ò': 0x63, 'Ù': 0x64, 'Ã': 0x65, 'Õ': 0x66,
		'Ä': 0x70, 'Ë': 0x71, 'Ï': 0x72, 'Ö': 0x73, 'Ü': 0x74, 'Â': 0x75, 'Ê': 0x76, 'Î': 0x77,
		'Ô': 0x78, 'Û': 0x79, 'Á': 0x7A, 'É': 0x7B, 'Í': 0x7C, 'Ó': 0x7D, 'Ú': 0x7E, 'Ñ': 0x7F,
		'æ': 0x9A, 'ø': 0x9B, 'å': 0x9C, 'Æ': 0xBA, 'Ø': 0xBB, 'Å': 0xBC, 'Ç': 0xBD,
		';': 0xBE, '*': 0xBF,
	}
	for i := 0; i < 10; i++ {
		m[rune('0'+i)] = uint8(0x20 + i)
	}
	for i := 0; i < 26; i++ {
		m[rune('a'+i)] = uint8(0x80 + i)
		m[rune('A'+i)] = uint8(0xA0 + i)
	}
	return m
}()

// cgRunes maps a buffer code back to its character (for copying text);
// unknown codes copy as spaces.
var cgRunes = func() [256]rune {
	var t [256]rune
	for i := range t {
		t[i] = ' '
	}
	for r, c := range CGChars {
		if t[c] == ' ' || r < t[c] { // the plainer of two look-alikes
			t[c] = r
		}
	}
	t[0x10] = ' '
	return t
}()

// BoxGlyphs maps a box-drawing character to its glyph in the second font
// bank (attribute bit 0), read off the 3483's font [C].
var BoxGlyphs = map[rune]uint8{
	'│': 0x5F, '─': 0xB9, '┌': 0x8C, '┐': 0x9C, '└': 0x8B, '┘': 0x9B,
	'├': 0x8D, '┤': 0x8E, '┴': 0xB8, '┬': 0x9D, '┼': 0x6F,
}

// bank2Runes maps second-bank glyphs back to characters for copying.
var bank2Runes = func() map[uint8]rune {
	m := map[uint8]rune{}
	for r, g := range BoxGlyphs {
		m[g] = r
	}
	return m
}()
