// Copyright 2026 by moshix. All rights reserved.

package tn3270

import (
	"bytes"
	"strings"
	"testing"
)

func TestAddressCoding(t *testing.T) {
	for _, a := range []int{0, 1, 63, 64, 80, 1919, 3563, 4095} {
		e := encodeAddr(a, 3564)
		if got := decodeAddr(e[0], e[1]); got != a {
			t.Errorf("12-bit %d -> % X -> %d", a, e, got)
		}
	}
	// known 12-bit codes: row 1 col 0 of 80 columns = 80 = 0x50
	if e := encodeAddr(80, 1920); e != [2]byte{0xC1, 0x50} {
		t.Errorf("addr 80 = % X", e)
	}
	// 14-bit: binary with the top two bits 00
	if e := encodeAddr(5000, 8000); e != [2]byte{0x13, 0x88} {
		t.Errorf("14-bit 5000 = % X", e)
	}
	if got := decodeAddr(0x13, 0x88); got != 5000 {
		t.Errorf("decode 14-bit = %d", got)
	}
	if got := decodeAddr(0x00, 0x50); got != 80 {
		t.Errorf("decode 14-bit 80 = %d", got)
	}
}

func TestEraseWriteOrders(t *testing.T) {
	c, _ := offline(t, 2)
	feed(t, c, cat(
		[]byte{cmdEW, wccRestore | wccAlarm},
		ba(0, 0), []byte{ordSF, 0xF0}, ebc("NAME:"), // protected+numeric (skip)
		[]byte{ordSF, 0xC1}, ebc("ab"), // unprotected, MDT set
		ba(0, 20), []byte{ordSF, 0x60}, // protected
		ba(1, 0), []byte{ordSF, 0x4C}, ebc("secret"), // nondisplay
		ba(1, 20), []byte{ordSF, 0x60},
		ba(2, 5), []byte{ordIC},
	)...)
	st := c.Screen()
	if st.Rows != 24 || st.Cols != 80 || !st.Formatted {
		t.Fatalf("size %dx%d formatted %v", st.Rows, st.Cols, st.Formatted)
	}
	if st.Cursor != 165 || st.Lock != LockNone || st.Alarms != 1 {
		t.Fatalf("cursor %d lock %v alarms %d", st.Cursor, st.Lock, st.Alarms)
	}
	if !st.Cells[0].IsFA || st.Cells[0].FA != 0x30 {
		t.Fatalf("FA 0 = %+v", st.Cells[0])
	}
	if !st.Cells[6].IsFA || st.Cells[6].FA != 0x01 || st.Cells[7].FA != 0x01 {
		t.Fatalf("FA 6 = %+v / %+v", st.Cells[6], st.Cells[7])
	}
	if got := row(c, 0); !strings.HasPrefix(got, " NAME: ab") {
		t.Fatalf("row 0 %q", got)
	}
	if got := row(c, 1); strings.TrimSpace(got) != "" {
		t.Fatalf("nondisplay field shown: %q", got)
	}
	if st.Cells[81].Char != 0xA2 { // 's' kept in the buffer
		t.Fatalf("nondisplay data lost: %02X", st.Cells[81].Char)
	}
	// Write (no erase) at the cursor, with reset MDT and without restore
	feed(t, c, cat([]byte{cmdW, wccResetMDT}, ebc("XY"))...)
	st = c.Screen()
	if st.Cells[165].Char != 0xE7 || st.Cells[166].Char != 0xE8 || st.Cursor != 165 {
		t.Fatalf("W wrote at the wrong place / moved the cursor")
	}
	if st.Cells[6].FA&FAMDT != 0 {
		t.Fatal("WCC reset MDT ignored")
	}
}

func TestExtendedAttributes(t *testing.T) {
	c, _ := offline(t, 2)
	feed(t, c, cat(
		[]byte{cmdEW, wccRestore},
		[]byte{ordSFE, 3, xa3270, 0x60, xaForeground, ColorRed, xaHighlight, HighlightReverse},
		ebc("AB"),
		[]byte{ordSA, xaForeground, ColorYellow}, ebc("C"),
		[]byte{ordSA, xaAll, 0}, ebc("D"),
		[]byte{ordGE, 0xAD},
		ba(1, 0), []byte{ordSF, 0x40},
		ba(1, 0), []byte{ordMF, 2, xaForeground, ColorTurquoise, xa3270, 0x48},
	)...)
	st := c.Screen()
	if f := st.Cells[0]; !f.IsFA || f.FA != 0x20 || f.Ext.Fg != ColorRed || f.Ext.Highlight != HighlightReverse {
		t.Fatalf("SFE field %+v", f)
	}
	if a := st.Cells[1]; a.Ext.Fg != ColorRed || a.Ext.Highlight != HighlightReverse || a.CharExt.Fg != 0 {
		t.Fatalf("inherited %+v", a)
	}
	if cc := st.Cells[3]; cc.Ext.Fg != ColorYellow || cc.CharExt.Fg != ColorYellow || cc.Ext.Highlight != HighlightReverse {
		t.Fatalf("SA cell %+v", cc)
	}
	if d := st.Cells[4]; d.Ext.Fg != ColorRed {
		t.Fatalf("SA reset %+v", d)
	}
	if g := st.Cells[5]; g.Char != 0xAD || g.Ext.CharSet != CharSetGE {
		t.Fatalf("GE %+v", g)
	}
	if m := st.Cells[80]; m.FA != 0x08 || m.Ext.Fg != ColorTurquoise {
		t.Fatalf("MF %+v", m)
	}
	// MF away from an FA is ignored
	feed(t, c, cat([]byte{cmdW, wccRestore}, ba(0, 2), []byte{ordMF, 1, xa3270, 0x00}, ebc("Z"))...)
	if st := c.Screen(); st.Cells[2].Char != 0xE9 || st.Cells[2].IsFA {
		t.Fatalf("MF on data: %+v", st.Cells[2])
	}
}

func TestRepeatToAddressAndEUA(t *testing.T) {
	c, _ := offline(t, 2)
	feed(t, c, cat(
		[]byte{cmdEW, wccRestore},
		[]byte{ordRA}, enc(10), ebc("*"),
		ba(1, 0), []byte{ordRA}, enc(85), []byte{ordGE, 0xC5},
	)...)
	if got := row(c, 0); got[:11] != "********** " {
		t.Fatalf("RA %q", got)
	}
	st := c.Screen()
	if st.Cells[84].Char != 0xC5 || st.Cells[84].Ext.CharSet != CharSetGE || st.Cells[85].Char != 0 {
		t.Fatal("RA with GE")
	}
	// RA to its own address fills the whole buffer
	feed(t, c, cat([]byte{cmdW, wccRestore}, ba(5, 5), []byte{ordRA}, enc(405), ebc("-"))...)
	for i, cell := range c.Screen().Cells {
		if cell.Char != 0x60 {
			t.Fatalf("RA full buffer: cell %d = %02X", i, cell.Char)
		}
	}
	// EUA nulls only unprotected positions
	feed(t, c, cat([]byte{cmdEW, wccRestore},
		[]byte{ordSF, 0x60}, ebc("PROT"), []byte{ordSF, 0x40}, ebc("UNPR"),
		[]byte{ordSF, 0x60}, ebc("PROT"),
		ba(0, 0), []byte{ordEUA}, enc(15), ebc("Q"))...)
	if got := row(c, 0); got[:16] != " PROT      PROTQ" {
		t.Fatalf("EUA %q", got)
	}
}

func TestProgramTab(t *testing.T) {
	c, _ := offline(t, 2)
	feed(t, c, cat([]byte{cmdEW, wccRestore},
		[]byte{ordSF, 0x40}, ebc("AAAAAAAA"),
		ba(0, 10), []byte{ordSF, 0x60},
		ba(0, 20), []byte{ordSF, 0x40}, ebc("BBBBBBBB"),
		ba(0, 30), []byte{ordSF, 0x60},
	)...)
	// PT right after an order (SBA): just moves to the next unprotected
	// field without nulling
	feed(t, c, cat([]byte{cmdW, 0}, ba(0, 3), []byte{ordPT}, ebc("x"))...)
	if got := row(c, 0)[:30]; got != " AAAAAAAA"+strings.Repeat(" ", 12)+"xBBBBBBB " {
		t.Fatalf("PT after order %q", got)
	}
	// PT after data nulls the rest of the field
	feed(t, c, cat([]byte{cmdW, 0}, ba(0, 1), ebc("y"), []byte{ordPT}, ebc("z"))...)
	if got := row(c, 0)[:30]; got != " y"+strings.Repeat(" ", 19)+"zBBBBBBB " {
		t.Fatalf("PT after data %q", got)
	}
	// PT on an unprotected FA steps over it
	feed(t, c, cat([]byte{cmdW, 0}, ba(0, 20), []byte{ordPT}, ebc("w"))...)
	if c.Screen().Cells[21].Char != 0xA6 {
		t.Fatal("PT on FA")
	}
}

func TestAlternateSizes(t *testing.T) {
	for model, want := range map[int][2]int{2: {24, 80}, 3: {32, 80}, 4: {43, 80}, 5: {27, 132}} {
		c, _ := offline(t, model)
		feed(t, c, cmdEWA, wccRestore)
		if st := c.Screen(); st.Rows != want[0] || st.Cols != want[1] || !st.Alternate {
			t.Errorf("model %d EWA: %dx%d", model, st.Rows, st.Cols)
		}
		feed(t, c, snaEW, wccRestore) // SNA command code
		if st := c.Screen(); st.Rows != 24 || st.Cols != 80 || st.Alternate {
			t.Errorf("model %d EW: %dx%d", model, st.Rows, st.Cols)
		}
	}
	if NewClient(9, "").Model() != 2 {
		t.Error("invalid model not defaulted")
	}
}

func TestEraseAllUnprotected(t *testing.T) {
	c, _ := offline(t, 2)
	feed(t, c, cat([]byte{cmdEW, 0},
		[]byte{ordSF, 0x60}, ebc("P"), []byte{ordSF, 0xC1}, ebc("data"),
		[]byte{ordSF, 0x60})...)
	// a write without restore does not lock a keyboard that is not
	// waiting for an AID reply: the first host write ends X SYSTEM
	if l := c.Screen().Lock; l != LockNone {
		t.Fatalf("lock after first write %v", l)
	}
	feed(t, c, snaEAU)
	st := c.Screen()
	if st.Cells[3].Char != 0 || st.Cells[2].FA&FAMDT != 0 || st.Cells[1].Char != 0xD7 {
		t.Fatal("EAU did not clear the unprotected field only")
	}
	if st.Cursor != 3 || st.Lock != LockNone {
		t.Fatalf("EAU cursor %d lock %v", st.Cursor, st.Lock)
	}
}

func TestReadCommands(t *testing.T) {
	c, h := offline(t, 2)
	feed(t, c, cat([]byte{cmdEW, wccRestore},
		[]byte{ordSF, 0x60}, ebc("AB"),
		[]byte{ordSF, 0x41}, ebc("CD"), []byte{0, 0}, ebc("E"), // MDT on
		[]byte{ordSF, 0x60}, ba(0, 1), []byte{ordIC})...)
	// Read Modified: AID none, cursor, SBA + data with nulls suppressed
	feed(t, c, cmdRM)
	want := cat([]byte{aidNone}, enc(1), []byte{ordSBA}, enc(4), ebc("CDE"))
	if got := h.readRecord(); !bytes.Equal(got, want) {
		t.Fatalf("RM % X\nwant % X", got, want)
	}
	// Read Buffer: everything, FAs graphic-converted, nulls included
	feed(t, c, snaRB)
	got := h.readRecord()
	head := cat([]byte{aidNone}, enc(1), []byte{ordSF, 0x60}, ebc("AB"),
		[]byte{ordSF, 0xC1}, ebc("CD"), []byte{0, 0}, ebc("E"), []byte{ordSF, 0x60, 0})
	if !bytes.HasPrefix(got, head) || len(got) != 1+2+1920+3 {
		t.Fatalf("RB % X (len %d)", got[:len(head)], len(got))
	}
	// in extended field mode Read Buffer uses SFE
	feed(t, c, cmdWSF, 0, 5, sfSetReplyMode, 0, replyExtended)
	feed(t, c, cmdRB)
	got = h.readRecord()
	if !bytes.HasPrefix(got, cat([]byte{aidNone}, enc(1), []byte{ordSFE, 1, xa3270, 0x60})) {
		t.Fatalf("RB ext % X", got[:10])
	}
	// short read after PA2, but not for Read Modified All
	c.Key("PA2")
	if got := h.readRecord(); !bytes.Equal(got, []byte{aidPA2}) {
		t.Fatalf("PA2 % X", got)
	}
	feed(t, c, cmdRM)
	if got := h.readRecord(); !bytes.Equal(got, []byte{aidPA2}) {
		t.Fatalf("RM after PA2 % X", got)
	}
	feed(t, c, cmdRMA)
	want = cat([]byte{aidPA2}, enc(1), []byte{ordSBA}, enc(4), ebc("CDE"))
	if got := h.readRecord(); !bytes.Equal(got, want) {
		t.Fatalf("RMA % X", got)
	}
}

func TestReadModifiedUnformatted(t *testing.T) {
	c, h := offline(t, 2)
	feed(t, c, cat([]byte{cmdEW, wccRestore}, ebc("AB"), ba(1, 0), ebc("C"))...)
	c.MoveCursor(2, 0)
	c.TypeChar('d')
	c.Key("Enter")
	want := cat([]byte{aidEnter}, enc(161), ebc("ABCd"))
	if got := h.readRecord(); !bytes.Equal(got, want) {
		t.Fatalf("unformatted RM % X", got)
	}
}

func TestReadModifiedCharacterMode(t *testing.T) {
	c, h := offline(t, 2)
	feed(t, c, cmdWSF, 0, 6, sfSetReplyMode, 0, replyChar, xaForeground)
	feed(t, c, cat([]byte{cmdW, wccRestore}, []byte{ordSF, 0x41},
		[]byte{ordSA, xaForeground, ColorPink}, ebc("A"), []byte{ordSA, xaAll, 0}, ebc("B"),
		[]byte{ordSF, 0x60})...)
	feed(t, c, cmdRM)
	want := cat([]byte{aidNone}, enc(0), []byte{ordSBA}, enc(1),
		[]byte{ordSA, xaForeground, ColorPink}, ebc("A"), []byte{ordSA, xaForeground, 0}, ebc("B"))
	if got := h.readRecord(); !bytes.Equal(got, want) {
		t.Fatalf("char mode RM % X\nwant % X", got, want)
	}
}

// queryReplyModel2 is the expected Query Reply for a model 2 on CP037.
var queryReplyModel2 = []byte{
	0x88,
	0x00, 0x0B, 0x81, 0x80, 0x80, 0x81, 0x85, 0x86, 0x87, 0x88, 0xA6, // summary
	0x00, 0x17, 0x81, 0x81, 0x01, 0x00, 0x00, 0x50, 0x00, 0x18, 0x01, // usable area
	0x00, 0x0A, 0x02, 0xE5, 0x00, 0x02, 0x00, 0x6F, 0x09, 0x0C, 0x07, 0x80,
	0x00, 0x1B, 0x81, 0x85, 0x82, 0x00, 0x09, 0x0C, 0x00, 0x00, 0x00, 0x00, // char sets
	0x07, 0x00, 0x10, 0x00, 0x02, 0xB9, 0x00, 0x25,
	0x01, 0x00, 0xF1, 0x03, 0xC3, 0x01, 0x36,
	0x00, 0x16, 0x81, 0x86, 0x00, 0x08, 0x00, 0xF4, // colour
	0xF1, 0xF1, 0xF2, 0xF2, 0xF3, 0xF3, 0xF4, 0xF4, 0xF5, 0xF5, 0xF6, 0xF6, 0xF7, 0xF7,
	0x00, 0x0F, 0x81, 0x87, 0x05, 0x00, 0xF0, 0xF1, 0xF1, 0xF2, 0xF2, 0xF4, 0xF4, 0xF8, 0xF8, // highlight
	0x00, 0x07, 0x81, 0x88, 0x00, 0x01, 0x02, // reply modes
	0x00, 0x11, 0x81, 0xA6, 0x00, 0x00, 0x0B, 0x01, 0x00, // implicit partition
	0x00, 0x50, 0x00, 0x18, 0x00, 0x50, 0x00, 0x18,
}

func TestQueryReply(t *testing.T) {
	c, h := offline(t, 2)
	// WSF Read Partition Query (partition FF, type 02)
	feed(t, c, cmdWSF, 0x00, 0x05, sfReadPartition, 0xFF, rpQuery)
	if got := h.readRecord(); !bytes.Equal(got, queryReplyModel2) {
		t.Fatalf("Query Reply\n% X\nwant\n% X", got, queryReplyModel2)
	}
	// model 5 reports 27x132 in Usable Area and Implicit Partition
	c5, h5 := offline(t, 5)
	feed(t, c5, snaWSF, 0x00, 0x05, sfReadPartition, 0xFF, rpQuery)
	got := h5.readRecord()
	if !bytes.Contains(got, []byte{0x81, 0x81, 0x01, 0x00, 0x00, 0x84, 0x00, 0x1B}) ||
		!bytes.HasSuffix(got, []byte{0x00, 0x50, 0x00, 0x18, 0x00, 0x84, 0x00, 0x1B}) {
		t.Fatalf("model 5 Query Reply % X", got)
	}
	// Query List (list type) asking for colour only: summary + colour
	feed(t, c, cmdWSF, 0x00, 0x07, sfReadPartition, 0xFF, rpQueryList, 0x00, qrColor)
	got = h.readRecord()
	if len(got) != 1+11+22 || got[15] != qrColor {
		t.Fatalf("Query List % X", got)
	}
	// Query List "all"
	feed(t, c, cmdWSF, 0x00, 0x06, sfReadPartition, 0xFF, rpQueryList, 0x80)
	if got := h.readRecord(); !bytes.Equal(got, queryReplyModel2) {
		t.Fatal("Query List all differs from Query")
	}
	// CP273 reports its CGCSGID 697/273
	if g := cgcsgidFor("273"); g != 697<<16|273 {
		t.Fatalf("CGCSGID %08X", g)
	}
}

func TestWSFOutbound3270AndEraseReset(t *testing.T) {
	c, _ := offline(t, 4)
	ds := cat([]byte{0x00, 0x00, sfOutbound3270, 0x00, cmdEW, wccRestore}, ebc("HI"))
	ds[1] = byte(len(ds))
	feed(t, c, append([]byte{cmdWSF}, ds...)...)
	if row(c, 0)[:2] != "HI" {
		t.Fatal("Outbound 3270DS")
	}
	feed(t, c, cmdWSF, 0x00, 0x04, sfEraseReset, 0x80)
	if st := c.Screen(); st.Rows != 43 || st.Cells[0].Char != 0 {
		t.Fatalf("Erase/Reset alternate: %d rows", st.Rows)
	}
}

func TestScreenText(t *testing.T) {
	c, _ := offline(t, 2)
	feed(t, c, cat([]byte{cmdEW, wccRestore}, ebc("Hello, World"), []byte{ebcDup, ebcFM, 0x0C})...)
	lines := strings.Split(c.ScreenText(), "\n")
	if len(lines) != 24 || len(lines[0]) != 80 {
		t.Fatalf("%d lines, %d cols", len(lines), len(lines[0]))
	}
	if lines[0][:16] != "Hello, World*;  " {
		t.Fatalf("%q", lines[0][:16])
	}
}
