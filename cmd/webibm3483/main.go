// Copyright 2026 by moshix. All rights reserved.

// Command webibm3483 is the multi-user server: it serves emulated IBM
// 3483 colour 3270 coax terminals to any browser that can reach it. Each
// browser tab gets its own emulated terminal running the original
// firmware; the coax cable is replaced by an emulated control unit that
// talks TN3270 to the host.
//
// Usage: webibm3483 [-listen :8050] [-model 2] [-romdir DIR]
//
//	[-host localhost] [-port 3270] [-lock]
//
// With -lock every terminal connects to -host:-port only (which must
// then be given explicitly); the host and port typed in the page are
// ignored, so visitors cannot use the server to reach other addresses.
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"

	"ibm3483/internal/board"
	release "ibm3483/internal/version"
	"ibm3483/internal/web"
)

// version is the release of all programs (internal/version)
var version = release.Number

func main() {
	listen := flag.String("listen", ":8050", "HTTP listen address")
	model := flag.String("model", "2", "default 3270 model: 2 (24x80), 3 (32x80), 4 (43x80) or 5 (27x132)")
	romDir := flag.String("romdir", "", "directory holding ibm3483ROM.bin "+
		"(default: the ROM built into this program)")
	host := flag.String("host", "localhost", "default TN3270 host shown in the page")
	port := flag.Int("port", 3270, "default TN3270 port")
	hostTLS := flag.Bool("host-tls", false, "connect to the TN3270 host over TLS (usually port 992)")
	lock := flag.Bool("lock", false, "connect only to -host:-port (requires -host); "+
		"the host and port entered in the page are ignored")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("webibm3483", version)
		return
	}
	if *lock {
		hostGiven := false
		flag.Visit(func(f *flag.Flag) { hostGiven = hostGiven || f.Name == "host" })
		if !hostGiven || *host == "" {
			log.Fatal("-lock requires -host: the host every terminal is locked to")
		}
		if *port < 1 || *port > 65535 {
			log.Fatalf("-port %d is not a valid TCP port", *port)
		}
	}
	_, where, err := board.ROMSource(*romDir, "3483")
	if err != nil {
		log.Fatal(err)
	}
	srv := web.New(web.Config{
		Model: *model, RomDir: *romDir, Host: *host, Port: *port, Version: version,
		HostTLS: *hostTLS, Lock: *lock,
	})
	log.Printf("webibm3483 %s on %s (ROM %s)", version, *listen, where)
	if *lock {
		log.Printf("locked to TN3270 host %s:%d", *host, *port)
	}
	log.Fatal(http.ListenAndServe(*listen, srv.Handler()))
}
