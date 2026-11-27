// Copyright 2026 by moshix. All rights reserved.

package board

import (
	"os"
	"testing"
)

// TestCursorFromSetup: the cursor the browser draws follows the
// terminal's Setup: config 0x22 bit 6 = block, 0x23 bit 5 = blink (the
// firmware copies them into 5800:001C bits 6 and 5). The emulator's
// default setup has a blinking block (emulatorSetup); the firmware's own
// factory default is a steady underline.
func TestCursorFromSetup(t *testing.T) {
	def, err := DefaultNVRAM(os.DirFS("../.."))
	if err != nil {
		t.Skip(err)
	}
	b := needROM(t)
	b.LoadNVRAM(def)
	b.Run(250_000_000)
	if s := b.ScreenTo(nil); !s.CursorBlock || !s.CursorBlink {
		t.Errorf("default cursor block=%v blink=%v, want a blinking block", s.CursorBlock, s.CursorBlink)
	}
	b = needROM(t)
	b.LoadNVRAM(def)
	b.setConfig(cfgCursor, 0)
	b.setConfig(cfgBlink, 0)
	b.Run(250_000_000)
	if s := b.ScreenTo(nil); s.CursorBlock || s.CursorBlink {
		t.Errorf("Setup underline, no blink: block=%v blink=%v", s.CursorBlock, s.CursorBlink)
	}
}

// The emulator's default 3483 setup is a model 3: both configuration
// copies hold it (valid), and the firmware sets up 32x80 from it.
func TestDefaultModel3483(t *testing.T) {
	def, err := DefaultNVRAM(os.DirFS("../.."))
	if err != nil {
		t.Skip(err)
	}
	b := needROM(t)
	b.LoadNVRAM(def)
	for _, blk := range []uint32{b.L.CfgA, b.L.CfgB} {
		if !b.cfgValid(blk) || b.mem[blk+cfgModel] != 3 {
			t.Errorf("block %05X valid %v model %d, want valid model 3", blk, b.cfgValid(blk), b.mem[blk+cfgModel])
		}
	}
	b.Run(250_000_000)
	if r, c := b.geometry(); r != 32 || c != 80 {
		t.Errorf("geometry %dx%d, want 32x80", r, c)
	}
}
