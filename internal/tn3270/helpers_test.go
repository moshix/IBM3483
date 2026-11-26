// Copyright 2026 by moshix. All rights reserved.

package tn3270

import (
	"bytes"
	"net"
	"testing"
	"time"
)

// fakeHost is the host end of a net.Pipe. A pump goroutine drains
// everything the client writes into a channel, so the client never blocks
// on a write while the test is itself writing (net.Pipe is unbuffered).
type fakeHost struct {
	t    *testing.T
	conn net.Conn
	in   chan byte
}

func newFakeHost(t *testing.T, conn net.Conn) *fakeHost {
	h := &fakeHost{t: t, conn: conn, in: make(chan byte, 1<<20)}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := conn.Read(buf)
			for _, b := range buf[:n] {
				h.in <- b
			}
			if err != nil {
				close(h.in)
				return
			}
		}
	}()
	return h
}

// send writes raw bytes to the client.
func (h *fakeHost) send(b ...byte) {
	h.t.Helper()
	_ = h.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := h.conn.Write(b); err != nil {
		h.t.Fatalf("host write: %v", err)
	}
}

// sendRecord sends one record (IAC doubled, IAC EOR appended).
func (h *fakeHost) sendRecord(rec ...byte) {
	h.t.Helper()
	h.send(frame(nil, rec)...)
}

// sendERecord sends 3270-DATA with a TN3270E header.
func (h *fakeHost) sendERecord(dataType, respFlag byte, seq uint16, data ...byte) {
	h.t.Helper()
	hdr := []byte{dataType, 0, respFlag, byte(seq >> 8), byte(seq)}
	h.send(frame(hdr, data)...)
}

// next returns the next byte the client sent.
func (h *fakeHost) next() byte {
	h.t.Helper()
	select {
	case b, ok := <-h.in:
		if !ok {
			h.t.Fatal("client closed the connection")
		}
		return b
	case <-time.After(2 * time.Second):
		h.t.Fatal("timed out waiting for client data")
	}
	return 0
}

// expect reads len(want) bytes and compares them.
func (h *fakeHost) expect(want ...byte) {
	h.t.Helper()
	got := make([]byte, len(want))
	for i := range got {
		got[i] = h.next()
	}
	if !bytes.Equal(got, want) {
		h.t.Fatalf("client sent\n % X\nwant\n % X", got, want)
	}
}

// readRecord reads one record up to IAC EOR, un-doubling IACs.
func (h *fakeHost) readRecord() []byte {
	h.t.Helper()
	var rec []byte
	for {
		b := h.next()
		if b == tnIAC {
			b2 := h.next()
			switch b2 {
			case tnEOR:
				return rec
			case tnIAC:
				rec = append(rec, tnIAC)
			default:
				h.t.Fatalf("unexpected IAC %02X in record % X", b2, rec)
			}
			continue
		}
		rec = append(rec, b)
	}
}

// quiet asserts the client sends nothing for a short while.
func (h *fakeHost) quiet() {
	h.t.Helper()
	select {
	case b := <-h.in:
		h.t.Fatalf("client sent unexpected byte %02X", b)
	case <-time.After(50 * time.Millisecond):
	}
}

// sb builds IAC SB opt ... IAC SE.
func sb(opt byte, body ...byte) []byte {
	out := []byte{tnIAC, tnSB, opt}
	out = append(out, body...)
	return append(out, tnIAC, tnSE)
}

// startSession attaches a client of the given model to a fake host and
// starts Run. It returns the Run result channel.
func startSession(t *testing.T, model int) (*Client, *fakeHost, chan error) {
	t.Helper()
	return startSessionModel(t, model, nil)
}

// startSessionWith is startSession for model 2 with a setup hook run
// before the connection is attached.
func startSessionWith(t *testing.T, setup func(*Client)) (*Client, *fakeHost, chan error) {
	t.Helper()
	return startSessionModel(t, 2, setup)
}

func startSessionModel(t *testing.T, model int, setup func(*Client)) (*Client, *fakeHost, chan error) {
	t.Helper()
	cli, host := net.Pipe()
	t.Cleanup(func() { host.Close(); cli.Close() })
	c := NewClient(model, "37")
	if setup != nil {
		setup(c)
	}
	if !c.attach(cli) {
		t.Fatal("attach failed")
	}
	h := newFakeHost(t, host)
	runErr := make(chan error, 1)
	go func() { runErr <- c.Run() }()
	return c, h, runErr
}

// waitFor polls cond until it holds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// negotiateE runs a complete TN3270E negotiation with the given function
// list in the host's FUNCTIONS IS.
func negotiateE(t *testing.T, c *Client, h *fakeHost, funcs ...byte) {
	t.Helper()
	h.send(tnIAC, tnDO, optTN3270E)
	h.expect(tnIAC, tnWILL, optTN3270E)
	h.send(sb(optTN3270E, teSend, teDeviceType)...)
	h.expect(sb(optTN3270E, append([]byte{teDeviceType, teRequest}, c.TerminalType()...)...)...)
	is := append([]byte{teDeviceType, teIs}, c.TerminalType()...)
	is = append(is, teConnect)
	is = append(is, "LU0001"...)
	h.send(sb(optTN3270E, is...)...)
	h.expect(sb(optTN3270E, teFunctions, teRequest, fnBindImage, fnResponses)...)
	h.send(sb(optTN3270E, append([]byte{teFunctions, teIs}, funcs...)...)...)
	waitFor(t, "TN3270E mode", func() bool { return c.Mode() == "TN3270E" })
}

// negotiateClassic runs the classic TN3270 option exchange.
func negotiateClassic(t *testing.T, c *Client, h *fakeHost) {
	t.Helper()
	h.send(tnIAC, tnDO, optTerminalType)
	h.expect(tnIAC, tnWILL, optTerminalType)
	h.send(sb(optTerminalType, sbSEND)...)
	h.expect(sb(optTerminalType, append([]byte{sbIS}, c.TerminalType()...)...)...)
	h.send(tnIAC, tnDO, optEndOfRecord, tnIAC, tnWILL, optEndOfRecord,
		tnIAC, tnDO, optBinary, tnIAC, tnWILL, optBinary)
	h.expect(tnIAC, tnWILL, optEndOfRecord, tnIAC, tnDO, optEndOfRecord,
		tnIAC, tnWILL, optBinary, tnIAC, tnDO, optBinary)
	waitFor(t, "TN3270 mode", func() bool { return c.Mode() == "TN3270" })
}

// offline returns a client with an attached pipe whose output is drained
// by a fake host, for data-stream and keyboard tests that feed records
// directly (classic framing, no Run loop).
func offline(t *testing.T, model int) (*Client, *fakeHost) {
	t.Helper()
	cli, host := net.Pipe()
	t.Cleanup(func() { host.Close(); cli.Close() })
	c := NewClient(model, "37")
	c.attach(cli)
	return c, newFakeHost(t, host)
}

// feed processes one host record (classic framing) synchronously.
func feed(t *testing.T, c *Client, rec ...byte) {
	t.Helper()
	if err := c.processRecordSafe(rec, false); err != nil {
		t.Fatal(err)
	}
}

// ba encodes a row/col as a 12-bit SBA address for an 80-column screen.
func ba(row, col int) []byte {
	e := encodeAddr(row*80+col, 1920)
	return []byte{ordSBA, e[0], e[1]}
}

// ebc converts ASCII text to CP037.
func ebc(s string) []byte {
	m := newCharMap("37")
	out := make([]byte, 0, len(s))
	for _, r := range s {
		out = append(out, m.toRemoteRune(r))
	}
	return out
}

// cat concatenates byte slices.
func cat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// row returns one text row of the screen.
func row(c *Client, r int) string {
	lines := bytes.Split([]byte(c.ScreenText()), []byte("\n"))
	return string(lines[r])
}
