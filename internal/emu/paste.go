// Copyright 2026 by moshix. All rights reserved.

package emu

import (
	"sort"
	"unicode/utf8"

	"ibm3483/internal/kbdlayout"
)

// Pasting types text through the emulated keyboard, one key at a time,
// so the terminal and the control unit apply their normal rules (field
// types, auto-advance) exactly as for real typing (as in ../ibm3486).

// pasteKeyGap is the time between pasted key events (a key press or a
// release), in CPU cycles: 15 ms. The terminal firmware's keystroke
// forwarding stalls for good when keyboard events arrive in a burst: a
// paste that sent Shift, the key and their releases back to back (about
// 1 ms apart, as no hand types) stopped after a few capital letters,
// while every 2,096-character mix of capitals, digits and punctuation got
// through intact with events 6 ms apart or more (paste_test.go
// TestPasteBurst). 15 ms leaves a wide margin; an event the keyboard does
// not send (the release of a press-only key) does not wait.
const pasteKeyGap = cpuHz * 15 / 1000

// charKey is the key that types a character: set-3 make code and Shift.
type charKey struct {
	code  uint8
	shift bool
}

// charKeys maps a character to its key on the US keyboard (main block
// preferred over the numeric pad).
var charKeys = func() map[rune]charKey {
	m := map[rune]charKey{}
	codes := make([]int, 0, len(kbdlayout.Chars))
	for code := range kbdlayout.Chars {
		codes = append(codes, int(code))
	}
	sort.Ints(codes) // a character two keys can type always uses the same one
	for _, ci := range codes {
		code := uint8(ci)
		ch := kbdlayout.Chars[code]
		for i, r := range ch {
			old, seen := m[r]
			pad := code >= 0x69 && code <= 0x7E
			if !seen || (old.code >= 0x69 && old.code <= 0x7E && !pad) {
				m[r] = charKey{code, i == 1 && ch[0] != ch[1]}
			}
		}
	}
	return m
}()

// pasteStep is one key event of a paste: a press (make code) or a
// release (F0 + code), as set-3 bytes.
type pasteStep struct {
	keys []uint8
}

// pasteSteps converts text to paste steps. Line breaks become New Line,
// tabs Tab; characters without a key and control characters are skipped.
func pasteSteps(text string) []pasteStep {
	var out []pasteStep
	// each key event is its own step, typed pasteKeyGap apart
	ev := func(keys ...uint8) { out = append(out, pasteStep{keys: keys}) }
	press := func(code uint8, shift bool) {
		if shift {
			ev(kbdlayout.ShiftLeft)
		}
		ev(code)
		ev(0xF0, code)
		if shift {
			ev(0xF0, kbdlayout.ShiftLeft)
		}
	}
	fn := func(name string) {
		if f, ok := kbdlayout.Lookup(name); ok {
			press(f.Code, f.Shift)
		}
	}
	for _, r := range text {
		switch r {
		case '\r':
		case '\n':
			fn("NewLine")
		case '\t':
			fn("Tab")
		default:
			if k, ok := charKeys[r]; ok {
				press(k.code, k.shift)
			}
		}
	}
	return out
}

// MaxPasteChars is the most characters one paste types; the rest of a
// longer text is dropped.
const MaxPasteChars = 8192

// Paste queues text to be typed (safe to call from any goroutine). Only
// one paste is typed at a time: text pasted while another is waiting is
// reported as busy; everything after MaxPasteChars is dropped and
// reported as truncated.
func (m *Machine) Paste(text string) (truncated, busy bool) {
	if utf8.RuneCountInString(text) > MaxPasteChars {
		r := []rune(text)
		text, truncated = string(r[:MaxPasteChars]), true
	}
	select {
	case m.paste <- pasteSteps(text):
	default:
		return false, true
	}
	return truncated, false
}
