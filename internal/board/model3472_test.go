package board

import (
	"os"
	"strings"
	"testing"
)

// boot3472 powers on a 3472 with its factory-default setup and runs it
// past POST into the run-time code.
func boot3472(t *testing.T) *Board {
	t.Helper()
	b := need3472(t)
	def, err := DefaultNVRAMFor(&Model3472, os.DirFS("../.."))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.LoadNVRAM(def); err != nil {
		t.Fatal(err)
	}
	b.Run(80_000_000)
	return b
}

// The factory default has both configuration copies valid (the 3472's
// factory init writes only the first, E000:4B07) with model 2.
func TestDefaultNVRAM3472(t *testing.T) {
	b := need3472(t)
	def, err := DefaultNVRAMFor(&Model3472, os.DirFS("../.."))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.LoadNVRAM(def); err != nil {
		t.Fatal(err)
	}
	for _, blk := range []uint32{b.L.CfgA, b.L.CfgB} {
		if !b.cfgValid(blk) {
			t.Errorf("configuration block %05X not valid", blk)
		}
		if m := b.mem[blk+cfgModel]; m != 2 {
			t.Errorf("block %05X model %d, want 2", blk, m)
		}
	}
}

// POST passes, the keyboard is configured to the end (F4 = enable), and
// the firmware sets up a 24x80 display.
func TestBoot3472(t *testing.T) {
	b := boot3472(t)
	if p := b.POSTCode(); p != postDone {
		t.Fatalf("POST code %02X, want AA", p)
	}
	log := b.Kbd.dev.Log
	if len(log) == 0 || log[len(log)-1] != 0xF4 {
		t.Errorf("keyboard commands % X, want the set-up through F4", log)
	}
	if r, c := b.geometry(); r != 24 || c != 80 {
		t.Errorf("geometry %dx%d, want 24x80", r, c)
	}
	s := b.ScreenTo(nil)
	if s.CellWidth != 12 {
		t.Errorf("cell width %d, want 12", s.CellWidth)
	}
}

// The 3472's glyphs are 12 dots wide: "O" (buffer code AE) has its top
// stroke 03F8 on line 3, dots 2-8 [C].
func TestFont3472(t *testing.T) {
	b := boot3472(t)
	f := b.Font()
	const glyph, line = 0xAE, 3
	got := uint16(f[glyph*32+line])<<8 | uint16(f[0x2000+glyph*32+line])
	if want := uint16(0x03F8) << 4; got != want {
		t.Errorf("glyph AE line 3 = %04X, want %04X", got, want)
	}
}

// screenHas reports whether the decoded screen shows text.
func screenHas(b *Board, text string) bool {
	s := b.ScreenTo(nil)
	for _, row := range ScreenText(s.Cells, s.Cols) {
		if strings.Contains(row, text) {
			return true
		}
	}
	return false
}

// The power-on logo: the firmware draws it on its local page (07A00,
// through the coax gate array's block engine) and shows it from the
// display list.
func TestLogo3472(t *testing.T) {
	b := need3472(t)
	def, err := DefaultNVRAMFor(&Model3472, os.DirFS("../.."))
	if err != nil {
		t.Fatal(err)
	}
	b.LoadNVRAM(def)
	b.Run(50_000_000)
	for _, want := range []string{"3472 Control Program", "Copyright IBM Corp. 1989"} {
		if !screenHas(b, want) {
			t.Errorf("logo screen lacks %q", want)
		}
	}
}

// Setup (Test) opens with key 09 held, then Alt, then 0A; Reset (11)
// leaves it.
func TestSetup3472(t *testing.T) {
	b := boot3472(t)
	press := func(make []uint8, hold uint64) {
		b.Keyboard().Key(make...)
		b.Run(hold)
		var brk []uint8
		for i := len(make) - 1; i >= 0; i-- {
			brk = append(brk, 0xF0, make[i])
		}
		b.Keyboard().Key(brk...)
		b.Run(20_000_000)
	}
	press([]uint8{0x09, 0x19, 0x0A}, CPUHz*15/100)
	if !screenHas(b, "Reset=Exit") {
		t.Fatal("Setup (Test panel) did not open")
	}
	press([]uint8{0x11}, CPUHz*15/100)
	if screenHas(b, "Reset=Exit") {
		t.Error("Reset did not leave Setup")
	}
}

// The 3472 has no palette registers, but its ROM keeps the 3483's
// character + EAB cells and it was sold with a colour monitor: it shows
// the colours the 3483 firmware programs into its palette after POST.
func TestPalette3472(t *testing.T) {
	b := boot3472(t)
	b83 := needROM(t)
	def, err := DefaultNVRAMFor(&Model3483, os.DirFS("../.."))
	if err != nil {
		t.Fatal(err)
	}
	if err := b83.LoadNVRAM(def); err != nil {
		t.Fatal(err)
	}
	b83.Run(150_000_000)
	if got, want := b.Palette(), b83.Palette(); got != want {
		t.Errorf("3472 palette\n%v\nwant the 3483's\n%v", got, want)
	}
}
