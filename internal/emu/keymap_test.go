package emu

import (
	"bytes"
	"testing"
)

// The Setup function follows the terminal: Alt + PA2 on the 3483, key 09
// held, then Alt, then 0A on the 3472 (released in reverse).
func TestSetupKeysPerModel(t *testing.T) {
	for _, c := range []struct {
		model    string
		down, up []uint8
	}{
		{"3483", []uint8{0x19, 0x03}, []uint8{0xF0, 0x03, 0xF0, 0x19}},
		{"3472", []uint8{0x09, 0x19, 0x0A}, []uint8{0xF0, 0x0A, 0xF0, 0x19, 0xF0, 0x09}},
	} {
		if got := ScanCodesFor(c.model, "fn:Setup", true); !bytes.Equal(got, c.down) {
			t.Errorf("%s Setup press % X, want % X", c.model, got, c.down)
		}
		if got := ScanCodesFor(c.model, "fn:Setup", false); !bytes.Equal(got, c.up) {
			t.Errorf("%s Setup release % X, want % X", c.model, got, c.up)
		}
	}
	// other keys are the same on every model
	if got := ScanCodesFor("3472", "KeyA", true); !bytes.Equal(got, ScanCodes("KeyA", true)) {
		t.Errorf("3472 KeyA % X", got)
	}
}

// Alt + Shift + PF11 (the 3472's Setup values panel): Alt, then Shift go
// down before the key and come up after it.
func TestAltShiftPF(t *testing.T) {
	if got, want := ScanCodes("fn:AltShiftPF11", true), []uint8{0x19, 0x12, 0x56}; !bytes.Equal(got, want) {
		t.Errorf("press % X, want % X", got, want)
	}
	if got, want := ScanCodes("fn:AltShiftPF11", false), []uint8{0xF0, 0x56, 0xF0, 0x12, 0xF0, 0x19}; !bytes.Equal(got, want) {
		t.Errorf("release % X, want % X", got, want)
	}
}
