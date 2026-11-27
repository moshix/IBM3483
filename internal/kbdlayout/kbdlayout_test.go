// Copyright 2026 by moshix. All rights reserved.

package kbdlayout

import "testing"

// TestFunctionsDistinct: no two functions share a key (Shift and Alt
// count, also together).
func TestFunctionsDistinct(t *testing.T) {
	seen := map[[2]uint8]string{}
	names := map[string]bool{}
	for _, f := range Functions {
		k := [2]uint8{f.Code, 0}
		if f.Shift {
			k[1] |= 1
		}
		if f.Alt {
			k[1] |= 2
		}
		if o, dup := seen[k]; dup {
			t.Errorf("%s and %s share key %02X shift=%v alt=%v", f.Name, o, f.Code, f.Shift, f.Alt)
		}
		seen[k] = f.Name
		if names[f.Name] {
			t.Errorf("function %s listed twice", f.Name)
		}
		names[f.Name] = true
	}
	if _, ok := Lookup("Enter"); !ok {
		t.Error("Enter missing")
	}
}
