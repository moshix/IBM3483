// Copyright 2026 by moshix. All rights reserved.

package tn3270

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	mrand "math/rand"
	"net"
	"os"
	"testing"
	"time"
)

// memConn is an in-memory connection that serves fixed host data.
type memConn struct {
	in     *bytes.Reader
	closed bool
}

func (m *memConn) Read(p []byte) (int, error) {
	if m.in.Len() == 0 {
		return 0, io.EOF
	}
	return m.in.Read(p)
}
func (m *memConn) Write(p []byte) (int, error) { return len(p), nil }
func (m *memConn) Close() error                { m.closed = true; return nil }

func within(t *testing.T, d time.Duration, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { fn(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not return within %v", what, d)
	}
}

func TestRecordWithoutEORIsCapped(t *testing.T) {
	big := bytes.Repeat([]byte{0x40}, maxRecordLen+10)
	st := newStream(&memConn{in: bytes.NewReader(big)}, "IBM-3278-2-E", "")
	if _, err := st.readRecord(); !errors.Is(err, ErrRecordTooLong) {
		t.Fatalf("readRecord = %v", err)
	}
	c := NewClient(2, "37")
	conn := &memConn{in: bytes.NewReader(big)}
	c.attach(conn)
	if err := c.Run(); !errors.Is(err, ErrRecordTooLong) {
		t.Fatalf("Run = %v", err)
	}
	if !conn.closed {
		t.Fatal("connection left open")
	}
	ok := append(bytes.Repeat([]byte{0x40}, maxRecordLen), tnIAC, tnEOR)
	st = newStream(&memConn{in: bytes.NewReader(ok)}, "IBM-3278-2-E", "")
	if rec, err := st.readRecord(); err != nil || len(rec) != maxRecordLen {
		t.Fatalf("record at the cap: %d bytes, %v", len(rec), err)
	}
}

func TestSubnegotiationWithoutSEIsCapped(t *testing.T) {
	data := append([]byte{tnIAC, tnSB, optTN3270E}, bytes.Repeat([]byte{'A'}, maxSubnegLen+10)...)
	st := newStream(&memConn{in: bytes.NewReader(data)}, "IBM-3278-2-E", "")
	if _, err := st.readRecord(); !errors.Is(err, ErrSubnegTooLong) {
		t.Fatalf("readRecord = %v", err)
	}
	data = []byte{tnIAC, tnSB, optTerminalType}
	for i := 0; i < maxSubnegLen+10; i++ {
		data = append(data, tnIAC, tnIAC)
	}
	st = newStream(&memConn{in: bytes.NewReader(data)}, "IBM-3278-2-E", "")
	if _, err := st.readRecord(); !errors.Is(err, ErrSubnegTooLong) {
		t.Fatalf("readRecord (IAC IAC) = %v", err)
	}
}

// hostWontRead has the host ask for a Read Buffer and then never read the
// reply.
func hostWontRead(t *testing.T) (*Client, chan error) {
	t.Helper()
	cli, host := net.Pipe()
	t.Cleanup(func() { host.Close() })
	c := NewClient(5, "37")
	c.attach(cli)
	runErr := make(chan error, 1)
	go func() { runErr <- c.Run() }()
	_ = host.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := host.Write(frame(nil, []byte{cmdEWA, wccRestore})); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Write(frame(nil, []byte{cmdRB})); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for c.mu.TryLock() {
		c.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("client never started its reply")
		}
		time.Sleep(time.Millisecond)
	}
	return c, runErr
}

func TestDisconnectWhileHostNotReading(t *testing.T) {
	c, runErr := hostWontRead(t)
	within(t, 2*time.Second, "Disconnect", c.Disconnect)
	within(t, 2*time.Second, "Screen", func() { _ = c.Screen() })
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run after hang-up = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return")
	}
}

func TestWriteDeadlineEndsSession(t *testing.T) {
	old := writeTimeout
	writeTimeout = 100 * time.Millisecond
	t.Cleanup(func() { writeTimeout = old })
	c, runErr := hostWontRead(t)
	select {
	case err := <-runErr:
		if err == nil || !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("Run = %v, want a deadline error", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked write not timed out")
	}
	within(t, time.Second, "Screen", func() { _ = c.Screen() })
	if c.Key("Enter") {
		t.Fatal("Enter accepted on a dead session")
	}
}

func TestDisconnectBeforeConnect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	c := NewClient(2, "37")
	c.Disconnect()
	if err := c.Connect(host, port, false); !errors.Is(err, ErrHungUp) {
		t.Fatalf("Connect = %v", err)
	}
	if c.attach(&memConn{in: bytes.NewReader(nil)}) {
		t.Fatal("attach after Disconnect")
	}
	if err := c.Run(); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("Run = %v", err)
	}
	if c.TypeChar('a') || c.Key("Enter") {
		t.Fatal("operator input without a session")
	}
}

func TestDisconnectAbortsTLSHandshake(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	c := NewClient(2, "37")
	errc := make(chan error, 1)
	go func() { errc <- c.Connect(host, port, true) }()
	time.Sleep(100 * time.Millisecond)
	c.Disconnect()
	select {
	case err := <-errc:
		if !errors.Is(err, ErrHungUp) {
			t.Fatalf("Connect = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Connect still running")
	}
}

func TestConnectTLS(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "x"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{{
		Certificate: [][]byte{der}, PrivateKey: key}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		s, err := ln.Accept()
		if err != nil {
			return
		}
		defer s.Close()
		// a classic TN3270 host over TLS writing one screen
		_, _ = s.Write([]byte{tnIAC, tnDO, optTerminalType})
		_, _ = s.Write(frame(nil, cat([]byte{cmdEW, wccRestore}, ebc("TLS OK"))))
		time.Sleep(200 * time.Millisecond)
	}()
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	c := NewClient(2, "37")
	if err := c.Connect(host, port, true); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	go func() { _ = c.Run() }()
	waitFor(t, "TLS screen", func() bool { return row(c, 0)[:6] == "TLS OK" })
	c.Disconnect()
	if tx, rx := c.Traffic(); tx == 0 || rx == 0 {
		t.Fatalf("traffic %d/%d", tx, rx)
	}
}

// TestMalformedRecordsDoNotPanic feeds truncated orders, addresses past the
// buffer and random bytes; each must be processed without a panic, and a
// snapshot must still render.
func TestMalformedRecordsDoNotPanic(t *testing.T) {
	cases := [][]byte{
		{cmdW},
		{cmdEW, wccRestore, ordSBA},
		{cmdEW, wccRestore, ordSBA, 0x7F, 0x7F, 0xC1}, // 4095 > 1919
		{cmdEW, wccRestore, ordSFE, 0x05, xa3270},
		{cmdEW, wccRestore, ordMF, 0x09},
		{cmdEW, wccRestore, ordRA, 0x00},
		{cmdEW, wccRestore, ordRA, 0x00, 0x05, ordGE},
		{cmdEW, wccRestore, ordRA, 0x3F, 0xFF, 0xC1},
		{cmdEW, wccRestore, ordEUA, 0x3F, 0xFF},
		{cmdEW, wccRestore, ordGE},
		{cmdEW, wccRestore, ordSA, xaForeground},
		{cmdWSF, 0x00},
		{cmdWSF, 0x00, 0x01, 0x01},
		{cmdWSF, 0xFF, 0xFF, 0x01, 0xFF},
		{cmdWSF, 0x00, 0x04, sfReadPartition, 0xFF},
		{cmdWSF, 0x00, 0x00, sfOutbound3270, 0x00, cmdEW},
		{cmdRB}, {cmdRM}, {cmdRMA}, {0x99, 0x01},
	}
	r := mrand.New(mrand.NewSource(1))
	for i := 0; i < 2000; i++ {
		n := r.Intn(64) + 1
		rec := make([]byte, n)
		r.Read(rec)
		cmds := []byte{cmdW, cmdEW, cmdEWA, cmdWSF, snaW, snaEW}
		rec[0] = cmds[r.Intn(len(cmds))]
		cases = append(cases, rec)
	}
	for model := 2; model <= 5; model++ {
		c, _ := offline(t, model)
		for _, rec := range cases {
			if err := c.processRecordSafe(rec, false); err != nil {
				t.Fatalf("model %d record % X: %v", model, rec, err)
			}
			// TN3270E framing too, including short headers
			for _, dt := range []byte{dt3270, dtSSCPLU, dtBindImage, dtUnbind} {
				e := append([]byte{dt, 0, rfAlwaysResponse, 0, 1}, rec...)
				if err := c.processRecordSafe(e, true); err != nil {
					t.Fatalf("model %d E record % X: %v", model, e, err)
				}
			}
			if err := c.processRecordSafe([]byte{0, 0}, true); err != nil {
				t.Fatal(err)
			}
			_ = c.Screen()
			_ = c.ScreenText()
			for _, k := range []string{"Tab", "BackTab", "Home", "NewLine", "Delete",
				"Backspace", "EraseEOF", "Insert", "Dup", "FieldMark", "CursorSelect", "Reset"} {
				c.Key(k)
			}
			c.TypeChar('1')
			c.Key("Reset")
		}
	}
}
