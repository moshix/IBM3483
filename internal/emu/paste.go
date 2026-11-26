package emu

import (
	"sort"
	"unicode/utf8"

	"ibm3483/internal/kbdlayout"
)

// Pasting types text through the emulated keyboard, one key at a time,
// so the terminal and the control unit apply their normal rules (field
// types, auto-advance) exactly as for real typing (as in ../ibm3486).

// pasteKeyGap is the time between pasted keys, in CPU cycles: 10 ms per
// character (100 per second).
const pasteKeyGap = cpuHz / 100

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

// pasteStep is one key of a paste: press and release as set-3 bytes.
type pasteStep struct {
	keys []uint8
}

// pasteSteps converts text to paste steps. Line breaks become New Line,
// tabs Tab; characters without a key and control characters are skipped.
func pasteSteps(text string) []pasteStep {
	var out []pasteStep
	press := func(code uint8, shift bool) {
		if shift {
			out = append(out, pasteStep{keys: []uint8{kbdlayout.ShiftLeft, code,
				0xF0, code, 0xF0, kbdlayout.ShiftLeft}})
			return
		}
		out = append(out, pasteStep{keys: []uint8{code, 0xF0, code}})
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
