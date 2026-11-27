// Copyright 2026 by moshix. All rights reserved.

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
	// in its font), the attribute byte and flags (cellField, cellHidden,
	// cellNormal, cellBright)
	Cells []byte
}

// CellBytes is the size of one cell in Screen.Cells.
const CellBytes = 3

// Cell flags (third byte of a cell).
const (
	cellField  = 0x01 // a field attribute position (shown blank) [L]
	cellHidden = 0x02 // part of a non-display field (passwords) [G]
	// On the 3472's own panels (Setup, logo) the field attribute's
	// intensify bit decides the brightness: Setup marks the chosen option
	// of each line only by moving it (FA C0 -> CA/CB, colour byte 38
	// unchanged) [C]. Host screens carry no such flag: the control unit
	// gives intensified fields their colour instead.
	cellNormal = 0x04 // panel cell of a normal-intensity field
	cellBright = 0x08 // panel cell of an intensified field
)

// faIntensified reports a 3270 field attribute whose display bits (3-2)
// are 10: intensified (00 and 01 are normal, 11 non-display).
func faIntensified(fa uint8) bool { return fa&0x0C == 0x08 }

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

// geometry returns the displayed host rows and columns, falling back to
// 24x80 while the firmware has not set them yet.
func (b *Board) geometry() (rows, cols int) {
	rows, cols = int(b.mem[b.L.Rows]), int(b.mem[b.L.Cols])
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
	addrs, logo := b.rowAddrs(rows, cols)
	panel := b.L.WalkDisplayList && b.localPage() // the 3472's own panels
	var inherit, inheritFA uint8
	for _, row := range addrs[:rows] {
		if row == blankRow {
			continue
		}
		for c := 0; c < cols; c++ {
			a := (row + 2*uint32(c)) & 0xFFFFF
			if b.mem[a]&0xC0 == 0xC0 {
				inherit, inheritFA = b.mem[a+1], b.mem[a]
			}
		}
	}
	put := func(row int, buf uint32) {
		// the status row's fields start there (Setup's title row: F8)
		statusFA := uint8(0)
		for c := 0; c < cols; c++ {
			i := (row*cols + c) * CellBytes
			if buf == blankRow { // a row the display list blanks
				dst[i], dst[i+1], dst[i+2] = 0, 0, 0
				continue
			}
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
			if panel && ch&0xC0 != 0xC0 {
				fa := inheritFA
				if row == rows {
					fa = statusFA
				}
				if faIntensified(fa) {
					fl |= cellBright
				} else {
					fl |= cellNormal
				}
			} else if ch&0xC0 == 0xC0 && row == rows {
				statusFA = ch
			}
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
			dst[i], dst[i+1], dst[i+2] = ch, at, fl
		}
	}
	for r, a := range addrs {
		put(r, a)
	}
	s := Screen{Rows: total, Cols: cols, CellWidth: b.L.CellWidth, Cells: dst}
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
	if cur != 0xFFFF && b.Video.W(vidCtl)&0x80 != 0 && !logo {
		s.CursorRow = int(cur>>8) - int(b.mem[b.L.CurOrgRow])
		s.CursorCol = int(cur&0xFF) - int(b.mem[b.L.CurOrgCol])
		s.CursorOn = s.CursorRow >= 0 && s.CursorRow < rows &&
			s.CursorCol >= 0 && s.CursorCol < cols
	}
	return s
}

// blankRow marks a screen row the display list leaves blank.
const blankRow = ^uint32(0)

// rowAddrs returns the addresses of the shown screen rows, the status
// row (OIA) last, and whether the 3483's logo/Setup page is shown.
func (b *Board) rowAddrs(rows, cols int) (addrs []uint32, logo bool) {
	addrs = make([]uint32, rows+1)
	if b.L.WalkDisplayList && b.localPage() {
		b.walkDisplayList(addrs)
		return addrs, false
	}
	buf := b.displayBase()
	logo = b.L.LogoBuf != 0 && buf == b.L.LogoBuf
	if logo {
		// the logo and Setup page is laid out from its first row (Setup:
		// title at 07000, rule at 070A0, "F3=Exit" at 07E60, F000:6319);
		// its status row is the local buffer's
		for r := 0; r < rows; r++ {
			addrs[r] = buf + 2*uint32(cols*r)
		}
		addrs[rows] = b.L.LocalBuf
		return addrs, true
	}
	// host page: row 0 of the buffer is the OIA, the screen rows follow
	for r := 0; r < rows; r++ {
		addrs[r] = buf + 2*uint32(cols*(r+1))
	}
	addrs[rows] = buf
	return addrs, false
}

// walkDisplayList fills addrs (screen rows, then the status row) the way
// the video gate array scans the screen: from the display list, whose
// first displayed row is entry 62, the next ones below it [C]
// (E000:B022 builds it):
//
//   - the row's word address W = (A byte 0 & 7F) << 8 | B byte 0, at
//     physical 2*W; A byte 0 bit 7 blanks the row;
//   - the 3472 shows its pages at 07A00 (W 3D00 + row*cols: the logo,
//     Setup and local screens, and the host screen the firmware copies
//     there from the regen buffer, E000:AE03) and the status row at
//     095F0 (W 4AF8, E000:B37F); blank rows point at W 4B7C;
//   - below the screen rows come blank separator rows, then the status
//     row: the first entry under them that is not blank.
func (b *Board) walkDisplayList(addrs []uint32) {
	rows := len(addrs) - 1
	entry := func(i int) uint32 {
		a := b.mem[b.L.DisplayListA+4*uint32(i)]
		if a&0x80 != 0 {
			return blankRow
		}
		w := uint32(a&0x7F)<<8 | uint32(b.mem[b.L.DisplayListB+4*uint32(i)])
		return 2 * w
	}
	for r := 0; r < rows; r++ {
		addrs[r] = blankRow
		if i := dlFirst - r; i >= 0 {
			addrs[r] = entry(i)
		}
	}
	addrs[rows] = blankRow
	for i := dlFirst - rows; i >= 0; i-- {
		if a := entry(i); a != blankRow {
			addrs[rows] = a
			break
		}
	}
}

// dlFirst is the display list entry of the first displayed row (as on
// the 3483, dlFirstB); entry 63 above it is not shown: during the logo it
// holds no screen row [L].
const dlFirst = 62

// The 3472's screen state [C]: [0xA6C] is 3 for the power-on logo, 2 for
// other local screens and 0 for the host's; [0x9B0] is 0x92 while Test /
// Setup runs, whose panels are written into the regen buffer
// (E000:8977, cs:8CE8 -> 0C00:0000).
const (
	var3472Local = 0x00A6C
	var3472State = 0x009B0
	stateTest    = 0x92
)

// localPage reports whether the 3472 shows one of its own pages (from the
// display list) rather than the host's or Setup's screen in the regen
// buffer. The host page's display list does not hold its first row and
// OIA where the walk could find them [L], so host screens keep the
// regen layout.
func (b *Board) localPage() bool {
	return b.mem[var3472Local] != 0 && b.mem[var3472State] != stateTest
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
		return b.L.LocalBuf
	}
	if b.L.ScreenOwner != 0 {
		switch b.mem[b.L.ScreenOwner] {
		case ownerLogo, ownerSetup:
			return b.L.LogoBuf
		}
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
			// the cell's dots (Layout.CellWidth, FontShift), moved to
			// the top of the word: bit 15 is the leftmost dot
			w := b.L.CellWidth
			row := (uint16(bb)<<8 | uint16(a)) >> b.L.FontShift & (1<<w - 1) << (16 - w)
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
	if b.L.FixedPalette {
		return palette3279
	}
	var p [16][3]uint8
	for i := uint32(0); i < 16; i++ {
		for k, base := range []uint32{0x50, 0x60, 0x40} { // R, G, B
			v := b.Video.regs[base+i]
			p[i][k] = v | v>>6 // scale 0-FC to 0-FF
		}
	}
	return p
}

// palette3279 is the colour set of a terminal without palette registers
// (3472): the 3483 firmware's default palette (ROM file 0x15F8, as
// Palette reads it after POST) [C for the 3483; G that the 3472's colour
// monitor shows the same 3279 colours]. The 3472 ROM supports colour: its
// regen buffer has the same character + EAB cells as the 3483's, and IBM
// sold it with a 14-inch colour monitor (model FC) beside the green and
// amber ones. The browser offers phosphor shades for the monochrome ones.
var palette3279 = func() (p [16][3]uint8) {
	base := [8][3]uint8{
		{24, 24, 24},    // 0 black
		{56, 24, 255},   // 1 blue
		{219, 24, 24},   // 2 red
		{231, 24, 255},  // 3 pink
		{195, 223, 113}, // 4 green
		{182, 227, 255}, // 5 turquoise
		{255, 219, 85},  // 6 yellow
		{255, 231, 255}, // 7 white
	}
	for i := range p {
		p[i] = base[i&7]
	}
	return p
}()

// ColorIndex is the palette index of a cell attribute: the EAB colour,
// bits 3-5 (3279 code) [C]. The OIA and cleared cells use 24 (green).
func ColorIndex(attr uint8) int { return int(attr>>3) & 7 }
