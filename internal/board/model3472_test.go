// Copyright 2026 by moshix. All rights reserved.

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
// factory init writes only the first, E000:4B07) with the emulator's
// defaults: model 3, a blinking block cursor (Model3472.SetupDefaults).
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
		if m := b.mem[blk+cfgModel]; m != 3 {
			t.Errorf("block %05X model %d, want 3", blk, m)
		}
		if b.mem[blk+cfgCursor]&cursorBlock == 0 || b.mem[blk+cfgBlink]&cursorBlink == 0 {
			t.Errorf("block %05X cursor % X, want block and blink", blk, b.mem[blk+0x22:blk+0x24])
		}
	}
}

// POST passes, the keyboard is configured to the end (F4 = enable), and
// the firmware sets up the default model 3 (32x80) with a blinking
// block cursor.
func TestBoot3472(t *testing.T) {
	b := boot3472(t)
	if p := b.POSTCode(); p != postDone {
		t.Fatalf("POST code %02X, want AA", p)
	}
	log := b.Kbd.dev.Log
	if len(log) == 0 || log[len(log)-1] != 0xF4 {
		t.Errorf("keyboard commands % X, want the set-up through F4", log)
	}
	if r, c := b.geometry(); r != 32 || c != 80 {
		t.Errorf("geometry %dx%d, want 32x80", r, c)
	}
	s := b.ScreenTo(nil)
	if !s.CursorBlock || !s.CursorBlink {
		t.Errorf("cursor block %v blink %v, want both", s.CursorBlock, s.CursorBlink)
	}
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

// Alt + PA2 (key 03, the browser's Setup) opens the 3472's Online Setup
// (F000:A10C, state 20); Enter on "Go to offline setup" and again on the
// warning gives Offline Setup (state 91), whose "Customize display
// station" holds the screen size (3270 model 2-5).
func TestOnlineSetup3472(t *testing.T) {
	b := boot3472(t)
	press := func(make ...uint8) {
		b.Keyboard().Key(make...)
		b.Run(CPUHz * 15 / 100)
		var brk []uint8
		for i := len(make) - 1; i >= 0; i-- {
			brk = append(brk, 0xF0, make[i])
		}
		b.Keyboard().Key(brk...)
		b.Run(30_000_000)
	}
	const enter, down = 0x58, 0x60
	press(0x19, 0x03)
	if !screenHas(b, "Online Setup") || !screenHas(b, "Go to offline setup") {
		t.Fatal("Alt + PA2 did not open Online Setup")
	}
	press(down)
	press(enter)
	press(enter)
	if !screenHas(b, "Offline Setup") {
		t.Fatal("Go to offline setup did not open Offline Setup")
	}
	press(enter)
	if !screenHas(b, "24 x 80     32 x 80     43 x 80     27 x 132") {
		t.Fatal("Customize display station does not offer the screen sizes")
	}
	// the chosen option is the intensified field: 32 x 80 (the default
	// model 3) at first, then 43 x 80 after Right twice (the cursor starts
	// on the first choice) and Space (all colour 38, white)
	bright := func(text string) bool {
		s := b.ScreenTo(nil)
		for r, row := range ScreenText(s.Cells, s.Cols) {
			if c := strings.Index(row, text); c >= 0 {
				return s.Cells[(r*s.Cols+c)*CellBytes+2]&cellBright != 0
			}
		}
		t.Fatalf("%q not on the screen", text)
		return false
	}
	if bright("24 x 80") || !bright("32 x 80") || bright("43 x 80") {
		t.Error("32 x 80 should be the intensified choice")
	}
	press(0x6A) // Right
	press(0x6A)
	press(0x29) // Space
	if bright("32 x 80") || !bright("43 x 80") {
		t.Error("Space did not intensify 43 x 80")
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
