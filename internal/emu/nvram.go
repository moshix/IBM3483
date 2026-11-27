// Copyright 2026 by moshix. All rights reserved.

// Package emu runs an emulated IBM 3483 (board) and keeps its state
// around it; this file holds the non-volatile setup memory file.
package emu

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"
)

// The terminal's non-volatile setup memory (battery-backed RAM on the
// real board; on the 3483 47000-47FFF) is kept per model in
// ~/.config/ibm<model>/nvram.bin, or under $XDG_CONFIG_HOME when that is
// set. The file is created with the
// default configuration the first time a terminal starts (made by the
// firmware itself, board.DefaultNVRAM), is loaded at every power-on, and
// is rewritten whenever the firmware changes the memory (e.g. after the
// user saves in Setup or updates the serial number).

// NVRAMPath returns the nvram.bin path of a terminal model.
func NVRAMPath(model string) (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "ibm"+model, "nvram.bin"), nil
}

// nvMu serialises every read and write of nvram.bin: all terminals in
// this process share one file (on the public server one visitor's Setup
// is everyone's), so concurrent power-ons and saves must neither see a
// half-written file nor trip over each other's temporary files.
var nvMu sync.Mutex

// NVStore persists one board's non-volatile memory in nvram.bin.
type NVStore struct {
	b    Hardware
	mdl  *Model
	path string // "" = not persisted
	last []byte // image last loaded or saved
}

// OpenNVRAM loads the saved setup memory into the board, or creates the
// file from the firmware-made default when there is none yet. A file of
// the wrong size (damaged, or from another build) is replaced by the
// default; the old file is kept as nvram.bin.bad.
func OpenNVRAM(b Hardware, mdl *Model, roms fs.FS) *NVStore {
	s := &NVStore{b: b, mdl: mdl}
	path, err := NVRAMPath(mdl.Name)
	if err != nil {
		log.Printf("nvram: %v (setup will not be saved)", err)
		return s.useDefault(roms)
	}
	nvMu.Lock()
	defer nvMu.Unlock()
	data, err := os.ReadFile(path)
	if err == nil {
		if lerr := b.LoadNVRAM(data); lerr != nil {
			// keep the old file instead of losing that setup for good
			bad := path + ".bad"
			if rerr := os.Rename(path, bad); rerr != nil {
				log.Printf("nvram: %s: %v; cannot keep it as %s: %v (setup will not be saved)",
					path, lerr, bad, rerr)
				return s.useDefault(roms) // never overwrite a file we could not set aside
			}
			log.Printf("nvram: %s: %v (kept as %s, using the default setup)", path, lerr, bad)
			err = os.ErrNotExist // write the default
		}
	}
	switch {
	case err == nil:
	case errors.Is(err, os.ErrNotExist):
		s.useDefault(roms)
		if err := writeNVRAM(path, s.last); err != nil {
			log.Printf("nvram: %v (setup will not be saved)", err)
			return s
		}
	default:
		log.Printf("nvram: %v (using the default setup)", err)
		return s.useDefault(roms)
	}
	s.path = path
	s.last = b.SaveNVRAM()
	// a setup saved before the emulator offered 132 columns gets the
	// display type that keeps model 5 (written with the next save)
	if b.AllowWideScreen() {
		s.last = nil
	}
	return s
}

// useDefault loads the firmware-made default image into the board.
func (s *NVStore) useDefault(roms fs.FS) *NVStore {
	def, err := s.mdl.DefaultNVRAM(roms)
	if err == nil {
		err = s.b.LoadNVRAM(def)
	}
	if err != nil {
		log.Printf("nvram: default setup: %v", err)
	}
	s.last = s.b.SaveNVRAM()
	return s
}

// Path returns the file the setup is saved to ("" = not persisted).
func (s *NVStore) Path() string { return s.path }

// Save writes the setup memory if the firmware changed it since the last
// save (the power-on counter alone does not count). Called from the
// goroutine that runs the board.
func (s *NVStore) Save() {
	if s.path == "" {
		return
	}
	cur := s.b.SaveNVRAM()
	at, n := s.b.PowerOnCounter()
	if !nvChanged(s.b.NVRAMRange().Start, at, n, s.last, cur) {
		return
	}
	nvMu.Lock()
	err := writeNVRAM(s.path, cur)
	nvMu.Unlock()
	if err != nil {
		log.Printf("nvram: %v", err)
		return
	}
	s.last = cur
}

// nvChanged reports whether two images of the range starting at base
// differ in more than the power-on counter: otherwise every power-on of
// every terminal would rewrite the shared file.
func nvChanged(base, counter uint32, n int, old, cur []byte) bool {
	if len(old) != len(cur) {
		return true
	}
	lo := int(counter) - int(base)
	hi := lo + n
	for i := range cur {
		if cur[i] != old[i] && (i < lo || i >= hi) {
			return true
		}
	}
	return false
}

// writeNVRAM replaces the file atomically: the data goes to a temporary
// file in the same directory, is synced to disk, and is then renamed over
// the old file, so a reader or a crash never sees a half-written setup.
// Callers hold nvMu.
func writeNVRAM(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, "nvram-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			os.Remove(tmp)
		}
	}()
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, 0o600)
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
