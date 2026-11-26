package board

import (
	"os"
	"testing"
)

// TestCursorFromSetup: the cursor the browser draws follows the
// terminal's Setup: config 0x22 bit 6 = block, 0x23 bit 5 = blink (the
// firmware copies them into 5800:001C bits 6 and 5); the default is a
// steady underline.
func TestCursorFromSetup(t *testing.T) {
	def, err := DefaultNVRAM(os.DirFS("../.."))
	if err != nil {
		t.Skip(err)
	}
	b := needROM(t)
	b.LoadNVRAM(def)
	b.Run(250_000_000)
	if s := b.ScreenTo(nil); s.CursorBlock || s.CursorBlink {
		t.Errorf("default cursor block=%v blink=%v, want a steady underline", s.CursorBlock, s.CursorBlink)
	}
	b = needROM(t)
	b.LoadNVRAM(def)
	b.setConfig(0x22, 0x40)
	b.setConfig(0x23, 0x20)
	b.Run(250_000_000)
	if s := b.ScreenTo(nil); !s.CursorBlock || !s.CursorBlink {
		t.Errorf("Setup block+blink: block=%v blink=%v", s.CursorBlock, s.CursorBlink)
	}
}
