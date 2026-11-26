package board

// The display, as the firmware sets it up (see MEMORY.md):
//
//   - Cells are words in RAM, the character (3270 buffer code, also the
//     glyph index) in the even byte and the attribute in the odd byte.
//     The status line (OIA) is the buffer row at 01000; host row r,
//     column c is at 01000 + 2*(cols*(r+1) + c) [C] (cleared with 2410
//     at D000:48F8; the cursor arithmetic at D000:2FB5 agrees).
//   - The video gate array walks a display list of row start addresses
//     at 50108/50508 (C000:7EFB); after boot it shows the host rows and
//     then the OIA at the bottom, which is what ScreenTo composes [L].
//   - The geometry is in the firmware's variables: rows at 2000:0056,
//     columns at 2000:0058, cursor origin at 2000:005A/005C [C].
//   - The font is decompressed at boot (D000:98FC, D000:7A3E) into
//     display memory: 512 glyphs of 32 scan lines, plane A at 40000 and
//     plane B at 48000, glyph = (attribute bit 0) << 8 | character [C].
//     A 9-dot row is B bits 6-0 followed by A bits 7-6.

// Screen is what the browser draws: the cells of the display, the cell
// geometry and the cursor.
type Screen struct {
	Rows, Cols            int
	CellWidth, CellHeight int // dots per cell, scan lines per row
	CursorRow, CursorCol  int
	CursorOn              bool
	// The cursor's look, as the firmware sets it from Setup (or a host's
	// Load Control Register): a reverse block or an underline on scan
	// lines CursorTop-CursorBottom, blinking or steady
	CursorBlock          bool
	CursorBlink          bool
	CursorTop, CursorBot int
	// Cells holds CellBytes bytes per cell: the character (glyph index
	// in its font), the attribute byte and flags (cellField, cellHidden)
	Cells []byte
}

// CellBytes is the size of one cell in Screen.Cells.
const CellBytes = 3

// Cell flags (third byte of a cell).
const (
	cellField  = 0x01 // a field attribute position (shown blank) [L]
	cellHidden = 0x02 // part of a non-display field (passwords) [G]
)

// Firmware variables and buffers used by the display.
const (
	varRows      = 0x20056
	varCols      = 0x20058
	varCurOrgRow = 0x2005A
	varCurOrgCol = 0x2005C
	screenBuf    = 0x01000        // local screens: buffer row 0 = OIA, rows follow
	hostBuf      = 0x0C000        // the coax regen buffer, same layout
	logoBuf      = 0x07000        // the IBM logo screen, same layout
	dlFirstB     = 0x50504 + 4*62 // display list B entry of the first row
	// varScreenOwner says whose screen is shown (displayBase)
	varScreenOwner = 0x207B8
	ownerSetup     = 2
	ownerLogo      = 3
	fontA          = 0x40000
	fontB          = 0x48000
	glyphBytes     = 0x20
	glyphCount     = 512
)

// Video gate array registers used for display.
const (
	vidCellH  = 0x0A // low byte: scan lines per row - 1 [C]
	vidCursor = 0x10 // cursor: high byte origin+row, low origin+col; FFFF off [L]
	vidCtl    = 0x1C // bit 7 cursor shown, bit 6 block (reverse), bit 5 blink [C]
	vidShape  = 0x16 // cursor scan lines: low byte first, high byte last [C]
	vidMode2  = 0x1A // bit 4: online, the display shows the host buffer [L]
)

// cellWidth is the width of a character cell in dots (the font is 9
// dots wide) [C].
const cellWidth = 9

// geometry returns the displayed host rows and columns, falling back to
// 24x80 while the firmware has not set them yet.
func (b *Board) geometry() (rows, cols int) {
	rows, cols = int(b.mem[varRows]), int(b.mem[varCols])
	if rows < 1 || rows > 62 || (cols != 80 && cols != 132) {
		return 24, 80
	}
	return rows, cols
}

// ScreenTo decodes the screen into dst (reused when large enough): the
// host rows, then the OIA as the last row.
func (b *Board) ScreenTo(dst []byte) Screen {
	rows, cols := b.geometry()
	total := rows + 1
	n := total * cols * CellBytes
	if cap(dst) < n {
		dst = make([]byte, n)
	}
	dst = dst[:n]
	// A cell whose attribute byte is 00 shows in the attribute of the
	// field attribute before it (the firmware's Setup panels write their
	// text that way: F8 08, C3 B0, C0 38 ... then 00s) [C]; like a 3270
	// field this wraps around from the end of the screen: the pre-scan
	// finds the last field attribute of the screen for the first cells.
	// A field attribute with display bits 0C makes its field non-display
	// (Setup: the "Sessions will be terminated" prompt and unavailable
	// choices follow FC/FD until needed, F000:6319) [C].
	buf := b.displayBase()
	var inherit, inheritFA uint8
	first := uint32(1) // host page: screen rows start after the OIA row
	if buf == logoBuf {
		first = 0
	}
	for r := 0; r < rows; r++ {
		row := buf + 2*uint32(cols*(r+int(first)))
		for c := 0; c < cols; c++ {
			a := (row + 2*uint32(c)) & 0xFFFFF
			if b.mem[a]&0xC0 == 0xC0 {
				inherit, inheritFA = b.mem[a+1], b.mem[a]
			}
		}
	}
	put := func(row int, buf uint32) {
		for c := 0; c < cols; c++ {
			a := (buf + 2*uint32(c)) & 0xFFFFF
			ch, at := b.mem[a], b.mem[a+1]
			nonDisplay := false
			if row < rows {
				if ch&0xC0 == 0xC0 {
					inherit, inheritFA = at, ch
				} else {
					if at == 0 {
						at = inherit
					}
					nonDisplay = inheritFA&0x0C == 0x0C
				}
			}
			var fl uint8
			if nonDisplay {
				fl |= cellHidden
			}
			if ch&0xC0 == 0xC0 && row < rows { // field attribute (F000:5A28)
				fl |= cellField
			}
			if ColorIndex(at) == 0 && row < rows {
				// colour 0 is black: a non-display field (the control unit
				// writes it for passwords), hidden from copying too
				fl |= cellHidden
			}
			i := (row*cols + c) * CellBytes
			dst[i], dst[i+1], dst[i+2] = ch, at, fl
		}
	}
	if buf == logoBuf {
		// the logo and Setup page is laid out from its first row (Setup:
		// title at 07000, rule at 070A0, "F3=Exit" at 07E60, F000:6319);
		// its status row is the local buffer's
		for r := 0; r < rows; r++ {
			put(r, buf+2*uint32(cols*r))
		}
		put(rows, screenBuf)
	} else {
		for r := 0; r < rows; r++ {
			put(r, buf+2*uint32(cols*(r+1)))
		}
		put(rows, buf)
	}
	s := Screen{Rows: total, Cols: cols, CellWidth: cellWidth, Cells: dst}
	s.CellHeight = int(b.Video.W(vidCellH)&0xFF) + 1
	if s.CellHeight < 8 || s.CellHeight > 32 {
		s.CellHeight = 19
	}
	ctl := b.Video.W(vidCtl)
	shape := b.Video.W(vidShape)
	s.CursorBlock = ctl&0x40 != 0
	s.CursorBlink = ctl&0x20 != 0
	s.CursorTop, s.CursorBot = int(shape&0x1F), int(shape>>8&0x1F)
	if s.CursorBot < s.CursorTop || s.CursorBot >= s.CellHeight {
		s.CursorTop, s.CursorBot = s.CellHeight-2, s.CellHeight-1
	}
	cur := b.Video.W(vidCursor)
	if cur != 0xFFFF && b.Video.W(vidCtl)&0x80 != 0 && buf != logoBuf {
		s.CursorRow = int(cur>>8) - int(b.mem[varCurOrgRow])
		s.CursorCol = int(cur&0xFF) - int(b.mem[varCurOrgCol])
		s.CursorOn = s.CursorRow >= 0 && s.CursorRow < rows &&
			s.CursorCol >= 0 && s.CursorCol < cols
	}
	return s
}

// displayBase returns where the shown screen starts (its OIA row). The
// display list holds word addresses from 01000 (the local buffer); bit 0
// of an entry's second B byte (50505 for the first row) moves the row to
// another page [L], chosen by the screen's owner, [2000:07B8] [C]
// (5800:001A bit 4 is set whenever the owner is not the logo,
// D000:49F4):
//
//   - owner 3 (the IBM logo, C000:D3E0) and 2 (Setup, F000:6319):
//     01000 + 0x6000 = 07000, the page both are drawn on;
//   - otherwise (the host): 01000 + 0xB000 = 0C000, the regen buffer the
//     coax writes.
func (b *Board) displayBase() uint32 {
	if b.mem[b.L.DisplayListB+4*62+1]&1 == 0 {
		return screenBuf
	}
	switch b.mem[varScreenOwner] {
	case ownerLogo, ownerSetup:
		return logoBuf
	}
	return b.L.Regen
}

// FontBytes is the size of the font in the browser's format.
const FontBytes = 0x8000

// Font returns the glyphs in the browser's format (as in ../ibm3486):
// two fonts of 256 glyphs, 32 scan lines each; in each 16 KB font the
// left 8 dots of glyph c, line y are at c*32+y and the right 8 dots at
// 0x2000+c*32+y, bit 7 leftmost. Font 2 (at 0x4000) holds glyphs
// 256-511, selected by attribute bit 0.
func (b *Board) Font() []byte {
	out := make([]byte, FontBytes)
	for g := 0; g < glyphCount; g++ {
		base := (g >> 8) * 0x4000
		c := g & 0xFF
		for y := 0; y < 32; y++ {
			a := b.mem[b.L.FontWin+uint32(g*glyphBytes+y)]
			bb := b.mem[b.L.FontWin+fontPlane+uint32(g*glyphBytes+y)]
			// dots 0-6 from plane B bits 6-0, dots 7-8 from A bits 7-6
			row := uint16(bb&0x7F)<<9 | uint16(a&0xC0)<<1
			out[base+c*32+y] = uint8(row >> 8)
			out[base+0x2000+c*32+y] = uint8(row)
		}
	}
	return out
}

// ScreenText returns the text of the cells, one string per row, for
// copying: field attributes and non-display cells become spaces; glyphs
// of the second font become their box-drawing characters (others spaces).
func ScreenText(cells []byte, cols int) []string {
	if cols <= 0 {
		return nil
	}
	n := len(cells) / CellBytes
	rows := make([]string, 0, n/cols)
	line := make([]rune, cols)
	for r := 0; r*cols < n; r++ {
		for c := 0; c < cols; c++ {
			i := (r*cols + c) * CellBytes
			ru := cgRunes[cells[i]]
			if cells[i+1]&1 != 0 { // second font bank: line drawing
				ru = ' '
				if br, ok := bank2Runes[cells[i]]; ok {
					ru = br
				}
			}
			if cells[i+2]&(cellField|cellHidden) != 0 {
				ru = ' '
			}
			line[c] = ru
		}
		rows = append(rows, string(line))
	}
	return rows
}

// Palette returns the 16 display colours as RGB from the video gate
// array's three intensity tables, 0-FC each (C000:F13E): +40 blue, +50
// red, +60 green [C]. Read that way the default set (ROM file 0x15F8)
// is the 3279 colour order the EAB uses: 0 black, 1 blue, 2 red,
// 3 pink, 4 green, 5 turquoise, 6 yellow, 7 white.
func (b *Board) Palette() [16][3]uint8 {
	var p [16][3]uint8
	for i := uint32(0); i < 16; i++ {
		for k, base := range []uint32{0x50, 0x60, 0x40} { // R, G, B
			v := b.Video.regs[base+i]
			p[i][k] = v | v>>6 // scale 0-FC to 0-FF
		}
	}
	return p
}

// ColorIndex is the palette index of a cell attribute: the EAB colour,
// bits 3-5 (3279 code) [C]. The OIA and cleared cells use 24 (green).
func ColorIndex(attr uint8) int { return int(attr>>3) & 7 }
