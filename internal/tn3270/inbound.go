// Copyright 2026 by moshix. All rights reserved.

package tn3270

// inbound.go builds what the terminal sends to the host: Read Modified
// (also the record an AID key produces), Read Modified All, Read Buffer,
// SSCP-LU input and the Query Reply to a Read Partition Query.

// inbound accumulates an inbound record, tracking the character
// attributes already announced with SA in character reply mode.
type inbound struct {
	s   *session
	out []byte
	sa  ExtAttr // the attributes the host currently assumes (char mode)
}

func (s *session) newInbound(aid byte) *inbound {
	return &inbound{s: s, out: []byte{aid}}
}

// addr appends an encoded buffer address.
func (in *inbound) addr(a int) {
	e := encodeAddr(a, in.s.sc.size())
	in.out = append(in.out, e[0], e[1])
}

// char appends the data character at buffer position a: in character
// reply mode preceded by SA orders for every reported attribute that
// changed, and as GE + character for a graphic-escape character.
func (in *inbound) char(a int) {
	c := in.s.sc.cells[a]
	if in.s.replyMode == replyChar {
		for _, typ := range in.s.replyAttrs {
			if typ == xaCharSet {
				continue // the character set travels as GE
			}
			if v := c.ext.get(typ); v != in.sa.get(typ) {
				in.out = append(in.out, ordSA, typ, v)
				in.sa.set(typ, v)
			}
		}
	}
	if c.ext.CharSet == CharSetGE {
		in.out = append(in.out, ordGE)
	}
	in.out = append(in.out, c.ch)
}

// field appends a field attribute: SF + FA in field mode, SFE with the
// basic attribute and every non-default extended one otherwise. FAs travel
// graphic-converted (codeTable), as on a real 3274.
func (in *inbound) field(a int) {
	c := in.s.sc.cells[a]
	fa := codeTable[c.fa&faMask]
	if in.s.replyMode == replyField {
		in.out = append(in.out, ordSF, fa)
		return
	}
	pairs := []byte{xa3270, fa}
	for _, typ := range []byte{xaHighlight, xaForeground, xaCharSet, xaBackground} {
		if v := c.ext.get(typ); v != 0 {
			pairs = append(pairs, typ, v)
		}
	}
	in.out = append(in.out, ordSFE, byte(len(pairs)/2))
	in.out = append(in.out, pairs...)
}

// readModified builds the Read Modified (all) reply for aid: AID, cursor
// address, then for every field with its MDT set an SBA to its first data
// position and its data with nulls suppressed. An unformatted screen sends
// all its non-null characters. PA keys, Clear and SysReq send the AID
// alone (the short read) unless all is set (Read Modified All).
func (s *session) readModified(aid byte, all bool) []byte {
	if s.sscp {
		return s.readSSCP()
	}
	in := s.newInbound(aid)
	if !all && isShortReadAID(aid) {
		return in.out
	}
	sc := s.sc
	in.addr(sc.cursor)
	if !sc.formatted() {
		for a := 0; a < sc.size(); a++ {
			if sc.cells[a].ch != ebcNull {
				in.char(a)
			}
		}
		return in.out
	}
	// Walk the fields in buffer order, starting with the first FA so each
	// field (even one wrapping past the end) is visited exactly once.
	first := sc.nextFA(sc.size() - 1)
	a := first
	for {
		if c := sc.cells[a]; c.isFA && c.fa&FAMDT != 0 {
			p := sc.inc(a)
			in.out = append(in.out, ordSBA)
			in.addr(p)
			for !sc.cells[p].isFA {
				if sc.cells[p].ch != ebcNull {
					in.char(p)
				}
				p = sc.inc(p)
			}
		}
		a = sc.nextFA(a)
		if a == first {
			return in.out
		}
	}
}

// nextFA returns the address of the next field attribute after a
// (wrapping; a itself when it is the only one). The screen must be
// formatted.
func (s *screen) nextFA(a int) int {
	p := a
	for {
		p = s.inc(p)
		if s.cells[p].isFA || p == a {
			return p
		}
	}
}

// readBuffer builds the Read Buffer reply: AID, cursor address and every
// buffer position, field attributes as SF/SFE orders, nulls included.
func (s *session) readBuffer(aid byte) []byte {
	in := s.newInbound(aid)
	sc := s.sc
	in.addr(sc.cursor)
	for a := 0; a < sc.size(); a++ {
		if sc.cells[a].isFA {
			in.field(a)
		} else {
			in.char(a)
		}
	}
	return in.out
}

// readSSCP is the SSCP-LU form of an Enter: the characters typed since
// the last SSCP-LU output, without AID or cursor address.
func (s *session) readSSCP() []byte {
	sc := s.sc
	out := []byte{}
	for a := s.sscpStart; a < sc.size(); a++ {
		if ch := sc.cells[a].ch; ch != ebcNull {
			out = append(out, ch)
		}
	}
	return out
}

// ── Query Reply ──────────────────────────────────────────────────────────

// Query Reply codes.
const (
	qrSummary           = 0x80
	qrUsableArea        = 0x81
	qrCharSets          = 0x85
	qrColor             = 0x86
	qrHighlight         = 0x87
	qrReplyModes        = 0x88
	qrImplicitPartition = 0xA6
)

// queryCodes is the set of replies we send, in order (as x3270 does for
// a 3279 model 2-5 without DBCS).
var queryCodes = []byte{qrSummary, qrUsableArea, qrCharSets, qrColor,
	qrHighlight, qrReplyModes, qrImplicitPartition}

// cgcsgidFor returns the CGCSGID (GCSGID << 16 | CPGID) reported for a
// code page: character set 697 for the Latin-1 pages, 959 for CP870.
func cgcsgidFor(name string) uint32 {
	cp := map[string]uint32{"37": 37, "37-bracket": 37, "500": 500,
		"273": 273, "277": 277, "278": 278, "280": 280, "284": 284,
		"285": 285, "297": 297, "871": 871, "870": 870}[name]
	if cp == 0 {
		cp = 37
	}
	gcsgid := uint32(697)
	if cp == 870 {
		gcsgid = 959
	}
	return gcsgid<<16 | cp
}

// queryReply builds the AID 0x88 inbound for a Read Partition Query. With
// all set every reply is sent; otherwise the Summary plus the requested
// codes we support (a Query List).
func (s *session) queryReply(list []byte, all bool) []byte {
	out := []byte{aidSF}
	want := func(code byte) bool {
		if all || code == qrSummary {
			return true
		}
		for _, c := range list {
			if c == code {
				return true
			}
		}
		return false
	}
	for _, code := range queryCodes {
		if !want(code) {
			continue
		}
		body := s.queryBody(code)
		n := 4 + len(body) // length(2) + 0x81 + code + body
		out = append(out, byte(n>>8), byte(n), 0x81, code)
		out = append(out, body...)
	}
	return out
}

func be16(v int) []byte { return []byte{byte(v >> 8), byte(v)} }

// queryBody returns the data of one Query Reply structured field.
func (s *session) queryBody(code byte) []byte {
	rows, cols := s.maxRows, s.maxCols
	switch code {
	case qrSummary:
		return append([]byte(nil), queryCodes...)
	case qrUsableArea:
		b := []byte{
			0x01, // 12/14-bit addressing
			0x00, // no special character features
		}
		b = append(b, be16(cols)...)
		b = append(b, be16(rows)...)
		b = append(b, 0x01)                   // units: millimetres
		b = append(b, 0x00, 0x0A, 0x02, 0xE5) // Xr = 10/741 mm per pel
		b = append(b, 0x00, 0x02, 0x00, 0x6F) // Yr = 2/111
		b = append(b, 0x09, 0x0C)             // cell width / height in pels
		b = append(b, be16(rows*cols)...)     // buffer size
		return b
	case qrCharSets:
		g := s.cgcsgid
		return []byte{
			0x82,       // flags: GE supported, CGCSGIDs present
			0x00,       // more flags
			0x09, 0x0C, // default character cell width / height
			0x00, 0x00, 0x00, 0x00, // load PS format types: none
			0x07, // descriptor length
			// set 0: the base set, LCID 0, non-loadable
			0x00, 0x10, 0x00, byte(g >> 24), byte(g >> 16), byte(g >> 8), byte(g),
			// set 1: the APL/GE set, LCID F1, CGCSGID 963/310
			0x01, 0x00, 0xF1, 0x03, 0xC3, 0x01, 0x36,
		}
	case qrColor:
		// eight pairs: the default (green) and the seven base colours
		b := []byte{0x00, 0x08, 0x00, ColorGreen}
		for c := byte(ColorBlue); c <= ColorWhite; c++ {
			b = append(b, c, c)
		}
		return b
	case qrHighlight:
		return []byte{0x05,
			0x00, HighlightNormal,
			HighlightBlink, HighlightBlink,
			HighlightReverse, HighlightReverse,
			HighlightUnderscore, HighlightUnderscore,
			HighlightIntensify, HighlightIntensify,
		}
	case qrReplyModes:
		return []byte{replyField, replyExtended, replyChar}
	case qrImplicitPartition:
		b := []byte{0x00, 0x00, // reserved
			0x0B, // self-defining parameter length
			0x01, // implicit partition sizes
			0x00, // reserved
		}
		b = append(b, be16(80)...)   // default width
		b = append(b, be16(24)...)   // default height
		b = append(b, be16(cols)...) // alternate width
		b = append(b, be16(rows)...) // alternate height
		return b
	}
	return nil
}
