// Copyright 2026 by moshix. All rights reserved.

package controller

import (
	"testing"

	"ibm3483/internal/board"
	"ibm3483/internal/tn3270"
)

// TestOIACodes: the status line uses the terminal's OIA glyphs (buffer
// codes C0-FF) for the indicators, at a 3274's columns.
func TestOIACodes(t *testing.T) {
	sp := uint8(cgSpace)
	cases := []struct {
		name string
		scr  tn3270.ScreenState
		at   int
		want []uint8
	}{
		{"ready, my job", tn3270.ScreenState{Conn: tn3270.StateTN3270E}, 0,
			[]uint8{oiaReady, oiaOnlineA, oiaMyJob}},
		{"SSCP", tn3270.ScreenState{Conn: tn3270.StateTN3270, SSCP: true}, 0,
			[]uint8{oiaReady, oiaOnlineA, sp, toCG('S'), toCG('S'), toCG('C'), toCG('P')}},
		{"system lock", tn3270.ScreenState{Lock: tn3270.LockSystem}, 8,
			[]uint8{oiaX, sp, toCG('S'), toCG('Y'), toCG('S')}},
		{"clock", tn3270.ScreenState{Lock: tn3270.LockClock}, 8,
			[]uint8{oiaX, sp, oiaClockL, oiaClockR, sp}},
		{"wrong place", tn3270.ScreenState{Lock: tn3270.LockWrongPlace}, 8,
			[]uint8{oiaX, sp, oiaArrowL, oiaOperator, oiaArrowR}},
		{"numeric", tn3270.ScreenState{Lock: tn3270.LockNumeric}, 8,
			[]uint8{oiaX, sp, oiaOperator, toCG('N'), toCG('U'), toCG('M')}},
		{"too much", tn3270.ScreenState{Lock: tn3270.LockTooMuch}, 8,
			[]uint8{oiaX, sp, oiaOperator, toCG('>')}},
		{"minus function", tn3270.ScreenState{Lock: tn3270.LockMinusFunction}, 8,
			[]uint8{oiaX, sp, toCG('-'), toCG('f')}},
		{"not connected", tn3270.ScreenState{Lock: tn3270.LockNotConnected}, 0,
			[]uint8{sp, sp, sp, sp, sp, sp, sp, sp, oiaX, sp, oiaCommCheck}},
		{"insert", tn3270.ScreenState{Insert: true}, 50,
			[]uint8{sp, oiaInsert, sp}},
	}
	for _, tc := range cases {
		line := oiaCodes(tc.scr, 80)
		got := line[tc.at : tc.at+len(tc.want)]
		if string(got) != string(tc.want) {
			t.Errorf("%s: % X, want % X", tc.name, got, tc.want)
		}
	}
}

// TestOIAWithinColumn79: nothing is written to column 79 or beyond,
// even on a 132-column screen.
func TestOIAWithinColumn79(t *testing.T) {
	scr := tn3270.ScreenState{Conn: tn3270.StateTN3270, Lock: tn3270.LockWrongPlace, Insert: true}
	for _, cols := range []int{80, 132} {
		line := oiaCodes(scr, cols)
		for i := 79; i < len(line); i++ {
			if line[i] != cgSpace {
				t.Errorf("%d columns: column %d is % X", cols, i, line[i])
			}
		}
	}
}

// TestOIAOnTerminal: the real firmware shows the status-line symbols the
// controller writes (the OIA row holds the glyph codes as written).
func TestOIAOnTerminal(t *testing.T) {
	b := bootTerminal(t)
	s := hostScreen(5, 10, "HELLO")
	s.Lock = tn3270.LockClock
	s.Insert = true
	h := &fakeHost{scr: s}
	c := New(b.CoaxIF, h)
	run(b, c, 3*board.CPUHz)
	scr := b.ScreenTo(nil)
	// the status row is the last one the display shows
	row := scr.Rows - 1
	code := func(col int) uint8 { return scr.Cells[(row*scr.Cols+col)*board.CellBytes] }
	want := map[int]uint8{0: oiaReady, 1: oiaOnlineA, 2: oiaMyJob, 8: oiaX,
		10: oiaClockL, 11: oiaClockR, 51: oiaInsert}
	for col, w := range want {
		if g := code(col); g != w {
			t.Errorf("status row column %d: %02X, want %02X", col, g, w)
		}
	}
}
