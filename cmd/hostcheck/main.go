// Copyright 2026 by moshix. All rights reserved.

// Command hostcheck connects the TN3270 host side alone (no terminal) to a
// host and prints the first screen it receives plus the negotiated mode
// (TN3270E or TN3270), to check connectivity and the 3270 data stream
// handling. Lines are cut to 79 columns.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"ibm3483/internal/tn3270"
)

// maxCols is the widest line printed (our 3270 screens are 79 columns).
const maxCols = 79

func main() {
	host := flag.String("host", "localhost", "TN3270 host")
	port := flag.String("port", "23", "TN3270 port")
	model := flag.Int("model", 2, "3278 model 2-5")
	useTLS := flag.Bool("tls", false, "connect with TLS")
	codepage := flag.String("codepage", "37", "EBCDIC code page")
	wait := flag.Duration("wait", 6*time.Second, "how long to wait for the screen")
	flag.Parse()

	c := tn3270.NewClient(*model, *codepage)
	if err := c.Connect(*host, *port, *useTLS); err != nil {
		fmt.Fprintln(os.Stderr, "connect:", err)
		os.Exit(1)
	}
	runErr := make(chan error, 1)
	go func() { runErr <- c.Run() }()

	// Wait for a screen with something on it, then a little longer so
	// that a host writing in several records is complete.
	deadline := time.Now().Add(*wait)
	var settled time.Time
	for time.Now().Before(deadline) {
		select {
		case err := <-runErr:
			if err != nil {
				fmt.Fprintln(os.Stderr, "session ended:", err)
			}
			deadline = time.Now()
			continue
		default:
		}
		if strings.TrimSpace(c.ScreenText()) != "" {
			if settled.IsZero() {
				settled = time.Now().Add(500 * time.Millisecond)
			} else if time.Now().After(settled) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}

	st := c.Screen()
	for _, line := range strings.Split(c.ScreenText(), "\n") {
		if r := []rune(line); len(r) > maxCols {
			line = string(r[:maxCols])
		}
		fmt.Println(strings.TrimRight(line, " "))
	}
	mode := c.Mode()
	if mode == "" {
		mode = "none (negotiation incomplete)"
	}
	dev, lu := c.DeviceInfo()
	fmt.Printf("mode %s  terminal %s  device %q  LU %q\n", mode, c.TerminalType(), dev, lu)
	fmt.Printf("screen %dx%d  cursor %d,%d  keyboard %v\n",
		st.Rows, st.Cols, st.Cursor/st.Cols, st.Cursor%st.Cols, st.Lock)
	tx, rx := c.Traffic()
	fmt.Printf("traffic tx %d rx %d bytes\n", tx, rx)
	c.Disconnect()
	if strings.TrimSpace(c.ScreenText()) == "" {
		fmt.Fprintln(os.Stderr, "no screen received")
		os.Exit(1)
	}
}
