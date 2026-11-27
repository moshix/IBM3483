// Copyright 2026 by moshix. All rights reserved.

package board

import "fmt"

// wordSum is the firmware's ROM check: the 16-bit little-endian word sum
// of a memory range.
func wordSum(mem *[1 << 20]uint8, start, end uint32) uint16 {
	var s uint16
	for a := start; a < end; a += 2 {
		s += uint16(mem[a]) | uint16(mem[a+1])<<8
	}
	return s
}

// Model3483 is the IBM 3483 colour 3270 coax display: one 512K ROM at
// 80000-FFFFF [C] and RAM at 00000-57FFF (POST test 1 checks 00000-
// 4BFFF; 50000-57FFF holds coax ID registers and tables, C000:9207).
var Model3483 = Model{
	Name: "3483",
	Hooks: Hooks{
		Seg: 0xC000,
		// test 16 keyboard and 17 aux port: the browser always has a
		// keyboard; the tests would wait for one (D000:31D4)
		Skip: map[uint16]string{
			0xA77C: "keyboard test (POST 16)",
			0xA794: "aux port test (POST 17)",
		},
		// POST error loops waiting for Ctrl (C000:94EA, C000:9510)
		ErrWait: map[uint16]bool{0x94EA: true, 0x9510: true},
		// POST test 7's measurement routines (devices.go videoCounter)
		Counter: [2][2]uint16{{0xC7C1, 0xC84C}, {0xC84C, 0xC8CD}},
	},
	Layout: Layout{
		Video: gaVideo, Coax: gaCoax, Sys: gaSys,
		PCB: true, Vector: 0x20,
		FontWin:      0x40000,
		CellWidth:    9,
		FontShift:    6,
		Regen:        regenBase,
		CoaxRegs:     coaxRegs3483,
		DisplayListA: 0x50104,
		DisplayListB: 0x50504,
		NVRAM:        Range{0x47000, 0x48000},
		CfgA:         cfgA, CfgB: cfgB,
		PowerOnCounter: NVPowerOnCounter,
		Rows:           varRows,
		Cols:           varCols,
		CurOrgRow:      varCurOrgRow,
		CurOrgCol:      varCurOrgCol,
		ScreenOwner:    varScreenOwner,
		LocalBuf:       screenBuf,
		LogoBuf:        logoBuf,
		WideCfg:        true,
		DMASeg:         true,
	},
	ROMs: []ROMFile{{Name: "ibm3483ROM.bin", Base: 0x80000, Size: 0x80000}},
	RAM:  []Range{{0x00000, 0x58000}},
	// Each 64K segment is padded to a fixed word sum; the firmware checks
	// them from its table at C000:CFE0 [C].
	Verify: func(mem *[1 << 20]uint8) error {
		want := []uint16{0x1234, 0x5678, 0x9ABC, 0xDEF0}
		for i := 0; i < 8; i++ {
			base := 0x80000 + uint32(i)*0x10000
			if got := wordSum(mem, base, base+0x10000); got != want[i%4] {
				return fmt.Errorf("segment %04X word sum %04X, want %04X",
					base>>4, got, want[i%4])
			}
		}
		return nil
	},
	// model 3 with a blinking block cursor (TestCursorFromSetup)
	SetupDefaults: emulatorSetup,
}

// Model3472 is the IBM 3472 InfoWindow (3270 coax). An 8086 on a 16-bit
// bus (no 80186 instructions or peripherals in its code) with the same
// gate-array design as the 3483 at other addresses [C]:
//
//   - ROM: a 16-bit pair, part1 the even bytes and part2 the odd bytes of
//     a 256K image at C0000-FFFFF; segment word sums 1234/5678/9ABC/DEF0
//     (checked at E000:1B66);
//   - RAM 00000-1FFFF, plus the 9-bit coax buffer RAM at 20000-2070F;
//   - gate arrays: video 28000, coax and interrupts 28100, system 30000;
//   - interrupts: one vector, 20h, for every source (no 80186);
//   - font window 10000 (attribute plane 18000), POST test 3 (E000:1D4C);
//   - setup memory 1C000-1FFFF: configuration at 1C000 and 1C100 (word
//     sum 3317), power-on counter at 1D302.
var Model3472 = Model{
	Name: "3472",
	Hooks: Hooks{
		Seg: 0xE000,
		// POST ends with ljmp [0x54] to the run-time code (E000:1120)
		Done: 0xA430,
		// POST test 6 (VDO): E000:2D82 restores AX before reading the
		// measurement counter (2DDE) and wants AL = AH (2D17); E000:2DEA
		// only needs a non-zero count (2CD1) [C]
		Counter: [2][2]uint16{{0x2D82, 0x2DEA}, {0x2DEA, 0x2E52}},
		// the same test times the retrace: the bit high for 14-39 and low
		// for 756-2265 polling loops of about 65 cycles (limits at
		// E000:2B40, loops E000:2F3A/2F5C) [C]
		VsyncCycles:  1700,
		FrameIRQLate: true,
	},
	Layout: Layout{
		Video: 0x28000, Coax: 0x28100, Sys: 0x30000,
		PCB: false, Vector: 0x20,
		FontWin:        0x10000,
		CellWidth:      12,
		FontShift:      0,
		Regen:          0x0C000, // [G] until the coax analysis says
		CoaxRegs:       0x20300,
		DisplayListA:   0x20104,
		DisplayListB:   0x20504,
		NVRAM:          Range{0x1C000, 0x20000},
		CfgA:           0x1C000,
		CfgB:           0x1C100,
		PowerOnCounter: 0x1D302,
		// set by F000:2302 from the model's geometry record [C]
		Rows:      0x00456,
		Cols:      0x00458,
		CurOrgRow: 0x0045A,
		CurOrgCol: 0x0045C,
		LocalBuf:  0x01000, // [G] the display list's local page, as on the 3483
		// no palette registers: fixed 3279 colours (video.go palette3279)
		FixedPalette: true,
		// the screen comes from the display list: pages at 07A00, the
		// host screen copied there from the regen buffer [C]
		WalkDisplayList: true,
	},
	ROMs: []ROMFile{
		{Name: "ibm3472_part1.bin", Base: 0xC0000, Size: 0x20000, Lane: LaneEven},
		{Name: "ibm3472_part2.bin", Base: 0xC0000, Size: 0x20000, Lane: LaneOdd},
	},
	RAM: []Range{{0x00000, 0x21000}},
	// Each 64K segment is padded to a fixed word sum (E000:1B66) [C]
	Verify: func(mem *[1 << 20]uint8) error {
		want := []uint16{0x1234, 0x5678, 0x9ABC, 0xDEF0}
		for i, w := range want {
			base := 0xC0000 + uint32(i)*0x10000
			if got := wordSum(mem, base, base+0x10000); got != w {
				return fmt.Errorf("segment %04X word sum %04X, want %04X",
					base>>4, got, w)
			}
		}
		return nil
	},
	// The 3472's setup offsets were found by choosing the options in its
	// own Setup (Customization: screen rows x columns; Display Setup:
	// cursor style, blink) and reading the setup block that changed [C]:
	// the same as the 3483's.
	SetupDefaults: emulatorSetup,
}

// emulatorSetup is the setup the emulator's terminals start with: a
// model 3 (32x80) with a blinking block cursor. The firmwares' factory
// setup is model 2 with a steady underline.
var emulatorSetup = []SetupDefault{
	{Off: cfgModel, Mask: 0xFF, Value: 3},
	{Off: cfgCursor, Mask: cursorBlock, Value: cursorBlock},
	{Off: cfgBlink, Mask: cursorBlink, Value: cursorBlink},
}

// Cursor setup bytes of the 3483 and the 3472 [C]: style (bit 6 =
// block) and blink (bit 5 = yes); the firmware copies them into the
// video gate array's +1C bits 6 and 5.
const (
	cfgCursor   = 0x22
	cursorBlock = 0x40
	cfgBlink    = 0x23
	cursorBlink = 0x20
)

// Models lists the supported models by name.
var Models = map[string]*Model{
	"3483": &Model3483,
	"3472": &Model3472,
}
