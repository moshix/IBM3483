// Copyright 2026 by moshix. All rights reserved.

package emu

import (
	"os"
	"path/filepath"
	"testing"

	"ibm3483/internal/board"
)

// TestMain points XDG_CONFIG_HOME at a temporary folder, so the tests
// never touch the user's ~/.config/ibm3483/nvram.bin.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "ibm3483-test-")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_CONFIG_HOME", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func newBoard(t *testing.T) Hardware {
	t.Helper()
	if _, err := os.Stat("../../ibm3483ROM.bin"); err != nil {
		t.Skip("ibm3483ROM.bin not found")
	}
	b, err := board.New(&board.Model3483, os.DirFS("../.."))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestNVRAMFileLifecycle: the first start writes the default, a change
// is saved and loaded by the next board, a damaged file is kept as .bad.
func TestNVRAMFileLifecycle(t *testing.T) {
	path, _ := NVRAMPath("3483")
	os.Remove(path)
	roms := os.DirFS("../..")

	b := newBoard(t)
	s := OpenNVRAM(b, Models["3483"], roms)
	if s.Path() != path {
		t.Fatalf("path %q, want %q", s.Path(), path)
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) != 0x1000 {
		t.Fatalf("default not written: %v (%d bytes)", err, len(data))
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", fi.Mode().Perm())
	}

	// a setup change is saved
	bb := b.(*board.Board)
	bb.Mem()[0x47410] ^= 0xFF
	s.Save()
	b2 := newBoard(t)
	OpenNVRAM(b2, Models["3483"], roms)
	if b2.(*board.Board).Mem()[0x47410] != bb.Mem()[0x47410] {
		t.Error("saved change not loaded by the next board")
	}

	// a damaged file is set aside and replaced by the default
	os.WriteFile(path, []byte("short"), 0o600)
	OpenNVRAM(newBoard(t), Models["3483"], roms)
	if bad, _ := os.ReadFile(path + ".bad"); string(bad) != "short" {
		t.Error("damaged file not kept as nvram.bin.bad")
	}
	if data, _ := os.ReadFile(path); len(data) != 0x1000 {
		t.Error("damaged file not replaced by the default")
	}
	if filepath.Dir(path) != filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "ibm3483") {
		t.Errorf("nvram not under XDG_CONFIG_HOME: %s", path)
	}
}

// TestPowerOnCounterAloneNotSaved: only the power-on counter changed.
func TestPowerOnCounterAloneNotSaved(t *testing.T) {
	base := uint32(0x47000)
	old := make([]byte, 0x1000)
	cur := append([]byte(nil), old...)
	cur[board.NVPowerOnCounter-base]++
	if nvChanged(base, board.NVPowerOnCounter, board.NVPowerOnCounterLen, old, cur) {
		t.Error("counter-only change counted as a change")
	}
	cur[0x410]++
	if !nvChanged(base, board.NVPowerOnCounter, board.NVPowerOnCounterLen, old, cur) {
		t.Error("setup change not detected")
	}
}
