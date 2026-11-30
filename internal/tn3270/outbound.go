// Copyright 2026 by moshix. All rights reserved.

package tn3270

// outbound.go processes what the host sends: the TN3270E header, the 3270
// commands (Write, Erase/Write(Alternate), Erase All Unprotected, the read
// commands, Write Structured Field), the WCC and the orders, plus BIND /
// UNBIND images and SSCP-LU data.

// session is the 3270 state behind a Client: the screen and the keyboard
// state of the emulated 3274. All of it is guarded by Client.mu.
type session struct {
	sc   *screen
	cmap *charMap
	st   *stream // nil when not attached (tests may run without one)

	model                 int
	maxRows, maxCols      int // the model's alternate (largest) size
	cgcsgid               uint32
	replyMode             byte   // 0 field, 1 extended field, 2 character
	replyAttrs            []byte // character mode: attribute types to report
	aid                   byte   // the AID of the pending inbound, aidNone after restore
	awaitingFirst         bool   // no host write yet: keyboard shows X SYSTEM
	lockSystem, lockClock bool
	opErr                 LockReason // operator input inhibit, cleared by Reset
	insert                bool
	alarms                uint64
	sscp                  bool // SSCP-LU mode (TN3270E BIND-IMAGE, no BIND yet)
	sscpStart             int  // where the last SSCP-LU output ended
	bound                 bool // a BIND image was received
	lastHostError         string

	ft     *FTSession // the IND$FILE transfer in progress, or nil
	ftPost ftPending  // transfer work of the record being processed
}

// Reply modes (Set Reply Mode).
const (
	replyField    = 0x00
	replyExtended = 0x01
	replyChar     = 0x02
)

// modelSize returns a model's alternate screen size; the default size is
// always 24x80.
func modelSize(model int) (rows, cols int) {
	switch model {
	case 3:
		return 32, 80
	case 4:
		return 43, 80
	case 5:
		return 27, 132
	}
	return 24, 80
}

func newSession(model int, cmap *charMap) *session {
	r, c := modelSize(model)
	return &session{
		sc:            newScreen(24, 80, r, c),
		cmap:          cmap,
		model:         model,
		maxRows:       r,
		maxCols:       c,
		cgcsgid:       cgcsgidFor(cmap.name),
		aid:           aidNone,
		awaitingFirst: true,
	}
}

// send writes one inbound record (SSCP-LU data in SSCP-LU mode).
func (s *session) send(data []byte) {
	if s.st == nil {
		return
	}
	dt := byte(dt3270)
	if s.sscp {
		dt = dtSSCPLU
	}
	_ = s.st.sendRecord(dt, data)
}

// processRecord handles one record from the host. In TN3270E mode it
// starts with the 5-byte header: data type, request flag, response flag
// and a 2-byte sequence number.
func (s *session) processRecord(rec []byte, eMode bool) {
	if !eMode {
		s.process3270(rec)
		return
	}
	if len(rec) < 5 {
		return // a header without data: nothing to do
	}
	dataType, respFlag := rec[0], rec[2]
	seq := uint16(rec[3])<<8 | uint16(rec[4])
	data := rec[5:]
	switch dataType {
	case dt3270:
		s.sscp = false
		ok := s.process3270(data)
		// RFC 2355 section 10.4: ALWAYS-RESPONSE wants an answer either
		// way, ERROR-RESPONSE only when the data could not be processed.
		if s.st != nil && s.st.hasFunction(fnResponses) {
			switch {
			case respFlag == rfAlwaysResponse && ok:
				_ = s.st.sendResponse(true, seq, respDeviceEnd)
			case (respFlag == rfAlwaysResponse || respFlag == rfErrorResponse) && !ok:
				_ = s.st.sendResponse(false, seq, respCommandReject)
			}
		}
	case dtSSCPLU:
		s.writeSSCP(data)
	case dtBindImage:
		s.bind(data)
	case dtUnbind:
		s.unbind()
	default:
		// SCS (printer), NVT, RESPONSE, REQUEST, PRINT-EOJ: nothing for a
		// display to do
	}
}

// process3270 runs one 3270 command; it reports false for an unknown
// command (so a TN3270E host asking for responses gets a negative one).
func (s *session) process3270(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	switch normCommand(data[0]) {
	case cmdW:
		s.write(data[1:])
	case cmdEW:
		s.sc.erase(false)
		s.write(data[1:])
	case cmdEWA:
		s.sc.erase(true)
		s.write(data[1:])
	case cmdEAU:
		s.eraseAllUnprotected()
	case cmdRB:
		s.send(s.readBuffer(s.aid))
	case cmdRM:
		if s.ft != nil && s.ft.wantsReadModified() {
			// during a DFT transfer the answer is the last record sent
			s.ftPost.readModified = true
		} else {
			s.send(s.readModified(s.aid, false))
		}
	case cmdRMA:
		s.send(s.readModified(s.aid, true))
	case cmdWSF:
		s.writeStructuredField(data[1:])
	default:
		s.lastHostError = "unknown command"
		return false
	}
	return true
}

// eraseAllUnprotected: nulls in every unprotected field, MDTs reset, the
// cursor to the first unprotected field, keyboard restored (an unformatted
// screen is cleared completely).
func (s *session) eraseAllUnprotected() {
	if s.sc.eraseUnprotected() {
		s.sc.cursor = s.sc.home()
	} else {
		s.sc.cells = make([]cell, s.sc.size())
		s.sc.cursor = 0
	}
	s.restoreKeyboard()
}

// restoreKeyboard is the WCC keyboard restore: the host is done, the
// operator may type again. Operator errors stay until Reset.
func (s *session) restoreKeyboard() {
	s.aid = aidNone
	s.lockSystem = false
	s.lockClock = false
	s.awaitingFirst = false
}

// write processes the WCC and the orders of a Write / Erase/Write. Writing
// starts at the cursor address (0 after an erase); the cursor itself moves
// only with an IC order.
func (s *session) write(data []byte) {
	s.awaitingFirst = false
	if len(data) == 0 {
		s.hostWroteWithoutRestore()
		return
	}
	wcc := data[0]
	if wcc&wccReset != 0 {
		s.replyMode = replyField
		s.replyAttrs = nil
	}
	if wcc&wccResetMDT != 0 {
		s.sc.resetAllMDT()
	}
	s.orders(data[1:])
	if wcc&wccAlarm != 0 {
		s.alarms++
	}
	if wcc&wccRestore != 0 {
		s.restoreKeyboard()
	} else {
		s.hostWroteWithoutRestore()
	}
}

// hostWroteWithoutRestore: a host write without keyboard restore turns
// the "X clock" wait after an AID into "X SYSTEM" (the host has answered
// but keeps the keyboard). An unlocked keyboard stays unlocked.
func (s *session) hostWroteWithoutRestore() {
	if s.lockClock {
		s.lockClock = false
		s.lockSystem = true
	}
}

// orders interprets the order/data stream after the WCC.
//
// lastCmd and lastZpt reproduce a subtle Program Tab rule: a PT that
// follows data (not a command or another order) also nulls the rest of
// the field it leaves; lastZpt remembers a null-filling PT that wrapped to
// address 0, after which the next PT null-fills as well.
func (s *session) orders(d []byte) {
	sc := s.sc
	addr := sc.cursor
	var cur ExtAttr // the SA character attributes
	lastCmd, lastZpt := true, false
	// need reports whether n more bytes follow position i; a truncated
	// order ends the write.
	need := func(i, n int) bool { return i+n < len(d) }
	for i := 0; i < len(d); i++ {
		b := d[i]
		switch b {
		case ordSF:
			if !need(i, 1) {
				return
			}
			i++
			sc.putFA(addr, d[i], ExtAttr{})
			addr = sc.inc(addr)
			lastCmd, lastZpt = true, false
		case ordSFE:
			if !need(i, 1) {
				return
			}
			n := int(d[i+1])
			i++
			if !need(i, 2*n) {
				return
			}
			var fa byte
			var ext ExtAttr
			for k := 0; k < n; k++ {
				typ, val := d[i+1+2*k], d[i+2+2*k]
				if typ == xa3270 {
					fa = val
				} else {
					ext.set(typ, val)
				}
			}
			i += 2 * n
			sc.putFA(addr, fa, ext)
			addr = sc.inc(addr)
			lastCmd, lastZpt = true, false
		case ordSBA:
			if !need(i, 2) {
				return
			}
			a := decodeAddr(d[i+1], d[i+2])
			i += 2
			if !sc.valid(a) {
				s.lastHostError = "SBA outside the buffer"
				return
			}
			addr = a
			lastCmd, lastZpt = true, false
		case ordSA:
			if !need(i, 2) {
				return
			}
			typ, val := d[i+1], d[i+2]
			i += 2
			if typ == xaAll {
				cur = ExtAttr{}
			} else {
				cur.set(typ, val)
			}
			lastCmd, lastZpt = true, false
		case ordMF:
			if !need(i, 1) {
				return
			}
			n := int(d[i+1])
			i++
			if !need(i, 2*n) {
				return
			}
			// MF changes the field at the current address, which must be
			// an FA; elsewhere the order is ignored and the address stays.
			if c := &sc.cells[addr]; c.isFA {
				for k := 0; k < n; k++ {
					typ, val := d[i+1+2*k], d[i+2+2*k]
					if typ == xa3270 {
						c.fa = val & faMask
					} else {
						c.ext.set(typ, val)
					}
				}
				addr = sc.inc(addr)
			}
			i += 2 * n
			lastCmd, lastZpt = true, false
		case ordIC:
			sc.cursor = addr
			lastCmd, lastZpt = true, false
		case ordPT:
			addr, lastZpt = s.programTab(addr, lastCmd, lastZpt)
			lastCmd = true
		case ordRA:
			if !need(i, 3) {
				return
			}
			stop := decodeAddr(d[i+1], d[i+2])
			i += 2
			ch, ext := d[i+1], cur
			i++
			if ch == ordGE {
				if !need(i, 1) {
					return
				}
				i++
				ch = d[i]
				ext.CharSet = CharSetGE
			}
			if !sc.valid(stop) {
				s.lastHostError = "RA outside the buffer"
				return
			}
			// stop == addr fills the whole buffer: hence do-while
			for {
				sc.putChar(addr, ch, ext)
				addr = sc.inc(addr)
				if addr == stop {
					break
				}
			}
			lastCmd, lastZpt = true, false
		case ordEUA:
			if !need(i, 2) {
				return
			}
			stop := decodeAddr(d[i+1], d[i+2])
			i += 2
			if !sc.valid(stop) {
				s.lastHostError = "EUA outside the buffer"
				return
			}
			s.eraseUnprotectedTo(addr, stop)
			addr = stop
			lastCmd, lastZpt = true, false
		case ordGE:
			if !need(i, 1) {
				return
			}
			i++
			ext := cur
			ext.CharSet = CharSetGE
			sc.putChar(addr, d[i], ext)
			addr = sc.inc(addr)
			lastCmd = false
		default:
			// data; control characters (NUL, DUP, FM, NL, ...) are stored
			// as they are
			sc.putChar(addr, b, cur)
			addr = sc.inc(addr)
			lastCmd = false
		}
	}
}

// programTab is the PT order. On an unprotected FA it just steps past it.
// Otherwise it moves to the first position of the next unprotected field
// (address 0 when that would wrap); if it follows data, or a PT that
// wrapped to 0, the rest of the current field is nulled on the way.
func (s *session) programTab(addr int, lastCmd, lastZpt bool) (int, bool) {
	sc := s.sc
	if c := sc.cells[addr]; c.isFA && !faProtected(c.fa) {
		return sc.inc(addr), false
	}
	next := sc.nextUnprotected(addr)
	if next < addr {
		next = 0
	}
	if lastCmd && !lastZpt {
		return next, false
	}
	// null the remainder of the field, stopping at the next FA or at the
	// end of the buffer
	for {
		sc.cells[addr].ch = ebcNull
		sc.cells[addr].ext = ExtAttr{}
		addr = sc.inc(addr)
		if addr == 0 || sc.cells[addr].isFA {
			break
		}
	}
	return next, next == 0
}

// eraseUnprotectedTo nulls the unprotected positions from a up to (not
// including) stop, wrapping; stop == a means the whole buffer.
func (s *session) eraseUnprotectedTo(a, stop int) {
	sc := s.sc
	fa, formatted := sc.fieldFA(a)
	for {
		c := &sc.cells[a]
		if c.isFA {
			fa = c.fa
		} else if !formatted || !faProtected(fa) {
			c.ch = ebcNull
			c.ext = ExtAttr{}
		}
		a = sc.inc(a)
		if a == stop {
			return
		}
	}
}

// ── Write Structured Field ───────────────────────────────────────────────

// Structured field IDs.
const (
	sfReadPartition = 0x01
	sfEraseReset    = 0x03
	sfSetReplyMode  = 0x09
	sfOutbound3270  = 0x40

	rpQuery     = 0x02
	rpQueryList = 0x03
)

// writeStructuredField walks the structured fields of a WSF: each starts
// with a 2-byte length (0 = to the end of the record) and its ID.
func (s *session) writeStructuredField(d []byte) {
	for len(d) >= 3 {
		n := int(d[0])<<8 | int(d[1])
		if n == 0 {
			n = len(d)
		}
		if n < 3 || n > len(d) {
			s.lastHostError = "bad structured field length"
			return
		}
		sf := d[:n]
		d = d[n:]
		switch sf[2] {
		case sfReadPartition:
			s.readPartition(sf[3:])
		case sfEraseReset:
			// flags 0x80: alternate size
			alt := len(sf) > 3 && sf[3]&0x80 != 0
			s.sc.erase(alt)
			s.replyMode, s.replyAttrs = replyField, nil
		case sfSetReplyMode:
			if len(sf) >= 5 && (sf[4] <= replyChar) {
				s.replyMode = sf[4]
				s.replyAttrs = append([]byte(nil), sf[5:]...)
			}
		case sfOutbound3270:
			// partition ID, then a 3270 write command and its data
			if len(sf) >= 5 {
				switch normCommand(sf[4]) {
				case cmdW, cmdEW, cmdEWA, cmdEAU:
					s.process3270(sf[4:])
				}
			}
		case sfTransferData:
			// IND$FILE DFT data: handed to the transfer after the record
			// (copied: it outlives the record)
			if s.ft != nil {
				s.ftPost.sfs = append(s.ftPost.sfs, append([]byte(nil), sf...))
			}
		}
	}
}

// readPartition handles Read Partition: a Query (or Query List) for
// partition 0xFF is answered with the Query Reply; a read for partition 0
// works like the corresponding read command.
func (s *session) readPartition(d []byte) {
	if len(d) < 2 {
		return
	}
	pid, typ := d[0], d[1]
	if pid == 0xFF {
		switch typ {
		case rpQuery:
			s.send(s.queryReply(nil, true))
		case rpQueryList:
			// request type: 0x00 list, 0x40 equivalent + list, 0x80 all
			if len(d) >= 3 && d[2]&0xC0 == 0 {
				s.send(s.queryReply(d[3:], false))
			} else {
				s.send(s.queryReply(nil, true))
			}
		}
		return
	}
	switch normCommand(typ) {
	case cmdRB:
		s.send(s.readBuffer(s.aid))
	case cmdRM:
		s.send(s.readModified(s.aid, false))
	case cmdRMA:
		s.send(s.readModified(s.aid, true))
	}
}

// ── BIND / UNBIND / SSCP-LU ─────────────────────────────────────────────

// BIND RU offsets (presentation space sizes for an LU type 2 session).
const (
	bindRU        = 0x31
	bindOffRows   = 20 // default rows
	bindOffCols   = 21
	bindOffAltRow = 22
	bindOffAltCol = 23
	bindOffSize   = 24 // presentation space size flags
)

// bind takes the screen sizes out of a BIND image. The PS size byte
// selects: 00/02 both 24x80; 03 default 24x80 and alternate the model's
// largest; 7E default = alternate = the explicit rows/cols; 7F explicit
// default and alternate. A size the model cannot show is ignored.
func (s *session) bind(ru []byte) {
	s.sscp = false
	s.bound = true
	s.restoreKeyboard()
	if len(ru) <= bindOffSize || ru[0] != bindRU {
		return
	}
	dr, dc := 24, 80
	ar, ac := s.maxRows, s.maxCols
	switch ru[bindOffSize] {
	case 0x00, 0x02:
		ar, ac = 24, 80
	case 0x03:
	case 0x7E:
		dr, dc = int(ru[bindOffRows]), int(ru[bindOffCols])
		ar, ac = dr, dc
	case 0x7F:
		dr, dc = int(ru[bindOffRows]), int(ru[bindOffCols])
		ar, ac = int(ru[bindOffAltRow]), int(ru[bindOffAltCol])
	default:
		return
	}
	fits := func(r, c int) bool { return r > 0 && c > 0 && r <= s.maxRows && c <= s.maxCols }
	if !fits(dr, dc) || !fits(ar, ac) {
		return
	}
	s.sc.defRows, s.sc.defCols, s.sc.altRows, s.sc.altCols = dr, dc, ar, ac
}

// unbind ends the LU-LU session: the model's sizes come back and the
// keyboard is unlocked (the screen is kept until the host writes again).
func (s *session) unbind() {
	s.bound = false
	s.sc.defRows, s.sc.defCols = 24, 80
	s.sc.altRows, s.sc.altCols = s.maxRows, s.maxCols
	s.restoreKeyboard()
}

// writeSSCP shows SSCP-LU data (USS messages before a BIND) the way a 3274
// does: plain characters written at the cursor, NL ends the line, and the
// orders that may appear are skipped. The keyboard is unlocked after it.
func (s *session) writeSSCP(d []byte) {
	sc := s.sc
	if !s.sscp {
		s.sscp = true
	}
	s.awaitingFirst = false
	a := sc.cursor
	for i := 0; i < len(d); i++ {
		switch d[i] {
		case ebcNL:
			row := a / sc.cols
			for a/sc.cols == row {
				sc.putChar(a, ebcNull, ExtAttr{})
				a = sc.inc(a)
				if a == 0 {
					break
				}
			}
		case ordSBA:
			i += 2
		case ordSF:
			i++
			sc.putChar(a, ebcSpace, ExtAttr{})
			a = sc.inc(a)
		case ordSFE:
			if i+1 < len(d) {
				i += 1 + 2*int(d[i+1])
			}
			sc.putChar(a, ebcSpace, ExtAttr{})
			a = sc.inc(a)
		case ordIC:
		default:
			sc.putChar(a, d[i], ExtAttr{})
			a = sc.inc(a)
		}
	}
	sc.cursor = a
	s.sscpStart = a
	s.restoreKeyboard()
}
