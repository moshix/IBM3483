// Copyright 2026 by moshix. All rights reserved.

package controller

import "ibm3483/internal/kbdlayout"

// keyDecoder turns the keystroke codes the terminal reports in its POLL
// responses into 3270 actions on the host session. With the 122-key
// keyboard the firmware reports the keyboard's own set-3 codes (make
// codes, and F0 + code on release of the make/break keys: Shift, Ctrl,
// Alt), so the control unit keeps the shift state and gives each key
// its meaning from internal/kbdlayout.
type keyDecoder struct {
	brk      bool // the previous code was F0: the next is a release
	shiftL   bool
	shiftR   bool
	altL     bool
	altR     bool
	capsLock bool
}

// Set-3 codes the decoder treats specially.
const (
	scBreak    = 0xF0
	scCapsLock = 0x14
	scAltRight = 0x39
)

// tn3270Name maps layout function names to tn3270.Client.Key names.
var tn3270Name = map[string]string{"ErInp": "EraseInput"}

// key handles one keystroke code.
func (d *keyDecoder) key(c *Controller, code uint8) {
	if code == scBreak {
		d.brk = true
		return
	}
	release := d.brk
	d.brk = false
	switch code {
	case kbdlayout.ShiftLeft:
		d.shiftL = !release
		return
	case kbdlayout.ShiftRight:
		d.shiftR = !release
		return
	case kbdlayout.AltLeft:
		d.altL = !release
		return
	case scAltRight:
		d.altR = !release
		return
	}
	if release {
		return
	}
	if code == scCapsLock {
		d.capsLock = !d.capsLock
		return
	}
	if d.altL || d.altR {
		// Alt + key is terminal-local (Alt + PA2 = Setup): the firmware
		// handles it, the host sees nothing
		return
	}
	shift := d.shiftL || d.shiftR
	// a function on this key (with this shift state) first
	for _, f := range kbdlayout.Functions {
		if f.Code == code && f.Shift == shift && !f.Alt {
			d.function(c, f.Name)
			return
		}
	}
	if ch, ok := kbdlayout.Chars[code]; ok {
		r := ch[0]
		upper := shift
		if d.capsLock && r >= 'a' && r <= 'z' {
			upper = !upper
		}
		if upper {
			r = ch[1]
		}
		c.host.TypeChar(r)
		return
	}
	// an unshifted function key pressed with Shift (e.g. Shift+Enter)
	for _, f := range kbdlayout.Functions {
		if f.Code == code && !f.Shift && !f.Alt {
			d.function(c, f.Name)
			return
		}
	}
}

// function performs a 3270 function on the host session; terminal-local
// functions (Setup) and Print are not sent.
func (d *keyDecoder) function(c *Controller, name string) {
	switch name {
	case "Setup", "Print":
		return
	}
	if n, ok := tn3270Name[name]; ok {
		name = n
	}
	c.host.Key(name)
}
