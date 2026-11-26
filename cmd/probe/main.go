// Command probe boots the IBM 3483 headless for reverse engineering: it
// reports where the CPU spends its time, which hardware accesses are not
// modelled yet, and the POST progress (test numbers written to 5840:000A).
package main

import (
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"sort"
	"strings"
	"time"

	"ibm3483/internal/board"
	"ibm3483/internal/controller"
	"ibm3483/internal/cpu"
	"ibm3483/internal/emu"
	"ibm3483/internal/tn3270"
)

func main() {
	termModel := flag.String("terminal", "3483", "terminal model: 3483 or 3472")
	romDir := flag.String("romdir", "", "directory holding the ROM files "+
		"(default: the ROM built into the binary, else . or next to the program)")
	cycles := flag.Uint64("cycles", 50_000_000, "CPU cycles to run")
	top := flag.Int("top", 25, "entries to show per report")
	dump := flag.String("dump", "", "hex range to dump at the end, e.g. 0-200")
	straps := flag.Uint("straps", 3, "POST mode straps (5840:000E bits 0-1): "+
		"3 normal, 2 mode 4 (default configuration), 1 mode 3, 0 mode 2")
	nvIn := flag.String("nvram", "", "load the config area 47000-47FFF from this file "+
		"(default: the firmware-made default setup)")
	nvFile := flag.Bool("nvfile", false, "use and update the terminal's own "+
		"~/.config/ibm3483/nvram.bin instead")
	nvOut := flag.String("nvsave", "", "save the config area 47000-47FFF to this file at the end")
	mon := flag.Uint("mon", 0xE, "monitor ID pin value (0-F) read in 5840:000E bits 8-11")
	ncalls := flag.Int("calls", 0, "show the last N calls (call site -> target)")
	patch := flag.String("patch", "", "comma-separated ROM patches addr=byte "+
		"(physical hex); the segment word sum is kept")
	seeds := flag.String("seeds", "", "append executed CS:IP addresses to this file "+
		"(feed to tools/disasm3483.py --seeds)")
	watch := flag.String("watch", "", "comma-separated physical hex addresses; "+
		"log every write that changes them")
	stopAt := flag.String("stopat", "", "stop when CS:IP reaches SSSS:OOOO "+
		"for the Nth time (SSSS:OOOO[/N], default N=1)")
	showScreen := flag.Bool("screen", false, "print the screen text at the end")
	connect := flag.String("connect", "", "after POST, connect to this TN3270 host:port "+
		"through the emulated control unit")
	model := flag.Int("model", 2, "3270 model for -connect (2-5)")
	keys := flag.String("keys", "", "comma-separated browser key codes to press after "+
		"connecting, one every 300 ms, each held 150 ms (e.g. KeyA,ShiftLeft+KeyB,\n"+
		"fn:Enter, sc:0A = raw set-3 code)")
	pngOut := flag.String("png", "", "write the screen, drawn with the terminal's font, to this PNG")
	flag.Parse()
	var stopCS, stopIP uint16
	stopN := 1
	if *stopAt != "" {
		fmt.Sscanf(*stopAt, "%x:%x/%d", &stopCS, &stopIP, &stopN)
	}

	probeTerminal = *termModel
	roms, from, err := board.ROMSource(*romDir, *termModel)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("ROM:", from)
	b, err := board.New(board.Models[*termModel], roms)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	b.MonitorID = uint8(*mon)
	b.Straps = uint8(*straps)
	var nv *emu.NVStore
	switch {
	case *nvFile:
		nv = emu.OpenNVRAM(b, emu.Models["3483"], roms)
		fmt.Println("nvram:", nv.Path())
	case *nvIn != "":
		data, err := os.ReadFile(*nvIn)
		if err == nil {
			err = b.LoadNVRAM(data)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "nvram:", err)
			os.Exit(1)
		}
	case b.Straps == 3:
		// a normal power-on needs a valid setup, as on a used terminal
		def, err := board.DefaultNVRAMFor(board.Models[*termModel], roms)
		if err == nil {
			err = b.LoadNVRAM(def)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "nvram default:", err)
			os.Exit(1)
		}
	}
	patchROM(b, *patch)

	var watched []uint32
	for _, w := range strings.Split(*watch, ",") {
		var a uint32
		if n, _ := fmt.Sscanf(w, "%x", &a); n == 1 {
			watched = append(watched, a)
		}
	}
	wval := make([]uint8, len(watched))
	for i, a := range watched {
		wval[i] = b.Mem()[a]
	}

	// -connect: a host session attached once POST has finished
	var ctl *controller.Controller
	var host *tn3270.Client
	connectAt := uint64(250_000_000)
	var keyList []string
	if *keys != "" {
		keyList = strings.Split(*keys, ",")
	}
	nextKey := uint64(0)
	// keys are held for 150 ms, as a finger would (the browser's SETUP
	// does the same): some firmware ignores a press and release that
	// arrive at once
	var releaseAt uint64
	var held []string
	pressKey := func(k string) {
		held = strings.Split(k, "+")
		for _, m := range held {
			b.Keyboard().Key(scanCodes(m, true)...)
		}
		releaseAt = b.CPU.Cycles + board.CPUHz*15/100
	}
	releaseKeys := func() {
		for i := len(held) - 1; i >= 0; i-- {
			b.Keyboard().Key(scanCodes(held[i], false)...)
		}
		held = nil
	}

	// Sample CS:IP after every instruction to find hot loops
	hot := map[uint32]int{}
	// Most recent distinct calls: a CALL opcode (E8/9A/FF) after which SP
	// dropped by 2 (near) or 4 (far); ordered by their last occurrence.
	type call struct{ from, to uint32 }
	last := map[call]uint64{}
	var steps, lastTick, connectCycles uint64
	var wallStart time.Time
	var postLog []string
	lastPOST := b.POSTCode()
	end := b.CPU.Cycles + *cycles
	for b.CPU.Cycles < end {
		c := b.CPU
		from := uint32(c.S[cpu.CS])<<16 | uint32(c.IP)
		op := b.Mem()[(uint32(c.S[cpu.CS])<<4+uint32(c.IP))&0xFFFFF]
		sp := c.R[cpu.SP]
		b.Step()
		steps++
		if *connect != "" && host == nil && c.Cycles >= connectAt {
			hp, pt, _ := strings.Cut(*connect, ":")
			host = tn3270.NewClient(*model, "37")
			if err := host.Connect(hp, pt, false); err != nil {
				fmt.Fprintln(os.Stderr, "connect:", err)
				os.Exit(1)
			}
			go host.Run()
			ctl = controller.New(b.CoaxIF, host)
			wallStart, connectCycles = time.Now(), c.Cycles
			nextKey = c.Cycles + 2*board.CPUHz
			fmt.Printf("%10d  connected to %s (%s)\n", c.Cycles, *connect, host.Mode())
		}
		if ctl != nil && steps%64 == 0 {
			ctl.Tick(int(c.Cycles - lastTick))
			lastTick = c.Cycles
			// connected: run in real time, so the host's answers arrive
			// at the pace the firmware expects
			due := wallStart.Add(time.Duration(float64(c.Cycles-connectCycles) /
				board.CPUHz * float64(time.Second)))
			if d := time.Until(due); d > 0 {
				time.Sleep(d)
			}
		}
		if held != nil && c.Cycles >= releaseAt {
			releaseKeys()
		}
		if *connect == "" && nextKey == 0 {
			nextKey = connectAt // no host: keys start after POST and set-up
		}
		if (ctl != nil || *connect == "") && len(keyList) > 0 && c.Cycles >= nextKey {
			fmt.Printf("%10d  key %s\n", c.Cycles, keyList[0])
			pressKey(keyList[0])
			keyList = keyList[1:]
			nextKey = c.Cycles + board.CPUHz*3/10
		}
		to := uint32(c.S[cpu.CS])<<16 | uint32(c.IP)
		hot[to]++
		if *stopAt != "" && c.S[cpu.CS] == stopCS && c.IP == stopIP {
			if stopN--; stopN <= 0 {
				fmt.Printf("stopped at %04X:%04X\n", stopCS, stopIP)
				break
			}
		}
		if p := b.POSTCode(); p != lastPOST {
			lastPOST = p
			postLog = append(postLog, fmt.Sprintf("%10d  POST code %04X (by %04X:%04X)",
				c.Cycles, p, from>>16, from&0xFFFF))
		}
		for i, a := range watched {
			if v := b.Mem()[a]; v != wval[i] {
				wval[i] = v
				fmt.Printf("%10d  [%05X] := %02X (by %04X:%04X)\n",
					c.Cycles, a, v, from>>16, from&0xFFFF)
			}
		}
		if *ncalls > 0 && (op == 0xE8 || op == 0x9A || op == 0xFF) &&
			(sp-c.R[cpu.SP] == 2 || sp-c.R[cpu.SP] == 4) {
			last[call{from, to}] = steps
		}
	}
	if *ncalls > 0 {
		var cs []call
		for k := range last {
			cs = append(cs, k)
		}
		sort.Slice(cs, func(i, j int) bool { return last[cs[i]] < last[cs[j]] })
		if len(cs) > *ncalls {
			cs = cs[len(cs)-*ncalls:]
		}
		fmt.Println("most recent distinct calls (site -> target), oldest first:")
		for _, e := range cs {
			fmt.Printf("  %04X:%04X -> %04X:%04X\n",
				e.from>>16, e.from&0xFFFF, e.to>>16, e.to&0xFFFF)
		}
	}
	fmt.Println("POST code history:")
	for _, l := range postLog {
		fmt.Println(" ", l)
	}

	c := b.CPU
	fmt.Printf("after %d cycles: CS:IP=%04X:%04X halted=%v flags=%04X\n",
		c.Cycles, c.S[cpu.CS], c.IP, c.Halted, c.Flags)
	fmt.Printf("AX=%04X BX=%04X CX=%04X DX=%04X SI=%04X DI=%04X BP=%04X SP=%04X\n",
		c.R[cpu.AX], c.R[cpu.BX], c.R[cpu.CX], c.R[cpu.DX],
		c.R[cpu.SI], c.R[cpu.DI], c.R[cpu.BP], c.R[cpu.SP])
	fmt.Printf("DS=%04X ES=%04X SS=%04X  POST code 5840:000A=%04X  PCB at %05X (mem=%v)\n",
		c.S[cpu.DS], c.S[cpu.ES], c.S[cpu.SS], b.POSTCode(),
		b.PCB.Base(), b.PCB.MemMapped())

	fmt.Printf("coax GA: stat0 %04X en0 %04X stat1 %04X en1 %04X ctl %04X  PCB mask %02X inserv %02X\n",
		b.Coax.W(0x0C), b.Coax.W(0x0E), b.Coax.W(0x20), b.Coax.W(0x22), b.Coax.W(0x00),
		b.PCB.Read(0x28), b.PCB.Read(0x2C))

	type kv struct {
		k uint32
		n int
	}
	var hs []kv
	for k, n := range hot {
		hs = append(hs, kv{k, n})
	}
	sort.Slice(hs, func(i, j int) bool { return hs[i].n > hs[j].n })
	fmt.Println("\nhottest instruction addresses:")
	for i, e := range hs {
		if i >= *top {
			break
		}
		fmt.Printf("%9d  %04X:%04X\n", e.n, e.k>>16, e.k&0xFFFF)
	}
	if l := b.Keyboard().Log; len(l) > 0 {
		fmt.Printf("bytes sent to the keyboard: % X\n", l)
	}
	fmt.Println("\nunmodelled hardware accesses:")
	for _, l := range b.TraceReport(*top) {
		fmt.Println(l)
	}
	if nv != nil {
		nv.Save()
	}
	if *showScreen {
		scr := b.ScreenTo(nil)
		fmt.Printf("screen %dx%d (last row = OIA), cell %dx%d, cursor %d,%d on=%v\n",
			scr.Rows, scr.Cols, scr.CellWidth, scr.CellHeight, scr.CursorRow, scr.CursorCol, scr.CursorOn)
		for i, l := range board.ScreenText(scr.Cells, scr.Cols) {
			fmt.Printf("%2d|%s|\n", i, strings.TrimRight(l[:min(len(l), 76)], " "))
		}
	}
	if *pngOut != "" {
		if err := writePNG(b, *pngOut); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}
	if *nvOut != "" {
		if err := os.WriteFile(*nvOut, b.SaveNVRAM(), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}
	if *seeds != "" {
		// One "SSSS:OOOO" per line for every executed instruction start
		f, err := os.OpenFile(*seeds, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		for k := range hot {
			fmt.Fprintf(f, "%04X:%04X\n", k>>16, k&0xFFFF)
		}
		f.Close()
	}
	if *dump != "" {
		var lo, hi uint32
		fmt.Sscanf(*dump, "%x-%x", &lo, &hi)
		mem := b.Mem()
		for a := lo; a < hi; a += 16 {
			fmt.Printf("%05X:", a)
			for i := uint32(0); i < 16; i++ {
				fmt.Printf(" %02X", mem[a+i])
			}
			fmt.Println()
		}
	}
}

// patchROM applies "addr=byte" patches and keeps every touched 64K
// segment's word sum unchanged (POST checks it) by adjusting a word
// inside a run of zero padding in the same segment.
func patchROM(b *board.Board, spec string) {
	mem := b.Mem()
	sum := func(base uint32) uint16 {
		var s uint16
		for a := base; a < base+0x10000; a += 2 {
			s += uint16(mem[a]) | uint16(mem[a+1])<<8
		}
		return s
	}
	before := map[uint32]uint16{}
	for _, p := range strings.Split(spec, ",") {
		var a, v uint32
		if n, _ := fmt.Sscanf(p, "%x=%x", &a, &v); n != 2 {
			continue
		}
		seg := a &^ 0xFFFF
		if _, ok := before[seg]; !ok {
			before[seg] = sum(seg)
		}
		b.PatchROM(a, uint8(v))
	}
	for seg, want := range before {
		delta := want - sum(seg)
		if delta == 0 {
			continue
		}
		// an aligned word inside 32 bytes of CC or 00 filler, away from
		// the PCB window at the end of segment 8000
		for a := seg; a < seg+0xFE00; a += 2 {
			fill := true
			for i := uint32(1); i < 32; i++ {
				if mem[a+i] != mem[a] || (mem[a] != 0xCC && mem[a] != 0) {
					fill = false
					break
				}
			}
			if fill {
				w := uint16(mem[a+16]) | uint16(mem[a+17])<<8
				w += delta
				b.PatchROM(a+16, uint8(w))
				b.PatchROM(a+17, uint8(w>>8))
				break
			}
		}
	}
}

// writePNG draws the screen the way the browser does: glyphs from the
// terminal's font (font 2 for attribute bit 0), colours from its palette
// (board.ColorIndex), the cursor as an underline.
func writePNG(b *board.Board, path string) error {
	scr := b.ScreenTo(nil)
	font := b.Font()
	pal := b.Palette()
	w, h := scr.Cols*scr.CellWidth, scr.Rows*scr.CellHeight
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		if i%4 == 3 {
			img.Pix[i] = 0xFF // opaque black background
		}
	}
	for r := 0; r < scr.Rows; r++ {
		for c := 0; c < scr.Cols; c++ {
			i := (r*scr.Cols + c) * board.CellBytes
			ch, at, fl := int(scr.Cells[i]), scr.Cells[i+1], scr.Cells[i+2]
			if fl != 0 {
				continue
			}
			p := pal[board.ColorIndex(at)]
			fg := color.RGBA{p[0], p[1], p[2], 0xFF}
			base := int(at&1) * 0x4000
			for y := 0; y < scr.CellHeight; y++ {
				bits := uint16(font[base+ch*32+y])<<8 | uint16(font[base+0x2000+ch*32+y])
				if scr.CursorOn && r == scr.CursorRow && c == scr.CursorCol && y >= scr.CellHeight-2 {
					bits = 0xFFFF
				}
				for x := 0; x < scr.CellWidth; x++ {
					if bits&(0x8000>>x) != 0 {
						img.Set(c*scr.CellWidth+x, r*scr.CellHeight+y, fg)
					}
				}
			}
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, img)
}

// scanCodes is emu.ScanCodes plus "sc:XX": a raw set-3 make code.
func scanCodes(k string, down bool) []uint8 {
	if hex, ok := strings.CutPrefix(k, "sc:"); ok {
		var v uint8
		fmt.Sscanf(hex, "%x", &v)
		if down {
			return []uint8{v}
		}
		return []uint8{0xF0, v}
	}
	return emu.ScanCodesFor(probeTerminal, k, down)
}

// probeTerminal is the -terminal model, for model-specific keys (Setup).
var probeTerminal = "3483"
