// Copyright 2026 by moshix. All rights reserved.

package tn3270

// IND$FILE transfers end to end against the fake host: the command typed
// into the screen, CUT downloads and uploads through screen frames, a DFT
// download through structured fields, and failure when the host goes away.

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"
)

// ftRecorder records a transfer's events and serves an upload's file.
type ftRecorder struct {
	mu     sync.Mutex
	data   []byte
	ok     bool
	msg    string
	done   chan struct{}
	upload []byte        // the file to upload
	ft     *FTSession    // set by the test once StartTransfer returned
	ready  chan struct{} // closed when ft is set
}

func newFTRecorder(upload []byte) *ftRecorder {
	return &ftRecorder{done: make(chan struct{}), ready: make(chan struct{}), upload: upload}
}

func (r *ftRecorder) setFT(ft *FTSession) { r.ft = ft; close(r.ready) }

func (r *ftRecorder) OnProgress(int64, FTDirection) {}

func (r *ftRecorder) OnComplete(ok bool, msg string, _ int64) {
	r.mu.Lock()
	r.ok, r.msg = ok, msg
	r.mu.Unlock()
	close(r.done)
}

func (r *ftRecorder) OnDownloadData(d []byte) {
	r.mu.Lock()
	r.data = append(r.data, d...)
	r.mu.Unlock()
}

// OnUploadWant hands over the whole file at once from another goroutine,
// as the browser does (the first request comes before StartTransfer
// returns).
func (r *ftRecorder) OnUploadWant(int) {
	go func() {
		<-r.ready
		r.ft.AddSendData(r.upload, true)
	}()
}

func (r *ftRecorder) wait(t *testing.T) (bool, string, []byte) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(3 * time.Second):
		t.Fatal("transfer never completed")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ok, r.msg, r.data
}

// startFT starts a transfer and checks the command the client typed: an
// Enter with the command at the field's first position.
func startFT(t *testing.T, c *Client, h *fakeHost, cfg FTConfig, rec *ftRecorder, at int) {
	t.Helper()
	ft, err := c.StartTransfer(cfg, rec)
	if err != nil {
		t.Fatal(err)
	}
	rec.setFT(ft)
	in := h.readRecord()
	cmd := BuildINDFileCommand(&cfg)
	want := cat([]byte{aidEnter}, encodeAddrBytes(at+len(cmd)), []byte{ordSBA},
		encodeAddrBytes(at), ebc(cmd))
	if !bytes.Equal(in, want) {
		t.Fatalf("command record\n % X\nwant\n % X", in, want)
	}
}

func encodeAddrBytes(a int) []byte {
	e := encodeAddr(a, 1920)
	return []byte{e[0], e[1]}
}

// commandScreen is a formatted screen like ISPF's: a protected prompt,
// the unprotected command field from (0,14), the cursor in the prompt.
func commandScreen() []byte {
	return cat([]byte{cmdEW, wccRestore}, ba(0, 0), []byte{ordSF, codeTable[FAProtected]},
		ebc("COMMAND ===>"), ba(0, 13), []byte{ordSF, codeTable[0]},
		ba(1, 0), []byte{ordSF, codeTable[FAProtected]}, ba(0, 2), []byte{ordIC})
}

// cutFrame writes a CUT frame: chars from position 0 and the skip field
// attribute (protected + numeric) at position 1919 (x3270's O_SF).
func cutFrame(chars ...[]byte) []byte {
	return cat([]byte{cmdEW, wccRestore}, ba(0, 0), cat(chars...),
		ba(23, 79), []byte{ordSF, codeTable[FAProtected|FANumeric]})
}

// enc6 encodes a 6-bit value as the CUT protocol does (table6, EBCDIC).
func enc6(v int) byte { return cutAsc2ebc[cutTable6[v&0x3F]] }

// cutEncode encodes host data for a CUT data frame with the quadrant
// tables (the inverse of what the client decodes).
func cutEncode(data []byte) []byte {
	enc := &FTSession{cutQuadrant: -1}
	var out []byte
	for _, b := range data {
		out = append(out, enc.cutStoreDownload(b)...)
	}
	return out
}

// expectAck reads the client's acknowledgement: Enter (or aid) plus the
// cursor address.
func expectAck(t *testing.T, h *fakeHost, aid byte) []byte {
	t.Helper()
	in := h.readRecord()
	if len(in) < 3 || in[0] != aid {
		t.Fatalf("expected AID %02X, got % X", aid, in)
	}
	return in
}

// TestFTInjectCommandField: the command goes into the first unprotected
// field when the cursor is in a protected one, the field's MDT set.
func TestFTInjectCommandField(t *testing.T) {
	c, h, _ := startSession(t, 2)
	negotiateClassic(t, c, h)
	h.sendRecord(commandScreen()...)
	waitFor(t, "screen", func() bool { return strings.HasPrefix(row(c, 0), " COMMAND") })
	rec := newFTRecorder(nil)
	startFT(t, c, h, FTConfig{HostFilename: "MY.DATA", HostType: HostTSO, ASCII: true, CR: true}, rec, 14)
	if !strings.Contains(row(c, 0), "IND$FILE GET MY.DATA ASCII CRLF") {
		t.Errorf("command not on the screen: %q", row(c, 0))
	}
	if _, err := c.StartTransfer(FTConfig{HostFilename: "X"}, newFTRecorder(nil)); err != ErrTransferActive {
		t.Errorf("second transfer: %v, want ErrTransferActive", err)
	}
	c.Transfer().Cancel()
	if ok, msg, _ := rec.wait(t); ok || msg != "Transfer cancelled" {
		t.Errorf("cancel: ok=%v msg=%q", ok, msg)
	}
	if c.Transfer() != nil {
		t.Error("transfer still attached after cancel")
	}
}

// TestFTInjectCommandTooLong: a command longer than the field is refused
// before anything is sent.
func TestFTInjectCommandTooLong(t *testing.T) {
	c, h, _ := startSession(t, 2)
	negotiateClassic(t, c, h)
	h.sendRecord(cat([]byte{cmdEW, wccRestore}, ba(0, 0), []byte{ordSF, codeTable[0]},
		ba(0, 10), []byte{ordSF, codeTable[FAProtected]})...)
	waitFor(t, "screen", func() bool { return c.Screen().Formatted })
	_, err := c.StartTransfer(FTConfig{HostFilename: "MY.DATA"}, newFTRecorder(nil))
	if err == nil || !strings.Contains(err.Error(), "does not fit") {
		t.Fatalf("err = %v, want a does-not-fit error", err)
	}
	h.quiet()
	if c.Transfer() != nil {
		t.Error("failed transfer left attached")
	}
}

// TestFTCUTDownload: HOST_ACK, a data frame, EOF and XFER_COMPLETE; each
// frame is acknowledged with Enter and the data arrives converted (ASCII,
// CR/LF to LF).
func TestFTCUTDownload(t *testing.T) {
	c, h, _ := startSession(t, 2)
	negotiateClassic(t, c, h)
	// TSO READY: an unformatted screen, the command goes at the cursor
	h.sendRecord(cat([]byte{cmdEW, wccRestore}, ba(0, 0), ebc("READY"), ba(1, 0), []byte{ordIC})...)
	waitFor(t, "READY", func() bool { return strings.HasPrefix(row(c, 0), "READY") })
	rec := newFTRecorder(nil)
	cfg := FTConfig{HostFilename: "MY.DATA", HostType: HostTSO, ASCII: true, CR: true, Remap: true}
	ft, err := c.StartTransfer(cfg, rec)
	if err != nil {
		t.Fatal(err)
	}
	rec.setFT(ft)
	in := h.readRecord() // unformatted: everything on the screen
	if !bytes.Contains(in, ebc("READY")) || !bytes.Contains(in, ebc("IND$FILE GET MY.DATA ASCII CRLF")) {
		t.Fatalf("command record % X", in)
	}

	h.sendRecord(cutFrame([]byte{ftControlCode, 0xC1, 0x81, 0x81})...) // HOST_ACK
	expectAck(t, h, aidEnter)
	waitFor(t, "running", func() bool { return ft.State() == FTRunning })

	text := []byte("HELLO, WORLD\r\nline 2\r\n")
	data := cutEncode(text)
	h.sendRecord(cutFrame([]byte{ftData, 0xC1, enc6(0), enc6(len(data) >> 6), enc6(len(data))}, data)...)
	expectAck(t, h, aidEnter)
	h.sendRecord(cutFrame([]byte{ftData, 0xC2, enc6(0), enc6(0), enc6(2), eofData1, eofData2})...)
	expectAck(t, h, aidEnter)
	h.sendRecord(cutFrame([]byte{ftControlCode, 0xC3, 0x81, 0x89})...) // XFER_COMPLETE
	expectAck(t, h, aidEnter)

	ok, msg, got := rec.wait(t)
	if !ok {
		t.Fatalf("transfer failed: %s", msg)
	}
	if string(got) != "HELLO, WORLD\nline 2\n" {
		t.Errorf("downloaded %q", got)
	}
}

// TestFTCUTUpload: the client answers each data request with a frame in
// the field after position 1 (sequence, checksum, length, data), then the
// EOF marker.
func TestFTCUTUpload(t *testing.T) {
	c, h, _ := startSession(t, 2)
	negotiateClassic(t, c, h)
	h.sendRecord(commandScreen()...)
	waitFor(t, "screen", func() bool { return c.Screen().Formatted })
	file := []byte("HELLO WORLD 123")
	rec := newFTRecorder(file)
	cfg := FTConfig{HostFilename: "MY.DATA", Direction: FTSend, HostType: HostTSO}
	startFT(t, c, h, cfg, rec, 14)

	h.sendRecord(cutFrame([]byte{ftControlCode, 0xC1, 0x81, 0x81})...)
	expectAck(t, h, aidEnter)

	// a data request: type, the upload field's FA, data code, sequence
	dataRequest := func(seq byte) []byte {
		return cutFrame([]byte{ftDataRequest, ordSF, codeTable[0], 0xC1, seq})
	}
	// readUpload decodes the client's frame: Enter, cursor, SBA to 2,
	// then data code, sequence, checksum, length and the data.
	readUpload := func(seq byte) []byte {
		t.Helper()
		in := expectAck(t, h, aidEnter)
		if len(in) < 11 || in[3] != ordSBA || !bytes.Equal(in[4:6], encodeAddrBytes(2)) {
			t.Fatalf("upload frame % X", in)
		}
		f := in[6:]
		if f[1] != seq {
			t.Errorf("frame sequence %02X, want %02X", f[1], seq)
		}
		n := from6(f[3])<<6 | from6(f[4])
		if 5+n > len(f) {
			t.Fatalf("frame length %d beyond % X", n, f)
		}
		return f[5 : 5+n]
	}

	h.sendRecord(dataRequest(0xC5)...)
	frame := readUpload(0xC5)
	dec := &FTSession{cutQuadrant: -1}
	if got := dec.cutUploadConvert(frame); !bytes.Equal(got, file) {
		t.Errorf("uploaded %q, want %q", got, file)
	}
	h.sendRecord(dataRequest(0xC6)...)
	if eof := readUpload(0xC6); !bytes.Equal(eof, []byte{eofData1, eofData2}) {
		t.Errorf("EOF frame % X", eof)
	}
	h.sendRecord(cutFrame([]byte{ftControlCode, 0xC7, 0x81, 0x89})...)
	expectAck(t, h, aidEnter)
	if ok, msg, _ := rec.wait(t); !ok {
		t.Fatalf("transfer failed: %s", msg)
	}
}

// dftSF wraps one DFT structured field (from 0xD0 on) in a WSF record.
func dftSF(body ...byte) []byte {
	n := len(body) + 2
	return cat([]byte{cmdWSF, byte(n >> 8), byte(n)}, body)
}

// dftOpen is a DFT Open request for name (sfLen 0x23, name at 25).
func dftOpen(name string) []byte {
	body := make([]byte, 0x23-2)
	body[0], body[1], body[2] = sfTransferData, 0x00, 0x12
	for i := 3; i < len(body); i++ {
		body[i] = ' '
	}
	copy(body[23:], name)
	return dftSF(body...)
}

// dftData is a DFT Data Insert carrying data.
func dftData(data []byte) []byte {
	n := len(data) + 5
	return dftSF(cat([]byte{sfTransferData, 0x47, 0x04, 0xC0, 0x80, 0x61, byte(n >> 8), byte(n)}, data)...)
}

// TestFTDFTDownload: Open, Data Insert, Close, then the FT:MSG message
// that ends the transfer, each answered with the DFT reply.
func TestFTDFTDownload(t *testing.T) {
	c, h, _ := startSession(t, 2)
	negotiateClassic(t, c, h)
	h.sendRecord(commandScreen()...)
	waitFor(t, "screen", func() bool { return c.Screen().Formatted })
	rec := newFTRecorder(nil)
	cfg := FTConfig{HostFilename: "MY.DATA", HostType: HostTSO, ASCII: true, CR: true}
	startFT(t, c, h, cfg, rec, 14)

	h.sendRecord(dftOpen("FT:DATA")...)
	if in := h.readRecord(); !bytes.Equal(in, []byte{aidSF, 0, 5, 0xD0, 0x00, 0x09}) {
		t.Fatalf("open ack % X", in)
	}
	h.sendRecord(dftData([]byte("ABC\r\nDEF\r\n"))...)
	if in := h.readRecord(); !bytes.Equal(in, []byte{aidSF, 0, 11, 0xD0, 0x47, 0x05, 0x63, 0x06, 0, 0, 0, 1}) {
		t.Fatalf("data ack % X", in)
	}
	h.sendRecord(dftSF(sfTransferData, 0x41, 0x12)...)
	if in := h.readRecord(); !bytes.Equal(in, []byte{aidSF, 0, 5, 0xD0, 0x41, 0x09}) {
		t.Fatalf("close ack % X", in)
	}
	h.sendRecord(dftOpen("FT:MSG ")...)
	h.readRecord()
	h.sendRecord(dftData([]byte("TRANS03 File transfer complete$"))...)
	h.readRecord()
	ok, msg, got := rec.wait(t)
	if !ok {
		t.Fatalf("transfer failed: %s", msg)
	}
	if string(got) != "ABC\nDEF\n" {
		t.Errorf("downloaded %q", got)
	}
}

// TestFTHostGone: a transfer still running when the host disconnects
// fails (and its data is to be discarded).
func TestFTHostGone(t *testing.T) {
	c, h, runErr := startSession(t, 2)
	negotiateClassic(t, c, h)
	h.sendRecord(commandScreen()...)
	waitFor(t, "screen", func() bool { return c.Screen().Formatted })
	rec := newFTRecorder(nil)
	startFT(t, c, h, FTConfig{HostFilename: "MY.DATA"}, rec, 14)
	h.conn.Close()
	if ok, msg, _ := rec.wait(t); ok || !strings.Contains(msg, "connection ended") {
		t.Errorf("ok=%v msg=%q", ok, msg)
	}
	<-runErr
}

// TestFTInjectCommandColumn79: on an unformatted screen the command must
// end by column 79 of the cursor's line; it is never wrapped past it.
func TestFTInjectCommandColumn79(t *testing.T) {
	c, h, _ := startSession(t, 2)
	negotiateClassic(t, c, h)
	// READY, the cursor at row 1 column 50: 29 columns left
	h.sendRecord(cat([]byte{cmdEW, wccRestore}, ba(0, 0), ebc("READY"), ba(1, 50), []byte{ordIC})...)
	waitFor(t, "READY", func() bool { return strings.HasPrefix(row(c, 0), "READY") })
	_, err := c.StartTransfer(FTConfig{HostFilename: "MY.DATA", ASCII: true, CR: true}, newFTRecorder(nil))
	if err == nil || !strings.Contains(err.Error(), "column 79") {
		t.Fatalf("err = %v, want a column 79 error", err)
	}
	h.quiet()
	if strings.TrimSpace(row(c, 1)) != "" {
		t.Errorf("row 1 written: %q", row(c, 1))
	}
}

// cpConsole is a screen like VM CP's console: the echoed command at
// position 0, the input field, and the protected skip status area from
// (23,60), whose field wraps around to cover position 1919 and the
// output area (it covers 1919, but its FA is not AT 1919).
func cpConsole() []byte {
	return cat([]byte{cmdEW, wccRestore}, ba(0, 0), ebc("IND$FILE PUT MY FILE A"),
		ba(22, 0), []byte{ordSF, codeTable[0]},
		ba(23, 60), []byte{ordSF, codeTable[FAProtected|FANumeric]}, ebc("RUNNING"))
}

// TestFTConsoleIsNotAFrame: CP's console screen after the IND$FILE
// command is no CUT frame (the earlier port aborted the transfer with
// PF2 here, and the host's real frames were then ignored: the VM hang).
func TestFTConsoleIsNotAFrame(t *testing.T) {
	c, h, _ := startSession(t, 2)
	negotiateClassic(t, c, h)
	h.sendRecord(commandScreen()...)
	waitFor(t, "screen", func() bool { return c.Screen().Formatted })
	rec := newFTRecorder([]byte("DATA"))
	startFT(t, c, h, FTConfig{HostFilename: "MY FILE A", Direction: FTSend, HostType: HostVM}, rec, 14)
	h.sendRecord(cpConsole()...)
	h.quiet() // no abort, no acknowledgement
	h.sendRecord(cutFrame([]byte{ftControlCode, 0xC1, 0x81, 0x81})...)
	expectAck(t, h, aidEnter)
	waitFor(t, "running", func() bool { return c.Transfer().State() == FTRunning })
}

// TestFTWaitsForKeyboardRestore: a frame written without keyboard
// restore is looked at only once a later record restores the keyboard.
func TestFTWaitsForKeyboardRestore(t *testing.T) {
	c, h, _ := startSession(t, 2)
	negotiateClassic(t, c, h)
	h.sendRecord(commandScreen()...)
	waitFor(t, "screen", func() bool { return c.Screen().Formatted })
	rec := newFTRecorder(nil)
	startFT(t, c, h, FTConfig{HostFilename: "MY.DATA"}, rec, 14)
	frame := cutFrame([]byte{ftControlCode, 0xC1, 0x81, 0x81})
	frame[1] = 0 // WCC without keyboard restore
	h.sendRecord(frame...)
	h.quiet()
	h.sendRecord(cmdW, wccRestore)
	expectAck(t, h, aidEnter)
}

// TestFTCancelAbortsAtHost: Cancel during a transfer answers the host's
// next frame with x3270's abort (control code, frame sequence and reason
// in the response area, PF2); the host's abort message ends the transfer.
// A second Cancel while the host does not answer ends it at once.
func TestFTCancelAbortsAtHost(t *testing.T) {
	c, h, _ := startSession(t, 2)
	negotiateClassic(t, c, h)
	h.sendRecord(commandScreen()...)
	waitFor(t, "screen", func() bool { return c.Screen().Formatted })
	rec := newFTRecorder(nil)
	startFT(t, c, h, FTConfig{HostFilename: "MY.DATA"}, rec, 14)
	h.sendRecord(cutFrame([]byte{ftControlCode, 0xC1, 0x81, 0x81})...)
	expectAck(t, h, aidEnter)
	ft := c.Transfer()
	waitFor(t, "running", func() bool { return ft.State() == FTRunning })

	ft.Cancel()
	if ft.State() != FTAbortWait {
		t.Fatalf("state %d after Cancel, want FTAbortWait", ft.State())
	}
	data := cutEncode([]byte("X"))
	h.sendRecord(cutFrame([]byte{ftData, 0xC5, enc6(0), enc6(0), enc6(len(data))}, data)...)
	expectAck(t, h, pfAIDs[1]) // PF2
	cells := c.Screen().Cells
	if got := []byte{cells[roFrameType].Char, cells[roFrameSeq].Char, cells[roReasonCode].Char,
		cells[roReasonCode+1].Char}; !bytes.Equal(got, []byte{rftControlCode, 0xC5, 0x81, 0x94}) {
		t.Errorf("response area % X", got)
	}
	h.sendRecord(cutFrame([]byte{ftControlCode, 0xC6, 0x81, 0x94}, ebc("TRANS13 cancelled$"))...)
	expectAck(t, h, aidEnter)
	if ok, msg, _ := rec.wait(t); ok || !strings.Contains(msg, "TRANS13") {
		t.Errorf("ok=%v msg=%q", ok, msg)
	}

	// a host that never answers: the second Cancel gives up
	rec2 := newFTRecorder(nil)
	h.sendRecord(commandScreen()...)
	waitFor(t, "screen", func() bool { return c.Screen().Lock == LockNone })
	startFT(t, c, h, FTConfig{HostFilename: "MY.DATA"}, rec2, 14)
	h.sendRecord(cutFrame([]byte{ftControlCode, 0xC1, 0x81, 0x81})...)
	expectAck(t, h, aidEnter)
	ft = c.Transfer()
	waitFor(t, "running", func() bool { return ft.State() == FTRunning })
	ft.Cancel()
	ft.Cancel()
	if ok, msg, _ := rec2.wait(t); ok || msg != "Transfer cancelled" {
		t.Errorf("second cancel: ok=%v msg=%q", ok, msg)
	}
}
