// Copyright 2026 by moshix. All rights reserved.

package tn3270

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Client is one TN3270(E) host session with its 3274-style operator model.
// The network reader (Run) and the controller's goroutine (TypeChar, Key,
// MoveCursor, Screen) may call it concurrently.
type Client struct {
	model    int
	termType string
	luName   string

	// mu guards sess, st and fault. A reply to the host is written with mu
	// held (bounded by writeTimeout).
	mu    sync.Mutex
	sess  *session
	st    *stream
	fault error // a panic recovered from an operator action

	// connMu guards the connection lifetime. It is separate from mu so
	// that Disconnect can close a connection while another goroutine holds
	// mu blocked in a write. Lock order: mu, then connMu.
	connMu     sync.Mutex
	conn       io.Closer
	hungUp     bool
	ended      bool // Run returned
	cancelDial context.CancelFunc

	changes atomic.Uint64 // bumped on every visible change
	notify  func()        // optional change callback

	tx, rx atomic.Uint64 // traffic counters
}

// NewClient creates a client for a 3278/3279 model 2-5 (other values mean
// model 2) and an EBCDIC code page ("37", "273", ..., see ebcdic.go).
func NewClient(model int, codepage string) *Client {
	if model < 2 || model > 5 {
		model = 2
	}
	c := &Client{
		model:    model,
		termType: fmt.Sprintf("IBM-3278-%d-E", model),
	}
	c.sess = newSession(model, newCharMap(codepage))
	return c
}

// SetTerminalType overrides the terminal type sent in TERMINAL-TYPE and
// TN3270E DEVICE-TYPE (default IBM-3278-<model>-E). Call before Connect.
func (c *Client) SetTerminalType(t string) { c.termType = t }

// SetLU asks the TN3270E server for a specific LU name (CONNECT). Call
// before Connect; an empty name lets the server pick.
func (c *Client) SetLU(name string) { c.luName = name }

// SetChangeNotify registers fn, called (without any lock held) after each
// change of the screen or the keyboard state. It must not block for long.
// Call before Run.
func (c *Client) SetChangeNotify(fn func()) { c.notify = fn }

// Model returns the 3278 model number (2-5).
func (c *Client) Model() int { return c.model }

// TerminalType returns the terminal type the client announces.
func (c *Client) TerminalType() string { return c.termType }

// Traffic returns the bytes sent to (tx) and received from (rx) the host.
func (c *Client) Traffic() (tx, rx uint64) { return c.tx.Load(), c.rx.Load() }

// Changes returns the change counter (also in ScreenState).
func (c *Client) Changes() uint64 { return c.changes.Load() }

// changed bumps the change counter and calls the notify callback. It must
// be called without c.mu held.
func (c *Client) changed() {
	c.changes.Add(1)
	if c.notify != nil {
		c.notify()
	}
}

// Mode returns the negotiated mode: "TN3270E", "TN3270", or "" while not
// connected or still negotiating.
func (c *Client) Mode() string {
	c.mu.Lock()
	st := c.st
	c.mu.Unlock()
	if st == nil {
		return ""
	}
	return st.mode()
}

// DeviceInfo returns the TN3270E device type and LU name the server
// confirmed ("" in classic TN3270).
func (c *Client) DeviceInfo() (devType, lu string) {
	c.mu.Lock()
	st := c.st
	c.mu.Unlock()
	if st == nil {
		return "", ""
	}
	return st.deviceInfo()
}

// ErrHungUp is returned by Connect when Disconnect was called before or
// while it was dialing.
var ErrHungUp = errors.New("tn3270: disconnected")

// ErrNotConnected is returned by Run without a connection.
var ErrNotConnected = errors.New("tn3270: not connected")

// dialTimeout bounds the TCP dial and the TLS handshake together.
var dialTimeout = 10 * time.Second

// Connect dials host:port, optionally over TLS (certificates are not
// verified: mainframe TN3270 ports often use self-signed ones). Telnet
// negotiation is answered by Run. A Disconnect before or during the dial
// aborts it with ErrHungUp.
func (c *Client) Connect(host, port string, useTLS bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()
	c.connMu.Lock()
	if c.hungUp {
		c.connMu.Unlock()
		return ErrHungUp
	}
	c.cancelDial = cancel
	c.connMu.Unlock()

	addr := net.JoinHostPort(host, port)
	dialer := &net.Dialer{}
	var conn net.Conn
	var err error
	if useTLS {
		td := &tls.Dialer{NetDialer: dialer, Config: &tls.Config{
			ServerName:         host,
			InsecureSkipVerify: true,
		}}
		conn, err = td.DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}

	c.connMu.Lock()
	c.cancelDial = nil
	hungUp := c.hungUp
	c.connMu.Unlock()
	if err != nil {
		if hungUp {
			return ErrHungUp
		}
		return err
	}
	if !c.attach(conn) {
		_ = conn.Close()
		return ErrHungUp
	}
	return nil
}

// attach binds a connection (also used by tests with net.Pipe). It
// reports false, attaching nothing, after Disconnect.
func (c *Client) attach(conn io.ReadWriteCloser) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.connMu.Lock()
	defer c.connMu.Unlock()
	if c.hungUp {
		return false
	}
	raw := conn
	conn = &countingConn{ReadWriteCloser: conn, tx: &c.tx, rx: &c.rx}
	c.conn = conn
	c.st = newStream(conn, c.termType, c.luName)
	c.st.onChange = func() { c.changed() }
	if d, ok := raw.(writeDeadliner); ok {
		c.st.deadline = d
	}
	c.sess.st = c.st
	return true
}

// closeConn closes the attached connection; it needs only connMu.
func (c *Client) closeConn() {
	c.connMu.Lock()
	conn := c.conn
	c.connMu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

// Run is the blocking read loop: it reads records and feeds them to the
// session until the host disconnects, Disconnect is called or an error
// ends the session. A hang-up by either side returns nil.
func (c *Client) Run() error {
	c.mu.Lock()
	st := c.st
	c.mu.Unlock()
	if st == nil {
		return ErrNotConnected
	}
	defer func() {
		c.connMu.Lock()
		c.ended = true
		c.connMu.Unlock()
		c.closeConn()
		c.abortTransfer("Transfer failed: the host connection ended")
		c.changed()
	}()
	c.changed()
	for {
		rec, err := st.readRecord()
		if err != nil {
			c.mu.Lock()
			fault := c.fault
			c.mu.Unlock()
			if fault != nil {
				return fault
			}
			c.connMu.Lock()
			hungUp := c.hungUp
			c.connMu.Unlock()
			if hungUp {
				return nil
			}
			if werr := st.writeError(); werr != nil {
				return werr
			}
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) ||
				errors.Is(err, io.ErrClosedPipe) {
				return nil
			}
			return err
		}
		traceRecord("host", rec)
		if perr := c.processRecordSafe(rec, st.isE()); perr != nil {
			return perr
		}
		c.ftDispatch()
		c.changed()
	}
}

// processRecordSafe processes one record under the lock, turning a panic
// (a malformed data stream slipping past a bounds check) into an error
// that ends only this session.
func (c *Client) processRecordSafe(rec []byte, eMode bool) (err error) {
	c.mu.Lock()
	defer func() {
		c.mu.Unlock()
		if r := recover(); r != nil {
			err = fmt.Errorf("tn3270: recovered from panic while processing record: %v", r)
		}
	}()
	c.sess.processRecord(rec, eMode)
	return nil
}

// Disconnect closes the connection, unblocking Run. It never takes c.mu,
// so it works while a write to a host that stopped reading holds it. A
// Client is one session: after Disconnect it cannot connect again.
func (c *Client) Disconnect() {
	c.connMu.Lock()
	c.hungUp = true
	conn, cancel := c.conn, c.cancelDial
	c.connMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close()
	}
}

// connState reports the connection state; c.mu must be held.
func (c *Client) connState() ConnState {
	c.connMu.Lock()
	attached, ended, hungUp := c.conn != nil, c.ended, c.hungUp
	c.connMu.Unlock()
	switch {
	case !attached || ended || hungUp:
		return StateDisconnected
	}
	switch c.st.mode() {
	case "TN3270E":
		return StateTN3270E
	case "TN3270":
		return StateTN3270
	}
	return StateNegotiating
}

// countingConn counts the bytes that pass through a host connection.
type countingConn struct {
	io.ReadWriteCloser
	tx, rx *atomic.Uint64
}

func (c *countingConn) Read(p []byte) (int, error) {
	n, err := c.ReadWriteCloser.Read(p)
	c.rx.Add(uint64(n))
	return n, err
}

func (c *countingConn) Write(p []byte) (int, error) {
	n, err := c.ReadWriteCloser.Write(p)
	c.tx.Add(uint64(n))
	return n, err
}
