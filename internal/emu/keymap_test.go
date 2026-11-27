// Copyright 2026 by moshix. All rights reserved.

package emu

import (
	"bytes"
	"testing"
)

func TestSetupKeys(t *testing.T) {
	// Setup is Alt + PA2 (key 03) on every model: the 3483's Setup and the
	// 3472's Online Setup (F000:A10C), not the 3472's Test panel
	if got, want := ScanCodes("fn:Setup", true), []uint8{0x19, 0x03}; !bytes.Equal(got, want) {
		t.Errorf("Setup press % X, want % X", got, want)
	}
	if got, want := ScanCodes("fn:Setup", false), []uint8{0xF0, 0x03, 0xF0, 0x19}; !bytes.Equal(got, want) {
		t.Errorf("Setup release % X, want % X", got, want)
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
