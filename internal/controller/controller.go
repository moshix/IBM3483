// Copyright 2026 by moshix. All rights reserved.

// Package controller emulates the IBM 3274 control unit on the far end
// of the 3483's coax cable (CUT mode): it polls the terminal, brings it
// up after power-on, mirrors the TN3270 host's presentation space into
// the terminal's regen buffer, keeps the operator information area
// (OIA) up to date, and turns the terminal's keystrokes into 3270
// actions on the host session. Modelled on ../ibm3486's twinax
// workstation controller.
package controller

import (
	"ibm3483/internal/board"
	"ibm3483/internal/tn3270"
)

// Terminal is the coax port of the terminal (board.Coax.Exec): words
// from the control unit in, the terminal's responses out.
type Terminal interface {
	Exec(words ...uint16) []uint16
}

// Host is the 3270 host session (tn3270.Client): the presentation space
// to show and the operator actions to apply.
type Host interface {
	Screen() tn3270.ScreenState
	Rune(e byte) rune
	TypeChar(r rune) bool
	Key(name string) bool
}

// pollEvery is the poll interval in CPU cycles (2 ms), about what a 3274
// does for an idle port.
const pollEvery = board.CPUHz / 500

// porTimeout: without a power-on reset status for this long after the
// RESET, the controller resets the terminal again (1 s).
const porTimeout = board.CPUHz

// Controller drives one terminal for one host session.
type Controller struct {
	term Terminal
	host Host

	wait    int  // cycles until the next poll
	online  bool // POR seen and the terminal set up
	sinceRe int  // cycles since the last RESET (bring-up)

	// shadow holds what the terminal's buffer shows, per buffer address:
	// character in the low byte, EAB in the high byte (-1: unknown)
	shadow  []int32
	lastChg uint64
	rows    int
	cols    int
	// oia is the status line last written (unknown when nil)
	oia []uint8

	lastAlarms uint64
	alarm      bool // ring the terminal's alarm with the next POLL

	// keys translates the terminal's keystroke codes (keys.go)
	keys keyDecoder
	// OnScan, when set, sees every keystroke code first (tests, tools)
	OnScan func(code uint8)
}

// New attaches a controller to a terminal and a host session. The
// terminal is reset at the first Tick.
func New(term Terminal, host Host) *Controller {
	return &Controller{term: term, host: host}
}

// Tick advances the controller by n CPU cycles of terminal time.
func (c *Controller) Tick(n int) {
	c.wait -= n
	if !c.online {
		c.sinceRe += n
	}
	if c.wait > 0 {
		return
	}
	c.wait = pollEvery
	c.poll()
}

// cmd sends one command with its data bytes and returns the responses.
func (c *Controller) cmd(code uint8, data ...uint8) []uint16 {
	ws := make([]uint16, 0, 1+len(data))
	ws = append(ws, board.Command(code))
	for _, d := range data {
		ws = append(ws, board.Data(d))
	}
	return c.term.Exec(ws...)
}

// CUT commands used by the control unit (board/coax.go has the codes).
const (
	cmdPoll       = 0x01
	cmdReset      = 0x02
	cmdLoadACHi   = 0x04
	cmdReadTermID = 0x09
	cmdLoadCtl    = 0x0A
	cmdWriteData  = 0x0C
	cmdPollAck    = 0x11
	cmdLoadACLo   = 0x14
	featEAB       = 0xC0 // feature address of the extended attribute buffer

	pollAlarm = 0x80 // POLL action bit: sound the alarm [L]
	pollClick = 0x40 // POLL action bit: key click enabled [L]
)

// statusPOR is the POLL status the firmware shows after a RESET (power-on
// reset complete, D000:74B7: 0102 -> keystroke-class status 02) [C].
const statusPOR = 0x02

// poll sends POLL and handles the terminal's status.
func (c *Controller) poll() {
	code := uint8(cmdPoll | pollClick)
	if c.alarm {
		code |= pollAlarm
		c.alarm = false
	}
	resp := c.cmd(code)
	if len(resp) == 0 {
		return
	}
	status, keyClass, none := board.PollStatus(resp[len(resp)-1])
	switch {
	case none:
		if !c.online {
			c.bringUp()
			return
		}
		c.sync()
	case !c.online:
		c.cmd(cmdPollAck)
		if keyClass && status == statusPOR {
			c.setUp()
		}
	case keyClass && status == statusPOR:
		// the terminal was reset (power cycle, RESET): set it up again
		c.cmd(cmdPollAck)
		c.setUp()
	case keyClass:
		c.cmd(cmdPollAck)
		if c.OnScan != nil {
			c.OnScan(status)
		}
		c.keys.key(c, status)
	default:
		c.cmd(cmdPollAck) // other status (e.g. after CLEAR)
	}
}

// bringUp resets a terminal that has not shown its power-on reset yet,
// and again when it does not answer within porTimeout.
func (c *Controller) bringUp() {
	if c.sinceRe > 0 && c.sinceRe < porTimeout {
		return
	}
	c.cmd(cmdReset)
	c.sinceRe = 1
}

// setUp prepares a terminal after its power-on reset: control register
// (display and cursor on, 24x80 format), forget what it shows, then the
// next sync writes the whole screen.
func (c *Controller) setUp() {
	c.cmd(cmdReadTermID)
	c.cmd(cmdLoadCtl, lcrFor(c.host.Screen().Cols))
	c.online = true
	c.shadow = nil
	c.oia = nil
	c.keys = keyDecoder{}
	c.sync()
}

// lcrFor is the LOAD CONTROL REGISTER value for a screen width: bits 7-5
// = 110 select the 27x132 format, otherwise 24x80; display, cursor and
// blink bits clear (F000:9D67) [C].
func lcrFor(cols int) uint8 {
	if cols == 132 {
		return 0xC0
	}
	return 0x00
}

// Online reports whether the terminal is up (POR seen and set up).
func (c *Controller) Online() bool { return c.online }

// Shutdown detaches the controller: the terminal is reset, so it shows
// no stale host screen and waits for a control unit again.
func (c *Controller) Shutdown() {
	c.cmd(cmdReset)
	c.online = false
}
