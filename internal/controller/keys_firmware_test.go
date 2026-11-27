// Copyright 2026 by moshix. All rights reserved.

package controller

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	"ibm3483/internal/board"
)

// onlineTerminal boots a terminal and brings it online under a
// controller with a blank host screen.
func onlineTerminal(t *testing.T) (*board.Board, *Controller, *fakeHost) {
	t.Helper()
	b := bootTerminal(t)
	h := &fakeHost{scr: hostScreen(0, 0, "")}
	c := New(b.CoaxIF, h)
	run(b, c, board.CPUHz/2)
	if !c.Online() {
		t.Fatal("terminal not online")
	}
	return b, c, h
}

// press presses and releases a key (set-3 make code, optionally with
// Shift held) and returns the keystroke codes the terminal reported.
func press(b *board.Board, c *Controller, code uint8, shift bool) []uint8 {
	var got []uint8
	c.OnScan = func(s uint8) { got = append(got, s) }
	if shift {
		b.Keyboard().Key(0x12)
		run(b, c, board.CPUHz/50)
	}
	b.Keyboard().Key(code)
	run(b, c, board.CPUHz/50)
	b.Keyboard().Key(0xF0, code)
	run(b, c, board.CPUHz/50)
	if shift {
		b.Keyboard().Key(0xF0, 0x12)
		run(b, c, board.CPUHz/50)
	}
	c.OnScan = nil
	return got
}

// TestRecordKeys prints the keystroke codes of every set-3 key (run with
// RECORD_KEYS=1 -v to regenerate the table in keys.go).
func TestRecordKeys(t *testing.T) {
	if os.Getenv("RECORD_KEYS") == "" {
		t.Skip("set RECORD_KEYS=1 to record")
	}
	b, c, _ := onlineTerminal(t)
	var lines []string
	for code := 1; code < 0x90; code++ {
		if code == 0x12 || code == 0x59 || code == 0x0A { // Shift; 0A local
			continue
		}
		plain := press(b, c, uint8(code), false)
		shifted := press(b, c, uint8(code), true)
		if len(plain)+len(shifted) > 0 {
			lines = append(lines, fmt.Sprintf("set3 %02X: plain % X  shift % X", code, plain, shifted))
		}
	}
	sort.Strings(lines)
	t.Log("\n" + strings.Join(lines, "\n"))
	t.Logf("shift alone: % X", press(b, c, 0x12, false))
}

// TestKey0A shows what the terminal displays after key 0A (set
// RECORD_KEYS=1).
func TestKey0A(t *testing.T) {
	if os.Getenv("RECORD_KEYS") == "" {
		t.Skip("set RECORD_KEYS=1 to record")
	}
	b, c, _ := onlineTerminal(t)
	t.Logf("0A: % X", press(b, c, 0x0A, false))
	run(b, c, board.CPUHz/2)
	scr := b.ScreenTo(nil)
	for i, l := range board.ScreenText(scr.Cells, scr.Cols) {
		t.Logf("%2d|%s|", i, strings.TrimRight(l, " "))
	}
}

// TestKeysReachHost: keys pressed on the emulated keyboard reach the
// host session through the firmware, the coax and the controller as
// characters (with Shift) and 3270 functions.
func TestKeysReachHost(t *testing.T) {
	b, c, h := onlineTerminal(t)
	press(b, c, 0x1C, false) // a
	press(b, c, 0x1C, true)  // A
	press(b, c, 0x16, true)  // !
	press(b, c, 0x29, false) // space
	press(b, c, 0x58, false) // Enter (right Ctrl position)
	press(b, c, 0x17, false) // PF3
	press(b, c, 0x08, false) // PF13
	press(b, c, 0x0D, true)  // BackTab
	press(b, c, 0x11, false) // Reset (left Ctrl position)
	press(b, c, 0x04, false) // PA1
	if got := string(h.typed); got != "aA! " {
		t.Errorf("typed %q, want %q", got, "aA! ")
	}
	want := []string{"Enter", "PF3", "PF13", "BackTab", "Reset", "PA1"}
	if strings.Join(h.keys, ",") != strings.Join(want, ",") {
		t.Errorf("keys %v, want %v", h.keys, want)
	}
}
