// Copyright 2026 by moshix. All rights reserved.

package board

import (
	"fmt"
	"io/fs"
)

// Non-volatile setup memory.
//
// The 3483 keeps its Setup configuration in RAM that survives power-off
// (battery-backed) at 47000-47FFF [L]:
//
//   - POST's RAM test (C000:BD56, regions C000:C03A) never destroys
//     44000-47FFF;
//   - the configuration block is stored twice at 47400 and 47500 (256
//     bytes each, word sum 3317; defaults at ROM file offset 0xC48,
//     copied by C000:9AD6);
//   - POST test 10 (C000:BAF8) checks it: a checksum (F000:45EE), and
//     the check byte at 47E2F, which with the value from C000:87F4 must
//     sum to ED; 47E30 holds the signature ABCD;
//   - 47C04 is a 32-bit power-on counter.
//
// A brand-new terminal fails test 10 and stops at the error screen. The
// default image is therefore produced by the firmware itself: POST mode 4
// (straps = 2, C000:9A55) loads the default configuration
// (C000:913F -> 9AD6). DefaultNVRAM boots a scratch board in that mode
// and keeps the result, so no ROM-derived data lives in this source.
//
// The emulator only preserves this RAM range: the host saves SaveNVRAM()
// and passes it back to LoadNVRAM() before the next power-on (see
// internal/emu/nvram.go for the nvram.bin file).

// NVPowerOnCounter is the address and size of the power-on counter in
// the non-volatile range [L]; a change of it alone is not worth saving.
const (
	NVPowerOnCounter    = 0x47C04
	NVPowerOnCounterLen = 4
)

// defaultNVRAMCycles is how long mode 4 runs before its image is taken:
// the defaults are in place after less than 20M cycles (checked by
// TestDefaultNVRAMPassesPOST).
const defaultNVRAMCycles = 20_000_000

// NVRAMRange returns the non-volatile RAM range.
func (b *Board) NVRAMRange() Range { return b.L.NVRAM }

// LoadNVRAM copies a saved image into the non-volatile RAM range. An
// image of any other size (a truncated or foreign file) is rejected and
// the memory left as it is.
func (b *Board) LoadNVRAM(p []uint8) error {
	r := b.L.NVRAM
	if n := int(r.End - r.Start); len(p) != n {
		return fmt.Errorf("nvram image is %d bytes, want %d", len(p), n)
	}
	copy(b.mem[r.Start:r.End], p)
	return nil
}

// SaveNVRAM returns a copy of the non-volatile RAM range.
func (b *Board) SaveNVRAM() []uint8 {
	r := b.L.NVRAM
	return append([]uint8(nil), b.mem[r.Start:r.End]...)
}

// DefaultNVRAM returns the IBM 3483's factory-default setup image.
func DefaultNVRAM(roms fs.FS) ([]uint8, error) { return DefaultNVRAMFor(&Model3483, roms) }

// DefaultNVRAMFor returns a model's factory-default setup image, made by
// running the firmware's own default-configuration POST mode (start mode
// straps 2 -> mode 4 on the 3483 and the 3472) on a scratch board.
func DefaultNVRAMFor(m *Model, roms fs.FS) ([]uint8, error) {
	b, err := New(m, roms)
	if err != nil {
		return nil, err
	}
	b.Straps = strapDefaults
	b.Run(defaultNVRAMCycles)
	// The 3472's factory init writes only the first copy (E000:4B07);
	// a backup copy that is not valid would be taken as the setup and
	// the first copy restored from it, so both copies start equal.
	if b.cfgValid(b.L.CfgA) && !b.cfgValid(b.L.CfgB) {
		copy(b.mem[b.L.CfgB:b.L.CfgB+cfgSize], b.mem[b.L.CfgA:b.L.CfgA+cfgSize])
	}
	b.AllowWideScreen()
	for _, d := range m.SetupDefaults {
		b.setConfig(d.Off, b.mem[b.L.CfgA+d.Off]&^d.Mask|d.Value)
	}
	return b.SaveNVRAM(), nil
}

// cfgSize is the size of one configuration block.
const cfgSize = 0x100

// cfgValid reports whether a configuration block holds a setup: words
// summing to cfgSumValue and not all zero.
func (b *Board) cfgValid(blk uint32) bool {
	var sum uint16
	nonZero := false
	for w := uint32(0); w < cfgSize; w += 2 {
		v := uint16(b.mem[blk+w]) | uint16(b.mem[blk+w+1])<<8
		sum += v
		nonZero = nonZero || (v != 0 && w != cfgSumWord)
	}
	return sum == cfgSumValue && nonZero
}

// strapDefaults selects POST mode 4, which loads the default setup.
const strapDefaults = 0x0002

// Configuration block layout (two identical 256-byte copies) [C]: the
// 128 little-endian words must sum to 3317; word 0xFE is the adjuster
// the firmware recomputes when Setup saves (F000:4900-4958).
const (
	cfgA     = 0x47400
	cfgB     = 0x47500
	cfgModel = 0x0A // configured 3270 model, 2-5
	// cfgDisplay overrides the display type the monitor reports (1-5 ->
	// types via E000:E50E); 0 = take it from the monitor ID. Model 5
	// (27x132) is only kept with a display type that has 132 columns
	// (F000:4772): the emulated monitor (ID E) reports one without, so
	// the emulator sets 02 (type 3, which allows model 5) [C].
	cfgDisplay     = 0xE4
	displayWith132 = 0x02
	cfgSumWord     = 0xFE
	cfgSumValue    = 0x3317
)

// SetConfigModel sets the terminal's configured 3270 model (2-5) in its
// setup memory, as the Setup panel does (Setup display, Model). It takes
// effect at the next power-on.
func (b *Board) SetConfigModel(model int) error {
	if model < 2 || model > 5 {
		return fmt.Errorf("model %d not supported (2-5)", model)
	}
	b.setConfig(cfgModel, uint8(model))
	return nil
}

// AllowWideScreen gives the terminal's setup a display type with 132
// columns (cfgDisplay) unless one is set already, so a model 5 chosen in
// Setup is kept. It reports whether it changed the setup memory.
func (b *Board) AllowWideScreen() bool {
	if !b.L.WideCfg || b.mem[b.L.CfgA+cfgDisplay] != 0 {
		return false
	}
	b.setConfig(cfgDisplay, displayWith132)
	return true
}

// setConfig sets one byte in both configuration blocks and recomputes
// their check words.
func (b *Board) setConfig(off uint32, v uint8) {
	for _, blk := range []uint32{b.L.CfgA, b.L.CfgB} {
		b.mem[blk+off] = v
		var sum uint16
		for w := uint32(0); w < cfgSumWord; w += 2 {
			sum += uint16(b.mem[blk+w]) | uint16(b.mem[blk+w+1])<<8
		}
		adj := uint16(cfgSumValue) - sum
		b.mem[blk+cfgSumWord], b.mem[blk+cfgSumWord+1] = uint8(adj), uint8(adj>>8)
	}
}
