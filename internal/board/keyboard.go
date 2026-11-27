// Copyright 2026 by moshix. All rights reserved.

package board

// Keyboard models the terminal's IBM keyboard on the far side of the
// keyboard cable (copied from ../ibm3486, whose 3477 uses the same IBM
// 122-key keyboard protocol). It speaks the PS/2 protocol with IBM scan
// code set 3: commands are acknowledged with FA, a reset answers FA, AA
// and the ID, and keys send make codes, plus F0+code on release only for
// keys set to make/break.
//
// The 3483 firmware (D000:A547) waits for AA and two more bytes (the ID)
// after power-on, then sends a configuration list one byte at a time,
// each waiting for FA (FE = resend), from its tables at D000:C4AC-C4EB:
// F0 03 (set 3), F5, FD/FB/FC key lists, F3 typematic, F4 enable [C].
type Keyboard struct {
	// out holds key codes (and the power-on AA/ID) queued for the
	// terminal; resp holds command replies, which go out first (reply).
	// Key codes are capped at keyBufferSize like a real keyboard's buffer.
	out     []uint8
	resp    []uint8
	last    uint8 // last byte sent (for FE resend)
	needArg uint8 // command waiting for its argument byte (ED, F3, F0)
	keyList uint8 // FB/FC/FD collecting key codes (0 = none)
	enabled bool
	// mode holds the set-3 key type of each make code
	mode [0x100]uint8
	held [0x100]bool // keys currently down (to drop non-typematic repeats)
	// Log records every byte the terminal sent (for reverse engineering)
	Log []uint8
}

// Set-3 key types (bit flags).
const (
	keyBreak     = 1 // sends F0+code on release
	keyTypematic = 2 // repeats while held
)

// keyboardID is the 2-byte keyboard ID sent after AA. The 3483 POST
// starts with BF BF as the keyboard ID ([2000:04A0], C000:91EE), which is
// also what the 3477 uses for its 122-key keyboard; PROVISIONAL [L].
var keyboardID = []uint8{0xBF, 0xBF}

// powerOn queues what an IBM terminal keyboard sends by itself after
// power-on or reset: AA (self test passed) and its ID (D000:A547 counts
// AA and the two ID bytes without asking for them).
func (k *Keyboard) powerOn() {
	k.setDefaults()
	k.send(0xAA)
	k.send(keyboardID...)
}

// setDefaults sets the set-3 default key types (power-on, F6): every key
// typematic and make-only, except Ctrl, Shift, Alt and Caps Lock, which
// are make/break (IBM scan code set 3 defaults). The 3477 relies on this:
// after F6 it only re-types a few keys (ROM table D000:28BE), so a data
// key must not send a break, or the firmware forwards the release to the
// controller as a second keystroke.
func (k *Keyboard) setDefaults() {
	k.setAll(keyTypematic)
	for _, c := range []uint8{0x11, 0x12, 0x14, 0x19, 0x39, 0x58, 0x59} {
		k.mode[c] = keyBreak
	}
}

func (k *Keyboard) setAll(m uint8) {
	for i := range k.mode {
		k.mode[i] = m
	}
}

// keyBufferSize is how many key-code bytes the keyboard buffers for a
// terminal that does not read them fast enough (the line carries about
// one byte per ms). A real keyboard buffers about 16 bytes and drops
// further keystrokes (an overrun); so does this one, which also keeps a
// client flooding key events from growing the queue without bound.
const keyBufferSize = 16

func (k *Keyboard) send(b ...uint8) { k.out = append(k.out, b...) }

// reply queues the answer to a command from the terminal ahead of key
// codes still waiting, as a real keyboard answers a command first. The
// 3477 sends an Echo (EE) about every 5 s; with a key code in front of
// the EE reply it took the keyboard for broken and reset it (FF and all
// key modes again), losing the key. Replies have their own queue, so
// this costs nothing per key code waiting; next() sends them first,
// except that a break already begun (F0 sent) is finished first: its
// key code must follow the F0.
func (k *Keyboard) reply(b ...uint8) { k.resp = append(k.resp, b...) }

// pending reports whether a byte is waiting for the terminal.
func (k *Keyboard) pending() bool { return len(k.out)+len(k.resp) > 0 }

// Pending reports whether key codes or replies are still waiting for the
// terminal to take them. Paste waits for this before pressing the next
// key, so its keys never overflow the keyboard's small buffer.
func (k *Keyboard) Pending() bool { return k.pending() }

// queued returns the bytes waiting for the terminal in the order next()
// will send them (tests).
func (k *Keyboard) queued() []uint8 {
	var q []uint8
	if k.last == 0xF0 && len(k.out) > 0 {
		q = append(q, k.out[0])
		q = append(q, k.resp...)
		return append(q, k.out[1:]...)
	}
	q = append(q, k.resp...)
	return append(q, k.out...)
}

// Command handles one byte written by the terminal.
func (k *Keyboard) Command(c uint8) {
	if len(k.Log) < 256 {
		k.Log = append(k.Log, c)
	}
	if k.needArg != 0 {
		// Argument of ED (LEDs), F3 (typematic rate), F0 (scan set)
		if k.needArg == 0xF0 && c == 0 {
			k.reply(0xFA, 0x03) // query scan set: set 3
		} else {
			k.reply(0xFA)
		}
		k.needArg = 0
		return
	}
	// FA/FB/FC/FD are followed by any number of key codes, ended by the next
	// command byte (ED-FF)
	if k.keyList != 0 && c < 0xED {
		switch k.keyList {
		case 0xFB:
			k.mode[c] = keyTypematic
		case 0xFC:
			k.mode[c] = keyBreak
		case 0xFD:
			k.mode[c] = 0
		case 0xFA:
			// Typematic only, no break: IBM's 122-key table (5250
			// Attachment Information, fig. 105) lists Left/Right (twinax
			// 72/73) as "T", and the firmware forwards a release of these
			// keys to the controller as the same code, a second keystroke.
			k.mode[c] = keyTypematic
		}
		k.reply(0xFA)
		return
	}
	k.keyList = 0
	switch c {
	case 0xFF: // reset: ack, then self test passed and the ID
		k.out, k.resp = k.out[:0], k.resp[:0]
		k.enabled = true
		k.reply(0xFA)
		k.powerOn()
	case 0xFE: // resend
		k.reply(k.last)
	case 0xEE: // echo
		k.reply(0xEE)
	case 0xF2: // read ID
		k.reply(0xFA)
		k.reply(keyboardID...)
	case 0xED, 0xF3, 0xF0:
		k.needArg = c
		k.reply(0xFA)
	case 0xFB, 0xFC, 0xFD:
		k.keyList = c
		k.reply(0xFA)
	case 0xF4: // enable
		k.enabled = true
		k.reply(0xFA)
	case 0xF5: // disable
		k.enabled = false
		k.reply(0xFA)
	case 0xF6: // defaults
		k.setDefaults()
		k.reply(0xFA)
	case 0xF7: // all typematic
		k.setAll(keyTypematic)
		k.reply(0xFA)
	case 0xF8: // all make/break
		k.setAll(keyBreak)
		k.reply(0xFA)
	case 0xF9: // all make only
		k.setAll(0)
		k.reply(0xFA)
	case 0xFA:
		// The 3477 sends FA followed by key codes (ROM D000:28BE:
		// "FA 61 6A", Left/Right), so on its keyboard FA starts a
		// per-key list like FB/FC/FD. FA with no list would mean "all
		// keys" (set 3); the firmware never does that.
		k.keyList = c
		k.reply(0xFA)
	default:
		k.reply(0xFA)
	}
}

// Key queues a key event given as set-3 bytes: a make code (repeated
// while held for auto-repeat) or F0 + code for the release. The key's
// set-3 type decides what actually goes to the terminal: releases only for
// make/break keys, repeats only for typematic keys.
//
// A make code that finds the buffer full (keyBufferSize) is dropped, as
// on a keyboard overrun, and its key is not marked as held. A release is
// sent only for a key that is held, and is never dropped: the terminal
// must not be left with a Shift it thinks is still down. Each release
// thus pairs with one accepted make, which keeps the queue bounded.
func (k *Keyboard) Key(codes ...uint8) {
	for i := 0; i < len(codes); i++ {
		c := codes[i]
		if c == 0xF0 && i+1 < len(codes) {
			i++
			code := codes[i]
			wasHeld := k.held[code]
			k.held[code] = false
			if wasHeld && k.mode[code]&keyBreak != 0 {
				k.send(0xF0, code)
			}
			continue
		}
		if k.held[c] && k.mode[c]&keyTypematic == 0 {
			continue // held key that does not repeat
		}
		if len(k.out) >= keyBufferSize {
			continue // overrun: the keystroke is lost
		}
		k.held[c] = true
		k.send(c)
	}
}

// next pops the next byte for the terminal, if any.
func (k *Keyboard) next() (uint8, bool) {
	var b uint8
	switch {
	case len(k.resp) > 0 && !(k.last == 0xF0 && len(k.out) > 0):
		b = k.resp[0]
		k.resp = k.resp[1:]
	case len(k.out) > 0:
		b = k.out[0]
		k.out = k.out[1:]
	default:
		return 0, false
	}
	k.last = b
	return b, true
}
