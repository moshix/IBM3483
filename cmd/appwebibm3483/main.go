// Copyright 2026 by moshix. All rights reserved.

// Command appwebibm3483 is the desktop app: it runs the emulated IBM 3483
// 3270 terminal for this computer only (loopback) and shows it in a window
// of its own (the system's web engine: WKWebView on macOS, WebKitGTK on
// Linux), so no browser is needed. Closing the window quits the app.
// Adapted from appweb5250 (../web5250/cmd/appweb5250).
//
// Usage: appwebibm3483 [-listen 127.0.0.1:53483] [-model 2]
//
//	[-romdir DIR] [-host h] [-port p] [-browser] [-no-browser]
//	[-idle-exit 30s] [-foreground]
//
// Started from a shell it returns to the prompt at once and the window
// (or server) runs on in the background (detach.go); -foreground keeps it
// in the shell. -browser opens the default browser instead of the window
// (also the fallback for a build without cgo or a Linux box without a
// display); the app then quits a while after the last tab closes.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ibm3483/internal/board"
	release "ibm3483/internal/version"
	"ibm3483/internal/web"
)

// version is the release of all programs (internal/version)
var version = release.Number

// defaultListen is fixed (not port 0) so the page's browser-side settings,
// which are per origin including the port, survive restarts.
const defaultListen = "127.0.0.1:53483"

// startupTimeout: exit if no browser ever connects.
const startupTimeout = 5 * time.Minute

func main() {
	listenAddr := flag.String("listen", defaultListen, "loopback address to serve on")
	model := flag.String("model", "2", "default 3270 model: 2 (24x80), 3 (32x80), 4 (43x80) or 5 (27x132)")
	romDir := flag.String("romdir", "", "directory holding the ROM files "+
		"(default: the ROMs built into this program)")
	host := flag.String("host", "localhost", "default TN3270 host")
	port := flag.Int("port", 3270, "default TN3270 port")
	hostTLS := flag.Bool("host-tls", false, "connect to the TN3270 host over TLS (usually port 992)")
	idle := flag.Duration("idle-exit", 30*time.Second,
		"browser modes: quit this long after the last tab closes (0 = never)")
	browser := flag.Bool("browser", false,
		"open the terminal in the default browser instead of its own window")
	noBrowser := flag.Bool("no-browser", false, "only print the URL (no window, no browser)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	foreground := flag.Bool("foreground", false,
		"stay in the shell until quit (default: return to the shell at once)")
	// Finder may add -psn_0_12345 (its process serial number) when it
	// starts the .app; the flag package would reject it
	os.Args = dropPSN(os.Args)
	flag.Parse()
	if *showVersion {
		fmt.Println("appwebibm3483", version)
		return
	}
	mode := chooseUI(*noBrowser, *browser, windowSupported())
	if shouldDetach(mode, *foreground, *idle, stdinIsTerminal()) && !isServerChild() {
		os.Exit(runInBackground(os.Stdout))
	}
	// fail reports a startup error. Started from the desktop there is no
	// terminal to read it in, so the window mode also shows it in a box.
	fail := func(err error) {
		if mode == modeWindow && !stdinIsTerminal() && !isServerChild() {
			showAlert(appTitle+" failed to start", err.Error())
		}
		log.Fatal(err)
	}
	if err := validateListen(*listenAddr); err != nil {
		fail(err)
	}
	_, where, err := board.ROMSource(*romDir, "3483")
	if err != nil {
		fail(err)
	}

	explicit := false
	flag.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "listen" })
	ln, err := listen(*listenAddr, explicit)
	if err != nil {
		fail(err)
	}
	addr := ln.Addr().(*net.TCPAddr)

	token, err := randomSecret(24)
	if err != nil {
		log.Fatal(err)
	}
	cookie, err := randomSecret(24)
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// the window mode ends when its window closes, never by idle time
	grace := *idle
	if mode == modeWindow {
		grace = 0
	}
	mon := newIdleMonitor(grace, func(reason string) {
		log.Printf("exiting: %s", reason)
		stop()
	})

	// tab presence only matters to the browser modes' idle exit
	extraHead := presenceScript
	if mode == modeWindow {
		extraHead = ""
	}
	srv := web.New(web.Config{
		Model: *model, RomDir: *romDir, Host: *host, Port: *port, Version: version, HostTLS: *hostTLS,
		ExtraHead: extraHead,
		// links clicked on the screen open in the default browser,
		// started by the app (not window.open in the page)
		OpenURL: openLink,
	})
	mux := http.NewServeMux()
	mux.HandleFunc("/", srv.Page)
	mux.Handle("/static/", srv.Handler())
	mux.HandleFunc("/ws", requireSameOrigin(countWS(mon, srv.WS)))
	mux.HandleFunc(presencePath, requireSameOrigin(presenceHandler(mon)))
	gate := newAppGate(addr, token, cookie, "/", mux)
	hs := &http.Server{Handler: gate, ReadHeaderTimeout: 10 * time.Second}

	url := fmt.Sprintf("http://%s/?t=%s", addr.String(), token)
	go func() {
		if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	log.Printf("appwebibm3483 %s on %s (ROM %s)", version, addr, where)
	if mode == modeWindow {
		if isServerChild() {
			serverReady("running in the background; quits when its window closes")
		}
		// Ctrl-C / SIGTERM close the window like the user would
		go func() {
			<-ctx.Done()
			closeWindow()
		}()
		if err := runWindow(url, appTitle, windowW, windowH); err != nil {
			log.Printf("%v; try -browser", err)
		}
		stop()
	} else {
		mon.start(startupTimeout)
		if mode == modeURL {
			printManualURL(url)
		} else {
			openBrowser(url)
		}
		if isServerChild() {
			serverReady("running in the background; quits when the last tab closes")
		}
	}
	<-ctx.Done()
	shut, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	hs.Shutdown(shut)
}
