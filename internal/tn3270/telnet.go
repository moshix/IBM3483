// Copyright 2026 by moshix. All rights reserved.

package tn3270

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// telnet.go is the transport layer: the IAC/telnet state machine, the
// TN3270E negotiation of RFC 2355 with its fall back to classic TN3270
// (RFC 1576: TERMINAL-TYPE + EOR + BINARY), and the IAC EOR record framing.
// It wraps any io.ReadWriteCloser so tests can drive it with net.Pipe.

// Telnet commands and options.
const (
	tnEOR  = 239 // end-of-record marker (after IAC)
	tnSE   = 240
	tnIP   = 244 // Interrupt Process: the 3270 ATTN key
	tnSB   = 250
	tnWILL = 251
	tnWONT = 252
	tnDO   = 253
	tnDONT = 254
	tnIAC  = 255

	optBinary       = 0
	optTimingMark   = 6
	optTerminalType = 24
	optEndOfRecord  = 25
	optTN3270E      = 40

	sbIS   = 0 // TERMINAL-TYPE IS
	sbSEND = 1 // TERMINAL-TYPE SEND
)

// TN3270E subnegotiation codes (RFC 2355 section 7).
const (
	teAssociate  = 0
	teConnect    = 1
	teDeviceType = 2
	teFunctions  = 3
	teIs         = 4
	teReason     = 5
	teReject     = 6
	teRequest    = 7
	teSend       = 8
)

// TN3270E functions (RFC 2355 section 7). The client requests BIND-IMAGE
// and RESPONSES; SYSREQ and the printer functions are never agreed to.
const (
	fnBindImage   = 0
	fnDataStream  = 1
	fnResponses   = 2
	fnSCSCtlCodes = 3
	fnSysreq      = 4
)

// requestedFunctions is the FUNCTIONS REQUEST list the client sends first.
var requestedFunctions = []byte{fnBindImage, fnResponses}

// TN3270E header data types (RFC 2355 section 8.1).
const (
	dt3270      = 0x00
	dtSCS       = 0x01
	dtResponse  = 0x02
	dtBindImage = 0x03
	dtUnbind    = 0x04
	dtNVT       = 0x05
	dtRequest   = 0x06
	dtSSCPLU    = 0x07
	dtPrintEOJ  = 0x08
)

// TN3270E header response-flag values for 3270-DATA sent by the host, and
// for the RESPONSE messages the client sends back.
const (
	rfNoResponse     = 0x00
	rfErrorResponse  = 0x01
	rfAlwaysResponse = 0x02

	rfPositive = 0x00
	rfNegative = 0x01

	// response data bytes
	respDeviceEnd     = 0x00 // positive: successful completion
	respCommandReject = 0x00 // negative: unknown command
)

// IAC state-machine states.
const (
	stData = iota
	stHaveIAC
	stHaveVerb
	stHaveSB
	stHaveSBIAC
)

// eorMarker is returned by getByte at an IAC EOR.
const eorMarker = -1000

// maxRecordLen caps one reassembled record (after IAC un-doubling). A full
// 27x132 screen written with an SFE per cell stays far below it; a host
// that never sends IAC EOR must not grow the buffer without limit.
const maxRecordLen = 64 * 1024

// maxSubnegLen caps one telnet subnegotiation (IAC SB ... IAC SE). The
// ones a TN3270(E) host sends are a few dozen bytes.
const maxSubnegLen = 4096

// Errors that end a session.
var (
	ErrRecordTooLong = errors.New("tn3270: host record exceeds 64 KB without end-of-record")
	ErrSubnegTooLong = errors.New("tn3270: telnet subnegotiation exceeds 4 KB without SE")
)

// writeDeadliner is the part of net.Conn writeRaw uses to bound a write.
type writeDeadliner interface {
	SetWriteDeadline(t time.Time) error
}

// writeTimeout bounds one write to the host. Replies are written with the
// client lock held, so a host that stops reading would otherwise freeze
// the session (and the emulated terminal driving it) for good.
var writeTimeout = 20 * time.Second

// stream is one telnet connection to a TN3270(E) host.
type stream struct {
	conn io.ReadWriteCloser
	r    *bufio.Reader

	state int
	verb  byte
	sbBuf []byte

	termType string // e.g. "IBM-3278-2-E"
	luName   string // TN3270E CONNECT name; "" lets the server pick

	wmu      sync.Mutex     // serialises writes (reader vs operator)
	deadline writeDeadliner // nil if the transport has no deadlines

	errMu    sync.Mutex
	writeErr error // the write failure that ended the session

	// nmu guards the negotiated state below: the reader goroutine changes
	// it, the operator goroutine reads it to frame inbound records.
	nmu        sync.Mutex
	local      map[byte]bool // options we agreed to perform (WILL sent)
	remote     map[byte]bool // options the host performs (DO sent)
	eRefused   bool          // TN3270E given up: classic TN3270 only
	eActive    bool          // TN3270E functions agreed: records carry headers
	functions  []byte        // the agreed TN3270E functions
	devType    string        // DEVICE-TYPE IS from the host
	lu         string        // CONNECT name from the host
	ttSent     bool          // TERMINAL-TYPE IS sent (classic path)
	seq        uint16        // TN3270E sequence number of our records
	funcRounds int           // FUNCTIONS REQUESTs we countered

	// onChange is called (from the reader goroutine) whenever the
	// negotiated mode changes; the client bumps its change counter.
	onChange func()
}

// newStream wraps a connection.
func newStream(conn io.ReadWriteCloser, termType, luName string) *stream {
	return &stream{
		conn:     conn,
		r:        bufio.NewReader(conn),
		state:    stData,
		termType: termType,
		luName:   luName,
		local:    map[byte]bool{},
		remote:   map[byte]bool{},
	}
}

// ── raw output ───────────────────────────────────────────────────────────

// writeRaw sends b to the host. A failed or timed-out write is fatal to the
// session: the connection is closed (ending the read loop, which reports
// the error) and every later write fails at once.
func (s *stream) writeRaw(b []byte) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if err := s.writeError(); err != nil {
		return err
	}
	if s.deadline != nil {
		_ = s.deadline.SetWriteDeadline(time.Now().Add(writeTimeout))
	}
	_, err := s.conn.Write(b)
	if err != nil {
		s.errMu.Lock()
		s.writeErr = fmt.Errorf("tn3270: write to host failed: %w", err)
		s.errMu.Unlock()
		_ = s.conn.Close()
	}
	return err
}

// writeError returns the error that ended writing to the host, if any.
func (s *stream) writeError() error {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return s.writeErr
}

func (s *stream) close() error { return s.conn.Close() }

// changed reports a mode change to the client.
func (s *stream) changed() {
	if s.onChange != nil {
		s.onChange()
	}
}

// ── negotiated state (read by the client) ───────────────────────────────

// isE reports whether records carry the 5-byte TN3270E header.
func (s *stream) isE() bool {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	return s.eActive
}

// hasFunction reports whether TN3270E function fn was agreed.
func (s *stream) hasFunction(fn byte) bool {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	if !s.eActive {
		return false
	}
	for _, f := range s.functions {
		if f == fn {
			return true
		}
	}
	return false
}

// mode returns "TN3270E", "TN3270" or "" while still negotiating. Classic
// TN3270 counts as negotiated once the terminal type was sent and EOR and
// BINARY are on in both directions.
func (s *stream) mode() string {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	switch {
	case s.eActive:
		return "TN3270E"
	case s.ttSent && s.local[optEndOfRecord] && s.remote[optEndOfRecord] &&
		s.local[optBinary] && s.remote[optBinary]:
		return "TN3270"
	}
	return ""
}

// deviceInfo returns the TN3270E device type and LU name the host
// confirmed ("" in classic TN3270).
func (s *stream) deviceInfo() (devType, lu string) {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	return s.devType, s.lu
}

// ── IAC state machine ────────────────────────────────────────────────────

// getByte returns the next data byte, answering telnet negotiation as it
// goes. It returns eorMarker at an IAC EOR, or an error on disconnect or a
// subnegotiation past maxSubnegLen.
func (s *stream) getByte() (int, error) {
	for {
		b, err := s.r.ReadByte()
		if err != nil {
			return 0, err
		}
		switch s.state {
		case stData:
			if b == tnIAC {
				s.state = stHaveIAC
			} else {
				return int(b), nil
			}
		case stHaveIAC:
			s.state = stData
			switch b {
			case tnIAC:
				return int(tnIAC), nil // escaped 0xFF: a literal data byte
			case tnDO, tnDONT, tnWILL, tnWONT:
				s.verb = b
				s.state = stHaveVerb
			case tnSB:
				s.state = stHaveSB
				s.sbBuf = s.sbBuf[:0]
			case tnEOR:
				return eorMarker, nil
			}
			// other commands (NOP, GA, AYT, ...) are ignored
		case stHaveVerb:
			s.state = stData
			s.doVerb(s.verb, b)
		case stHaveSB:
			if b == tnIAC {
				s.state = stHaveSBIAC
				continue
			}
			if len(s.sbBuf) >= maxSubnegLen {
				return 0, ErrSubnegTooLong
			}
			s.sbBuf = append(s.sbBuf, b)
		case stHaveSBIAC:
			switch b {
			case tnIAC:
				if len(s.sbBuf) >= maxSubnegLen {
					return 0, ErrSubnegTooLong
				}
				s.sbBuf = append(s.sbBuf, tnIAC)
				s.state = stHaveSB
			case tnSE:
				s.state = stData
				s.doSB(s.sbBuf)
			default:
				s.state = stHaveSB // malformed; keep collecting
			}
		}
	}
}

// supportedLocal reports whether we agree to perform option opt.
func (s *stream) supportedLocal(opt byte) bool {
	switch opt {
	case optBinary, optEndOfRecord, optTerminalType:
		return true
	case optTN3270E:
		return !s.eRefused
	}
	return false
}

// doVerb answers DO/DONT/WILL/WONT. It replies only when an option really
// changes state (a light form of RFC 1143), so two sides that both answer
// every request cannot loop.
func (s *stream) doVerb(verb, opt byte) {
	var reply []byte
	s.nmu.Lock()
	switch verb {
	case tnDO:
		switch {
		case opt == optTimingMark:
			// timing mark is answered every time, never "on"
			reply = []byte{tnIAC, tnWILL, opt}
		case s.supportedLocal(opt):
			if !s.local[opt] {
				s.local[opt] = true
				reply = []byte{tnIAC, tnWILL, opt}
			}
		default:
			reply = []byte{tnIAC, tnWONT, opt}
		}
	case tnDONT:
		if s.local[opt] {
			s.local[opt] = false
			reply = []byte{tnIAC, tnWONT, opt}
		}
		if opt == optTN3270E {
			// the host does not want TN3270E: classic TN3270
			s.eRefused = true
			s.eActive = false
		}
	case tnWILL:
		switch opt {
		case optBinary, optEndOfRecord:
			if !s.remote[opt] {
				s.remote[opt] = true
				reply = []byte{tnIAC, tnDO, opt}
			}
		default:
			reply = []byte{tnIAC, tnDONT, opt}
		}
	case tnWONT:
		if s.remote[opt] {
			s.remote[opt] = false
			reply = []byte{tnIAC, tnDONT, opt}
		}
	}
	s.nmu.Unlock()
	if reply != nil {
		_ = s.writeRaw(reply)
	}
	s.changed()
}

// doSB answers a subnegotiation: TERMINAL-TYPE SEND and the TN3270E
// DEVICE-TYPE / FUNCTIONS exchange.
func (s *stream) doSB(sb []byte) {
	if len(sb) == 0 {
		return
	}
	switch sb[0] {
	case optTerminalType:
		if len(sb) < 2 || sb[1] != sbSEND {
			return
		}
		out := []byte{tnIAC, tnSB, optTerminalType, sbIS}
		out = append(out, s.termType...)
		out = append(out, tnIAC, tnSE)
		s.nmu.Lock()
		s.ttSent = true
		s.nmu.Unlock()
		_ = s.writeRaw(out)
	case optTN3270E:
		s.doTN3270E(sb[1:])
	}
	s.changed()
}

// doTN3270E runs the client side of the RFC 2355 negotiation:
//
//	host: SEND DEVICE-TYPE
//	us:   DEVICE-TYPE REQUEST <type> [CONNECT <lu>]
//	host: DEVICE-TYPE IS <type> CONNECT <lu>   (or REJECT REASON <code>)
//	us:   FUNCTIONS REQUEST <list>
//	host: FUNCTIONS IS <list>                  (or FUNCTIONS REQUEST <other>)
//	us:   FUNCTIONS IS <other>                 (only if it is a subset)
//
// A REJECT, or a function list we cannot live with, ends TN3270E: we send
// WONT TN3270E and the host carries on with classic TN3270 negotiation.
func (s *stream) doTN3270E(sb []byte) {
	if len(sb) < 2 {
		return
	}
	switch {
	case sb[0] == teSend && sb[1] == teDeviceType:
		out := []byte{tnIAC, tnSB, optTN3270E, teDeviceType, teRequest}
		out = append(out, s.termType...)
		if s.luName != "" {
			out = append(out, teConnect)
			out = append(out, s.luName...)
		}
		out = append(out, tnIAC, tnSE)
		_ = s.writeRaw(out)

	case sb[0] == teDeviceType && sb[1] == teIs:
		// <type> [CONNECT <lu>]
		rest := sb[2:]
		dev, lu := rest, []byte(nil)
		for i, b := range rest {
			if b == teConnect {
				dev, lu = rest[:i], rest[i+1:]
				break
			}
		}
		s.nmu.Lock()
		s.devType, s.lu = string(dev), string(lu)
		s.nmu.Unlock()
		s.sendFunctions(teRequest, requestedFunctions)

	case sb[0] == teDeviceType && sb[1] == teReject:
		s.refuseE()

	case sb[0] == teFunctions && sb[1] == teRequest:
		// the host proposes another list: accept it if we can
		list := sb[2:]
		if !subset(list, requestedFunctions) {
			// RFC 2355: answer with the functions we can do. A host
			// that keeps insisting gets WONT TN3270E instead of an
			// endless REQUEST ping-pong.
			s.nmu.Lock()
			s.funcRounds++
			rounds := s.funcRounds
			s.nmu.Unlock()
			if rounds > 3 {
				s.refuseE()
				return
			}
			s.sendFunctions(teRequest, intersect(list, requestedFunctions))
			return
		}
		s.sendFunctions(teIs, list)
		s.activateE(list)

	case sb[0] == teFunctions && sb[1] == teIs:
		list := sb[2:]
		if !subset(list, requestedFunctions) {
			s.refuseE()
			return
		}
		s.activateE(list)
	}
}

// sendFunctions sends FUNCTIONS <op> <list>.
func (s *stream) sendFunctions(op byte, list []byte) {
	out := []byte{tnIAC, tnSB, optTN3270E, teFunctions, op}
	for _, f := range list {
		out = append(out, f)
		if f == tnIAC {
			out = append(out, tnIAC)
		}
	}
	out = append(out, tnIAC, tnSE)
	_ = s.writeRaw(out)
}

// activateE switches to TN3270E framing with the agreed functions.
func (s *stream) activateE(list []byte) {
	s.nmu.Lock()
	s.eActive = true
	s.functions = append([]byte(nil), list...)
	s.nmu.Unlock()
}

// refuseE gives up TN3270E (WONT TN3270E): the host is expected to
// continue with TERMINAL-TYPE / EOR / BINARY.
func (s *stream) refuseE() {
	s.nmu.Lock()
	s.eRefused = true
	s.eActive = false
	s.local[optTN3270E] = false
	s.nmu.Unlock()
	_ = s.writeRaw([]byte{tnIAC, tnWONT, optTN3270E})
}

// intersect returns the bytes of a that are also in b, in a's order.
func intersect(a, b []byte) []byte {
	out := []byte{}
	for _, x := range a {
		if subset([]byte{x}, b) {
			out = append(out, x)
		}
	}
	return out
}

// subset reports whether every byte of a is in b.
func subset(a, b []byte) bool {
	for _, x := range a {
		found := false
		for _, y := range b {
			if x == y {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// ── record framing ───────────────────────────────────────────────────────

// readRecord reads bytes through the IAC machine until IAC EOR and returns
// the record (TN3270E header included when in TN3270E mode). Empty records
// are skipped; a record longer than maxRecordLen is an error.
func (s *stream) readRecord() ([]byte, error) {
	var rec []byte
	for {
		c, err := s.getByte()
		if err != nil {
			return nil, err
		}
		if c == eorMarker {
			if len(rec) > 0 {
				return rec, nil
			}
			continue
		}
		if len(rec) >= maxRecordLen {
			return nil, ErrRecordTooLong
		}
		rec = append(rec, byte(c))
	}
}

// sendRecord frames data as one record: in TN3270E mode the 5-byte header
// (data type, request flag, response flag, 2-byte sequence number) goes
// first; IACs are doubled and IAC EOR ends the record.
func (s *stream) sendRecord(dataType byte, data []byte) error {
	var hdr []byte
	s.nmu.Lock()
	if s.eActive {
		seq := s.seq
		s.seq++
		hdr = []byte{dataType, 0, 0, byte(seq >> 8), byte(seq)}
	}
	s.nmu.Unlock()
	if tracing() {
		traceRecord("term", append(hdr, data...))
	}
	return s.writeRaw(frame(hdr, data))
}

// sendResponse sends a TN3270E RESPONSE for the host record with sequence
// number seq.
func (s *stream) sendResponse(positive bool, seq uint16, code byte) error {
	flag := byte(rfPositive)
	if !positive {
		flag = rfNegative
	}
	hdr := []byte{dtResponse, 0, flag, byte(seq >> 8), byte(seq)}
	return s.writeRaw(frame(hdr, []byte{code}))
}

// frame doubles IACs in hdr+data and appends IAC EOR.
func frame(hdr, data []byte) []byte {
	out := make([]byte, 0, len(hdr)+len(data)+8)
	for _, part := range [][]byte{hdr, data} {
		for _, b := range part {
			out = append(out, b)
			if b == tnIAC {
				out = append(out, tnIAC)
			}
		}
	}
	return append(out, tnIAC, tnEOR)
}

// sendIP sends IAC IP, the telnet form of the 3270 ATTN key.
func (s *stream) sendIP() error { return s.writeRaw([]byte{tnIAC, tnIP}) }
