// Copyright 2026 by moshix. All rights reserved.

// Package kbdlayout describes the terminal keyboard on both ends of the
// emulation: browser key -> scan code (internal/emu) and, later, the
// 3270 scan code the firmware reports in its POLL responses -> 3270 key
// action (the emulated control unit).
//
// The 3483 uses the IBM 122-key keyboard, which sends IBM scan code set
// 3. In CUT mode with this keyboard the terminal firmware passes the
// set-3 codes on to the control unit unchanged in its POLL responses
// (recorded: internal/controller/keys_firmware_test.go), except the
// keys it handles itself (02, 0A, 0C). The control unit therefore owns
// the meaning of every key, as a 3174 does for a 122-key keyboard: the
// table below is that meaning, following the usual IBM 122-key 3270
// layout (PF keys on the two function key rows, Enter in the right Ctrl
// position, Reset in the left Ctrl position, the left key block for
// Attn/SysReq, Clear, PA1-PA3 and Print).
package kbdlayout

// Function is a 3270 keyboard function carried by a key (optionally with
// Shift held).
type Function struct {
	Name  string
	Code  uint8 // set-3 make code
	Shift bool  // the function is Shift + key
	Alt   bool  // the function is Alt + key (terminal-local functions)
}

// ShiftLeft is the set-3 make code of the left Shift key.
const ShiftLeft = 0x12

// Functions lists the 3270 functions and the key that carries each.
var Functions = []Function{
	{"PF1", 0x07, false, false}, {"PF2", 0x0F, false, false}, {"PF3", 0x17, false, false},
	{"PF4", 0x1F, false, false}, {"PF5", 0x27, false, false}, {"PF6", 0x2F, false, false},
	{"PF7", 0x37, false, false}, {"PF8", 0x3F, false, false}, {"PF9", 0x47, false, false},
	{"PF10", 0x4F, false, false}, {"PF11", 0x56, false, false}, {"PF12", 0x5E, false, false},
	// PF13-PF24: the top function key row of the 122-key keyboard
	{"PF13", 0x08, false, false}, {"PF14", 0x10, false, false}, {"PF15", 0x18, false, false},
	{"PF16", 0x20, false, false}, {"PF17", 0x28, false, false}, {"PF18", 0x30, false, false},
	{"PF19", 0x38, false, false}, {"PF20", 0x40, false, false}, {"PF21", 0x48, false, false},
	{"PF22", 0x50, false, false}, {"PF23", 0x57, false, false}, {"PF24", 0x5F, false, false},
	{"Attn", 0x05, false, false},
	{"SysReq", 0x05, true, false},
	{"Clear", 0x06, false, false},
	{"PA1", 0x04, false, false},
	{"PA2", 0x03, false, false},
	{"PA3", 0x0B, false, false},
	{"Print", 0x83, false, false},
	{"Reset", 0x11, false, false},   // left Ctrl position
	{"Enter", 0x58, false, false},   // right Ctrl position
	{"NewLine", 0x5A, false, false}, // large Enter key
	{"Tab", 0x0D, false, false},
	{"BackTab", 0x0D, true, false},
	{"Left", 0x61, false, false},
	{"Right", 0x6A, false, false},
	{"Up", 0x63, false, false},
	{"Down", 0x60, false, false},
	{"Backspace", 0x66, false, false},
	{"Home", 0x6E, false, false},
	{"Insert", 0x67, false, false},
	{"Dup", 0x67, true, false},
	{"Delete", 0x64, false, false},
	{"EraseEOF", 0x65, false, false},
	{"ErInp", 0x6D, false, false},
	{"FieldMark", 0x65, true, false},
	// Setup is Alt + PA2: the firmware opens Online Setup itself
	// (D000:B8CD: Alt held and key 03 -> internal code F2, F000:5D20)
	{Name: "Setup", Code: 0x03, Alt: true},
}

// The terminals' local panels use Alt + PF1-PF12, and Alt + Shift +
// PF1-PF12: the 3472's Test panel selects its tests with Alt + F1-F12 and
// opens its Setup values with Alt + F11, then Alt + Shift + F11
// (E000:5937, E000:63DE) [C, verified in the emulator]. The browser
// sends them for Alt (+ Shift) + F1-F12 that are not mapped otherwise.
func init() {
	pf := []uint8{0x07, 0x0F, 0x17, 0x1F, 0x27, 0x2F, 0x37, 0x3F, 0x47, 0x4F, 0x56, 0x5E}
	for i, c := range pf {
		n := itoa(i + 1)
		Functions = append(Functions,
			Function{Name: "AltPF" + n, Code: c, Alt: true},
			Function{Name: "AltShiftPF" + n, Code: c, Alt: true, Shift: true})
	}
}

// itoa formats 1-12 (no strconv import for this alone).
func itoa(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return "1" + string(rune('0'+n-10))
}

// Lookup returns the function of that name.
func Lookup(name string) (Function, bool) {
	for _, f := range Functions {
		if f.Name == name {
			return f, true
		}
	}
	return Function{}, false
}

// AltLeft is the set-3 make code of the left Alt key.
const AltLeft = 0x19

// ShiftRight is the set-3 make code of the right Shift key.
const ShiftRight = 0x59

// Chars maps set-3 make codes of character keys to their unshifted and
// shifted characters (US layout).
var Chars = map[uint8][2]rune{
	0x0E: {'`', '~'}, 0x16: {'1', '!'}, 0x1E: {'2', '@'}, 0x26: {'3', '#'},
	0x25: {'4', '$'}, 0x2E: {'5', '%'}, 0x36: {'6', '^'}, 0x3D: {'7', '&'},
	0x3E: {'8', '*'}, 0x46: {'9', '('}, 0x45: {'0', ')'}, 0x4E: {'-', '_'},
	0x55: {'=', '+'},
	0x15: {'q', 'Q'}, 0x1D: {'w', 'W'}, 0x24: {'e', 'E'}, 0x2D: {'r', 'R'},
	0x2C: {'t', 'T'}, 0x35: {'y', 'Y'}, 0x3C: {'u', 'U'}, 0x43: {'i', 'I'},
	0x44: {'o', 'O'}, 0x4D: {'p', 'P'}, 0x54: {'[', '{'}, 0x5B: {']', '}'},
	0x53: {'\\', '|'}, // the key left of the large Enter
	0x1C: {'a', 'A'}, 0x1B: {'s', 'S'}, 0x23: {'d', 'D'}, 0x2B: {'f', 'F'},
	0x34: {'g', 'G'}, 0x33: {'h', 'H'}, 0x3B: {'j', 'J'}, 0x42: {'k', 'K'},
	0x4B: {'l', 'L'}, 0x4C: {';', ':'}, 0x52: {'\'', '"'},
	0x13: {'<', '>'}, // the key left of Z
	0x1A: {'z', 'Z'}, 0x22: {'x', 'X'}, 0x21: {'c', 'C'}, 0x2A: {'v', 'V'},
	0x32: {'b', 'B'}, 0x31: {'n', 'N'}, 0x3A: {'m', 'M'}, 0x41: {',', '<'},
	0x49: {'.', '>'}, 0x4A: {'/', '?'},
	0x29: {' ', ' '},
	// numeric pad
	0x77: {'/', '/'}, 0x7E: {'*', '*'},
	0x6C: {'7', '7'}, 0x75: {'8', '8'}, 0x7D: {'9', '9'},
	0x6B: {'4', '4'}, 0x73: {'5', '5'}, 0x74: {'6', '6'},
	0x69: {'1', '1'}, 0x72: {'2', '2'}, 0x7A: {'3', '3'},
	0x70: {'0', '0'}, 0x71: {'.', '.'},
}
