// Copyright 2026 by moshix. All rights reserved.

package tn3270

// ft_dft.go — DFT (Distributed File Transfer) protocol handler.
// Implements structured-field-based file transfer protocol.
// Ported from suite3270 ft_dft.c.

import (
	"encoding/binary"
	"log"
)

// ── DFT protocol constants ─────────────────────────────────────────────

const (
	// Host request types
	trOpenReq    uint16 = 0x0012
	trCloseReq   uint16 = 0x4112
	trSetCurReq  uint16 = 0x4511
	trGetReq     uint16 = 0x4611
	trInsertReq  uint16 = 0x4711
	trDataInsert uint16 = 0x4704

	// Client reply types
	trGetReply    uint16 = 0x4605
	trNormalReply uint16 = 0x4705
	trErrorReply  byte   = 0x08
	trCloseReply  uint16 = 0x4109

	// Headers
	trRecnumHdr     uint16 = 0x6306
	trErrorHdr      uint16 = 0x6904
	trNotCompressed uint16 = 0xC080
	trBeginData     byte   = 0x61

	// Error codes
	trErrEOF     uint16 = 0x2200
	trErrCmdFail uint16 = 0x0100

	// Structured field identifiers
	sfTransferData byte = 0xD0

	// Buffer size bounds
	dftMinBuf = 256
	dftMaxBuf = 32768
	dftDefBuf = 4096

	// Open request messages
	openMsgName = "FT:MSG"
	endTransfer = "TRANS03"
)

// ── DFT structured field entry point ───────────────────────────────────

// dftProcessSF processes a Transfer Data structured field from the host.
// The data parameter starts at the SF length field (after the WSF command byte).
func (ft *FTSession) dftProcessSF(data []byte) {
	if len(data) < 5 {
		return
	}

	// Parse the structured field:
	// [0:2] = SF length
	// [2]   = 0xD0 (SF_TRANSFER_DATA)
	// [3:5] = request type
	sfLen := binary.BigEndian.Uint16(data[0:2])
	if data[2] != sfTransferData {
		log.Printf("[FT/DFT] Unexpected SF type: 0x%02X", data[2])
		return
	}

	reqType := binary.BigEndian.Uint16(data[3:5])

	switch reqType {
	case trOpenReq:
		ft.dftOpenRequest(sfLen, data[3:])
	case trInsertReq:
		ft.dftInsertRequest()
	case trDataInsert:
		ft.dftDataInsert(data)
	case trSetCurReq:
		ft.dftSetCurRequest()
	case trGetReq:
		ft.dftGetRequest()
	case trCloseReq:
		ft.dftCloseRequest()
	default:
		log.Printf("[FT/DFT] Unsupported request type: 0x%04X", reqType)
	}
}

// ── Open request ───────────────────────────────────────────────────────

func (ft *FTSession) dftOpenRequest(sfLen uint16, cp []byte) {
	name := "?"

	// Extract filename from the open request
	// sfLen 0x23: name at offset 25 from start of request type field (offset 22 from cp)
	// sfLen 0x29: name at offset 31 from start of request type field (offset 28 from cp)
	if sfLen == 0x23 && len(cp) >= 24 {
		name = trimSpaces(cp[22:min(29, len(cp))])
	} else if sfLen == 0x29 && len(cp) >= 30 {
		name = trimSpaces(cp[28:min(35, len(cp))])
	}

	log.Printf("[FT/DFT] Open('%s')", name)

	ft.mu.Lock()
	if name == openMsgName || name == "FT:MSG " {
		ft.dftMessageFlag = true
	} else {
		ft.dftMessageFlag = false
		ft.mu.Unlock()
		ft.Running(false) // DFT protocol
		ft.mu.Lock()
	}
	ft.dftEOF = false
	ft.dftRecnum = 1
	ft.mu.Unlock()

	// Send Open acknowledgement
	ft.dftSendOpenAck()
}

func (ft *FTSession) dftSendOpenAck() {
	// Build: AID_SF + length(5) + SF_TRANSFER_DATA + 0x0009 (open ack code)
	var sf []byte
	sf = append(sf, aidSF)
	sf = appendU16(sf, 5) // SF length
	sf = append(sf, sfTransferData)
	sf = appendU16(sf, 0x0009) // Open ack

	log.Printf("[FT/DFT] Sending OpenAck")
	if err := ft.callbacks.SendStructuredField(sf); err != nil {
		log.Printf("[FT/DFT] Failed to send OpenAck: %v", err)
	}
}

// ── Insert request ─────────────────────────────────────────────────────

func (ft *FTSession) dftInsertRequest() {
	log.Printf("[FT/DFT] Insert request (no-op)")
}

// ── Data insert (download: host → local) ───────────────────────────────

func (ft *FTSession) dftDataInsert(data []byte) {
	ft.mu.Lock()
	state := ft.state
	msgFlag := ft.dftMessageFlag
	fatal := ft.fatal
	ft.mu.Unlock()

	// Already aborted for good — stay silent so the host stops.
	if fatal {
		return
	}

	if !msgFlag && state == FTAbortWait {
		ft.dftAbort("User cancelled transfer", trDataInsert)
		return
	}

	// Parse data buffer:
	// [0:2] = SF length
	// [2]   = 0xD0
	// [3:5] = request type (0x4704)
	// [5:7] = compress indicator (0xC080)
	// [7]   = begin data (0x61)
	// [8:10] = data length (includes 5 extra)
	// [10:] = actual data
	if len(data) < 10 {
		log.Printf("[FT/DFT] Data insert too short")
		return
	}

	dataLen := int(binary.BigEndian.Uint16(data[8:10])) - 5
	if dataLen < 0 || 10+dataLen > len(data) {
		log.Printf("[FT/DFT] Invalid data length: %d", dataLen)
		return
	}

	payload := data[10 : 10+dataLen]

	if msgFlag {
		// Message data — check for completion
		ft.dftDataAck()

		msg := string(payload)
		// Truncate at '$' if present
		if idx := indexOf(msg, '$'); idx >= 0 {
			msg = msg[:idx]
		}

		if len(msg) >= len(endTransfer) && msg[:len(endTransfer)] == endTransfer {
			ft.Complete(true, "")
		} else {
			ft.Complete(false, msg)
		}
		return
	}

	// File data — convert if ASCII mode
	var converted []byte
	if ft.config.ASCII && (ft.config.Remap || ft.config.CR) {
		converted = ft.dftConvertDownload(payload)
	} else {
		converted = make([]byte, len(payload))
		copy(converted, payload)
	}

	ft.AddReceivedData(converted)
	// An abort is sticky: do NOT acknowledge, or the host keeps sending and
	// the transfer never actually stops.
	if ft.isFatal() {
		return
	}
	ft.ReportProgress()
	ft.dftDataAck()
}

// dftConvertDownload converts downloaded DFT data for ASCII mode.
// Matches x3270's dft_data_insert() remap logic: IND$FILE sends data
// as its internal "ASCII". When remap is on, convert back through
// EBCDIC to get proper local characters.
func (ft *FTSession) dftConvertDownload(data []byte) []byte {
	out := make([]byte, 0, len(data))
	for _, c := range data {
		// Strip CR and ^Z
		if ft.config.CR && (c == '\r' || c == 0x1a) {
			continue
		}
		if ft.config.Remap {
			// x3270: displayable chars → i_asc2ft[c] (EBCDIC) → multibyte
			// For us: IND$FILE ASCII → EBCDIC → real ASCII
			if c >= 0x20 && c != 0xFF {
				ebcdic := asc2ft[c]
				c = ft2asc[ebcdic]
			}
		}
		out = append(out, c)
	}
	return out
}

// ── Data acknowledgement ───────────────────────────────────────────────

func (ft *FTSession) dftDataAck() {
	ft.mu.Lock()
	recnum := ft.dftRecnum
	ft.dftRecnum++
	ft.mu.Unlock()

	// Build: AID_SF + length(11) + SF_TRANSFER_DATA + TR_NORMAL_REPLY + TR_RECNUM_HDR + recnum(4)
	var sf []byte
	sf = append(sf, aidSF)
	sf = appendU16(sf, 11) // SF length
	sf = append(sf, sfTransferData)
	sf = appendU16(sf, trNormalReply)
	sf = appendU16(sf, trRecnumHdr)
	sf = appendU32(sf, recnum)

	if err := ft.callbacks.SendStructuredField(sf); err != nil {
		log.Printf("[FT/DFT] Failed to send DataAck: %v", err)
	}
}

// ── Set cursor request ─────────────────────────────────────────────────

func (ft *FTSession) dftSetCurRequest() {
	log.Printf("[FT/DFT] SetCursor (no-op)")
}

// ── Get request (upload: local → host) ─────────────────────────────────

func (ft *FTSession) dftGetRequest() {
	log.Printf("[FT/DFT] Get request")

	ft.mu.Lock()
	state := ft.state
	msgFlag := ft.dftMessageFlag
	ft.mu.Unlock()

	if !msgFlag && state == FTAbortWait {
		ft.dftAbort("User cancelled transfer", trGetReq)
		return
	}

	// Read up to bufferSize-27 bytes from the upload data
	maxRead := ft.config.DFTBufferSize - 27
	if maxRead < 1 {
		maxRead = dftDefBuf - 27
	}

	var totalData []byte

	ft.mu.Lock()
	eof := ft.dftEOF
	ft.mu.Unlock()

	if !eof {
		if ft.config.ASCII && (ft.config.Remap || ft.config.CR) {
			// ASCII mode: x3270's dft_ascii_read() converts local char →
			// EBCDIC → i_ft2asc[ebcdic] (IND$FILE ASCII), with CR/LF expansion.
			// For simple ASCII text: char → asc2ft[char] → ft2asc[ebcdic].
			rawData, isEOF := ft.ReadSendData(maxRead)
			if isEOF && len(rawData) == 0 {
				ft.mu.Lock()
				ft.dftEOF = true
				ft.mu.Unlock()
			} else {
				totalData = dftASCIIConvertUpload(rawData, ft.config.CR, ft.config.Remap)
				if isEOF {
					ft.mu.Lock()
					ft.dftEOF = true
					ft.mu.Unlock()
				}
			}
		} else {
			// Binary mode: read directly
			rawData, isEOF := ft.ReadSendData(maxRead)
			if isEOF && len(rawData) == 0 {
				ft.mu.Lock()
				ft.dftEOF = true
				ft.mu.Unlock()
			} else {
				totalData = rawData
				if isEOF {
					ft.mu.Lock()
					ft.dftEOF = true
					ft.mu.Unlock()
				}
			}
		}
	}

	// Build the structured field response
	var sf []byte
	sf = append(sf, aidSF)
	sf = append(sf, 0, 0) // placeholder for SF length
	sf = append(sf, sfTransferData)

	if len(totalData) > 0 {
		ft.mu.Lock()
		recnum := ft.dftRecnum
		ft.dftRecnum++
		ft.mu.Unlock()

		sf = appendU16(sf, trGetReply)
		sf = appendU16(sf, trRecnumHdr)
		sf = appendU32(sf, recnum)
		sf = appendU16(sf, trNotCompressed)
		sf = append(sf, trBeginData)
		sf = appendU16(sf, uint16(len(totalData)+5))
		sf = append(sf, totalData...)
	} else {
		log.Printf("[FT/DFT] Sending EOF")

		sf = append(sf, byte(trGetReq>>8))
		sf = append(sf, trErrorReply)
		sf = appendU16(sf, trErrorHdr)
		sf = appendU16(sf, trErrEOF)
	}

	// Set the SF length (bytes 1-2, covers from byte 1 to end)
	sfLen := uint16(len(sf) - 1) // exclude the AID byte
	sf[1] = byte(sfLen >> 8)
	sf[2] = byte(sfLen)

	ft.mu.Lock()
	ft.dftSaveBuf = make([]byte, len(sf))
	copy(ft.dftSaveBuf, sf)
	ft.mu.Unlock()

	ft.ReportProgress()

	if err := ft.callbacks.SendStructuredField(sf); err != nil {
		log.Printf("[FT/DFT] Failed to send Get reply: %v", err)
	}
}

// ── Close request ──────────────────────────────────────────────────────

func (ft *FTSession) dftCloseRequest() {
	log.Printf("[FT/DFT] Close request")

	// Send close acknowledgement
	var sf []byte
	sf = append(sf, aidSF)
	sf = appendU16(sf, 5) // SF length
	sf = append(sf, sfTransferData)
	sf = appendU16(sf, trCloseReply)

	if err := ft.callbacks.SendStructuredField(sf); err != nil {
		log.Printf("[FT/DFT] Failed to send CloseAck: %v", err)
	}
}

// ── Abort ──────────────────────────────────────────────────────────────

func (ft *FTSession) dftAbort(msg string, code uint16) {
	log.Printf("[FT/DFT] Abort: %s (code=0x%04X)", msg, code)

	var sf []byte
	sf = append(sf, aidSF)
	sf = appendU16(sf, 9) // SF length
	sf = append(sf, sfTransferData)
	sf = append(sf, byte(code>>8))
	sf = append(sf, trErrorReply)
	sf = appendU16(sf, trErrorHdr)
	sf = appendU16(sf, trErrCmdFail)

	if err := ft.callbacks.SendStructuredField(sf); err != nil {
		log.Printf("[FT/DFT] Failed to send abort: %v", err)
	}

	ft.Aborting()
}

// ── DFT Read Modified handler ──────────────────────────────────────────

// DFTReadModified resends the saved upload data when the host issues
// a Read Modified command during a DFT upload.
//
// Per rule R2 the callback is invoked with ft.mu released.
func (ft *FTSession) DFTReadModified() {
	ft.mu.Lock()
	saveBuf := ft.dftSaveBuf
	ft.mu.Unlock()

	if len(saveBuf) > 0 {
		if err := ft.callbacks.SendStructuredField(saveBuf); err != nil {
			log.Printf("[FT/DFT] Failed to resend saved data: %v", err)
		}
	}
}

// HandleHostReadModified answers a host-initiated Read Modified from the saved
// DFT record when a DFT transfer is in flight, and reports whether it did.
//
// suite3270 routes Read Modified to dft_read_modified() while a DFT transfer is
// active, because the correct answer is the last structured-field record, not
// the modified fields of the screen. Without this the client replied with
// screen fields and a host that re-polled mid-upload received the wrong record.
//
// Returns false when there is no active DFT transfer or nothing saved yet, in
// which case the caller must fall back to the normal screen-field reply.
func (ft *FTSession) HandleHostReadModified() bool {
	if ft == nil {
		return false
	}
	ft.mu.Lock()
	active := !ft.isCut && ft.state != FTNone && len(ft.dftSaveBuf) > 0
	ft.mu.Unlock()
	if !active {
		return false
	}
	ft.DFTReadModified()
	return true
}

// ── Utility functions ──────────────────────────────────────────────────

// dftASCIIConvertUpload converts local ASCII data for DFT upload.
// Matches x3270's dft_ascii_read(): local char → EBCDIC → i_ft2asc[ebcdic].
// With CR expansion: \n → \r\n.
func dftASCIIConvertUpload(data []byte, cr bool, remap bool) []byte {
	out := make([]byte, 0, len(data)*2)
	lastCR := false
	for _, c := range data {
		// CR/LF expansion: insert \r before \n
		if cr && !lastCR && c == '\n' {
			if remap {
				out = append(out, ft2asc[asc2ft['\r']])
			} else {
				out = append(out, '\r')
			}
		}
		lastCR = (c == '\r')

		if remap {
			// x3270: unicode_to_ebcdic(c) → e, then i_ft2asc[e]
			// Simplified for ASCII: asc2ft[c] → EBCDIC, ft2asc[EBCDIC] → IND$FILE ASCII
			e := asc2ft[c]
			if e == 0 {
				out = append(out, '?')
			} else {
				out = append(out, ft2asc[e])
			}
		} else {
			out = append(out, c)
		}
	}
	return out
}

func appendU16(buf []byte, v uint16) []byte {
	return append(buf, byte(v>>8), byte(v))
}

func appendU32(buf []byte, v uint32) []byte {
	return append(buf, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}

func trimSpaces(b []byte) string {
	end := len(b)
	for end > 0 && b[end-1] == ' ' {
		end--
	}
	return string(b[:end])
}

func indexOf(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}
