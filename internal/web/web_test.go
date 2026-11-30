// Copyright 2026 by moshix. All rights reserved.

package web

import (
	"bytes"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"ibm3483/internal/board"
)

// TestMain keeps the tests away from the user's nvram.bin.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "ibm3483-web-test-")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_CONFIG_HOME", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func TestPageInjectsDefaults(t *testing.T) {
	srv := httptest.NewServer(New(Config{Model: "5", Host: "h<x>", Port: 3270, Version: "9.9.9"}).Handler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	page := string(body)
	if !strings.Contains(page, `window.WEBIBM3483_DEFAULTS={"model":"5","host":"h\u003cx\u003e"`) {
		t.Errorf("defaults not injected (or not escaped): %.300s", page)
	}
	if strings.Contains(page, "h<x>") {
		t.Error("host not escaped")
	}
	if strings.Contains(page, "appOpensLinks") {
		t.Error("a plain server must leave links to the page (window.open)")
	}
	// with OpenURL (the desktop app) the page sends links to the server
	app := httptest.NewServer(New(Config{OpenURL: func(string) error { return nil }}).Handler())
	defer app.Close()
	resp, err = http.Get(app.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `"appOpensLinks":true`) {
		t.Errorf("appOpensLinks not injected: %.300s", body)
	}
}

// TestWebLink: only absolute http(s) URLs with a host and no user info
// are handed to the system's browser.
func TestWebLink(t *testing.T) {
	for _, c := range []struct {
		in, want string
		ok       bool
	}{
		{"https://www.ibm.com/", "https://www.ibm.com/", true},
		{"http://localhost:8080/x?y=1#z", "http://localhost:8080/x?y=1#z", true},
		{"https://en.wikipedia.org/wiki/A_(b)", "https://en.wikipedia.org/wiki/A_(b)", true},
		{"", "", false},
		{"file:///etc/passwd", "", false},
		{"javascript:alert(1)", "", false},
		{"bbs://topic1", "", false},
		{"https://user:pw@evil.com/", "", false},
		{"https:///nohost", "", false},
		{"/relative", "", false},
		{"https://a.com/\nx", "", false},
		{"https://a.com/\x7f", "", false},
		{"https://a.com/" + strings.Repeat("x", maxLinkURL), "", false},
	} {
		got, ok := webLink(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("webLink(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestSameOrigin(t *testing.T) {
	r := httptest.NewRequest("GET", "http://a.example/ws", nil)
	r.Header.Set("Origin", "http://evil.example")
	if sameOrigin(r) {
		t.Error("foreign origin accepted")
	}
	r.Header.Set("Origin", "http://a.example")
	if !sameOrigin(r) {
		t.Error("own origin refused")
	}
}

// TestPowerOnShowsScreen powers the terminal on over the WebSocket and
// waits for the status, the font and a screen of 24 rows plus the OIA.
func TestPowerOnShowsScreen(t *testing.T) {
	if _, err := os.Stat("../../ibm3483ROM.bin"); err != nil {
		t.Skip("ibm3483ROM.bin not found")
	}
	srv := httptest.NewServer(New(Config{RomDir: "../.."}).Handler())
	defer srv.Close()
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	if err := ws.WriteJSON(clientMsg{Type: "power"}); err != nil {
		t.Fatal(err)
	}
	ws.SetReadDeadline(time.Now().Add(30 * time.Second))
	var gotOn, gotFont, gotScreen bool
	for !(gotOn && gotFont && gotScreen) {
		var m serverMsg
		if err := ws.ReadJSON(&m); err != nil {
			t.Fatalf("on=%v font=%v screen=%v: %v", gotOn, gotFont, gotScreen, err)
		}
		switch m.Type {
		case "status":
			gotOn = gotOn || m.Text == "IBM 3483 powered on"
		case "font":
			f, _ := base64.StdEncoding.DecodeString(m.Font)
			gotFont = len(f) == board.FontBytes
		case "screen":
			cells, _ := base64.StdEncoding.DecodeString(m.Cells)
			if m.Rows == 25 && m.Cols == 80 && len(cells) == 25*80*board.CellBytes &&
				len(m.Palette) == 16 {
				gotScreen = true
			}
		}
	}
	powerOff(t, ws)
}

func TestFit79(t *testing.T) {
	long := strings.Repeat("x", 100)
	if n := len([]rune(fit79(long))); n != 79 {
		t.Errorf("fit79 gives %d columns", n)
	}
	if fit79("short") != "short" {
		t.Error("short text changed")
	}
}

// TestTerminalJSRuns loads terminal.js in a fake DOM (testdata, from
// ../ibm3486) and feeds it font, screen and sound messages.
func TestTerminalJSRuns(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	out, err := exec.Command(node, "testdata/domcheck.js", "static/terminal.js").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ran OK") {
		t.Fatalf("terminal.js failed in the fake DOM: %s %v", out, err)
	}
	// Connect while off powers on and waits for POST before connecting
	if !strings.Contains(string(out), `CONNECT {"before":["power"],"timers":1}`) {
		t.Errorf("connect while off:\n%s", out)
	}
	// PRINT prints the screen text (not the status row) through print()
	if !strings.Contains(string(out), `PRINT {"calls":1,"text":true,"status":false}`) {
		t.Errorf("local screen print:\n%s", out)
	}
	// on macOS Cmd-Q goes to the app menu (Quit), untouched by the page
	want := `CMDKEY {"cmdQ":{"prevented":false,"sent":[]},"q":{"prevented":true,"sent":["key"]}}`
	if !strings.Contains(string(out), want) {
		t.Errorf("Cmd shortcut: want %s in\n%s", want, out)
	}
	// a key mapped to Print (default Ctrl+P) prints as well
	if !strings.Contains(string(out), "PRINTKEY 2") {
		t.Errorf("mapped Print key did not print:\n%s", out)
	}
	// the 3472's Monitor setting shows (instead of Text colour) only
	// while a 3472 runs; its colour monitor draws in the server's palette,
	// a phosphor in that phosphor's normal and high shade (and black); a change is saved
	if !strings.Contains(string(out), `PHOSPHOR {"off":"none/","on":"/none","colour":true,`+
		`"mono":"0,0,0 167,167,157 255,255,255","saved":"white"}`) {
		t.Errorf("3472 phosphor setting:\n%s", out)
	}
	// settings changed in the page are kept in the ibm3483_settings cookie
	if !strings.Contains(string(out), "COOKIE ibm3483_settings=") ||
		!strings.Contains(string(out), "amber") {
		t.Errorf("settings not written to the ibm3483_settings cookie:\n%s", out)
	}
	// copy selection over rows 0-1 marks the text cells (A B, C; D) and
	// the two password cells, not the blanks
	want = "SEL [[0,0,20,10],[50,0,10,10],[10,10,20,10],[40,10,10,10]]"
	if !strings.Contains(string(out), want) {
		t.Errorf("selection: want %s in\n%s", want, out)
	}
	// links are underlined: www.ibm.com (row 0, 4-14), https://x.org/a_(b)
	// without the '.' after it (20-38), bbs://topicDecRsts553 (row 1,
	// 3-23); not xbbs://, http://x, user@host, a bare www., bbs://topic0
	// (id 0) or anything on the status row
	if !strings.Contains(string(out), "LINKS 0:4-14 0:20-38 1:3-23\n") {
		t.Errorf("link underlines:\n%s", out)
	}
	// hovering shows the hand; a click on a web link opens it in a new tab
	// and sends nothing to the terminal; a click on a bbs:// link puts the
	// cursor on its first character and presses PF22; elsewhere a click
	// only moves the cursor
	want = `LINKCLICK {"hover":"pointer https://www.ibm.com/","away":"\"\"",` +
		`"opened":[["https://www.ibm.com/","_blank","noopener,noreferrer"],` +
		`["https://x.org/a_(b)","_blank","noopener,noreferrer"]],"webSent":0,` +
		`"bbs":[{"type":"cursor","row":1,"col":3},{"type":"key","code":"fn:PF22","down":true},` +
		`{"type":"key","code":"fn:PF22","down":false}],"plain":[{"type":"cursor","row":2,"col":2}]}`
	if !strings.Contains(string(out), want) {
		t.Errorf("link clicks: want %s in\n%s", want, out)
	}
	// the click that only focuses the window follows no link
	if !strings.Contains(string(out), "LINKFOCUS 0") {
		t.Errorf("focus click followed a link:\n%s", out)
	}
	// file transfer: TRANSFER shows once connected and opens the dialog;
	// Start sends ft_start with the options; the streamed download is
	// saved (link click) under the server's name with all its chunks and
	// the dialog closes; an upload answers "want" with the file, at EOF
	for _, want := range []string{
		`FT {"link":"","open":true,"start":{"type":"ft_start","direction":"receive",` +
			`"hostFile":"MY.DATA","hostType":"tso","ascii":true,"cr":true,"remap":true,"bufferSize":4096}`,
		`"clicked":["MY.DATA.txt"],"saved":"HELLO WORLD\n","after":{"open":false,` +
			`"status":"Transfer complete. 12 bytes"}`,
		`{"type":"ft_upload_chunk","chunkData":"YWJj","chunkEOF":true}]`,
		// Cancel asks the host first, a second Cancel and closing the
		// dialog end the transfer at once
		`"cancel":[false,true,true]}`,
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("file transfer: want %s in\n%s", want, out)
		}
	}
	// in the desktop app (appOpensLinks) a web link goes to the server to
	// open, never to window.open
	cmd := exec.Command(node, "testdata/domcheck.js", "static/terminal.js")
	cmd.Env = append(os.Environ(), "APP_OPENS_LINKS=1")
	out, err = cmd.CombinedOutput()
	want = `LINKWEB {"opened":[],"sent":[{"type":"open","url":"https://www.ibm.com/"},` +
		`{"type":"open","url":"https://x.org/a_(b)"}]}`
	if err != nil || !strings.Contains(string(out), want) {
		t.Errorf("app link opening: want %s in\n%s %v", want, out, err)
	}
}

// fakeTN3270 is a minimal classic TN3270 host: it negotiates TERMINAL-
// TYPE, EOR and BINARY, then sends one Erase/Write with a protected
// field holding text, and keeps the connection open until closed.
func fakeTN3270(t *testing.T, text []byte) (addr string, stop func()) {
	t.Helper()
	return fakeTN3270Recv(t, text, nil)
}

// fakeTN3270Recv is fakeTN3270 that also passes every chunk of bytes the
// terminal sends to recv (when not nil).
func fakeTN3270Recv(t *testing.T, text []byte, recv chan<- []byte) (addr string, stop func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		const iac, do, will, sb, se, eor = 255, 253, 251, 250, 240, 239
		w := func(b ...byte) { conn.Write(b) }
		w(iac, do, 24)                                          // DO TERMINAL-TYPE
		w(iac, sb, 24, 1, iac, se)                              // SEND
		w(iac, do, 25, iac, will, 25)                           // EOR both ways
		w(iac, do, 0, iac, will, 0)                             // BINARY both ways
		rec := []byte{0xF5, 0xC3, 0x11, 0x40, 0x40, 0x1D, 0x60} // EW, WCC, SBA 0, SF prot
		rec = append(rec, text...)
		rec = append(rec, iac, eor)
		time.Sleep(200 * time.Millisecond) // let the negotiation settle
		conn.Write(rec)
		buf := make([]byte, 512)
		for {
			n, err := conn.Read(buf)
			if err != nil {
				return
			}
			if recv != nil {
				recv <- append([]byte(nil), buf[:n]...)
			}
		}
	}()
	return ln.Addr().String(), func() { ln.Close(); close(done) }
}

// TestConnectShowsHostScreen: power on, connect to a TN3270 host, and
// the host's text appears on the emulated terminal's screen (ROM, coax,
// control unit and TN3270 together). Runs in real time (POST alone is
// about 7 s), so it is skipped with -short.
func TestConnectShowsHostScreen(t *testing.T) {
	if testing.Short() {
		t.Skip("real-time end-to-end test")
	}
	if _, err := os.Stat("../../ibm3483ROM.bin"); err != nil {
		t.Skip("ibm3483ROM.bin not found")
	}
	// "HELLO 3483" in EBCDIC
	addr, stop := fakeTN3270(t, []byte{0xC8, 0xC5, 0xD3, 0xD3, 0xD6, 0x40, 0xF3, 0xF4, 0xF8, 0xF3})
	defer stop()
	hostName, port, _ := net.SplitHostPort(addr)
	srv := httptest.NewServer(New(Config{RomDir: "../.."}).Handler())
	defer srv.Close()
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	msgs := readAll(ws)
	ws.WriteJSON(clientMsg{Type: "power"})
	time.Sleep(9 * time.Second) // POST
	ws.WriteJSON(clientMsg{Type: "connect", Host: hostName, Port: port})
	waitScreen(t, msgs, "the host screen", func(m serverMsg) bool {
		return len(m.Lines) > 0 && strings.Contains(m.Lines[0], "HELLO 3483")
	})
	powerOffMsgs(ws, msgs)
}

// readAll reads the server's messages in a goroutine (the server is
// silent while nothing changes, so a test must not block on a read).
func readAll(ws *websocket.Conn) chan serverMsg {
	msgs := make(chan serverMsg, 64)
	go func() {
		for {
			var m serverMsg
			if ws.ReadJSON(&m) != nil {
				close(msgs)
				return
			}
			msgs <- m
		}
	}()
	return msgs
}

// waitScreen returns the first screen message for which ok holds.
func waitScreen(t *testing.T, msgs chan serverMsg, what string, ok func(m serverMsg) bool) serverMsg {
	t.Helper()
	deadline := time.After(15 * time.Second)
	for {
		select {
		case m, open := <-msgs:
			if !open {
				t.Fatalf("connection closed waiting for %s", what)
			}
			if m.Type == "screen" && ok(m) {
				return m
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// powerOffMsgs switches the terminal off and waits for the server to
// confirm, so no machine keeps running (and saving nvram.bin).
func powerOffMsgs(ws *websocket.Conn, msgs chan serverMsg) {
	ws.WriteJSON(clientMsg{Type: "poweroff"})
	deadline := time.After(5 * time.Second)
	for {
		select {
		case m, open := <-msgs:
			if !open || (m.Type == "status" && m.Text == "Powered off") {
				return
			}
		case <-deadline:
			return
		}
	}
}

// powerOff switches the terminal off and waits until the server says so,
// so no machine is left running (and saving nvram.bin) after the test.
func powerOff(t *testing.T, ws *websocket.Conn) {
	t.Helper()
	ws.WriteJSON(clientMsg{Type: "poweroff"})
	for {
		var m serverMsg
		if err := ws.ReadJSON(&m); err != nil {
			t.Fatalf("power off: %v", err)
		}
		if m.Type == "status" && m.Text == "Powered off" {
			return
		}
	}
}

// TestTabMovesToNextField: the browser's Tab key (keydown/keyup "Tab")
// moves the cursor to the next input field, then typed text lands there.
func TestTabMovesToNextField(t *testing.T) {
	if testing.Short() {
		t.Skip("real-time end-to-end test")
	}
	if _, err := os.Stat("../../ibm3483ROM.bin"); err != nil {
		t.Skip("ibm3483ROM.bin not found")
	}
	// row 0: protected "A", unprotected field attribute at column 4
	// (input from column 5, cursor there with IC), protected stop at 14;
	// row 1 the same (12-bit addresses: 4 = 40 C4, 14 = 40 4E,
	// 84 = C1 D4, 94 = C1 5E)
	rec := []byte{0xC1, 0x11, 0x40, 0xC4, 0x1D, 0x40, 0x13, 0x11, 0x40, 0x4E, 0x1D, 0x60,
		0x11, 0xC1, 0xD4, 0x1D, 0x40, 0x11, 0xC1, 0x5E, 0x1D, 0x60}
	addr, stop := fakeTN3270(t, rec)
	defer stop()
	hostName, port, _ := net.SplitHostPort(addr)
	srv := httptest.NewServer(New(Config{RomDir: "../.."}).Handler())
	defer srv.Close()
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	msgs := readAll(ws)
	key := func(code string) {
		ws.WriteJSON(clientMsg{Type: "key", Code: code, Down: true})
		time.Sleep(80 * time.Millisecond)
		ws.WriteJSON(clientMsg{Type: "key", Code: code, Down: false})
		time.Sleep(150 * time.Millisecond)
	}
	ws.WriteJSON(clientMsg{Type: "power"})
	time.Sleep(9 * time.Second) // POST
	ws.WriteJSON(clientMsg{Type: "connect", Host: hostName, Port: port})
	waitScreen(t, msgs, "the host screen", func(m serverMsg) bool {
		return m.CurOn && m.CurRow == 0 && m.CurCol == 5
	})
	key("Tab")
	key("KeyX")
	m := waitScreen(t, msgs, "x typed after Tab", func(m serverMsg) bool {
		return len(m.Lines) > 1 && strings.Contains(m.Lines[1], "x")
	})
	if m.Lines[1][5] != 'x' {
		t.Errorf("typed after Tab at %q, want row 1 column 5", m.Lines[1])
	}
	powerOffMsgs(ws, msgs)
}

// TestBBSLinkClickSendsPF22: a click on a bbs:// link sends what
// terminal.js followBBSLink sends (cursor onto the link, then PF22 down
// and up); the host must get the PF22 AID with the cursor address of the
// link, so "cursor" has to reach the host session before the key does.
func TestBBSLinkClickSendsPF22(t *testing.T) {
	if testing.Short() {
		t.Skip("real-time end-to-end test")
	}
	if _, err := os.Stat("../../ibm3483ROM.bin"); err != nil {
		t.Skip("ibm3483ROM.bin not found")
	}
	recv := make(chan []byte, 64)
	// "HELLO" in EBCDIC, on a protected field
	addr, stop := fakeTN3270Recv(t, []byte{0xC8, 0xC5, 0xD3, 0xD3, 0xD6}, recv)
	defer stop()
	hostName, port, _ := net.SplitHostPort(addr)
	srv := httptest.NewServer(New(Config{RomDir: "../.."}).Handler())
	defer srv.Close()
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	msgs := readAll(ws)
	ws.WriteJSON(clientMsg{Type: "power"})
	time.Sleep(9 * time.Second) // POST
	ws.WriteJSON(clientMsg{Type: "connect", Host: hostName, Port: port})
	waitScreen(t, msgs, "the host screen", func(m serverMsg) bool {
		return len(m.Lines) > 0 && strings.Contains(m.Lines[0], "HELLO")
	})
	// the click alone moves the cursor (row 1, column 3 = address 83)
	ws.WriteJSON(clientMsg{Type: "cursor", Row: 1, Col: 3})
	waitScreen(t, msgs, "the cursor at the click", func(m serverMsg) bool {
		return m.CurRow == 1 && m.CurCol == 3
	})
	// then PF22, as followBBSLink sends it
	ws.WriteJSON(clientMsg{Type: "key", Code: "fn:PF22", Down: true})
	ws.WriteJSON(clientMsg{Type: "key", Code: "fn:PF22", Down: false})
	// AID PF22 (4A), then the cursor address 83 in 12-bit form (C1 D3)
	want := []byte{0x4A, 0xC1, 0xD3}
	var got []byte
	deadline := time.After(5 * time.Second)
	for !bytes.Contains(got, want) {
		select {
		case b := <-recv:
			got = append(got, b...)
		case <-deadline:
			t.Fatalf("host never got PF22 at row 1 column 3: % X", got)
		}
	}
	powerOffMsgs(ws, msgs)
}

// TestStaticNotCached: the script is served with Cache-Control no-cache,
// so an updated program's terminal.js is always used.
func TestStaticNotCached(t *testing.T) {
	srv := httptest.NewServer(New(Config{}).Handler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/static/terminal.js")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("Cache-Control %q, want no-cache", cc)
	}
}
