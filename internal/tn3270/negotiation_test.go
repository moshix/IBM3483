// Copyright 2026 by moshix. All rights reserved.

package tn3270

import (
	"testing"
)

// The test screen every negotiation test writes: Erase/Write, WCC with
// keyboard restore, a protected field "HELLO" at row 0, a 9-position
// unprotected field at row 1 with the cursor in it.
var helloScreen = cat([]byte{cmdEW, wccRestore, ordSF, 0x60}, ebc("HELLO"),
	ba(1, 0), []byte{ordSF, 0x40, ordIC}, ba(1, 10), []byte{ordSF, 0x60})

func TestNegotiateTN3270E(t *testing.T) {
	c, h, _ := startSession(t, 2)
	negotiateE(t, c, h, fnBindImage, fnResponses)
	if dev, lu := c.DeviceInfo(); dev != "IBM-3278-2-E" || lu != "LU0001" {
		t.Fatalf("DeviceInfo = %q %q", dev, lu)
	}
	if got := c.Screen().Conn; got != StateTN3270E {
		t.Fatalf("Conn = %v", got)
	}
	// 3270-DATA asking for a response always
	h.sendERecord(dt3270, rfAlwaysResponse, 7, helloScreen...)
	h.expect(frame([]byte{dtResponse, 0, rfPositive, 0, 7}, []byte{respDeviceEnd})...)
	if got := row(c, 0); got[1:6] != "HELLO" {
		t.Fatalf("row 0 = %q", got)
	}
	st := c.Screen()
	if st.Lock != LockNone || st.Cursor != 81 {
		t.Fatalf("lock %v cursor %d", st.Lock, st.Cursor)
	}
	// Enter goes back with a 3270-DATA header (sequence 0)
	c.TypeChar('x')
	if !c.Key("Enter") {
		t.Fatal("Enter refused")
	}
	rec := h.readRecord()
	want := cat([]byte{dt3270, 0, 0, 0, 0, aidEnter}, enc(82), []byte{ordSBA}, enc(81), ebc("x"))
	if string(rec) != string(want) {
		t.Fatalf("inbound % X\nwant      % X", rec, want)
	}
	// an unknown command with ERROR-RESPONSE gets a negative response
	h.sendERecord(dt3270, rfErrorResponse, 8, 0x99)
	h.expect(frame([]byte{dtResponse, 0, rfNegative, 0, 8}, []byte{respCommandReject})...)
	// SCS and NVT data are ignored
	h.sendERecord(dtSCS, 0, 9, 0x40, 0x40)
	h.sendERecord(dtNVT, 0, 10, 'h', 'i')
	h.quiet()
	if got := row(c, 0); got[1:6] != "HELLO" {
		t.Fatalf("row 0 after SCS/NVT = %q", got)
	}
}

func enc(a int) []byte {
	e := encodeAddr(a, 1920)
	return e[:]
}

func TestNegotiateTN3270ENoFunctions(t *testing.T) {
	c, h, _ := startSession(t, 3)
	negotiateE(t, c, h)
	if c.st.hasFunction(fnResponses) {
		t.Fatal("RESPONSES active although not agreed")
	}
	// no response is sent even when asked for
	h.sendERecord(dt3270, rfAlwaysResponse, 1, helloScreen...)
	h.quiet()
}

func TestNegotiateFunctionsCounterRequest(t *testing.T) {
	c, h, _ := startSession(t, 2)
	h.send(tnIAC, tnDO, optTN3270E)
	h.expect(tnIAC, tnWILL, optTN3270E)
	h.send(sb(optTN3270E, teSend, teDeviceType)...)
	h.readRecordSB()
	h.send(sb(optTN3270E, append([]byte{teDeviceType, teIs}, "IBM-3278-2-E"...)...)...)
	h.expect(sb(optTN3270E, teFunctions, teRequest, fnBindImage, fnResponses)...)
	// the host wants SYSREQ too: the client counters with what it can do
	h.send(sb(optTN3270E, teFunctions, teRequest, fnResponses, fnSysreq)...)
	h.expect(sb(optTN3270E, teFunctions, teRequest, fnResponses)...)
	// the host settles for RESPONSES: the client confirms with IS
	h.send(sb(optTN3270E, teFunctions, teRequest, fnResponses)...)
	h.expect(sb(optTN3270E, teFunctions, teIs, fnResponses)...)
	waitFor(t, "TN3270E", func() bool { return c.Mode() == "TN3270E" })
}

// readRecordSB skips one subnegotiation from the client.
func (h *fakeHost) readRecordSB() {
	h.t.Helper()
	for {
		if h.next() == tnIAC && h.next() == tnSE {
			return
		}
	}
}

func TestNegotiateFallbackAfterReject(t *testing.T) {
	c, h, _ := startSession(t, 4)
	h.send(tnIAC, tnDO, optTN3270E)
	h.expect(tnIAC, tnWILL, optTN3270E)
	h.send(sb(optTN3270E, teSend, teDeviceType)...)
	h.expect(sb(optTN3270E, append([]byte{teDeviceType, teRequest}, "IBM-3278-4-E"...)...)...)
	h.send(sb(optTN3270E, teDeviceType, teReject, teReason, 0x04)...)
	h.expect(tnIAC, tnWONT, optTN3270E)
	// a later DO TN3270E is refused
	h.send(tnIAC, tnDO, optTN3270E)
	h.expect(tnIAC, tnWONT, optTN3270E)
	negotiateClassic(t, c, h)
	h.sendRecord(helloScreen...)
	waitFor(t, "screen", func() bool { return row(c, 0)[1:6] == "HELLO" })
	if st := c.Screen(); st.Conn != StateTN3270 || st.Rows != 24 {
		t.Fatalf("conn %v rows %d", st.Conn, st.Rows)
	}
	// classic inbound has no header
	c.Key("PA1")
	if rec := h.readRecord(); string(rec) != string([]byte{aidPA1}) {
		t.Fatalf("PA1 inbound % X", rec)
	}
}

func TestNegotiateClassicOnly(t *testing.T) {
	c, h, _ := startSession(t, 5)
	if c.Mode() != "" || c.Screen().Conn != StateNegotiating {
		t.Fatal("mode before negotiation")
	}
	negotiateClassic(t, c, h)
	if c.TerminalType() != "IBM-3278-5-E" {
		t.Fatalf("terminal type %q", c.TerminalType())
	}
	// repeated requests do not produce repeated answers (no loops)
	h.send(tnIAC, tnDO, optBinary, tnIAC, tnWILL, optBinary)
	h.quiet()
	// unknown options are refused, timing mark answered
	h.send(tnIAC, tnDO, 31, tnIAC, tnWILL, 1, tnIAC, tnDO, optTimingMark)
	h.expect(tnIAC, tnWONT, 31, tnIAC, tnDONT, 1, tnIAC, tnWILL, optTimingMark)
	// an IAC IAC in data is a literal 0xFF; a host EWA on a model 5
	h.sendRecord(cmdEWA, wccRestore, ordSBA, 0x40, 0x40, 0xFF)
	waitFor(t, "EWA", func() bool { st := c.Screen(); return st.Cols == 132 && st.Cells[0].Char == 0xFF })
	if st := c.Screen(); st.Rows != 27 {
		t.Fatalf("rows %d", st.Rows)
	}
}

func TestDontTN3270EFallsBack(t *testing.T) {
	c, h, _ := startSession(t, 2)
	h.send(tnIAC, tnDO, optTN3270E)
	h.expect(tnIAC, tnWILL, optTN3270E)
	h.send(tnIAC, tnDONT, optTN3270E)
	h.expect(tnIAC, tnWONT, optTN3270E)
	negotiateClassic(t, c, h)
}

func TestLUNameRequested(t *testing.T) {
	cliC, h, _ := startSessionLU(t, "TERM42")
	h.send(tnIAC, tnDO, optTN3270E)
	h.expect(tnIAC, tnWILL, optTN3270E)
	h.send(sb(optTN3270E, teSend, teDeviceType)...)
	body := append([]byte{teDeviceType, teRequest}, "IBM-3278-2-E"...)
	body = append(body, teConnect)
	body = append(body, "TERM42"...)
	h.expect(sb(optTN3270E, body...)...)
	_ = cliC
}

func startSessionLU(t *testing.T, lu string) (*Client, *fakeHost, chan error) {
	t.Helper()
	c, h, errc := startSessionWith(t, func(c *Client) { c.SetLU(lu) })
	return c, h, errc
}

func TestAttnSendsIP(t *testing.T) {
	c, h, _ := startSession(t, 2)
	negotiateE(t, c, h, fnResponses)
	h.sendERecord(dt3270, 0, 1, helloScreen...)
	waitFor(t, "screen", func() bool { return c.Screen().Lock == LockNone })
	c.Key("Enter")
	h.readRecord()
	// Attn works while the keyboard is locked
	if c.Screen().Lock != LockClock || !c.Key("Attn") {
		t.Fatal("Attn refused")
	}
	h.expect(tnIAC, tnIP)
}

func TestHostHangupEndsRun(t *testing.T) {
	c, h, errc := startSession(t, 2)
	negotiateClassic(t, c, h)
	h.conn.Close()
	if err := <-errc; err != nil {
		t.Fatalf("Run = %v", err)
	}
	if st := c.Screen(); st.Conn != StateDisconnected || st.Lock != LockNotConnected {
		t.Fatalf("after hang-up conn %v lock %v", st.Conn, st.Lock)
	}
}

func TestSSCPLUMode(t *testing.T) {
	c, h, _ := startSession(t, 2)
	negotiateE(t, c, h, fnBindImage, fnResponses)
	h.sendERecord(dtSSCPLU, 0, 1, cat(ebc("USS MSG10"), []byte{ebcNL}, ebc("ENTER:"))...)
	waitFor(t, "SSCP text", func() bool { return c.Screen().SSCP })
	if row(c, 0)[:9] != "USS MSG10" || row(c, 1)[:6] != "ENTER:" {
		t.Fatalf("screen\n%s", c.ScreenText())
	}
	if c.Screen().Lock != LockNone {
		t.Fatal("keyboard locked in SSCP-LU mode")
	}
	for _, r := range "LOGON" {
		c.TypeChar(r)
	}
	if c.Key("PF3") {
		t.Fatal("PF3 accepted in SSCP-LU mode")
	}
	c.Key("Reset")
	c.Key("Enter")
	rec := h.readRecord()
	if string(rec) != string(cat([]byte{dtSSCPLU, 0, 0, 0, 0}, ebc("LOGON"))) {
		t.Fatalf("SSCP inbound % X", rec)
	}
	// BIND (model 2: 24x80 both) ends SSCP-LU mode, data is 3270 again
	bind := make([]byte, 28)
	bind[0] = bindRU
	bind[bindOffSize] = 0x02
	h.sendERecord(dtBindImage, 0, 2, bind...)
	h.sendERecord(dt3270, 0, 3, helloScreen...)
	waitFor(t, "3270 screen", func() bool { return !c.Screen().SSCP && row(c, 0)[1:6] == "HELLO" })
	h.sendERecord(dtUnbind, 0, 4, 0x32, 0x01)
	waitFor(t, "unbind", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return !c.sess.bound })
}

func TestBindImageSizes(t *testing.T) {
	c, _ := offline(t, 5)
	bind := make([]byte, 28)
	bind[0] = bindRU
	bind[bindOffSize] = 0x7F
	bind[bindOffRows], bind[bindOffCols] = 24, 80
	bind[bindOffAltRow], bind[bindOffAltCol] = 27, 132
	c.processRecordSafe(append([]byte{dtBindImage, 0, 0, 0, 0}, bind...), true)
	feed(t, c, cmdEWA, wccRestore)
	if st := c.Screen(); st.Rows != 27 || st.Cols != 132 {
		t.Fatalf("EWA after BIND: %dx%d", st.Rows, st.Cols)
	}
	// 0x7E: both sizes the explicit one; an impossible size is ignored
	bind[bindOffSize] = 0x7E
	bind[bindOffRows], bind[bindOffCols] = 60, 160
	c.processRecordSafe(append([]byte{dtBindImage, 0, 0, 0, 0}, bind...), true)
	feed(t, c, cmdEWA, wccRestore)
	if st := c.Screen(); st.Rows != 27 || st.Cols != 132 {
		t.Fatalf("bad BIND applied: %dx%d", st.Rows, st.Cols)
	}
	bind[bindOffRows], bind[bindOffCols] = 24, 80
	c.processRecordSafe(append([]byte{dtBindImage, 0, 0, 0, 0}, bind...), true)
	feed(t, c, cmdEWA, wccRestore)
	if st := c.Screen(); st.Rows != 24 || st.Cols != 80 {
		t.Fatalf("BIND 7E: %dx%d", st.Rows, st.Cols)
	}
}
