// Copyright 2026 by moshix. All rights reserved.

package controller

import (
	"os"
	"testing"

	"ibm3483/internal/board"
	"ibm3483/internal/tn3270"
)

// TestModel5Wide: a terminal set to model 5 switches to 27x132 when the
// host sends a 132-column screen (Load Control Register C0), and the
// corners of that screen are where they belong.
func TestModel5Wide(t *testing.T) {
	if _, err := os.Stat("../../ibm3483ROM.bin"); err != nil {
		t.Skip("ibm3483ROM.bin not found")
	}
	roms := os.DirFS("../..")
	b, _ := board.New(&board.Model3483, roms)
	def, _ := board.DefaultNVRAM(roms)
	b.LoadNVRAM(def)
	if err := b.SetConfigModel(5); err != nil {
		t.Fatal(err)
	}
	b.Run(250_000_000)
	h := &fakeHost{scr: hostScreen(5, 10, "HELLO")}
	c := New(b.CoaxIF, h)
	run(b, c, board.CPUHz)
	s := tn3270.ScreenState{Rows: 27, Cols: 132, Cells: make([]tn3270.Cell, 27*132), Conn: tn3270.StateTN3270, Changes: 7}
	for i := range s.Cells {
		s.Cells[i].Char = 0x40
	}
	put := func(r, col int, e []byte) {
		for i, x := range e {
			s.Cells[r*132+col+i].Char = x
		}
	}
	put(0, 0, []byte{0xC1, 0xC2, 0xC3})
	put(0, 129, []byte{0xE7, 0xE8, 0xE9})
	put(26, 0, []byte{0xD3, 0xC1, 0xE2, 0xE3})
	put(26, 128, []byte{0xC5, 0xD5, 0xC4, 0x40})
	h.scr = s
	run(b, c, 2*board.CPUHz)
	scr := b.ScreenTo(nil)
	if scr.Rows != 28 || scr.Cols != 132 {
		t.Fatalf("screen %dx%d, want 27x132 + OIA", scr.Rows-1, scr.Cols)
	}
	txt := board.ScreenText(scr.Cells, scr.Cols)
	if txt[0][:3] != "ABC" || txt[0][129:] != "XYZ" || txt[26][:4] != "LAST" || txt[26][128:131] != "END" {
		t.Errorf("corners wrong: %q %q / %q %q", txt[0][:3], txt[0][129:], txt[26][:4], txt[26][128:])
	}
}
