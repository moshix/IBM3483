// Copyright 2026 by moshix. All rights reserved.

package roms

import (
	"os"
	"strings"
	"testing"
)

// TestROMEmbeddedAndIgnored: the build embeds the IBM ROM into the
// binaries, and git never picks it up (IBM firmware, not committed):
// both the ROM in the project directory and its embedded copy are in
// .gitignore.
func TestROMEmbeddedAndIgnored(t *testing.T) {
	build, err := os.ReadFile("../../build.bash")
	if err != nil {
		t.Skip("build.bash not found")
	}
	for _, rom := range []string{"ibm3483ROM.bin", "ibm3472_part1.bin", "ibm3472_part2.bin"} {
		if !strings.Contains(string(build), rom) {
			t.Errorf("build.bash does not embed %s", rom)
		}
	}
	ignore, err := os.ReadFile("../../.gitignore")
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{"ibm3483ROM.bin", "ibm3472_part*.bin", "internal/roms/files/*.bin"} {
		found := false
		for _, line := range strings.Split(string(ignore), "\n") {
			if strings.TrimSpace(line) == rule {
				found = true
			}
		}
		if !found {
			t.Errorf(".gitignore has no line %q", rule)
		}
	}
}
