// Copyright 2026 by moshix. All rights reserved.

// Package tn3270 is a pure-Go TN3270 / TN3270E host session for an emulated
// IBM 3274 control unit. In CUT (control unit terminal) mode the control
// unit, not the terminal, owns the 3270 data stream, the field logic and
// the keyboard editing, so this package implements all of that without any
// rendering: a controller mirrors Screen() into the terminal's regen buffer
// and feeds keystrokes in through TypeChar / Key / MoveCursor.
//
// Files: telnet.go (telnet, TN3270E negotiation, framing), codes.go (data
// stream constants and buffer addressing), screen.go (the presentation
// space), outbound.go (host commands and orders), inbound.go (reads and
// Query Reply), operator.go (keyboard), client.go (connection lifetime),
// ebcdic.go (code pages).
package tn3270

// 3270 commands. Each has a local (channel) code and an SNA code; a
// TN3270 host may use either.
const (
	cmdW    = 0xF1 // Write
	cmdEW   = 0xF5 // Erase/Write
	cmdEWA  = 0x7E // Erase/Write Alternate
	cmdEAU  = 0x6F // Erase All Unprotected
	cmdRB   = 0xF2 // Read Buffer
	cmdRM   = 0xF6 // Read Modified
	cmdRMA  = 0x6E // Read Modified All
	cmdWSF  = 0xF3 // Write Structured Field
	snaW    = 0x01
	snaEW   = 0x05
	snaEWA  = 0x0D
	snaEAU  = 0x0F
	snaRB   = 0x02
	snaRM   = 0x06
	snaRMA  = 0x0E
	snaWSF  = 0x11
	cmdNone = 0x00
)

// normCommand maps an SNA command code to its local equivalent (0 if cmd
// is not a 3270 command).
func normCommand(cmd byte) byte {
	switch cmd {
	case cmdW, snaW:
		return cmdW
	case cmdEW, snaEW:
		return cmdEW
	case cmdEWA, snaEWA:
		return cmdEWA
	case cmdEAU, snaEAU:
		return cmdEAU
	case cmdRB, snaRB:
		return cmdRB
	case cmdRM, snaRM:
		return cmdRM
	case cmdRMA, snaRMA:
		return cmdRMA
	case cmdWSF, snaWSF:
		return cmdWSF
	}
	return cmdNone
}

// Write Control Character bits.
const (
	wccReset        = 0x40 // reset reply mode to field mode
	wccStartPrinter = 0x08 // ignored: no printer
	wccAlarm        = 0x04
	wccRestore      = 0x02 // keyboard restore
	wccResetMDT     = 0x01
)

// Orders.
const (
	ordPT  = 0x05 // Program Tab
	ordGE  = 0x08 // Graphic Escape
	ordSBA = 0x11 // Set Buffer Address
	ordEUA = 0x12 // Erase Unprotected to Address
	ordIC  = 0x13 // Insert Cursor
	ordSF  = 0x1D // Start Field
	ordSA  = 0x28 // Set Attribute
	ordSFE = 0x29 // Start Field Extended
	ordMF  = 0x2C // Modify Field
	ordRA  = 0x3C // Repeat to Address
)

// Field attribute bits (after masking off the two graphic-conversion
// bits: an FA is stored as its low six bits).
const (
	FAProtected = 0x20
	FANumeric   = 0x10
	FADisplay   = 0x0C // 00 normal, 04 normal pen-detectable,
	// 08 intensified pen-detectable, 0C nondisplay
	FAIntensified = 0x08
	FANonDisplay  = 0x0C
	FAMDT         = 0x01

	faMask = 0x3F
)

// faProtected / faSkip / faNonDisplay decode an FA.
func faProtected(fa byte) bool  { return fa&FAProtected != 0 }
func faNumeric(fa byte) bool    { return fa&FANumeric != 0 }
func faSkip(fa byte) bool       { return fa&(FAProtected|FANumeric) == FAProtected|FANumeric }
func faNonDisplay(fa byte) bool { return fa&FADisplay == FANonDisplay }

// faDetectable reports a selector-pen detectable field (display 04 or 08).
func faDetectable(fa byte) bool {
	d := fa & FADisplay
	return d == 0x04 || d == 0x08
}

// Extended attribute types (SFE, SA, MF).
const (
	xaAll        = 0x00 // SA only: reset all character attributes
	xa3270       = 0xC0 // the basic field attribute
	xaHighlight  = 0x41
	xaForeground = 0x42
	xaCharSet    = 0x43
	xaBackground = 0x45
	xaTransp     = 0x46
)

// Highlighting / colour / character set values.
const (
	HighlightDefault    = 0x00
	HighlightNormal     = 0xF0
	HighlightBlink      = 0xF1
	HighlightReverse    = 0xF2
	HighlightUnderscore = 0xF4
	HighlightIntensify  = 0xF8

	ColorDefault   = 0x00
	ColorBlue      = 0xF1
	ColorRed       = 0xF2
	ColorPink      = 0xF3
	ColorGreen     = 0xF4
	ColorTurquoise = 0xF5
	ColorYellow    = 0xF6
	ColorWhite     = 0xF7

	CharSetDefault = 0x00
	CharSetGE      = 0xF1 // APL / graphic escape set
)

// AID codes.
const (
	aidNone      = 0x60
	aidSF        = 0x88 // structured field (Query Reply)
	aidEnter     = 0x7D
	aidClear     = 0x6D
	aidPA1       = 0x6C
	aidPA2       = 0x6E
	aidPA3       = 0x6B
	aidSysReq    = 0xF0
	aidSelectPen = 0x7E
)

// pfAIDs[n-1] is the AID of PFn.
var pfAIDs = [24]byte{
	0xF1, 0xF2, 0xF3, 0xF4, 0xF5, 0xF6, 0xF7, 0xF8, 0xF9, 0x7A, 0x7B, 0x7C,
	0xC1, 0xC2, 0xC3, 0xC4, 0xC5, 0xC6, 0xC7, 0xC8, 0xC9, 0x4A, 0x4B, 0x4C,
}

// isShortReadAID reports the AIDs whose Read Modified carries the AID byte
// alone: PA1-PA3, Clear and SysReq (the "short read").
func isShortReadAID(aid byte) bool {
	switch aid {
	case aidPA1, aidPA2, aidPA3, aidClear, aidSysReq:
		return true
	}
	return false
}

// EBCDIC data bytes the keyboard logic needs.
const (
	ebcNull     = 0x00
	ebcSpace    = 0x40
	ebcDup      = 0x1C
	ebcFM       = 0x1E
	ebcNL       = 0x15
	ebcQuestion = 0x6F // selector-pen designator '?'
	ebcGreater  = 0x6E // selector-pen designator '>'
	ebcAmp      = 0x50 // selector-pen designator '&'
)

// codeTable is the 6-bit graphic conversion table: 12-bit buffer addresses
// and field attributes in inbound data are sent as codeTable[x & 0x3F].
var codeTable = [64]byte{
	0x40, 0xC1, 0xC2, 0xC3, 0xC4, 0xC5, 0xC6, 0xC7,
	0xC8, 0xC9, 0x4A, 0x4B, 0x4C, 0x4D, 0x4E, 0x4F,
	0x50, 0xD1, 0xD2, 0xD3, 0xD4, 0xD5, 0xD6, 0xD7,
	0xD8, 0xD9, 0x5A, 0x5B, 0x5C, 0x5D, 0x5E, 0x5F,
	0x60, 0x61, 0xE2, 0xE3, 0xE4, 0xE5, 0xE6, 0xE7,
	0xE8, 0xE9, 0x6A, 0x6B, 0x6C, 0x6D, 0x6E, 0x6F,
	0xF0, 0xF1, 0xF2, 0xF3, 0xF4, 0xF5, 0xF6, 0xF7,
	0xF8, 0xF9, 0x7A, 0x7B, 0x7C, 0x7D, 0x7E, 0x7F,
}

// decodeAddr decodes a 2-byte buffer address. The top two bits of the
// first byte select the format: 00 means 14-bit binary (the low 6 bits of
// b1 are the high part); anything else means 12-bit coded, where each byte
// carries 6 bits (its graphic-conversion bits are ignored). 16-bit
// addressing is never enabled (the Usable Area reply offers 12/14-bit
// only) and would decode identically for any address below 16384 anyway.
func decodeAddr(b1, b2 byte) int {
	if b1&0xC0 == 0 {
		return int(b1&0x3F)<<8 | int(b2)
	}
	return int(b1&0x3F)<<6 | int(b2&0x3F)
}

// encodeAddr encodes a buffer address for inbound data: 12-bit coded when
// the buffer has at most 4096 positions (every supported model), 14-bit
// binary above that.
func encodeAddr(addr, size int) [2]byte {
	if size <= 4096 {
		return [2]byte{codeTable[(addr>>6)&0x3F], codeTable[addr&0x3F]}
	}
	return [2]byte{byte(addr>>8) & 0x3F, byte(addr)}
}
