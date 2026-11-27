// Copyright 2026 by moshix. All rights reserved.

package board

import "testing"

// TestCGRoundTrip: every character of the table copies back as itself
// (look-alike glyphs aside), and the letters and digits are where the
// firmware's own texts put them.
func TestCGRoundTrip(t *testing.T) {
	for r, c := range CGChars {
		if back := cgRunes[c]; back != r {
			if _, dup := map[rune]bool{' ': true}[r]; !dup {
				// two characters share a glyph only for the accents
				if r < 0x80 {
					t.Errorf("%q -> %02X -> %q", r, c, back)
				}
			}
		}
	}
	for _, tc := range []struct {
		r rune
		c uint8
	}{{'A', 0xA0}, {'z', 0x99}, {'0', 0x20}, {' ', 0x10}, {'.', 0x32}} {
		if CGChars[tc.r] != tc.c {
			t.Errorf("%q = %02X, want %02X", tc.r, CGChars[tc.r], tc.c)
		}
	}
}
