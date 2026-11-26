// Copyright 2026 by moshix. All rights reserved.

package tn3270

import "testing"

// Code-page tests copied from the sister TN5250 package, adapted to the
// 3270 display overrides (NUL, DUP and Field Mark).

func TestCodePagesRoundTrip(t *testing.T) {
	for _, name := range []string{"37", "500", "37-bracket", "273", "277", "278",
		"280", "284", "285", "297", "871", "870"} {
		m := newCharMap(name)
		for i := 0; i < 256; i++ {
			b := byte(i)
			if got := m.toLocal[m.toRemote[b]]; got != b {
				t.Errorf("CP%s: local %02X -> remote %02X -> local %02X", name, b, m.toRemote[b], got)
			}
			if got := m.toRemote[m.toLocal[b]]; got != b {
				t.Errorf("CP%s: remote %02X -> local %02X -> remote %02X", name, b, m.toLocal[b], got)
			}
			// Through Unicode (the operator path); local() shows 0x00,
			// 0x1C and 0x1E specially, so they are excluded.
			if b != 0x00 && b != 0x1C && b != 0x1E {
				if got := m.toRemoteRune(m.toLocalRune(b)); got != b {
					t.Errorf("CP%s: EBCDIC %02X -> %q -> %02X", name, b, m.toLocalRune(b), got)
				}
			}
		}
	}
	m := newCharMap("870")
	for i := 0; i < 256; i++ {
		r := m.localToUnicode[i]
		if lb, ok := m.unicodeToLocal[r]; !ok || int(lb) != i {
			t.Errorf("Latin-2 bridge: local %02X -> U+%04X -> %02X", i, r, lb)
		}
	}
}

func TestBracketMapIsSwap(t *testing.T) {
	m := newCharMap("37-bracket")
	for _, tc := range []struct {
		ebc   byte
		local rune
	}{{0x4A, '['}, {0x5A, ']'}, {0xBA, '¢'}, {0xBB, '!'}} {
		if got := m.toLocalRune(tc.ebc); got != tc.local {
			t.Errorf("0x%02X -> %q, want %q", tc.ebc, got, tc.local)
		}
		if got := m.toRemoteRune(tc.local); got != tc.ebc {
			t.Errorf("%q -> 0x%02X, want 0x%02X", tc.local, got, tc.ebc)
		}
	}
}

func TestCP870FixedDuplicates(t *testing.T) {
	m := newCharMap("870")
	seen := map[rune]byte{}
	for i := 0; i < 256; i++ {
		if i == 0x00 || i == 0x1C || i == 0x1E {
			continue // local() display overrides
		}
		r := m.toLocalRune(byte(i))
		if prev, dup := seen[r]; dup {
			t.Errorf("EBCDIC %02X and %02X both decode to %q", prev, i, r)
		}
		seen[r] = byte(i)
	}
	for _, r := range "ĘęźŹŽž" {
		if m.toRemoteRune(r) == m.toRemoteRune(' ') {
			t.Errorf("%q has no CP870 code point", r)
		}
	}
}

func TestCP37Basics(t *testing.T) {
	m := newCharMap("37")
	for r, e := range map[rune]byte{'A': 0xC1, 'a': 0x81, '0': 0xF0, ' ': 0x40, '$': 0x5B} {
		if got := m.toRemoteRune(r); got != e {
			t.Errorf("%q -> %02X, want %02X", r, got, e)
		}
	}
	if m.toRemoteRune(0x1C) != 0x1C || m.toRemoteRune(0x1E) != 0x1E {
		t.Error("DUP / FM must map to themselves")
	}
}
