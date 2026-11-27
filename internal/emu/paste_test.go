// Copyright 2026 by moshix. All rights reserved.

package emu

import (
	"os"
	"strings"
	"testing"

	"ibm3483/internal/board"
	"ibm3483/internal/controller"
	"ibm3483/internal/tn3270"
)

// typingHost is a host session with an empty 24x80 screen that records
// the characters typed.
type typingHost struct{ typed []rune }

func (h *typingHost) Screen() tn3270.ScreenState {
	s := tn3270.ScreenState{Rows: 24, Cols: 80, Cells: make([]tn3270.Cell, 24*80),
		Conn: tn3270.StateTN3270, Changes: 1}
	for i := range s.Cells {
		s.Cells[i].Char = 0x40
	}
	return s
}
func (h *typingHost) Rune(e byte) rune     { return ' ' }
func (h *typingHost) TypeChar(r rune) bool { h.typed = append(h.typed, r); return true }
func (h *typingHost) Key(name string) bool { return true }

// TestPasteBurst: a paste of capitals, digits and punctuation reaches the
// host completely and in order, through the real firmware and control
// unit. Before the paste typed one key event per pasteKeyGap, its bursts
// (Shift, key and releases about 1 ms apart) stalled the firmware's
// keystroke forwarding for good after a few capitals ("I received RO").
func TestPasteBurst(t *testing.T) {
	if testing.Short() {
		t.Skip("long firmware run")
	}
	if _, err := os.Stat("../../ibm3483ROM.bin"); err != nil {
		t.Skip("ibm3483ROM.bin not found")
	}
	roms := os.DirFS("../..")
	b, err := board.New(&board.Model3483, roms)
	if err != nil {
		t.Fatal(err)
	}
	def, err := board.DefaultNVRAM(roms)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.LoadNVRAM(def); err != nil {
		t.Fatal(err)
	}
	b.Run(250_000_000) // POST and keyboard set-up
	h := &typingHost{}
	m := &Machine{b: b, ctl: controller.New(b.CoaxIF, h)}
	m.run(3 * cpuHz) // the control unit brings the terminal online
	text := "Hi Jay, I received ROMs for the IBM 3472 and IBM 3483: " +
		"https://github.com/moshix/IBM3483 (A-Z; 0-9) HTTPS:GITHUB.COM ABCDEFGHIJ!"
	m.pending = pasteSteps(text)
	for i := 0; len(m.pending) > 0 && i < 120; i++ {
		m.run(cpuHz / 2)
	}
	m.run(cpuHz / 2)
	if got := string(h.typed); got != text {
		t.Errorf("host got %q\nwant %q", got, text)
	}
}

// pasteSteps types one key event per step: Shift, the key, the key's
// release and Shift's release for a capital.
func TestPasteStepsOneEventEach(t *testing.T) {
	var got []string
	for _, s := range pasteSteps("aB") {
		got = append(got, hex(s.keys))
	}
	want := []string{"1C", "F0 1C", "12", "32", "F0 32", "F0 12"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("steps %v, want %v", got, want)
	}
}

func hex(b []uint8) string {
	const digits = "0123456789ABCDEF"
	var parts []string
	for _, v := range b {
		parts = append(parts, string([]byte{digits[v>>4], digits[v&15]}))
	}
	return strings.Join(parts, " ")
}
