// Copyright 2026 by moshix. All rights reserved.

package emu

import (
	"fmt"
	"io/fs"

	"ibm3483/internal/board"
)

// Hardware is one emulated terminal model's logic board, as the machine
// loop, the control unit and the web front end use it. board.Board (the
// IBM 3483) implements it; other models add their own board package.
type Hardware interface {
	// Run executes at least cycles CPU cycles; Cycles is the CPU clock
	Run(cycles uint64)
	Cycles() uint64
	// Keyboard is the emulated IBM keyboard on the terminal's cable
	Keyboard() *board.Keyboard
	// CoaxPort is the terminal's coax port, driven by the control unit
	CoaxPort() board.CoaxPort
	// what the browser shows and plays
	ScreenTo(dst []byte) board.Screen
	Font() []byte
	Palette() [16][3]uint8
	Sound() board.Sound
	// POSTCode is the self-test progress (POSTPassed when done)
	POSTCode() uint16
	// TerminalModel is the 3270 model set in the terminal's own Setup
	TerminalModel() int
	// the terminal's non-volatile setup memory (nvram.go)
	LoadNVRAM(p []uint8) error
	SaveNVRAM() []uint8
	NVRAMRange() board.Range
	// PowerOnCounter is the power-on counter inside the setup memory,
	// which alone is not worth saving
	PowerOnCounter() (addr uint32, n int)
	// AllowWideScreen prepares the setup memory for 27x132 (model 5);
	// it reports whether it changed it
	AllowWideScreen() bool
}

// Model describes one terminal model the emulator offers.
type Model struct {
	Name string // "3483", "3472"
	// New builds the board from the model's ROM files
	New func(roms fs.FS) (Hardware, error)
	// DefaultNVRAM is the factory setup of a new terminal
	DefaultNVRAM func(roms fs.FS) ([]uint8, error)
}

// Models lists the terminal models by name.
var Models = map[string]*Model{
	"3483": {
		Name: "3483",
		New: func(roms fs.FS) (Hardware, error) {
			return board.New(&board.Model3483, roms)
		},
		DefaultNVRAM: board.DefaultNVRAM,
	},
	"3472": {
		Name: "3472",
		New: func(roms fs.FS) (Hardware, error) {
			return board.New(&board.Model3472, roms)
		},
		DefaultNVRAM: func(roms fs.FS) ([]uint8, error) {
			return board.DefaultNVRAMFor(&board.Model3472, roms)
		},
	},
}

// lookupModel returns the model of that name, or an error.
func lookupModel(name string) (*Model, error) {
	m, ok := Models[name]
	if !ok {
		return nil, fmt.Errorf("unknown terminal model %q", name)
	}
	return m, nil
}
