// Copyright 2026 by moshix. All rights reserved.

package tn3270

// ft_host.go connects the IND$FILE engine (ft*.go) to the Client: it
// starts and ends transfers, implements the engine's host-side callbacks
// on the session, and dispatches the transfer work that host records
// produce once c.mu is released (rule R1 in ft.go).

import (
	"errors"
	"fmt"
	"log"
	"runtime/debug"
)

// ftPending is the transfer work one host record produced, collected under
// c.mu while the record is processed and run by ftDispatch afterwards.
type ftPending struct {
	sfs          [][]byte // DFT structured fields (from the length bytes on)
	readModified bool     // a Read Modified to answer from the saved DFT record
}

// ErrTransferActive is returned by StartTransfer while a transfer runs.
var ErrTransferActive = errors.New("tn3270: a file transfer is already in progress")

// StartTransfer starts an IND$FILE transfer: it types the IND$FILE
// command into the screen's input field and presses Enter; the host then
// runs the transfer, reporting through ev. One transfer at a time. An
// upload's file is supplied with AddSendData in reply to OnUploadWant.
func (c *Client) StartTransfer(cfg FTConfig, ev FTEvents) (*FTSession, error) {
	link := &ftLink{c: c, ev: ev}
	ft := NewFTSession(cfg, link, nil)
	link.ft = ft

	c.mu.Lock()
	if c.st == nil {
		c.mu.Unlock()
		return nil, ErrNotConnected
	}
	if c.sess.ft != nil {
		c.mu.Unlock()
		return nil, ErrTransferActive
	}
	c.sess.ft = ft
	c.mu.Unlock()

	// StartTransfer calls InjectCommand, which takes c.mu: c.mu must be
	// released here (rule R2's mirror image).
	if err := ft.StartTransfer(); err != nil {
		c.detachFT(ft)
		return nil, err
	}
	return ft, nil
}

// Transfer returns the transfer in progress, or nil.
func (c *Client) Transfer() *FTSession {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sess.ft
}

// detachFT forgets ft if it is still the current transfer (a late
// completion of an earlier one must not detach its successor).
func (c *Client) detachFT(ft *FTSession) {
	c.mu.Lock()
	if c.sess.ft == ft {
		c.sess.ft = nil
	}
	c.mu.Unlock()
}

// abortTransfer fails a transfer still running when the session ends.
func (c *Client) abortTransfer(msg string) {
	if ft := c.Transfer(); ft != nil {
		ft.Abort(msg)
	}
}

// ftDispatch runs the transfer work the last record produced. It is
// called by Run without c.mu held. The engine reads the screen from a
// snapshot taken under the lock, so its frame parsing never races the
// controller; its writes go through WithScreen.
func (c *Client) ftDispatch() {
	c.mu.Lock()
	ft := c.sess.ft
	post := c.sess.ftPost
	c.sess.ftPost = ftPending{}
	// x3270's ps_process looks for a CUT frame after every host record,
	// but only on a formatted screen with the keyboard unlocked: the host
	// has finished writing the frame (WCC keyboard restore) and has not
	// been answered yet (every answer locks the keyboard again).
	var snap *ftSnapshot
	if ft != nil && c.sess.sc.formatted() && c.inputAllowed() {
		snap = snapshotScreen(c.sess.sc)
	}
	c.mu.Unlock()
	if ft == nil {
		return
	}
	// A bug in the engine fails the transfer, not the whole session.
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[FT] panic recovered: %v\n%s", r, debug.Stack())
			ft.Abort(fmt.Sprintf("Transfer failed: internal error (%v)", r))
		}
	}()
	for _, sf := range post.sfs {
		ft.HandleStructuredField(sf)
	}
	if post.readModified {
		ft.DFTReadModified()
	}
	if snap != nil {
		ft.HandleScreenData(snap)
	}
}

// wantsReadModified reports whether a host Read Modified must be answered
// from the saved DFT record instead of the screen (suite3270 routes it to
// dft_read_modified while a DFT transfer is active). It takes only ft.mu,
// so the session may call it under c.mu.
func (ft *FTSession) wantsReadModified() bool {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	return !ft.isCut && ft.state != FTNone && len(ft.dftSaveBuf) > 0
}

// ── The engine's callbacks ──────────────────────────────────────────────

// ftLink implements FTCallbacks for one transfer: the user's events plus
// the host side on the Client.
type ftLink struct {
	c  *Client
	ev FTEvents
	ft *FTSession
}

func (l *ftLink) OnProgress(n int64, dir FTDirection) { l.ev.OnProgress(n, dir) }
func (l *ftLink) OnDownloadData(data []byte)          { l.ev.OnDownloadData(data) }
func (l *ftLink) OnUploadWant(n int)                  { l.ev.OnUploadWant(n) }

// OnComplete detaches the transfer from the Client before reporting, so
// the user can start the next one from its OnComplete.
func (l *ftLink) OnComplete(ok bool, msg string, n int64) {
	l.c.detachFT(l.ft)
	l.ev.OnComplete(ok, msg, n)
}

// hostLocked runs fn under c.mu with a session attached, then reports a
// change (the keyboard state or the screen may have changed).
func (c *Client) hostLocked(fn func(s *session) error) error {
	c.mu.Lock()
	if c.st == nil {
		c.mu.Unlock()
		return ErrNotConnected
	}
	err := fn(c.sess)
	c.mu.Unlock()
	c.changed()
	return err
}

// SendReadModified sends aid with a Read Modified of the screen, like the
// operator's AID key but whatever the keyboard state: the CUT protocol
// acknowledges every frame this way while the keyboard is locked.
func (l *ftLink) SendReadModified(aid byte) error {
	return l.c.hostLocked(func(s *session) error {
		s.insert = false
		s.aid = aid
		s.lockClock = true
		s.send(s.readModified(aid, false))
		return nil
	})
}

// SendStructuredField sends one inbound structured-field record.
func (l *ftLink) SendStructuredField(data []byte) error {
	return l.c.hostLocked(func(s *session) error {
		s.send(data)
		return nil
	})
}

// WithScreen runs fn on the live screen under c.mu.
func (l *ftLink) WithScreen(fn func(ftScreen)) {
	_ = l.c.hostLocked(func(s *session) error {
		fn(liveScreen{s.sc})
		return nil
	})
}

// InjectCommand types cmd into the input field and presses Enter.
func (l *ftLink) InjectCommand(cmd string) error {
	c := l.c
	c.mu.Lock()
	if c.st == nil {
		c.mu.Unlock()
		return ErrNotConnected
	}
	err := c.injectCommand(cmd)
	c.mu.Unlock()
	c.changed()
	return err
}

// injectCommand puts cmd where the operator would type it and sends
// Enter; c.mu must be held. On a formatted screen that is the unprotected
// field holding the cursor (ISPF's command line), else the first
// unprotected field; its old contents are erased. On an unformatted
// screen (TSO READY, CMS) it is the cursor position.
func (c *Client) injectCommand(cmd string) error {
	s := c.sess
	sc := s.sc
	if s.sscp {
		return errors.New("no 3270 session yet: log on to the host first")
	}
	if !c.inputAllowed() {
		return errors.New("the keyboard is locked: press Reset and try again")
	}
	n := sc.size()
	start, end := sc.cursor, n-1
	formatted := sc.formatted()
	if formatted {
		if sc.protectedAt(sc.cursor) {
			start = sc.nextUnprotected(sc.cursor)
			if sc.protectedAt(start) {
				return errors.New("the screen has no input field for the IND$FILE command")
			}
		} else {
			start = sc.inc(sc.fieldStart(sc.cursor))
		}
		end = sc.fieldEnd(start)
	}
	room := (end-start+n)%n + 1
	// The command stays on its screen line and within column 79 (the
	// screens used here are 79 columns wide): it never runs on past it.
	if col := start % sc.cols; col >= 79 {
		room = 0
	} else if lineRoom := 79 - col; lineRoom < room {
		room = lineRoom
	}

	codes := make([]byte, 0, len(cmd))
	for _, r := range cmd {
		e := s.cmap.toRemoteRune(r)
		if s.cmap.toLocalRune(e) != r {
			return fmt.Errorf("the code page cannot represent %q in the IND$FILE command", r)
		}
		codes = append(codes, e)
	}
	if len(codes) > room {
		return fmt.Errorf("the IND$FILE command (%d characters) does not fit "+
			"in the input field (%d before column 79)", len(codes), room)
	}

	a := start
	for _, e := range codes {
		sc.cells[a].ch, sc.cells[a].ext = e, ExtAttr{}
		a = sc.inc(a)
	}
	if formatted {
		// erase the rest of the field, as EraseEOF would
		for k := len(codes); k < room; k++ {
			sc.cells[a].ch, sc.cells[a].ext = ebcNull, ExtAttr{}
			a = sc.inc(a)
		}
		sc.setMDT(start)
	}
	sc.cursor = (start + len(codes)) % n
	if !c.aidKey(aidEnter) {
		return errors.New("the host did not accept Enter")
	}
	return nil
}

// ── Screen views ────────────────────────────────────────────────────────

// liveScreen is the session's screen as an ftScreen (c.mu must be held
// while it is used). Field attributes keep only the 3270 FA bits.
type liveScreen struct{ sc *screen }

func (v liveScreen) Size() int                   { return v.sc.size() }
func (v liveScreen) Char(a int) byte             { return v.sc.cells[a].ch }
func (v liveScreen) SetChar(a int, ch byte)      { v.sc.cells[a].ch = ch }
func (v liveScreen) IsField(a int) bool          { return v.sc.cells[a].isFA }
func (v liveScreen) FieldAttr(a int) byte        { return v.sc.cells[a].fa }
func (v liveScreen) SetFieldAttr(a int, fa byte) { v.sc.cells[a].fa = fa & faMask }

// ftSnapshot is a copy of the screen the engine parses CUT frames from
// without holding c.mu.
type ftSnapshot struct {
	ch, fa []byte
	isFA   []bool
}

func snapshotScreen(sc *screen) *ftSnapshot {
	n := sc.size()
	s := &ftSnapshot{ch: make([]byte, n), fa: make([]byte, n), isFA: make([]bool, n)}
	for i := 0; i < n; i++ {
		c := sc.cells[i]
		s.ch[i], s.fa[i], s.isFA[i] = c.ch, c.fa, c.isFA
	}
	return s
}

func (s *ftSnapshot) Size() int                   { return len(s.ch) }
func (s *ftSnapshot) Char(a int) byte             { return s.ch[a] }
func (s *ftSnapshot) SetChar(a int, ch byte)      { s.ch[a] = ch }
func (s *ftSnapshot) IsField(a int) bool          { return s.isFA[a] }
func (s *ftSnapshot) FieldAttr(a int) byte        { return s.fa[a] }
func (s *ftSnapshot) SetFieldAttr(a int, fa byte) { s.fa[a] = fa & faMask }
