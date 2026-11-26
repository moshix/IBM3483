// Copyright 2026 by moshix. All rights reserved.

package tn3270

import (
	"bytes"
	"strings"
	"sync"
	"testing"
)

// formScreen: a protected label, an 8-position alphanumeric input field at
// row 0 col 10, an autoskip label, a 4-digit numeric field at row 1 col 10
// and a protected field after it.
//
//	0         10        20
//	 Name:    _________ ...
//	 Num:     _____
func formScreen(t *testing.T, c *Client) {
	t.Helper()
	feed(t, c, cat([]byte{cmdEW, wccRestore},
		[]byte{ordSF, 0x60}, ebc("Name:"),
		ba(0, 9), []byte{ordSF, 0x40}, // input 10..17
		ba(0, 18), []byte{ordSF, 0x70}, ebc("skip"), // autoskip 19..
		ba(1, 0), []byte{ordSF, 0x60}, ebc("Num:"),
		ba(1, 9), []byte{ordSF, 0x50}, // numeric 90..93
		ba(1, 14), []byte{ordSF, 0x60},
		ba(0, 10), []byte{ordIC})...)
}

func typeString(c *Client, s string) bool {
	for _, r := range s {
		if !c.TypeChar(r) {
			return false
		}
	}
	return true
}

func TestTypeIntoField(t *testing.T) {
	c, h := offline(t, 2)
	formScreen(t, c)
	if !typeString(c, "Moshe") {
		t.Fatal("typing refused")
	}
	st := c.Screen()
	if st.Cursor != 15 || st.Cells[9].FA&FAMDT == 0 {
		t.Fatalf("cursor %d MDT %v", st.Cursor, st.Cells[9].FA&FAMDT != 0)
	}
	// filling the field skips the autoskip field to the numeric field
	typeString(c, "abc")
	if st := c.Screen(); st.Cursor != 90 {
		t.Fatalf("autoskip: cursor %d", st.Cursor)
	}
	if got := row(c, 0)[10:18]; got != "Mosheabc" {
		t.Fatalf("field %q", got)
	}
	// numeric field: digits ok, letters lock with X NUM
	if !c.TypeChar('4') || c.TypeChar('x') {
		t.Fatal("numeric check")
	}
	if l := c.Screen().Lock; l != LockNumeric {
		t.Fatalf("lock %v", l)
	}
	if c.TypeChar('5') || c.Key("Tab") || c.Key("Enter") {
		t.Fatal("input accepted while inhibited")
	}
	c.Key("Reset")
	if c.Screen().Lock != LockNone || !c.TypeChar('5') {
		t.Fatal("Reset did not clear the inhibit")
	}
	// Enter sends both modified fields
	c.Key("Enter")
	want := cat([]byte{aidEnter}, enc(92), []byte{ordSBA}, enc(10), ebc("Mosheabc"),
		[]byte{ordSBA}, enc(90), ebc("45"))
	if got := h.readRecord(); !bytes.Equal(got, want) {
		t.Fatalf("Enter % X\nwant  % X", got, want)
	}
}

func TestProtectedAndFieldAttribute(t *testing.T) {
	c, _ := offline(t, 2)
	formScreen(t, c)
	for _, pos := range [][2]int{{0, 2}, {0, 9}, {0, 20}} {
		c.MoveCursor(pos[0], pos[1])
		if c.TypeChar('a') {
			t.Fatalf("typed at %v", pos)
		}
		if l := c.Screen().Lock; l != LockWrongPlace {
			t.Fatalf("lock %v at %v", l, pos)
		}
		if c.Key("Delete") || c.Key("Right") {
			t.Fatal("keys accepted while inhibited")
		}
		c.Key("Reset")
	}
	c.MoveCursor(0, 2)
	if c.Key("EraseEOF") || c.Screen().Lock != LockWrongPlace {
		t.Fatal("EraseEOF in protected field")
	}
	c.Key("Reset")
	if c.MoveCursor(24, 0) || c.MoveCursor(0, 80) {
		t.Fatal("MoveCursor out of range accepted")
	}
	// characters the code page cannot represent are refused, no lock
	c.MoveCursor(0, 10)
	if c.TypeChar('€') || c.Screen().Lock != LockNone {
		t.Fatal("unmappable rune")
	}
}

func TestInsertDeleteErase(t *testing.T) {
	c, _ := offline(t, 2)
	formScreen(t, c)
	typeString(c, "ACDE")
	c.MoveCursor(0, 11)
	c.Key("Insert")
	if !c.Screen().Insert || !c.TypeChar('B') {
		t.Fatal("insert")
	}
	if got := row(c, 0)[10:18]; got != "ABCDE   " {
		t.Fatalf("after insert %q", got)
	}
	typeString(c, "xyz") // fills the field: ABxyzCDE
	if got := row(c, 0)[10:18]; got != "ABxyzCDE" {
		t.Fatalf("full %q", got)
	}
	c.MoveCursor(0, 12)
	if c.TypeChar('!') || c.Screen().Lock != LockTooMuch {
		t.Fatal("insert into a full field must be X TOO MUCH")
	}
	c.Key("Reset")
	if c.Screen().Insert {
		t.Fatal("Reset keeps insert mode")
	}
	// Delete shifts the rest of the field left
	c.MoveCursor(0, 12)
	c.Key("Delete")
	if got := row(c, 0)[10:18]; got != "AByzCDE " {
		t.Fatalf("delete %q", got)
	}
	// Backspace: left + delete
	c.Key("Backspace")
	if got := row(c, 0)[10:18]; got != "AyzCDE  " || c.Screen().Cursor != 11 {
		t.Fatalf("backspace %q", got)
	}
	// overwrite mode replaces
	c.TypeChar('Q')
	if got := row(c, 0)[10:18]; got != "AQzCDE  " {
		t.Fatalf("overwrite %q", got)
	}
	// EraseEOF from the cursor
	c.MoveCursor(0, 13)
	c.Key("EraseEOF")
	if got := row(c, 0)[10:18]; got != "AQz     " {
		t.Fatalf("EraseEOF %q", got)
	}
	st := c.Screen()
	if st.Cells[13].Char != ebcNull || st.Cells[9].FA&FAMDT == 0 {
		t.Fatal("EraseEOF must write nulls and set the MDT")
	}
	// EraseInput clears every unprotected field and homes the cursor
	c.MoveCursor(1, 10)
	typeString(c, "12")
	c.Key("EraseInput")
	st = c.Screen()
	if st.Cursor != 10 || strings.TrimSpace(row(c, 0)[10:18]) != "" ||
		st.Cells[90].Char != 0 || st.Cells[9].FA&FAMDT != 0 {
		t.Fatalf("EraseInput cursor %d", st.Cursor)
	}
	if row(c, 0)[1:6] != "Name:" {
		t.Fatal("EraseInput cleared a protected field")
	}
}

func TestTabBackTabHomeNewLine(t *testing.T) {
	c, _ := offline(t, 2)
	formScreen(t, c)
	steps := []struct {
		key  string
		want int
	}{
		{"Tab", 90}, {"Tab", 10}, {"BackTab", 90}, {"BackTab", 10},
		{"Right", 11}, {"Right", 12}, {"BackTab", 10}, {"Home", 10},
		{"NewLine", 90}, {"NewLine", 10}, {"Down", 90}, {"Up", 10},
		{"Left", 9}, {"Right", 10},
	}
	for i, s := range steps {
		if !c.Key(s.key) {
			t.Fatalf("step %d %s refused", i, s.key)
		}
		if got := c.Screen().Cursor; got != s.want {
			t.Fatalf("step %d %s: cursor %d want %d", i, s.key, got, s.want)
		}
	}
	c.MoveCursor(23, 79)
	c.Key("Right")
	if c.Screen().Cursor != 0 {
		t.Fatal("cursor does not wrap")
	}
	if c.Key("NoSuchKey") {
		t.Fatal("unknown key accepted")
	}
	// unformatted screen: Tab and Home go to 0
	feed(t, c, cmdEW, wccRestore)
	c.MoveCursor(3, 3)
	c.Key("Tab")
	if c.Screen().Cursor != 0 {
		t.Fatal("unformatted Tab")
	}
}

func TestDupAndFieldMark(t *testing.T) {
	c, h := offline(t, 2)
	formScreen(t, c)
	c.TypeChar('a')
	c.Key("FieldMark")
	c.Key("Dup")
	st := c.Screen()
	if st.Cells[11].Char != ebcFM || st.Cells[12].Char != ebcDup || st.Cursor != 90 {
		t.Fatalf("FM/DUP: %02X %02X cursor %d", st.Cells[11].Char, st.Cells[12].Char, st.Cursor)
	}
	if !c.Key("Dup") { // DUP is valid in a numeric field
		t.Fatal("Dup in numeric field")
	}
	c.Key("Enter")
	want := cat([]byte{aidEnter}, enc(10), []byte{ordSBA}, enc(10), []byte{0x81, ebcFM, ebcDup},
		[]byte{ordSBA}, enc(90), []byte{ebcDup})
	if got := h.readRecord(); !bytes.Equal(got, want) {
		t.Fatalf("% X\nwant % X", got, want)
	}
}

func TestKeyboardLockAndRestore(t *testing.T) {
	c, h := offline(t, 2)
	if l := c.Screen().Lock; l != LockSystem {
		t.Fatalf("before the first write: %v", l)
	}
	if c.TypeChar('a') {
		t.Fatal("typing before the first host write")
	}
	formScreen(t, c)
	c.Key("Enter")
	h.readRecord()
	if l := c.Screen().Lock; l != LockClock {
		t.Fatalf("after Enter: %v", l)
	}
	if c.TypeChar('a') || c.Key("PF1") || c.Key("Tab") {
		t.Fatal("input while X clock")
	}
	// Reset does not clear X clock
	c.Key("Reset")
	if c.Screen().Lock != LockClock {
		t.Fatal("Reset cleared X clock")
	}
	// a host write without keyboard restore: X SYSTEM
	feed(t, c, cmdW, 0)
	if l := c.Screen().Lock; l != LockSystem {
		t.Fatalf("after W without restore: %v", l)
	}
	// with restore: unlocked
	feed(t, c, cmdW, wccRestore)
	if st := c.Screen(); st.Lock != LockNone || st.PendingAID != aidNone {
		t.Fatalf("after restore: %v aid %02X", st.Lock, st.PendingAID)
	}
	// Reset unlocks X SYSTEM (as x3270 and a 3274 do)
	c.Key("PF5")
	if got := h.readRecord(); got[0] != 0xF5 {
		t.Fatalf("PF5 AID %02X", got[0])
	}
	feed(t, c, cmdW, 0)
	c.Key("Reset")
	if c.Screen().Lock != LockNone {
		t.Fatal("Reset left X SYSTEM")
	}
	// the PF keys map to the right AIDs
	for n, aid := range map[string]byte{"PF12": 0x7C, "PF13": 0xC1, "PF24": 0x4C, "SysReq": 0xF0} {
		feed(t, c, cmdW, wccRestore)
		c.Key(n)
		if got := h.readRecord(); got[0] != aid {
			t.Fatalf("%s AID %02X", n, got[0])
		}
	}
	// the alarm counter follows the WCC
	before := c.Screen().Alarms
	feed(t, c, cmdW, wccRestore|wccAlarm)
	feed(t, c, cmdW, wccAlarm)
	if got := c.Screen().Alarms; got != before+2 {
		t.Fatalf("alarms %d", got)
	}
}

func TestClearKey(t *testing.T) {
	c, h := offline(t, 4)
	feed(t, c, cat([]byte{cmdEWA, wccRestore}, ebc("X"))...)
	c.Key("Clear")
	if got := h.readRecord(); !bytes.Equal(got, []byte{aidClear}) {
		t.Fatalf("Clear % X", got)
	}
	st := c.Screen()
	if st.Rows != 24 || st.Cells[0].Char != 0 || st.Cursor != 0 {
		t.Fatal("Clear did not erase to the default size")
	}
}

func TestCursorSelect(t *testing.T) {
	c, h := offline(t, 2)
	feed(t, c, cat([]byte{cmdEW, wccRestore},
		[]byte{ordSF, 0x64}, ebc("?opt"), // detectable, '?'
		ba(1, 0), []byte{ordSF, 0x64}, ebc("&go"),
		ba(2, 0), []byte{ordSF, 0x60}, ebc("plain"))...)
	c.MoveCursor(0, 2)
	c.Key("CursorSelect")
	if st := c.Screen(); st.Cells[1].Char != ebcGreater || st.Cells[0].FA&FAMDT == 0 {
		t.Fatal("? -> >")
	}
	c.Key("CursorSelect")
	if st := c.Screen(); st.Cells[1].Char != ebcQuestion || st.Cells[0].FA&FAMDT != 0 {
		t.Fatal("> -> ?")
	}
	c.MoveCursor(2, 2)
	if c.Key("CursorSelect") {
		t.Fatal("non-detectable field selected")
	}
	c.Key("Reset")
	c.MoveCursor(1, 1)
	c.Key("CursorSelect")
	rec := h.readRecord()
	if rec[0] != aidEnter || !bytes.Contains(rec, ebc("&go")) {
		t.Fatalf("& select % X", rec)
	}
}

// TestConcurrentOperatorAndHost runs keyboard input against host writes
// (meaningful under -race).
func TestConcurrentOperatorAndHost(t *testing.T) {
	c, h, _ := startSession(t, 2)
	negotiateClassic(t, c, h)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			c.TypeChar('a')
			c.Key("Tab")
			c.Key("Reset")
			_ = c.Screen()
			_ = c.ScreenText()
		}
	}()
	for i := 0; i < 50; i++ {
		h.sendRecord(cat([]byte{cmdEW, wccRestore}, []byte{ordSF, 0x40}, ebc("abc"),
			ba(5, 0), []byte{ordSF, 0x60})...)
	}
	wg.Wait()
	before := c.Changes()
	h.sendRecord(cmdW, wccRestore)
	waitFor(t, "change counter", func() bool { return c.Changes() > before })
}
