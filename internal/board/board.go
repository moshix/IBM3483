// Copyright 2026 by moshix. All rights reserved.

// Package board models the IBM 3483 logic board around the 80186:
// memory map, ROM loading and verification, the 186's peripheral control
// block, and the memory-mapped gate arrays. Everything the firmware
// touches that is not modelled yet is recorded, so the hardware can be
// reverse-engineered iteratively (see cmd/probe and MEMORY.md).
//
// Confidence marks in comments: [C] confirmed from the ROM, [L] likely,
// [G] guess.
package board

import (
	"fmt"
	"io/fs"
	"sort"

	"ibm3483/internal/cpu"
)

// Range is a half-open physical address range [Start, End).
type Range struct{ Start, End uint32 }

// ROMFile is one ROM image and the physical address it is mapped at.
type ROMFile struct {
	Name string
	Base uint32
	Size int
	// Lane: 0 = the file is the image itself; LaneEven / LaneOdd = the
	// file holds the even or odd bytes of a 16-bit ROM pair (the 3472's
	// two chips), which then covers 2*Size bytes from Base
	Lane int
}

// ROM byte lanes of a 16-bit ROM pair.
const (
	LaneEven = 1
	LaneOdd  = 2
)

// Layout holds the addresses of one model's board. The 3483 and 3472 use
// the same gate-array design at different places (the 3472's start-up
// writes the same values to the same register offsets: E000:1028 against
// the 3483's C000:8E4F) [C].
type Layout struct {
	Video, Coax, Sys uint32 // the three gate-array register blocks
	// PCB: an 80186 whose interrupt controller the firmware programs
	// (3483); otherwise the gate array hands the CPU Vector on interrupt
	// acknowledge (3472, an 8086)
	PCB    bool
	Vector uint8
	// FontWin is the character plane of the font-RAM window (fill write
	// mode, POST font test); the attribute plane is FontWin + 0x8000
	FontWin uint32
	// CellWidth is the character cell in dots; a glyph line's dots are
	// the low CellWidth bits of the word (plane B byte << 8 | plane A
	// byte) >> FontShift, leftmost dot first [C]:
	//   - 3483: 9 dots, shift 6 (B bits 6-0, then A bits 7-6);
	//   - 3472: 12 dots, shift 0: all glyphs together use bits 11-0;
	//     letters sit in bits 10-2 ("O" is 03F8/0404), box and
	//     underline characters run to the cell edges
	CellWidth int
	FontShift uint
	// Regen is the coax regen buffer, CoaxRegs the chip's registers
	// (CoaxRegs + 2*index), DisplayListA/B the display list tables
	Regen        uint32
	CoaxRegs     uint32
	DisplayListA uint32
	DisplayListB uint32
	// the non-volatile setup memory: its range, the two configuration
	// blocks and the power-on counter
	NVRAM          Range
	CfgA, CfgB     uint32
	PowerOnCounter uint32
	// the firmware's display variables: host rows and columns, cursor
	// origin (row, column), and who owns the shown screen (0 = no such
	// variable: the page bit of the display list alone decides)
	Rows, Cols           uint32
	CurOrgRow, CurOrgCol uint32
	ScreenOwner          uint32
	// LocalBuf: the local screen page (display list page bit 0); LogoBuf
	// the IBM logo and Setup page (0 = none known)
	LocalBuf, LogoBuf uint32
	// WalkDisplayList: the screen decoder follows the display list row by
	// row (3472) instead of the 3483's fixed page layout (displayBase)
	WalkDisplayList bool
	// DMASeg: the block engine's register +12 is the segment of its
	// addresses (3483); otherwise the addresses are physical and +12
	// holds a field-attribute word (3472: 38C0, 28F0 for local screens,
	// E000:AC1E) [C]
	DMASeg bool
	// FixedPalette: the firmware never loads the palette registers (3472:
	// no write above video +24) [C]; the display decodes the EAB colour
	// bits itself, so Palette is the fixed 3279 set (palette3279)
	FixedPalette bool
	// WideCfg: configuration byte cfgDisplay = 02 gives a display type
	// with 132 columns (3483, F000:4772); not known for other models
	WideCfg bool
}

// Hooks are a model's firmware-specific POST handling: tests skipped,
// where POST waits for a key after an error, where it ends, and the
// POST-only video counter windows. All offsets are in segment Seg.
type Hooks struct {
	Seg uint16
	// Skip: entries of far-called POST tests that return at once, as a
	// passing test (keyboard tests: the browser always has a keyboard)
	Skip map[uint16]string
	// ErrWait: POST error loops that wait for a key (the keyboard must
	// have announced itself by then)
	ErrWait map[uint16]bool
	// Done: reached when POST has passed (models without a POST code
	// register); 0 = POST code AA in the system gate array
	Done uint16
	// Counter: [from, to) offsets where reads of the video measurement
	// counter return AH (first window) or a non-zero value (second)
	Counter [2][2]uint16
	// VsyncCycles: how long the vertical-retrace status bit stays set
	// each frame; 0 = vsyncCycles
	VsyncCycles int
	// FrameIRQLate: raise the frame interrupt when the retrace bit drops
	// instead of when it rises. The 3472's retrace is short; its page
	// switch (F000:2596, loop at 25BB) waits for the bit, and an interrupt
	// at the start of retrace used it up, so the wait never ended and
	// Setup hung [C, verified]
	FrameIRQLate bool
}

// Model describes one terminal model's board.
type Model struct {
	Name   string
	Layout Layout
	Hooks  Hooks
	ROMs   []ROMFile
	RAM    []Range
	// Verify checks the assembled ROM space (indexed by physical
	// address) with the firmware's own checksum rule.
	Verify func(mem *[1 << 20]uint8) error
	// SetupDefaults change the firmware's factory setup in the emulator's
	// default setup memory (DefaultNVRAMFor); Setup can still change them.
	SetupDefaults []SetupDefault
}

// SetupDefault sets the bits Mask of configuration byte Off to Value.
type SetupDefault struct {
	Off         uint32
	Mask, Value uint8
}

// page kinds, at 4 KB granularity
const (
	pgUnmapped = iota
	pgRAM
	pgROM
	pgMMIO
	// pgVRAM is display memory 40000-47FFF: RAM whose writes depend on
	// the video gate array's write mode (Video.vramWrite)
	pgVRAM
)

// The 3483's gate-array blocks inside the MMIO page 58000-58FFF [C]: the
// firmware reaches them through far pointers 5800:0000, 5810:0000,
// 5840:0000 (Layout3483; the 3472 has them at 28000, 28100, 30000).
const (
	gaVideo   = 0x58000 // video controller (CRTC, cursor, palette, sense mux)
	gaCoax    = 0x58100 // coax interface, DMA engine, interrupt status
	gaSys     = 0x58400 // keyboard/aux ports, tone, POST code, straps
	gaBlockSz = 0x100
)

// Access is one traced hardware access (unmapped or unmodelled MMIO).
type Access struct {
	Addr  uint32
	Write bool
	CS    uint16
	IP    uint16
}

// Board is a complete machine: CPU, memory and devices.
type Board struct {
	Model *Model
	// L is the model's address layout (Model.Layout)
	L     *Layout
	CPU   *cpu.CPU
	PCB   *PCB
	Video *GA
	Coax  *GA
	Sys   *GA
	// CoaxIF is the coax interface behind the Coax gate array (coax.go)
	CoaxIF *Coax
	snd    sound
	// kbdAnnounced: the keyboard has sent its power-on bytes (devices.go)
	kbdAnnounced bool
	// postPassed: POST finished (code AA); only then does the coax port
	// take part in line traffic (Coax.Exec)
	postPassed bool
	// Kbd and Aux are the keyboard and auxiliary PS/2 ports (ps2.go)
	Kbd, Aux *ps2Port
	// Straps is the value of 5840:000E bits 0-1, the POST mode
	// (devices.go: 3 = normal power-on, 2 = mode 4, which loads the
	// default configuration)
	Straps uint8
	// MonitorID is the value of the four monitor ID pins (devices.go)
	MonitorID uint8

	mem  [1 << 20]uint8
	page [256]uint8

	// Accesses counts unmapped/unmodelled accesses by site
	Accesses map[Access]int
	// LastVal records the last value written per traced address
	LastVal map[uint32]uint8
}

// New builds a board for model m, loading its ROMs from roms (see
// ROMSource for where they usually come from).
func New(m *Model, roms fs.FS) (*Board, error) {
	b := &Board{
		Model:    m,
		L:        &m.Layout,
		Accesses: map[Access]int{},
		LastVal:  map[uint32]uint8{},
	}
	for _, r := range m.ROMs {
		data, err := fs.ReadFile(roms, r.Name)
		if err != nil {
			return nil, fmt.Errorf("%s ROM: %w", m.Name, err)
		}
		if len(data) != r.Size {
			return nil, fmt.Errorf("%s ROM %s: size %d, want %d",
				m.Name, r.Name, len(data), r.Size)
		}
		span := uint32(r.Size)
		switch r.Lane {
		case LaneEven, LaneOdd:
			// one chip of a 16-bit pair: every other byte
			lane := uint32(r.Lane - LaneEven)
			for i, v := range data {
				b.mem[r.Base+2*uint32(i)+lane] = v
			}
			span *= 2
		default:
			copy(b.mem[r.Base:], data)
		}
		for a := r.Base; a < r.Base+span; a += 0x1000 {
			b.page[a>>12] = pgROM
		}
	}
	if m.Verify != nil {
		if err := m.Verify(&b.mem); err != nil {
			return nil, fmt.Errorf("%s ROM check failed: %w", m.Name, err)
		}
	}
	for _, r := range m.RAM {
		for a := r.Start; a < r.End; a += 0x1000 {
			b.page[a>>12] = pgRAM
		}
	}
	for _, ga := range []uint32{b.L.Video, b.L.Coax, b.L.Sys} {
		b.page[ga>>12] = pgMMIO
	}
	for a := b.L.FontWin; a < b.L.FontWin+fontPlane; a += 0x1000 {
		b.page[a>>12] = pgVRAM
	}
	b.Straps = strapNormal
	b.MonitorID = 0x0E // [G] accepted IDs: 6, A, B, D, E (C000:B634)
	b.PCB = newPCB(b)
	b.Video = newVideoGA(b)
	b.Coax = newCoaxGA(b)
	b.Sys = newSysGA(b)
	b.CPU = cpu.New(b)
	if b.L.PCB {
		b.CPU.Intr = b.PCB
	} else {
		b.CPU.Intr = gateArrayIntr{b}
	}
	return b, nil
}

// trace records an access the board does not model.
func (b *Board) trace(addr uint32, write bool, v uint8) {
	k := Access{Addr: addr, Write: write}
	if b.CPU != nil {
		k.CS, k.IP = b.CPU.S[cpu.CS], b.CPU.IP
	}
	b.Accesses[k]++
	if write {
		b.LastVal[addr] = v
	}
}

// Read8 implements cpu.Bus.
func (b *Board) Read8(a uint32) uint8 {
	// The relocated PCB overlays whatever is mapped there (the firmware
	// puts it on top of zero padding at the end of ROM segment 8000).
	if b.PCB.memMapped && a&^0xFF == b.PCB.base {
		return b.PCB.Read(a & 0xFF)
	}
	switch b.page[a>>12] {
	case pgRAM, pgROM, pgVRAM:
		return b.mem[a]
	case pgMMIO:
		return b.mmioRead(a)
	}
	b.trace(a, false, 0)
	return 0xFF
}

// Write8 implements cpu.Bus. Writes to ROM are ignored: the firmware
// probes 9A000 for writable (in-circuit emulator) RAM and must find ROM.
func (b *Board) Write8(a uint32, v uint8) {
	if b.PCB.memMapped && a&^0xFF == b.PCB.base {
		b.PCB.Write(a&0xFF, v)
		return
	}
	switch b.page[a>>12] {
	case pgRAM:
		b.mem[a] = v
		return
	case pgVRAM:
		b.vramWrite(a, v)
		return
	case pgMMIO:
		b.mmioWrite(a, v)
		return
	}
	b.trace(a, true, v) // ROM or unmapped
}

// In8 implements cpu.Bus: only the PCB (in its I/O-mapped reset state)
// answers on I/O ports.
func (b *Board) In8(p uint16) uint8 {
	if !b.PCB.memMapped && uint32(p)&^0xFF == b.PCB.base {
		return b.PCB.Read(uint32(p) & 0xFF)
	}
	b.trace(0x100000|uint32(p), false, 0)
	return 0xFF
}

// Out8 implements cpu.Bus.
func (b *Board) Out8(p uint16, v uint8) {
	if !b.PCB.memMapped && uint32(p)&^0xFF == b.PCB.base {
		b.PCB.Write(uint32(p)&0xFF, v)
		return
	}
	b.trace(0x100000|uint32(p), true, v)
}

func (b *Board) mmioRead(a uint32) uint8 {
	switch a &^ (gaBlockSz - 1) {
	case b.L.Video:
		return b.Video.Read(a & 0xFF)
	case b.L.Coax:
		return b.Coax.Read(a & 0xFF)
	case b.L.Sys:
		return b.Sys.Read(a & 0xFF)
	}
	b.trace(a, false, 0)
	return 0xFF
}

func (b *Board) mmioWrite(a uint32, v uint8) {
	switch a &^ (gaBlockSz - 1) {
	case b.L.Video:
		b.Video.Write(a&0xFF, v)
	case b.L.Coax:
		b.Coax.Write(a&0xFF, v)
	case b.L.Sys:
		b.Sys.Write(a&0xFF, v)
	default:
		b.trace(a, true, v)
	}
}

// Mem gives direct access to physical memory (for devices and tests).
func (b *Board) Mem() *[1 << 20]uint8 { return &b.mem }

// Run executes until at least `cycles` CPU cycles have elapsed, ticking
// the devices as time passes.
func (b *Board) Run(cycles uint64) {
	end := b.CPU.Cycles + cycles
	for b.CPU.Cycles < end {
		b.Step()
	}
}

// Step executes one instruction, ticks the devices, and returns the
// cycles used.
func (b *Board) Step() int {
	c := b.CPU
	if h := &b.Model.Hooks; c.S[cpu.CS] == h.Seg && !c.Halted {
		if _, ok := h.Skip[c.IP]; ok {
			b.skipTest()
		}
		if h.ErrWait[c.IP] {
			b.announceKeyboard()
		}
		if h.Done != 0 && c.IP == h.Done && !b.postPassed {
			b.postPassed = true
			b.announceKeyboard()
		}
	}
	n := c.Step()
	b.Video.Tick(n)
	b.Coax.Tick(n)
	b.Sys.Tick(n)
	return n
}

// TraceReport lists traced accesses, most frequent first.
func (b *Board) TraceReport(max int) []string {
	type kv struct {
		k Access
		n int
	}
	var all []kv
	for k, n := range b.Accesses {
		all = append(all, kv{k, n})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].n != all[j].n {
			return all[i].n > all[j].n
		}
		return all[i].k.Addr < all[j].k.Addr
	})
	var out []string
	for i, e := range all {
		if i >= max {
			break
		}
		rw := "R"
		if e.k.Write {
			rw = fmt.Sprintf("W(last %02X)", b.LastVal[e.k.Addr])
		}
		out = append(out, fmt.Sprintf("%6d  %05X %-12s at %04X:%04X",
			e.n, e.k.Addr, rw, e.k.CS, e.k.IP))
	}
	return out
}

// PatchROM overwrites one ROM byte. It exists only for the reverse-
// engineering probe; the emulator itself always runs the ROM unmodified.
func (b *Board) PatchROM(addr uint32, v uint8) { b.mem[addr&0xFFFFF] = v }

// skipTest performs the RETF of a skipped POST test: pop IP and CS.
func (b *Board) skipTest() {
	c := b.CPU
	ss := uint32(c.S[cpu.SS]) << 4
	sp := c.R[cpu.SP]
	rd := func(off uint16) uint16 {
		return uint16(b.Read8(ss+uint32(off))) | uint16(b.Read8(ss+uint32(off+1)))<<8
	}
	c.IP = rd(sp)
	c.S[cpu.CS] = rd(sp + 2)
	c.R[cpu.SP] = sp + 4
}

// Keyboard returns the emulated keyboard on the keyboard port.
func (b *Board) Keyboard() *Keyboard { return b.Kbd.dev }

// Cycles returns the CPU clock in cycles.
func (b *Board) Cycles() uint64 { return b.CPU.Cycles }

// POSTCode returns the self-test code register (5840:000A): the test in
// progress, AA when all passed.
// Models without a POST code register report 55 during POST and AA
// once it has passed.
func (b *Board) POSTCode() uint16 {
	if b.Model.Hooks.Done != 0 {
		if b.postPassed {
			return postDone
		}
		return 0x55
	}
	return b.Sys.W(sysPOST)
}

// PowerOnCounter returns where the power-on counter sits in the setup
// memory.
func (b *Board) PowerOnCounter() (uint32, int) {
	return b.L.PowerOnCounter, NVPowerOnCounterLen
}
