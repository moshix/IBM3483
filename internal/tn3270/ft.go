// Copyright 2026 by moshix. All rights reserved.

package tn3270

// ft.go — IND$FILE file transfer engine: state machine, configuration,
// command builder, and coordination between CUT/DFT protocol handlers.
// Ported from ../tsu (web3270), itself ported from suite3270.
//
// Locking: ft.mu is a LEAF. Two rules make it one:
//
//	R1. The Client never calls into an FTSession while holding c.mu, except
//	    for methods that take only ft.mu (wantsReadModified). Records are
//	    processed under c.mu, the transfer work they produce is queued in
//	    session.ftPost and dispatched by Client.ftDispatch after the unlock.
//	R2. FTSession never invokes an FTCallbacks method while holding ft.mu,
//	    because every callback reaches back into the Client and takes c.mu.

import (
	"fmt"
	"log"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

// ── Transfer enums ─────────────────────────────────────────────────────

type HostType int

const (
	HostTSO HostType = iota
	HostVM
	HostCICS
)

type RecFm int

const (
	RecFmDefault RecFm = iota
	RecFmFixed
	RecFmVariable
	RecFmUndefined
)

type SpaceUnits int

const (
	UnitsDefault SpaceUnits = iota
	UnitsTracks
	UnitsCylinders
	UnitsAvblock
)

type FTDirection int

const (
	FTReceive FTDirection = iota // download from host
	FTSend                       // upload to host
)

type FTState int

const (
	FTNone      FTState = iota
	FTAwaitAck          // IND$FILE command sent, waiting for host ack
	FTRunning           // transfer in progress
	FTAbortWait         // user requested cancel, waiting for safe point
	FTAbortSent         // abort sent to host
)

// ── Transfer configuration ─────────────────────────────────────────────

type FTConfig struct {
	HostFilename   string
	Direction      FTDirection
	HostType       HostType
	ASCII          bool
	CR             bool
	Remap          bool
	Append         bool
	RecFm          RecFm
	Units          SpaceUnits
	LRECL          int
	BlkSize        int
	PrimarySpace   int
	SecondarySpace int
	Avblock        int
	DFTBufferSize  int
}

// ── Transfer callbacks ─────────────────────────────────────────────────

// FTEvents is how a transfer reports to its user (the web layer).
type FTEvents interface {
	// OnProgress reports bytes transferred so far.
	OnProgress(bytesTransferred int64, direction FTDirection)
	// OnComplete reports transfer completion (success false: failed or
	// cancelled; downloaded data must then be discarded).
	OnComplete(success bool, message string, bytesTransferred int64)
	// OnDownloadData delivers one record of received file data as it
	// arrives. It is called repeatedly for a single download, in order, and
	// never after the OnComplete that ends the transfer. The implementation
	// owns the destination, so a transfer is limited only by where the bytes
	// are being put — nothing is buffered in this process.
	OnDownloadData(data []byte)
	// OnUploadWant asks for up to n more bytes of the file being uploaded.
	// Exactly one request is outstanding at a time; the reply is an
	// AddSendData call. This is the flow control that keeps an upload of any
	// size inside a fixed amount of memory.
	OnUploadWant(n int)
}

// FTCallbacks is the interface the FT engine uses: the user's FTEvents
// plus the host side, implemented by the Client (ftLink).
type FTCallbacks interface {
	FTEvents
	// SendReadModified sends the AID with a Read Modified of the screen
	// (CUT acknowledgements and upload frames).
	SendReadModified(aid byte) error
	// SendStructuredField sends an inbound structured field record (AID
	// 0x88 and the SF) to the host.
	SendStructuredField(data []byte) error
	// InjectCommand types the IND$FILE command into the input field and
	// presses Enter.
	InjectCommand(cmd string) error
	// WithScreen runs fn against the live screen with the Client's lock
	// held. The CUT protocol writes its upload frames straight into the
	// buffer at fixed offsets.
	WithScreen(fn func(ftScreen))
}

// ftScreen is the engine's view of the presentation space: characters in
// EBCDIC, field attributes as the 3270 FA bits (protected 20, numeric 10,
// display 0C, MDT 01).
type ftScreen interface {
	Size() int
	Char(a int) byte
	SetChar(a int, ch byte)
	IsField(a int) bool
	FieldAttr(a int) byte
	SetFieldAttr(a int, fa byte)
}

// ── File Transfer Session ──────────────────────────────────────────────

type FTSession struct {
	mu        sync.Mutex
	config    FTConfig
	state     FTState
	callbacks FTCallbacks

	// Upload streaming. sendBuf holds only the bytes the browser has been
	// asked for and has not yet handed to the host, so an upload costs
	// ftUploadHighWater of memory whatever the file's size. sendSignal is a
	// broadcast channel: it is closed and replaced whenever data arrives, so
	// a reader blocked for more bytes wakes without polling.
	sendBuf     []byte // pending upload bytes
	sendOff     int    // read position within sendBuf
	sendEOF     bool   // the browser has delivered the whole file
	sendWantOut bool   // a request for more bytes is outstanding
	sendSignal  chan struct{}
	bytesXfered int64
	isCut       bool // true = CUT protocol, false = DFT

	// CUT protocol state
	cutQuadrant    int
	cutSeq         byte
	cutEOF         bool
	cutXlateBuf    []byte
	cutXlateBufIdx int

	// DFT protocol state
	dftRecnum      uint32
	dftMessageFlag bool
	dftEOF         bool
	dftSaveBuf     []byte

	// fatal is sticky for the life of the session: once the transfer has been
	// breached the transfer must stop ACKNOWLEDGING records, not merely stop
	// buffering them. Complete() sets state back to FTNone and returns to a
	// caller that would otherwise carry straight on to dftDataAck/cutAck and
	// ask the host for the next record — so a looping or hostile host would
	// stream forever, emitting one ft_complete frame to the browser per
	// 16 MB. Cleared only by StartTransfer.
	fatal bool

	// Timing
	startTime time.Time
	ackTimer  *time.Timer
}

// isFatal reports whether this session has been aborted for good.
func (ft *FTSession) isFatal() bool {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	return ft.fatal
}

// NewFTSession creates a new file transfer session.
func NewFTSession(cfg FTConfig, callbacks FTCallbacks, sendData []byte) *FTSession {
	bufSize := cfg.DFTBufferSize
	if bufSize < 256 {
		bufSize = 4096
	}
	if bufSize > 32768 {
		bufSize = 32768
	}
	cfg.DFTBufferSize = bufSize

	ft := &FTSession{
		config:      cfg,
		callbacks:   callbacks,
		state:       FTNone,
		cutQuadrant: -1,
		sendSignal:  make(chan struct{}),
	}
	// A caller that hands over the whole file up front (the tests, and any
	// non-streaming user of the engine) is already at EOF. A nil buffer means
	// the browser streams it in, so EOF has to be waited for.
	if sendData != nil {
		ft.sendBuf = sendData
		ft.sendEOF = true
	}
	return ft
}

// State returns the current transfer state.
func (ft *FTSession) State() FTState {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	return ft.state
}

// ── IND$FILE command builder ───────────────────────────────────────────

// sanitizeHostFilename strips characters that could inject additional
// IND$FILE parameters or shell metacharacters into the command string.
// Only letters, digits, dots, hyphens, underscores, and spaces (for VM/CMS
// filenames like "MYFILE TXT A") are allowed.
func sanitizeHostFilename(name string) string {
	var out strings.Builder
	for _, r := range name {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') ||
			(r >= '0' && r <= '9') || r == '.' || r == '-' ||
			r == '_' || r == ' ' || r == '@' || r == '#' || r == '$' {
			out.WriteRune(r)
		}
	}
	return out.String()
}

// BuildINDFileCommand constructs the IND$FILE command string for the
// configured host type and transfer parameters.
func BuildINDFileCommand(cfg *FTConfig) string {
	var b strings.Builder

	direction := "GET"
	if cfg.Direction == FTSend {
		direction = "PUT"
	}

	openParen := ""
	if cfg.HostType != HostTSO {
		openParen = "("
	}

	hostFile := sanitizeHostFilename(cfg.HostFilename)
	fmt.Fprintf(&b, "IND$FILE %s %s %s", direction, hostFile, openParen)

	// ASCII/Binary mode
	if cfg.ASCII {
		b.WriteString("ASCII")
	} else if cfg.HostType == HostCICS {
		b.WriteString("BINARY")
	}

	// CRLF handling
	if cfg.ASCII && cfg.CR {
		b.WriteString(" CRLF")
	} else if cfg.HostType == HostCICS {
		b.WriteString(" NOCRLF")
	}

	// Append (send/PUT only)
	if cfg.Append && cfg.Direction == FTSend {
		b.WriteString(" APPEND")
	}

	// Record format and allocation (send/PUT only)
	if cfg.Direction == FTSend {
		switch cfg.HostType {
		case HostTSO:
			if cfg.RecFm != RecFmDefault {
				b.WriteString(" RECFM(")
				switch cfg.RecFm {
				case RecFmFixed:
					b.WriteString("F")
				case RecFmVariable:
					b.WriteString("V")
				case RecFmUndefined:
					b.WriteString("U")
				}
				b.WriteString(")")
				if cfg.LRECL > 0 {
					fmt.Fprintf(&b, " LRECL(%d)", cfg.LRECL)
				}
				if cfg.BlkSize > 0 {
					fmt.Fprintf(&b, " BLKSIZE(%d)", cfg.BlkSize)
				}
			}
			if cfg.Units != UnitsDefault {
				fmt.Fprintf(&b, " SPACE(%d", cfg.PrimarySpace)
				if cfg.SecondarySpace > 0 {
					fmt.Fprintf(&b, ",%d", cfg.SecondarySpace)
				}
				b.WriteString(")")
				switch cfg.Units {
				case UnitsTracks:
					b.WriteString(" TRACKS")
				case UnitsCylinders:
					b.WriteString(" CYLINDERS")
				case UnitsAvblock:
					fmt.Fprintf(&b, " AVBLOCK(%d)", cfg.Avblock)
				}
			}

		case HostVM:
			if cfg.RecFm != RecFmDefault {
				b.WriteString(" RECFM ")
				switch cfg.RecFm {
				case RecFmFixed:
					b.WriteString("F")
				case RecFmVariable:
					b.WriteString("V")
				}
				if cfg.LRECL > 0 {
					fmt.Fprintf(&b, " LRECL %d", cfg.LRECL)
				}
			}
		}
	}

	return b.String()
}

// ── Transfer lifecycle ─────────────────────────────────────────────────

// StartTransfer initiates the file transfer by injecting the IND$FILE
// command and setting the state to AwaitAck.
//
// The explicit unlocks below replace a deferred one on purpose: the whole
// point is that InjectCommand — an FTCallbacks method that takes c.mu — must
// run OUTSIDE ft.mu. Holding ft.mu across it inverted the lock order against
// the TN3270 read goroutine (which takes c.mu then reaches the FT engine) and
// deadlocked both, leaking the WebSocket connection slot permanently.
func (ft *FTSession) StartTransfer() error {
	ft.mu.Lock()

	if ft.state != FTNone {
		ft.mu.Unlock()
		return fmt.Errorf("transfer already in progress")
	}

	cmd := BuildINDFileCommand(&ft.config)
	log.Printf("[FT] Starting transfer: %s", cmd)

	ft.state = FTAwaitAck
	ft.fatal = false
	ft.startTime = time.Now()
	ft.bytesXfered = 0
	ft.sendOff = 0
	ft.cutQuadrant = -1
	ft.cutEOF = false
	ft.cutXlateBuf = nil
	ft.cutXlateBufIdx = 0
	ft.dftRecnum = 1
	ft.dftMessageFlag = false
	ft.dftEOF = false
	ft.dftSaveBuf = nil

	// 30 second timeout for host acknowledgement. This closure runs on its
	// own goroutine, so an unrecovered panic here is as fatal as one on the
	// read loop.
	ft.ackTimer = time.AfterFunc(30*time.Second, func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[FT] ack timeout handler panic recovered: %v\n%s", r, debug.Stack())
			}
		}()
		ft.mu.Lock()
		state := ft.state
		ft.mu.Unlock()
		if state != FTNone {
			ft.Complete(false, "Transfer timeout: no response from host")
		}
	})

	ft.mu.Unlock() // released before any callback — ft.mu is a leaf (rule R2)

	// Ask for the first slice now: the browser's read of the local file then
	// overlaps the host's acknowledgement of the IND$FILE command.
	if ft.config.Direction == FTSend {
		ft.requestMoreSendData()
	}

	// Inject the IND$FILE command
	if err := ft.callbacks.InjectCommand(cmd); err != nil {
		ft.mu.Lock()
		ft.state = FTNone
		if ft.ackTimer != nil {
			ft.ackTimer.Stop()
			ft.ackTimer = nil
		}
		ft.mu.Unlock()
		return fmt.Errorf("failed to inject command: %v", err)
	}

	return nil
}

// Cancel requests cancellation of an in-progress transfer.
//
// Setting the sticky fatal flag is what actually stops the host. Complete()
// only returns the state to FTNone, and a record arriving after that would
// otherwise be streamed on and acknowledged, so the host would keep sending
// into a cancelled transfer forever. While a size cap existed it was the only
// thing that ever set this flag and cancel inherited no such protection.
//
// As x3270's ft_do_cancel: a running transfer is not dropped, the next
// frame or record from the host is answered with an abort, so the host
// leaves IND$FILE cleanly (FTAbortWait). Otherwise (still waiting for
// the host's acknowledgement, or a second Cancel while the host does not
// answer) the transfer just ends here.
func (ft *FTSession) Cancel() {
	ft.mu.Lock()
	if ft.state == FTRunning {
		ft.state = FTAbortWait
		ft.mu.Unlock()
		log.Printf("[FT] Cancel: aborting at the host's next request")
		return
	}
	ft.mu.Unlock()
	ft.Abort("Transfer cancelled")
}

// Abort ends an in-progress transfer for good with message msg (Cancel,
// and the Client when the host connection ends mid-transfer).
func (ft *FTSession) Abort(msg string) {
	ft.mu.Lock()
	state := ft.state
	if state != FTNone {
		ft.fatal = true
	}
	ft.mu.Unlock()

	if state != FTNone {
		ft.Complete(false, msg)
	}
}

// Running transitions from AwaitAck to Running state.
// Called when the host acknowledges the IND$FILE command.
func (ft *FTSession) Running(isCut bool) {
	ft.mu.Lock()
	defer ft.mu.Unlock()

	if ft.ackTimer != nil {
		ft.ackTimer.Stop()
		ft.ackTimer = nil
	}

	ft.isCut = isCut
	ft.state = FTRunning
	log.Printf("[FT] Transfer running (protocol=%s)", map[bool]string{true: "CUT", false: "DFT"}[isCut])
}

// Complete finalizes the transfer and notifies the browser.
func (ft *FTSession) Complete(success bool, message string) {
	ft.mu.Lock()
	if ft.state == FTNone {
		ft.mu.Unlock()
		return
	}

	if ft.ackTimer != nil {
		ft.ackTimer.Stop()
		ft.ackTimer = nil
	}
	ft.state = FTNone

	// Wake any ReadSendData blocked waiting for the browser; the state check
	// it makes on waking is what lets it give up.
	close(ft.sendSignal)
	ft.sendSignal = make(chan struct{})

	bytesXfered := ft.bytesXfered
	ft.mu.Unlock()

	if success && message == "" {
		elapsed := time.Since(ft.startTime).Seconds()
		rate := float64(0)
		if elapsed > 0 {
			rate = float64(bytesXfered) / elapsed
		}
		scale := "bytes"
		rateVal := rate
		if rate > 1024*1024 {
			rateVal = rate / (1024 * 1024)
			scale = "MB"
		} else if rate > 1024 {
			rateVal = rate / 1024
			scale = "KB"
		}
		protocol := "DFT"
		if ft.isCut {
			protocol = "CUT"
		}
		message = fmt.Sprintf("Transfer complete. %d bytes at %.1f %s/sec (%s)",
			bytesXfered, rateVal, scale, protocol)
	}

	// The downloaded bytes have already been streamed to the callbacks record
	// by record; OnComplete carries the verdict that says whether to keep
	// them. A failed transfer must discard, not save a truncated file.
	ft.callbacks.OnComplete(success, message, bytesXfered)
	log.Printf("[FT] %s", message)
}

// Aborting transitions to AbortSent state.
func (ft *FTSession) Aborting() {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	if ft.state == FTAbortWait || ft.state == FTRunning {
		ft.state = FTAbortSent
	}
}

// ── Data access helpers ────────────────────────────────────────────────

// AddReceivedData hands one record of downloaded data straight to the
// callbacks. Nothing is accumulated here: a download is bounded by the
// destination the browser is writing to, not by this process's memory, which
// is what makes an arbitrarily large IND$FILE transfer possible. Peak server
// memory is one record plus whatever the callbacks coalesce before sending.
func (ft *FTSession) AddReceivedData(data []byte) {
	ft.mu.Lock()
	if ft.fatal {
		ft.mu.Unlock()
		return
	}
	ft.bytesXfered += int64(len(data))
	ft.mu.Unlock()

	// Rule R2: never invoke a callback holding ft.mu.
	ft.callbacks.OnDownloadData(data)
}

// ftUploadHighWater is how far ahead of the host the browser is allowed to
// run. The host consumes an upload a record at a time over a TN3270 link,
// far slower than a browser reads a local file, so without this the browser
// would push the whole file into memory as fast as the socket accepted it —
// which is the ceiling this design exists to remove.
const ftUploadHighWater = 1 << 20

// ftUploadStallTimeout bounds the wait for bytes the browser owes us. The
// transfer loop is blocked while we wait, so a browser that goes away must
// fail the transfer rather than park a goroutine and a host session forever.
// A var so a test can shorten it.
var ftUploadStallTimeout = 60 * time.Second

// ReadSendData reads up to n bytes of the file being uploaded, waiting for
// the browser to supply them if they have not arrived yet. Returns the bytes
// read and whether the end of the file has been reached.
func (ft *FTSession) ReadSendData(n int) ([]byte, bool) {
	deadline := time.Now().Add(ftUploadStallTimeout)

	for {
		ft.mu.Lock()
		if ft.fatal || ft.state == FTNone {
			ft.mu.Unlock()
			return nil, true
		}

		avail := len(ft.sendBuf) - ft.sendOff
		if avail >= n || ft.sendEOF {
			if n > avail {
				n = avail
			}
			var data []byte
			if n > 0 {
				data = make([]byte, n)
				copy(data, ft.sendBuf[ft.sendOff:ft.sendOff+n])
				ft.sendOff += n
				ft.bytesXfered += int64(n)
			}
			if ft.sendOff >= len(ft.sendBuf) {
				ft.sendBuf = ft.sendBuf[:0]
				ft.sendOff = 0
			}
			eof := ft.sendEOF && ft.sendOff >= len(ft.sendBuf)
			ft.mu.Unlock()
			// Draining may have opened room for the next slice.
			ft.requestMoreSendData()
			return data, eof
		}

		// Not enough yet, and the browser has more to come.
		signal := ft.sendSignal
		ft.mu.Unlock()
		ft.requestMoreSendData()

		remaining := time.Until(deadline)
		if remaining <= 0 {
			ft.Complete(false, "Transfer stalled: no more data from the browser")
			return nil, true
		}
		timer := time.NewTimer(remaining)
		select {
		case <-signal:
			timer.Stop()
		case <-timer.C:
			ft.Complete(false, "Transfer stalled: no more data from the browser")
			return nil, true
		}
	}
}

// AddSendData accepts a slice of the file from the browser. eof marks the
// last one.
func (ft *FTSession) AddSendData(data []byte, eof bool) {
	ft.mu.Lock()
	// Compact first: the read position only ever moves forward, so without
	// this the backing array would grow by the whole file.
	if ft.sendOff > 0 {
		ft.sendBuf = append(ft.sendBuf[:0], ft.sendBuf[ft.sendOff:]...)
		ft.sendOff = 0
	}
	ft.sendBuf = append(ft.sendBuf, data...)
	if eof {
		ft.sendEOF = true
	}
	ft.sendWantOut = false

	// Broadcast to every waiter by closing the current signal and installing
	// a fresh one.
	close(ft.sendSignal)
	ft.sendSignal = make(chan struct{})
	ft.mu.Unlock()

	// Keep the pipeline primed: ask for the next slice now rather than when
	// the host next asks us, so the browser's read overlaps the host's write.
	ft.requestMoreSendData()
}

// requestMoreSendData asks the browser for more of the file when there is
// room for it, at most one request outstanding at a time. Rule R2: the
// callback runs with ft.mu released.
func (ft *FTSession) requestMoreSendData() {
	ft.mu.Lock()
	want := 0
	if !ft.sendEOF && !ft.sendWantOut && !ft.fatal && ft.state != FTNone {
		if pending := len(ft.sendBuf) - ft.sendOff; pending < ftUploadHighWater {
			want = ftUploadHighWater - pending
			ft.sendWantOut = true
		}
	}
	ft.mu.Unlock()

	if want > 0 {
		ft.callbacks.OnUploadWant(want)
	}
}

// ReportProgress sends a progress update to the browser.
func (ft *FTSession) ReportProgress() {
	ft.mu.Lock()
	bytes := ft.bytesXfered
	dir := ft.config.Direction
	ft.mu.Unlock()
	ft.callbacks.OnProgress(bytes, dir)
}

// ── Screen-data hook for CUT protocol detection ────────────────────────

// HandleScreenData is called after a host record left a formatted screen
// with the keyboard unlocked (Client.ftDispatch). It detects CUT protocol
// frames and dispatches to the CUT handler.
func (ft *FTSession) HandleScreenData(screen ftScreen) {
	ft.mu.Lock()
	state := ft.state
	ft.mu.Unlock()

	// Every state but idle: the host's answers to an abort are frames too.
	if state == FTNone {
		return
	}

	// x3270's ft_cut_data: a CUT frame has a skip field attribute
	// (protected + numeric) exactly AT position O_SF (1919). In x3270,
	// ea_buf[a].fa is nonzero only where a field attribute is stored
	// (ctlr.c clears it for characters); the field that merely covers
	// 1919 does not count. Taking the covering field, as the earlier port
	// did, made CP's console screen look like a frame: its first
	// character was taken for an unknown frame type and the transfer was
	// aborted before the host's first real frame.
	if oSF >= screen.Size() || !screen.IsField(oSF) {
		return
	}
	if fa := screen.FieldAttr(oSF); fa&0x30 != 0x30 {
		return
	}
	ft.cutProcessData(screen)
}

// HandleStructuredField is called when a DFT structured field is received.
func (ft *FTSession) HandleStructuredField(data []byte) {
	ft.mu.Lock()
	state := ft.state
	ft.mu.Unlock()

	if state == FTNone {
		return
	}

	ft.dftProcessSF(data)
}
