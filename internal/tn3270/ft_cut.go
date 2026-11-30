// Copyright 2026 by moshix. All rights reserved.

package tn3270

// ft_cut.go — CUT (Command for Upload/Transfer) protocol handler.
// Implements the legacy screen-buffer-based file transfer protocol.
// Ported from suite3270 ft_cut.c.

import (
	"log"
)

// ── CUT frame constants ────────────────────────────────────────────────

const (
	// Frame types (at screen position 0)
	ftControlCode byte = 0xC3
	ftDataRequest byte = 0xC2
	ftRetransmit  byte = 0x4C
	ftData        byte = 0xC1

	// Status codes (2-byte, at positions 2-3 of control frame)
	scHostAck      uint16 = 0x8181
	scXferComplete uint16 = 0x8189
	scAbortFile    uint16 = 0x8194
	scAbortXmit    uint16 = 0x8198

	// EOF markers
	eofData1 byte = 0x5C
	eofData2 byte = 0xA9

	// Screen offsets for CUT protocol
	oFrameType    = 0
	oCCFrameSeq   = 1
	oCCStatusCode = 2
	oCCMessage    = 4
	oDRSF         = 1
	oDRDataCode   = 2
	oDRFrameSeq   = 3
	oDTFrameSeq   = 1
	oDTCSum       = 2
	oDTLen        = 3
	oDTData       = 5

	// Upload data offsets
	oUpDataCode = 2
	oUpFrameSeq = 3
	oUpCSum     = 4
	oUpLen      = 5
	oUpData     = 7

	// SF position and response area
	oSF       = 1919
	oResponse = oSF - 5

	// Response area offsets
	roFrameType  = oResponse + 1
	roFrameSeq   = oResponse + 2
	roReasonCode = oResponse + 3

	// Response frame types
	rftRetransmit  byte = 0x4C
	rftControlCode byte = 0xC3

	// Max upload data per frame
	oUpMax = oSF - oUpData
)

// ── Quadrant translation tables ────────────────────────────────────────

const cutNQ = 4  // number of quadrants
const cutNE = 77 // elements per quadrant
const cutOther2 = 2
const cutXlateNull byte = 0xC1

var cutAlphas = []byte(" ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789%&_()<+,-./:>?")

type cutQuadrantEntry struct {
	selector byte
	xlate    [cutNE]byte
}

var cutConv = [cutNQ]cutQuadrantEntry{
	{0x5E, [cutNE]byte{ // ';'
		0x40, 0xC1, 0xC2, 0xC3, 0xC4, 0xC5, 0xC6, 0xC7, 0xC8, 0xC9, 0xD1, 0xD2,
		0xD3, 0xD4, 0xD5, 0xD6, 0xD7, 0xD8, 0xD9, 0xE2, 0xE3, 0xE4, 0xE5, 0xE6,
		0xE7, 0xE8, 0xE9, 0x81, 0x82, 0x83, 0x84, 0x85, 0x86, 0x87, 0x88, 0x89,
		0x91, 0x92, 0x93, 0x94, 0x95, 0x96, 0x97, 0x98, 0x99, 0xA2, 0xA3, 0xA4,
		0xA5, 0xA6, 0xA7, 0xA8, 0xA9, 0xF0, 0xF1, 0xF2, 0xF3, 0xF4, 0xF5, 0xF6,
		0xF7, 0xF8, 0xF9, 0x6C, 0x50, 0x6D, 0x4D, 0x5D, 0x4C, 0x4E, 0x6B, 0x60,
		0x4B, 0x61, 0x7A, 0x6E, 0x6F,
	}},
	{0x7E, [cutNE]byte{ // '='
		0x20, 0x41, 0x42, 0x43, 0x44, 0x45, 0x46, 0x47, 0x48, 0x49, 0x4A, 0x4B,
		0x4C, 0x4D, 0x4E, 0x4F, 0x50, 0x51, 0x52, 0x53, 0x54, 0x55, 0x56, 0x57,
		0x58, 0x59, 0x5A, 0x61, 0x62, 0x63, 0x64, 0x65, 0x66, 0x67, 0x68, 0x69,
		0x6A, 0x6B, 0x6C, 0x6D, 0x6E, 0x6F, 0x70, 0x71, 0x72, 0x73, 0x74, 0x75,
		0x76, 0x77, 0x78, 0x79, 0x7A, 0x30, 0x31, 0x32, 0x33, 0x34, 0x35, 0x36,
		0x37, 0x38, 0x39, 0x25, 0x26, 0x27, 0x28, 0x29, 0x2A, 0x2B, 0x2C, 0x2D,
		0x2E, 0x2F, 0x3A, 0x3B, 0x3F,
	}},
	{0x5C, [cutNE]byte{ // '*'
		0x00, 0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0A,
		0x0B, 0x0C, 0x0D, 0x0E, 0x0F, 0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16,
		0x17, 0x18, 0x19, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00, 0x00, 0x3C, 0x3D, 0x3E, 0x00, 0xFA, 0xFB, 0xFC,
		0xFD, 0xFE, 0xFF, 0x7B, 0x7C, 0x7D, 0x7E, 0x7F, 0x1A, 0x1B, 0x1C, 0x1D,
		0x1E, 0x1F, 0x00, 0x00, 0x00,
	}},
	{0x7D, [cutNE]byte{ // '\''
		0x00, 0xA0, 0xA1, 0xEA, 0xEB, 0xEC, 0xED, 0xEE, 0xEF, 0xE0, 0xE1, 0xAA,
		0xAB, 0xAC, 0xAD, 0xAE, 0xAF, 0xB0, 0xB1, 0xB2, 0xB3, 0xB4, 0xB5, 0xB6,
		0xB7, 0xB8, 0xB9, 0x80, 0x00, 0xCA, 0xCB, 0xCC, 0xCD, 0xCE, 0xCF, 0xC0,
		0x00, 0x8A, 0x8B, 0x8C, 0x8D, 0x8E, 0x8F, 0x90, 0x00, 0xDA, 0xDB, 0xDC,
		0xDD, 0xDE, 0xDF, 0xD0, 0x00, 0x00, 0x21, 0x22, 0x23, 0x24, 0x5B, 0x5C,
		0x00, 0x5E, 0x5F, 0x00, 0x9C, 0x9D, 0x9E, 0x9F, 0xBA, 0xBB, 0xBC, 0xBD,
		0xBE, 0xBF, 0x9A, 0x9B, 0x00,
	}},
}

// table6 is used for checksum and length encoding (base-64 variant).
var cutTable6 = []byte("abcdefghijklmnopqrstuvwxyz&-.,:+ABCDEFGHIJKLMNOPQRSTUVWXYZ012345")

// ebc2asc0 maps EBCDIC to ASCII for index lookup in CUT protocol.
// This is a simple 1:1 mapping used for the alphas index lookup.
// We use the go3270 codepage for this, but for CUT we need the ft2asc table.
var cutEbc2asc [256]byte

// cutAsc2ebc0 maps ASCII to EBCDIC for CUT upload encoding.
var cutAsc2ebc [256]byte

func init() {
	// Build reverse lookup tables from the ft translation tables
	for i := 0; i < 256; i++ {
		cutEbc2asc[i] = ft2asc[byte(i)]
		cutAsc2ebc[i] = asc2ft[byte(i)]
	}
}

// from6 decodes a table6-encoded byte to its integer value.
func from6(c byte) int {
	ascii := cutEbc2asc[c]
	for i, b := range cutTable6 {
		if b == ascii {
			return i
		}
	}
	return 0
}

// ── CUT protocol entry point ───────────────────────────────────────────

// cutProcessData is the main entry point from the screen data hook.
func (ft *FTSession) cutProcessData(screen ftScreen) {
	frameType := screen.Char(oFrameType)

	switch frameType {
	case ftControlCode:
		ft.cutControlCode(screen)
	case ftDataRequest:
		ft.cutDataRequest(screen)
	case ftRetransmit:
		ft.cutRetransmit()
	case ftData:
		ft.cutDataFrame(screen)
	default:
		log.Printf("[FT/CUT] Unknown frame type 0x%02X", frameType)
		ft.cutAbort("Unknown CUT frame type", scAbortXmit)
	}
}

// ── Control code processing ────────────────────────────────────────────

func (ft *FTSession) cutControlCode(screen ftScreen) {
	code := uint16(screen.Char(oCCStatusCode))<<8 | uint16(screen.Char(oCCStatusCode+1))

	switch code {
	case scHostAck:
		log.Printf("[FT/CUT] HOST_ACK received")
		ft.cutQuadrant = -1
		ft.cutEOF = false
		ft.cutXlateBuf = nil
		ft.cutXlateBufIdx = 0
		ft.cutAck()
		ft.Running(true)

	case scXferComplete:
		log.Printf("[FT/CUT] XFER_COMPLETE")
		ft.cutAck()
		ft.Complete(true, "")

	case scAbortFile, scAbortXmit:
		log.Printf("[FT/CUT] ABORT (code=0x%04X)", code)
		ft.cutAck()

		// Extract error message from screen (80 bytes at oCCMessage)
		msg := ft.cutReadMessage(screen)
		ft.Complete(false, msg)

	default:
		log.Printf("[FT/CUT] Unknown control code 0x%04X", code)
		ft.cutAbort("Unknown CUT control code", scAbortXmit)
	}
}

// cutReadMessage extracts the error message from a CUT control code frame.
func (ft *FTSession) cutReadMessage(screen ftScreen) string {
	var buf []byte
	size := screen.Size()
	for i := 0; i < 80 && oCCMessage+i < size; i++ {
		c := screen.Char(oCCMessage + i)
		ascii := ft2asc[c]
		if ascii != 0 {
			buf = append(buf, ascii)
		}
	}
	// Trim trailing spaces and '$'
	msg := string(buf)
	for len(msg) > 0 && (msg[len(msg)-1] == ' ' || msg[len(msg)-1] == '$') {
		msg = msg[:len(msg)-1]
	}
	if msg == "" {
		msg = "Host cancelled transfer"
	}
	return msg
}

// ── Data frame processing (download: host → local) ────────────────────

func (ft *FTSession) cutDataFrame(screen ftScreen) {
	ft.mu.Lock()
	state := ft.state
	fatal := ft.fatal
	ft.mu.Unlock()

	// Already aborted for good — stay silent so the host stops.
	if fatal {
		return
	}

	if state == FTAbortWait {
		ft.cutAbort("User cancelled transfer", scAbortFile)
		return
	}

	// Decode raw length (2x 6-bit encoded)
	rawLen := from6(screen.Char(oDTLen))<<6 | from6(screen.Char(oDTLen+1))
	maxData := oResponse - oDTData
	if rawLen > maxData {
		ft.cutAbort("CUT data frame oversize", scAbortXmit)
		return
	}

	// Extract raw data from screen buffer
	rawData := make([]byte, rawLen)
	for i := 0; i < rawLen; i++ {
		rawData[i] = screen.Char(oDTData + i)
	}

	// Check for EOF marker
	if rawLen == 2 && rawData[0] == eofData1 && rawData[1] == eofData2 {
		log.Printf("[FT/CUT] EOF received")
		ft.cutAck()
		return
	}

	// Convert data using quadrant tables
	converted := ft.cutUploadConvert(rawData)
	if converted == nil {
		return // abort was called
	}

	ft.AddReceivedData(converted)
	// An abort is sticky: do NOT acknowledge, or the host keeps sending and
	// the transfer never actually stops.
	if ft.isFatal() {
		return
	}
	ft.ReportProgress()
	ft.cutAck()
}

// cutUploadConvert converts received CUT data (host→local) using quadrant tables.
func (ft *FTSession) cutUploadConvert(buf []byte) []byte {
	var out []byte

	for _, c := range buf {
	retry:
		if ft.cutQuadrant < 0 {
			// Find quadrant by selector
			found := false
			for q := 0; q < cutNQ; q++ {
				if c == cutConv[q].selector {
					ft.cutQuadrant = q
					found = true
					break
				}
			}
			if !found {
				ft.cutAbort("CUT conversion error: invalid quadrant selector", scAbortXmit)
				return nil
			}
			continue
		}

		// Validate range
		if c < 0x40 || c > 0xF9 {
			ft.cutAbort("CUT conversion error: byte out of range", scAbortXmit)
			return nil
		}

		// Find the alpha index
		ascii := cutEbc2asc[c]
		ix := -1
		for j, a := range cutAlphas {
			if a == ascii {
				ix = j
				break
			}
		}
		if ix < 0 {
			// Try different quadrant
			ft.cutQuadrant = -1
			goto retry
		}

		// Check if mapped (handle NULLs specially)
		mapped := cutConv[ft.cutQuadrant].xlate[ix]
		if ft.cutQuadrant != cutOther2 && c != cutXlateNull && mapped == 0 {
			ft.cutQuadrant = -1
			goto retry
		}

		// Apply ASCII mode conversions
		if ft.config.ASCII && ft.config.CR && (mapped == '\r' || mapped == 0x1a) {
			continue
		}

		if ft.config.ASCII && ft.config.Remap {
			// x3270 upload_convert(): IND$FILE ASCII → EBCDIC → local char.
			// For printable chars: asc2ft[mapped] gives EBCDIC, then we
			// convert EBCDIC back to real ASCII. For simple ASCII text this
			// is effectively a no-op, but it handles special chars correctly.
			if mapped >= 0x20 && mapped != 0xFF {
				ebcdic := asc2ft[mapped]
				// EBCDIC → ASCII via the standard ft2asc table
				mapped = ft2asc[ebcdic]
			}
		}

		out = append(out, mapped)
	}

	return out
}

// ── Data request processing (upload: local → host) ─────────────────────

// The screen argument is unused: every access now goes through WithScreen so
// it happens under the client's lock. The parameter is kept for symmetry with
// the sibling frame handlers dispatched from cutProcessData.
func (ft *FTSession) cutDataRequest(_ ftScreen) {
	// Both the read of the frame-sequence byte and the frame writes further
	// down go through WithScreen, which holds the Client's lock. This runs
	// on the read goroutine after the record was processed and c.mu was
	// released, while the controller reads the same buffer under c.mu from
	// the machine goroutine. See the lock-ordering rules at the top of ft.go.
	var seq byte
	ft.callbacks.WithScreen(func(s ftScreen) {
		if oDRFrameSeq < s.Size() {
			seq = s.Char(oDRFrameSeq)
		}
	})

	ft.mu.Lock()
	state := ft.state
	ft.mu.Unlock()

	if state == FTAbortWait {
		ft.cutAbort("User cancelled transfer", scAbortFile)
		return
	}

	// Read data from the upload buffer and encode it.
	count := 0
	frameData := make([]byte, oUpMax)

	for count < oUpMax && !ft.cutEOF {
		c := ft.cutGetNextByte()
		if c < 0 {
			ft.cutEOF = true
			break
		}
		frameData[count] = byte(c)
		count++
	}

	// If no data and EOF, send EOF marker
	if count == 0 && ft.cutEOF {
		frameData[0] = eofData1
		frameData[1] = eofData2
		count = 2
	}

	// Compute checksum (XOR of all data bytes)
	var cs byte
	for i := 0; i < count; i++ {
		cs ^= frameData[i]
	}

	// Write data into the screen buffer at the exact CUT protocol offsets,
	// matching x3270's ctlr_add() calls in cut_data_request() (ft_cut.c:513-556).
	// Then send a Read Modified which includes this data.
	ft.callbacks.WithScreen(func(s ftScreen) {
		size := s.Size()

		// Frame sequence
		if oUpFrameSeq < size {
			s.SetChar(oUpFrameSeq, seq)
		}
		// Checksum (table6 + EBCDIC encoded)
		if oUpCSum < size {
			s.SetChar(oUpCSum, cutAsc2ebc[cutTable6[cs&0x3F]])
		}
		// Length (2x 6-bit table6 + EBCDIC encoded)
		if oUpLen < size {
			s.SetChar(oUpLen, cutAsc2ebc[cutTable6[(count>>6)&0x3F]])
		}
		if oUpLen+1 < size {
			s.SetChar(oUpLen+1, cutAsc2ebc[cutTable6[count&0x3F]])
		}
		// Data payload
		for i := 0; i < count; i++ {
			pos := oUpData + i
			if pos < size {
				s.SetChar(pos, frameData[i])
			}
		}

		// Update the field attribute at O_DR_SF to hidden (non-display),
		// matching x3270: attr = (attr & ~FA_INTENSITY) | FA_INT_ZERO_NSEL
		if oDRSF < size && s.IsField(oDRSF) {
			attr := s.FieldAttr(oDRSF)
			attr = (attr & 0xF3) | 0x0C // clear intensity bits, set non-display
			attr |= 0x01                // set MDT so Read Modified includes this field
			s.SetFieldAttr(oDRSF, attr)
		}
	})

	ft.ReportProgress()

	// Send Read Modified — this reads from the screen buffer we just updated,
	// exactly like x3270's run_action(AnEnter) after ctlr_add() calls.
	if err := ft.callbacks.SendReadModified(aidEnter); err != nil {
		log.Printf("[FT/CUT] Failed to send upload data: %v", err)
		ft.Complete(false, "Failed to send upload data")
	}
}

// cutGetNextByte gets the next encoded byte for upload.
// Returns -1 on EOF.
func (ft *FTSession) cutGetNextByte() int {
	// Return buffered data first
	if ft.cutXlateBufIdx < len(ft.cutXlateBuf) {
		b := ft.cutXlateBuf[ft.cutXlateBufIdx]
		ft.cutXlateBufIdx++
		return int(b)
	}
	ft.cutXlateBuf = nil
	ft.cutXlateBufIdx = 0

	// Read from send data
	data, eof := ft.ReadSendData(1)
	if len(data) == 0 {
		if eof {
			return -1
		}
		return -1
	}

	c := data[0]

	if ft.config.ASCII {
		// In ASCII mode with CR flag, expand LF to CR+LF.
		// x3270 download_convert() inserts \r before \n.
		if ft.config.CR && c == '\n' {
			// \r and \n are control codes — pass through i_ft2asc[i_asc2ft[c]]
			// which for these values produces the IND$FILE-ASCII form.
			cr := ft2asc[asc2ft['\r']]
			lf := ft2asc[asc2ft['\n']]
			encoded := ft.cutStoreDownload(cr)
			encoded = append(encoded, ft.cutStoreDownload(lf)...)
			if len(encoded) > 1 {
				ft.cutXlateBuf = encoded[1:]
				ft.cutXlateBufIdx = 0
			}
			if len(encoded) > 0 {
				return int(encoded[0])
			}
			return -1
		}

		// x3270's download_convert(): convert local char → EBCDIC → IND$FILE ASCII.
		// For printable ASCII: unicode_to_ebcdic(c) → e, then i_ft2asc[e].
		// For simple ASCII chars, this is: asc2ft[c] gives EBCDIC, ft2asc[EBCDIC]
		// gives back the IND$FILE ASCII form. The quadrant tables operate on
		// IND$FILE ASCII values, NOT on EBCDIC.
		e := asc2ft[c] // ASCII → EBCDIC
		c = ft2asc[e]  // EBCDIC → IND$FILE ASCII
	}

	encoded := ft.cutStoreDownload(c)
	if len(encoded) > 1 {
		ft.cutXlateBuf = encoded[1:]
		ft.cutXlateBufIdx = 0
	}
	if len(encoded) > 0 {
		return int(encoded[0])
	}
	return -1
}

// cutStoreDownload encodes a single byte for CUT upload using quadrant tables.
// Returns 1 byte if quadrant is already set, or 2 bytes (selector + encoded).
func (ft *FTSession) cutStoreDownload(c byte) []byte {
	// Try current quadrant first
	if ft.cutQuadrant >= 0 {
		for ix := 0; ix < cutNE; ix++ {
			if cutConv[ft.cutQuadrant].xlate[ix] == c {
				return []byte{cutAsc2ebc[cutAlphas[ix]]}
			}
		}
	}

	// Find a new quadrant
	oldQ := ft.cutQuadrant
	for q := 0; q < cutNQ; q++ {
		if q == oldQ {
			continue
		}
		for ix := 0; ix < cutNE; ix++ {
			if cutConv[q].xlate[ix] == c {
				ft.cutQuadrant = q
				return []byte{cutConv[q].selector, cutAsc2ebc[cutAlphas[ix]]}
			}
		}
	}

	ft.cutQuadrant = -1
	return []byte{cutAsc2ebc['?']}
}

// cutBuildUploadResponse builds the encoded upload frame for CUT.
func (ft *FTSession) cutBuildUploadResponse(seq byte, data []byte) []byte {
	count := len(data)

	// Compute checksum
	var cs byte
	for _, b := range data {
		cs ^= b
	}

	// Encode checksum and length using table6
	csEncoded := cutAsc2ebc[cutTable6[cs&0x3F]]
	lenHi := cutAsc2ebc[cutTable6[(count>>6)&0x3F]]
	lenLo := cutAsc2ebc[cutTable6[count&0x3F]]

	var resp []byte
	resp = append(resp, seq)          // frame sequence
	resp = append(resp, csEncoded)    // checksum
	resp = append(resp, lenHi, lenLo) // length
	resp = append(resp, data...)      // data
	return resp
}

// ── Retransmit handling ────────────────────────────────────────────────

func (ft *FTSession) cutRetransmit() {
	log.Printf("[FT/CUT] Retransmit requested (not supported)")
	ft.cutAbort("Retransmit not supported", scAbortXmit)
}

// ── ACK and abort ──────────────────────────────────────────────────────

// cutAck sends an acknowledgement (Enter AID) to the host.
// Uses SendReadModified to include the screen buffer content,
// matching x3270's cut_ack() → run_action(AnEnter) which does
// a full Read Modified of the current screen.
func (ft *FTSession) cutAck() {
	if err := ft.callbacks.SendReadModified(aidEnter); err != nil {
		log.Printf("[FT/CUT] Failed to send ACK: %v", err)
	}
}

// cutAbort sends an abort sequence and transitions state.
// x3270 writes abort data into the screen buffer response area and sends PF2.
func (ft *FTSession) cutAbort(msg string, reason uint16) {
	log.Printf("[FT/CUT] Abort: %s (reason=0x%04X)", msg, reason)

	// x3270's cut_abort: the abort control code, the frame sequence of
	// the current frame and the reason go into the response area, then
	// PF2 sends it with a Read Modified.
	ft.callbacks.WithScreen(func(s ftScreen) {
		if roReasonCode+1 >= s.Size() {
			return
		}
		s.SetChar(roFrameType, rftControlCode)
		s.SetChar(roFrameSeq, s.Char(oDTFrameSeq))
		s.SetChar(roReasonCode, byte(reason>>8))
		s.SetChar(roReasonCode+1, byte(reason))
	})
	if err := ft.callbacks.SendReadModified(pfAIDs[1]); err != nil { // PF2
		log.Printf("[FT/CUT] Failed to send abort: %v", err)
	}

	ft.Aborting()
}
