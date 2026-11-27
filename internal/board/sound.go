// Copyright 2026 by moshix. All rights reserved.

package board

// Sound is the speaker state the browser plays: the alarm tone on or
// off with its volume, and the number of key clicks so far.
type Sound struct {
	ToneOn bool
	Volume uint8  // 0-31
	Clicks uint32 // key clicks since power-on (the browser plays new ones)
}

// The speaker register 5840:0002 (D000:3478, written on every tick) [L]:
//
//	bits 0-6  tone value (pitch/volume selection from Setup)
//	bit 7     tone on (the alarm)
//	bit 10    click strobe: each 0->1 is one key click
//	bit 15    set at all times at run time (8000 idle, 841A click,
//	          808D alarm); not an off switch [C]
const (
	sndTone   = 0x007F
	sndOn     = 0x0080
	sndClick  = 0x0400
	sysSpeakr = 0x02
)

// toneVolume is the volume (0-31) the browser plays the alarm at.
const toneVolume = 20

type sound struct {
	clicks uint32
}

// installSound hooks the speaker register of the system gate array.
func (b *Board) installSound(g *GA) {
	g.onWrite[sysSpeakr] = func(old, v, mask uint16) uint16 {
		if v&sndClick != 0 && old&sndClick == 0 {
			b.snd.clicks++
		}
		return v
	}
}

// Sound returns the speaker state.
func (b *Board) Sound() Sound {
	v := b.Sys.W(sysSpeakr)
	s := Sound{Clicks: b.snd.clicks}
	if v&sndOn != 0 {
		s.ToneOn = true
		// bits 0-6 (0D for the alarm, 1A with a click) look like a
		// pitch or Setup choice rather than a volume [G]: the browser
		// gets a fixed moderate volume
		s.Volume = toneVolume
	}
	return s
}
