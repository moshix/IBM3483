package emu

import (
	"bytes"
	"io/fs"
	"sync"
	"sync/atomic"
	"time"

	"ibm3483/internal/board"
	"ibm3483/internal/controller"
)

// cpuHz is the emulated 80186 clock (board.CPUHz).
const cpuHz = board.CPUHz

// Snapshot is one published screen state (same shape as ../ibm3486).
type Snapshot struct {
	Rows, Cols int
	CellWidth  int // dots per character cell
	CellHeight int // scan lines per character row
	CursorRow  int
	CursorCol  int
	CursorOn   bool
	// cursor look from the terminal's Setup: block or underline (scan
	// lines CursorTop-CursorBot), blinking or steady
	CursorBlock, CursorBlink bool
	CursorTop, CursorBot     int
	// Cells holds board.CellBytes bytes per cell (see board.Screen)
	Cells []byte
	// Text is the displayed text, one line per row, for copying:
	// attribute positions and non-display fields are spaces
	Text []string
	Font []byte // glyphs (board.Font); nil when unchanged since the last
	// Palette is the terminal's 16 colours (board.Palette)
	Palette [16][3]uint8
	// Model is the 3270 model set in the terminal's own Setup (2-5)
	Model int
	// POST is the POST code register (5840:000A); AA = POST passed
	POST uint16
	// Sound is the speaker state (tone on/off, volume, clicks so far)
	Sound board.Sound
}

// Machine is a running terminal.
type Machine struct {
	b        Hardware
	model    *Model
	keys     chan []uint8
	paste    chan []pasteStep
	pending  []pasteStep
	nextPast uint64
	stop     chan struct{}
	stopOnce sync.Once
	done     sync.WaitGroup
	nv       *NVStore

	// hostQ hands a (new) host session to the machine goroutine, which
	// owns the board and builds the control unit for it; nil detaches
	hostQ chan controller.Host
	ctl   *controller.Controller

	// cuModel is the terminal's configured 3270 model (Model), updated by
	// the machine goroutine
	cuModel atomic.Int32
}

// New builds a terminal of the given model ("3483", "3472") with the
// ROMs from roms and the setup memory from its nvram.bin (created with
// the firmware's defaults on first use).
func New(model string, roms fs.FS) (*Machine, error) {
	mdl, err := lookupModel(model)
	if err != nil {
		return nil, err
	}
	b, err := mdl.New(roms)
	if err != nil {
		return nil, err
	}
	m := &Machine{
		b:     b,
		model: mdl,
		keys:  make(chan []uint8, 64),
		paste: make(chan []pasteStep, 1),
		stop:  make(chan struct{}),
		hostQ: make(chan controller.Host, 1),
	}
	m.nv = OpenNVRAM(b, mdl, roms)
	m.cuModel.Store(2)
	return m, nil
}

// Key queues scan code bytes for the emulated keyboard (safe to call
// from any goroutine).
func (m *Machine) Key(codes []uint8) {
	select {
	case m.keys <- codes:
	default: // drop when the queue is full, like a typeahead overrun
	}
}

// Start runs the machine until Stop, calling update (from the machine's
// goroutine) whenever the screen changes, at most 30 times a second.
func (m *Machine) Start(update func(*Snapshot)) {
	m.done.Add(1)
	go m.loop(update)
}

// Stop halts the machine (power off) and waits for its goroutine.
// Calling it again, or from several goroutines, is harmless.
func (m *Machine) Stop() {
	m.stopOnce.Do(func() { close(m.stop) })
	m.done.Wait()
}

// loop emulates in 5 ms slices: each slice runs the CPU cycles that
// match the wall-clock time elapsed, so the firmware's delay loops and
// timeouts behave as on real hardware.
func (m *Machine) loop(update func(*Snapshot)) {
	defer m.done.Done()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	start := time.Now()
	var emulated uint64
	pub := &publisher{}
	lastSave := time.Now()
	for {
		select {
		case <-m.stop:
			m.nv.Save()
			return
		case steps := <-m.paste:
			// one paste at a time: a paste arriving while another is
			// still being typed is dropped (Paste)
			if len(m.pending) == 0 {
				m.pending = steps
			}
		case codes := <-m.keys:
			m.b.Keyboard().Key(codes...)
		case host := <-m.hostQ:
			if m.ctl != nil {
				m.ctl.Shutdown()
				m.ctl = nil
			}
			if host != nil {
				m.ctl = controller.New(m.b.CoaxPort(), host)
			}
		case now := <-tick.C:
			target := uint64(now.Sub(start).Seconds() * cpuHz)
			if target-emulated > cpuHz/10 {
				emulated = target - cpuHz/10 // never catch up more than 100 ms
			}
			m.run(target - emulated)
			emulated = target
			if now.Sub(lastSave) >= time.Second {
				m.nv.Save() // the firmware may have changed the setup
				lastSave = now
			}
			if s := pub.check(m, now); s != nil {
				update(s)
			}
		}
	}
}

// run emulates cycles in 1 ms chunks, typing the next pasted key when
// its time has come.
func (m *Machine) run(cycles uint64) {
	const chunk = cpuHz / 1000
	for cycles > 0 {
		n := uint64(chunk)
		if cycles < n {
			n = cycles
		}
		m.b.Run(n)
		if m.ctl != nil {
			m.ctl.Tick(int(n))
		}
		if len(m.pending) > 0 && m.b.Cycles() >= m.nextPast && !m.b.Keyboard().Pending() {
			m.b.Keyboard().Key(m.pending[0].keys...)
			m.pending = m.pending[1:]
			// an event the keyboard does not send (the release of a
			// press-only key) needs no pause before the next one
			if m.b.Keyboard().Pending() {
				m.nextPast = m.b.Cycles() + pasteKeyGap
			}
		}
		cycles -= n
	}
}

// publisher decides when the screen changed and builds the snapshots.
// It looks at the board at most every 33 ms (sound at once); an idle
// terminal costs one compare of the cells and the font per check.
type publisher struct {
	scratch   []byte
	lastCells []byte
	lastText  []string
	lastFont  []byte
	lastGeom  [4]int // rows, cols, cell width, cell height
	lastPOST  uint16
	lastPal   [16][3]uint8
	lastModel int
	lastCur   [6]int
	lastSound board.Sound
	lastCheck time.Time
	sent      bool
}

// check returns a snapshot when something changed since the last one,
// otherwise nil. Called from the machine goroutine.
func (p *publisher) check(m *Machine, now time.Time) *Snapshot {
	snd := m.b.Sound()
	if snd == p.lastSound && now.Sub(p.lastCheck) < 33*time.Millisecond {
		return nil
	}
	p.lastCheck = now
	scr := m.b.ScreenTo(p.scratch)
	p.scratch = scr.Cells
	post := m.b.POSTCode()
	model := m.b.TerminalModel()
	m.cuModel.Store(int32(model))
	cur := [6]int{scr.CursorRow, scr.CursorCol, btoi(scr.CursorOn),
		btoi(scr.CursorBlock)<<1 | btoi(scr.CursorBlink), scr.CursorTop, scr.CursorBot}
	geom := [4]int{scr.Rows, scr.Cols, scr.CellWidth, scr.CellHeight}
	cellsChanged := !p.sent || geom != p.lastGeom || !bytes.Equal(scr.Cells, p.lastCells)
	font := m.b.Font()
	pal := m.b.Palette()
	fontChanged := !p.sent || !bytes.Equal(font, p.lastFont)
	if !cellsChanged && !fontChanged && post == p.lastPOST && cur == p.lastCur &&
		snd == p.lastSound && pal == p.lastPal && model == p.lastModel {
		return nil
	}
	p.sent = true
	if cellsChanged {
		// the published cells belong to the snapshot: a copy, never the
		// scratch buffer reused at the next check
		p.lastCells = append([]byte(nil), scr.Cells...)
		p.lastText = board.ScreenText(p.lastCells, scr.Cols)
		p.lastGeom = geom
	}
	s := &Snapshot{Rows: scr.Rows, Cols: scr.Cols, CellWidth: scr.CellWidth,
		CellHeight: scr.CellHeight, CursorRow: scr.CursorRow, CursorCol: scr.CursorCol,
		CursorOn: scr.CursorOn, CursorBlock: scr.CursorBlock, CursorBlink: scr.CursorBlink,
		CursorTop: scr.CursorTop, CursorBot: scr.CursorBot, Cells: p.lastCells, Text: p.lastText, POST: post, Sound: snd,
		Palette: pal, Model: model}
	if fontChanged {
		p.lastFont = append([]byte(nil), font...)
		s.Font = p.lastFont
	}
	p.lastPOST, p.lastCur, p.lastSound, p.lastPal = post, cur, snd, pal
	p.lastModel = model
	return s
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Attach connects a 3270 host session to the terminal's coax port
// through the emulated control unit (nil detaches). Safe to call from
// any goroutine.
func (m *Machine) Attach(host controller.Host) {
	select {
	case <-m.hostQ: // replace a hand-over not yet picked up
	default:
	}
	m.hostQ <- host
}

// Model returns the 3270 model set in the terminal's own Setup (2-5);
// the control unit announces it to the host. Safe from any goroutine.
func (m *Machine) Model() int { return int(m.cuModel.Load()) }

// TerminalName is the terminal model's name ("3483", "3472").
func (m *Machine) TerminalName() string { return m.model.Name }
