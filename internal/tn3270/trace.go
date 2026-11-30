// Copyright 2026 by moshix. All rights reserved.

package tn3270

// trace.go: with IBM3483_TRACE=<file> in the environment every record
// to and from the host is logged as a hex dump, and the standard logger
// (where the file transfer engine reports) writes to that file as well as
// to stderr, for diagnosing a host's behaviour (an IND$FILE transfer,
// say). Without it nothing is recorded.

import (
	"encoding/hex"
	"io"
	"log"
	"os"
	"sync"
)

var traceOnce sync.Once
var traceOn bool

// tracing opens the trace file on first use and reports whether
// tracing is on.
func tracing() bool {
	traceOnce.Do(func() {
		path := os.Getenv("IBM3483_TRACE")
		if path == "" {
			return
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			log.Printf("tn3270: trace: %v", err)
			return
		}
		log.SetOutput(io.MultiWriter(os.Stderr, f))
		log.SetFlags(log.LstdFlags | log.Lmicroseconds)
		traceOn = true
	})
	return traceOn
}

// traceRecord logs a record (dir "host" or "term", the sender) as hex.
func traceRecord(dir string, rec []byte) {
	if tracing() {
		log.Printf("%s record, %d bytes:\n%s", dir, len(rec), hex.Dump(rec))
	}
}
