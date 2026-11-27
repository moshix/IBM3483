// Copyright 2026 by moshix. All rights reserved.

package controller

import (
	"os"
	"strings"
	"testing"

	"ibm3483/internal/board"
	"ibm3483/internal/tn3270"
)

// fakeHost is a host session with a fixed screen.
type fakeHost struct {
	scr   tn3270.ScreenState
	typed []rune
	keys  []string
}

func (h *fakeHost) Screen() tn3270.ScreenState { return h.scr }
func (h *fakeHost) Rune(e byte) rune {
	// enough of CP037 for the tests: A-I, J-R, S-Z, 0-9, space
	switch {
	case e >= 0xC1 && e <= 0xC9:
		return rune('A' + e - 0xC1)
	case e >= 0xD1 && e <= 0xD9:
		return rune('J' + e - 0xD1)
	case e >= 0xE2 && e <= 0xE9:
		return rune('S' + e - 0xE2)
	case e >= 0xF0 && e <= 0xF9:
		return rune('0' + e - 0xF0)
	case e == 0x40:
		return ' '
	}
	return 0
}
func (h *fakeHost) TypeChar(r rune) bool { h.typed = append(h.typed, r); return true }
func (h *fakeHost) Key(n string) bool    { h.keys = append(h.keys, n); return true }

// bootTerminal powers a 3483 on with the default setup and runs POST.
func bootTerminal(t *testing.T) *board.Board {
	t.Helper()
	if _, err := os.Stat("../../ibm3483ROM.bin"); err != nil {
		t.Skip("ibm3483ROM.bin not found")
	}
	roms := os.DirFS("../..")
	b, err := board.New(&board.Model3483, roms)
	if err != nil {
		t.Fatal(err)
	}
	def, err := board.DefaultNVRAM(roms)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.LoadNVRAM(def); err != nil {
		t.Fatal(err)
	}
	b.Run(250_000_000) // POST takes about 57M cycles, set-up follows
	return b
}

// run runs the terminal and the controller together.
func run(b *board.Board, c *Controller, cycles int) {
	const chunk = board.CPUHz / 1000
	for done := 0; done < cycles; done += chunk {
		b.Run(chunk)
		c.Tick(chunk)
	}
}

// hostScreen builds a 24x80 screen with text at row r, column col.
func hostScreen(r, col int, text string) tn3270.ScreenState {
	s := tn3270.ScreenState{Rows: 24, Cols: 80, Cells: make([]tn3270.Cell, 24*80),
		Conn: tn3270.StateTN3270, Changes: 1}
	for i := range s.Cells {
		s.Cells[i].Char = 0x40
	}
	for i, ch := range text {
		var e byte
		switch {
		case ch >= 'A' && ch <= 'I':
			e = byte(0xC1 + ch - 'A')
		case ch >= 'J' && ch <= 'R':
			e = byte(0xD1 + ch - 'J')
		case ch >= 'S' && ch <= 'Z':
			e = byte(0xE2 + ch - 'S')
		default:
			e = 0x40
		}
		s.Cells[r*80+col+i].Char = e
	}
	return s
}

// TestBringUpAndShowScreen: the controller resets the terminal, sees its
// power-on reset, and the host text appears on the terminal's display.
func TestBringUpAndShowScreen(t *testing.T) {
	b := bootTerminal(t)
	h := &fakeHost{scr: hostScreen(5, 10, "HELLO COAX")}
	c := New(b.CoaxIF, h)
	run(b, c, 3*board.CPUHz)
	if !c.Online() {
		t.Fatal("terminal never came online (no power-on reset status)")
	}
	scr := b.ScreenTo(nil)
	text := board.ScreenText(scr.Cells, scr.Cols)
	t.Logf("screen %dx%d", scr.Rows, scr.Cols)
	for i, l := range text {
		t.Logf("%2d|%s|", i, l)
	}
	if len(text) < 6 || len(text[5]) < 20 || text[5][10:20] != "HELLO COAX" {
		t.Errorf("host text not on row 5")
	}
}

// TestPasswordFieldHidden: characters in a non-display field (a password)
// are not visible on the terminal and are left out of the copied text.
func TestPasswordFieldHidden(t *testing.T) {
	b := bootTerminal(t)
	s := hostScreen(5, 10, "VISIBLE")
	// row 5: a normal protected field for "VISIBLE" (without it the text
	// would belong to the screen's last field, the password field, as
	// 3270 fields wrap around)
	s.Cells[5*80+9] = tn3270.Cell{IsFA: true, FA: tn3270.FAProtected}
	// row 6: FA non-display unprotected at column 9, "SECRET" from 10
	s.Cells[6*80+9] = tn3270.Cell{IsFA: true, FA: tn3270.FANonDisplay}
	for i, e := range []byte{0xE2, 0xC5, 0xC3, 0xD9, 0xC5, 0xE3} {
		s.Cells[6*80+10+i] = tn3270.Cell{Char: e, FA: tn3270.FANonDisplay}
	}
	h := &fakeHost{scr: s}
	c := New(b.CoaxIF, h)
	run(b, c, 3*board.CPUHz)
	scr := b.ScreenTo(nil)
	text := board.ScreenText(scr.Cells, scr.Cols)
	if text[5][10:17] != "VISIBLE" {
		t.Errorf("normal text missing: %q", text[5][10:17])
	}
	if strings.Contains(text[6], "SECRET") {
		t.Errorf("password visible in copy text: %q", text[6])
	}
	for col := 10; col < 16; col++ {
		at := scr.Cells[(6*80+col)*board.CellBytes+1]
		if board.ColorIndex(at) != 0 {
			t.Errorf("password cell %d has colour %d, want 0 (black)", col, board.ColorIndex(at))
		}
	}
}

// TestAlarmAndClick: a host alarm (WCC) sounds the terminal's tone, and
// a key press makes a key click, both through the firmware.
func TestAlarmAndClick(t *testing.T) {
	b, c, h := onlineTerminal(t)
	clicks := b.Sound().Clicks
	press(b, c, 0x1C, false) // a
	if b.Sound().Clicks == clicks {
		t.Error("no key click for a key press")
	}
	h.scr.Alarms++
	h.scr.Changes++
	toneSeen := false
	for i := 0; i < 100 && !toneSeen; i++ {
		run(b, c, board.CPUHz/100)
		toneSeen = b.Sound().ToneOn
	}
	if !toneSeen {
		t.Error("host alarm did not sound the tone")
	}
	// the alarm ends by itself
	for i := 0; i < 300 && b.Sound().ToneOn; i++ {
		run(b, c, board.CPUHz/100)
	}
	if b.Sound().ToneOn {
		t.Error("alarm tone never stopped")
	}
}

// TestGraphicEscapeBoxes: box drawing sent with graphic escape (APL code
// page) is shown with the terminal's line-drawing glyphs (font bank 2),
// not as the CP037 letters of the same codes.
func TestGraphicEscapeBoxes(t *testing.T) {
	b := bootTerminal(t)
	s := hostScreen(0, 0, "")
	ge := func(i int, e byte) {
		s.Cells[i] = tn3270.Cell{Char: e, CharExt: tn3270.ExtAttr{CharSet: tn3270.CharSetGE}}
	}
	ge(2*80+5, 0xC5) // ┌
	ge(2*80+6, 0xA2) // ─
	ge(2*80+7, 0xD5) // ┐
	ge(3*80+5, 0x85) // │
	h := &fakeHost{scr: s}
	c := New(b.CoaxIF, h)
	run(b, c, 3*board.CPUHz)
	scr := b.ScreenTo(nil)
	want := map[int]uint8{2*80 + 5: 0x8C, 2*80 + 6: 0xB9, 2*80 + 7: 0x9C, 3*80 + 5: 0x5F}
	for i, g := range want {
		ch, at := scr.Cells[i*board.CellBytes], scr.Cells[i*board.CellBytes+1]
		if ch != g || at&1 == 0 {
			t.Errorf("cell %d: glyph %02X attr %02X, want glyph %02X in bank 2", i, ch, at, g)
		}
	}
}

// TestModel3FromSetup: a terminal set to model 3 in its setup reports
// model 3 (terminal ID 06) and shows 32 rows; a host screen of 32x80
// (Erase/Write Alternate) fits it.
func TestModel3FromSetup(t *testing.T) {
	if _, err := os.Stat("../../ibm3483ROM.bin"); err != nil {
		t.Skip("ibm3483ROM.bin not found")
	}
	roms := os.DirFS("../..")
	b, err := board.New(&board.Model3483, roms)
	if err != nil {
		t.Fatal(err)
	}
	def, _ := board.DefaultNVRAM(roms)
	b.LoadNVRAM(def)
	if err := b.SetConfigModel(3); err != nil {
		t.Fatal(err)
	}
	b.Run(250_000_000)
	if m := b.TerminalModel(); m != 3 {
		t.Fatalf("terminal model %d, want 3", m)
	}
	s := tn3270.ScreenState{Rows: 32, Cols: 80, Cells: make([]tn3270.Cell, 32*80),
		Conn: tn3270.StateTN3270, Changes: 1}
	for i := range s.Cells {
		s.Cells[i].Char = 0x40
	}
	for i, e := range []byte{0xD3, 0xC1, 0xE2, 0xE3} { // LAST
		s.Cells[31*80+i].Char = e
	}
	c := New(b.CoaxIF, &fakeHost{scr: s})
	run(b, c, 3*board.CPUHz)
	scr := b.ScreenTo(nil)
	if scr.Rows != 33 {
		t.Fatalf("screen %d rows, want 32 + OIA", scr.Rows)
	}
	if text := board.ScreenText(scr.Cells, scr.Cols); text[31][:4] != "LAST" {
		t.Errorf("row 32 is %q, want LAST", text[31][:10])
	}
}

// TestConnectDuringPOST: a control unit attached at power-on (Connect
// pressed while the terminal was off) must not disturb POST's coax wrap
// test; the terminal passes POST and comes online afterwards.
func TestConnectDuringPOST(t *testing.T) {
	if _, err := os.Stat("../../ibm3483ROM.bin"); err != nil {
		t.Skip("ibm3483ROM.bin not found")
	}
	roms := os.DirFS("../..")
	b, err := board.New(&board.Model3483, roms)
	if err != nil {
		t.Fatal(err)
	}
	def, _ := board.DefaultNVRAM(roms)
	b.LoadNVRAM(def)
	h := &fakeHost{scr: hostScreen(5, 10, "HELLO COAX")}
	c := New(b.CoaxIF, h)  // attached from the first instruction
	run(b, c, 320_000_000) // POST (about 57M cycles), set-up, bring-up
	if p := b.Sys.W(0x0A); p != 0xAA {
		t.Fatalf("POST code %04X, want 00AA (POST disturbed by the control unit)", p)
	}
	if !c.Online() {
		t.Fatal("terminal never came online after POST")
	}
	scr := b.ScreenTo(nil)
	if text := board.ScreenText(scr.Cells, scr.Cols); text[5][10:20] != "HELLO COAX" {
		t.Errorf("host text missing after POST: %q", text[5])
	}
}
