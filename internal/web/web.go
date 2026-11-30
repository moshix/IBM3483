// Copyright 2026 by moshix. All rights reserved.

// Package web serves an emulated IBM 3483 3270 terminal in the browser:
// the page, its static files, and one WebSocket per terminal. It is
// shared by the public server (cmd/webibm3483) and the desktop launcher
// (cmd/appwebibm3483). Adapted from ../ibm3486/internal/web.
package web

import (
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"ibm3483/internal/board"
	"ibm3483/internal/emu"
	"ibm3483/internal/tn3270"
)

//go:embed static
var staticFiles embed.FS

// Config holds the server defaults.
type Config struct {
	Model   string // default 3270 model ("2" to "5")
	RomDir  string // ROM directory override; "" = built-in ROM, then disk
	Host    string // default TN3270 host shown in the page
	Port    int    // default TN3270 port
	Version string // build version shown in the page
	HostTLS bool   // connect to the TN3270 host over TLS
	// Lock restricts connections to Host:Port: the host and port the
	// browser sends are ignored, so visitors of a public server cannot
	// make it open connections to other (e.g. internal) addresses.
	Lock bool
	// ExtraHead is HTML inserted before </head> (the desktop app adds its
	// tab-presence script here).
	ExtraHead string
	// OpenURL, when set, opens a web link clicked on the screen outside
	// the page (the desktop app: the system's default browser). The page
	// then sends the link here ("open") instead of calling window.open,
	// which left the emulated terminal ignoring keys after the click.
	// Unset on a plain server, which may run on another machine than
	// the browser.
	OpenURL func(url string) error
}

// Server serves the terminal page and its WebSocket.
type Server struct {
	cfg    Config
	static fs.FS
}

// New builds a server with the given defaults.
func New(cfg Config) *Server {
	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err) // the embedded directory always exists
	}
	if _, ok := models[cfg.Model]; !ok {
		cfg.Model = "2"
	}
	return &Server{cfg: cfg, static: sub}
}

// models are the 3270 models the terminal can announce, with their size.
var models = map[string]string{"2": "24x80", "3": "32x80", "4": "43x80", "5": "27x132"}

// Handler returns the routes: "/" (page), "/static/" (assets) and "/ws".
func (s *Server) Handler() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.Page)
	mux.Handle("/static/", noCache(http.StripPrefix("/static/", http.FileServer(http.FS(s.static)))))
	mux.HandleFunc("/ws", s.WS)
	return mux
}

// noCache makes browsers revalidate the page's script and styles on every
// load: the embedded files carry no modification time, and a browser
// that kept an old terminal.js would keep showing old behaviour (colours,
// keys) after the program was updated.
func noCache(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		h.ServeHTTP(w, r)
	})
}

type pageDefaults struct {
	Model   string `json:"model"`
	Host    string `json:"host"`
	Port    int    `json:"port"`
	Version string `json:"version"`
	Locked  bool   `json:"locked,omitempty"` // host and port fixed by the server
	// AppOpensLinks: web links are sent to the server to open (OpenURL)
	AppOpensLinks bool `json:"appOpensLinks,omitempty"`
}

// Page returns index.html with the server defaults injected as a JS
// global before </head>.
func (s *Server) Page(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	page, err := fs.ReadFile(s.static, "index.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// json.Marshal escapes <, > and & so the values cannot end the script
	defaults, _ := json.Marshal(pageDefaults{
		Model: s.cfg.Model, Host: s.cfg.Host, Port: s.cfg.Port, Version: s.cfg.Version,
		Locked: s.cfg.Lock, AppOpensLinks: s.cfg.OpenURL != nil,
	})
	inject := "<script>window.WEBIBM3483_DEFAULTS=" + string(defaults) + ";</script>" +
		s.cfg.ExtraHead + "</head>"
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, strings.Replace(string(page), "</head>", inject, 1))
}

// clientMsg is a message from the browser.
type clientMsg struct {
	Type  string `json:"type"` // "power", "poweroff", "key", "paste", "cursor", "open", "connect", "disconnect", "ft_*"
	Model string `json:"model,omitempty"`
	// Terminal is the terminal to switch on ("power"): "3483" or "3472"
	Terminal string `json:"terminal,omitempty"`
	Code     string `json:"code,omitempty"` // KeyboardEvent.code or "fn:<function>"
	Down     bool   `json:"down,omitempty"`
	Host     string `json:"host,omitempty"`
	Port     string `json:"port,omitempty"`
	// Codepage is the host EBCDIC codepage ("37", "273", ...)
	Codepage string `json:"codepage,omitempty"`
	// Text is clipboard text to type into the terminal ("paste")
	Text string `json:"text,omitempty"`
	// Row and Col (0-based) are where a click puts the cursor ("cursor")
	Row int `json:"row"`
	Col int `json:"col"`
	// URL is a clicked web link to open ("open")
	URL string `json:"url,omitempty"`
	// IND$FILE file transfer ("ft_start", "ft_upload_chunk", "ft_cancel")
	ftClientMsg
}

// maxLinkURL is the longest link "open" accepts; a screen row is at most
// 132 characters, so anything longer did not come from a click.
const maxLinkURL = 2048

// webLink returns url in canonical form when it is safe to hand to the
// system's browser: absolute http or https with a host, no user info
// (the classic way to disguise where a link goes), no control
// characters. The page checks the same; this is the server's own gate,
// as anything that can reach the WebSocket can send "open".
func webLink(raw string) (string, bool) {
	if raw == "" || len(raw) > maxLinkURL {
		return "", false
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7F {
			return "", false
		}
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") ||
		u.Host == "" || u.User != nil || u.Opaque != "" {
		return "", false
	}
	return u.String(), true
}

// serverMsg is a message to the browser.
type serverMsg struct {
	Type  string `json:"type"` // "screen", "font", "status", "traffic", "sound", "ft"
	Rows  int    `json:"rows,omitempty"`
	Cols  int    `json:"cols,omitempty"`
	CellW int    `json:"cellw,omitempty"` // dots per character cell
	CellH int    `json:"cellh,omitempty"` // scan lines per character row
	// Cursor position (cursor shown when CurOn)
	CurRow int  `json:"currow"`
	CurCol int  `json:"curcol"`
	CurOn  bool `json:"curon"`
	// cursor look (terminal Setup): block or underline on scan lines
	// CurTop-CurBot, blinking or steady
	CurBlock bool   `json:"curblock,omitempty"`
	CurBlink bool   `json:"curblink,omitempty"`
	CurTop   int    `json:"curtop,omitempty"`
	CurBot   int    `json:"curbot,omitempty"`
	Cells    string `json:"cells,omitempty"` // base64, board.CellBytes per cell
	// Palette is the terminal's 16 colours as [r, g, b]
	Palette [][3]uint8 `json:"palette,omitempty"`
	// Lines is the displayed text per row, for copying a selection
	Lines []string `json:"lines,omitempty"`
	Font  string   `json:"font,omitempty"` // base64 glyphs (board.Font)
	POST  int      `json:"post"`           // POST code; AA = passed
	// Model is the 3270 model set in the terminal's Setup (2-5)
	Model int `json:"model,omitempty"`
	// TX/RX are the bytes sent to / received from the host ("traffic")
	TX   uint64 `json:"tx"`
	RX   uint64 `json:"rx"`
	Text string `json:"text,omitempty"`
	// Tone/Volume/Clicks: the terminal's speaker ("sound"): tone on or
	// off, volume 0-31, key clicks so far
	Tone   bool   `json:"tone,omitempty"`
	Volume int    `json:"volume,omitempty"`
	Clicks uint32 `json:"clicks,omitempty"`
	// FT is a file transfer message ("ft", see ft.go)
	FT *ftServerMsg `json:"ft,omitempty"`
}

var upgrader = websocket.Upgrader{CheckOrigin: sameOrigin}

// sameOrigin accepts WebSocket upgrades only from pages this server
// served (Origin host == Host). Non-browser clients send no Origin.
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	o = strings.TrimPrefix(strings.TrimPrefix(o, "http://"), "https://")
	return strings.EqualFold(o, r.Host)
}

// maxClientMessage is the largest message accepted from the browser.
const maxClientMessage = 128 << 10

// writeWait is how long one message to the browser may take to write
// before the browser counts as gone (a variable for tests).
var writeWait = 10 * time.Second

// WS runs one emulated terminal for the life of a WebSocket connection.
func (s *Server) WS(w http.ResponseWriter, r *http.Request) {
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	ws.SetReadLimit(maxClientMessage)

	// A single writer goroutine owns the socket. done closes when it
	// stops, so senders never block on a dead connection.
	out := make(chan serverMsg, 8)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(done)
		for m := range out {
			ws.SetWriteDeadline(time.Now().Add(writeWait))
			if ws.WriteJSON(m) != nil {
				ws.Close()
				return
			}
		}
	}()
	// must: deliver unless the socket is gone (fonts, status, sound)
	must := func(m serverMsg) {
		select {
		case out <- m:
		case <-done:
		}
	}
	// lossy: screens may be dropped when the browser lags; a newer one
	// follows within 33 ms
	lossy := func(m serverMsg) {
		select {
		case out <- m:
		default:
		}
	}

	var mach *emu.Machine
	// The TN3270 host session runs in its own goroutine (sessWG); it is
	// disconnected and waited for before out is closed.
	var host *tn3270.Client
	var sessWG sync.WaitGroup
	hangUp := func() {
		if host != nil {
			host.Disconnect()
			host = nil
		}
		sessWG.Wait()
	}
	defer func() {
		hangUp()
		if mach != nil {
			mach.Stop() // waits for the machine goroutine: no more sends
		}
		close(out)
		wg.Wait()
	}()

	for {
		// A message that does not decode is skipped: only a broken
		// connection ends the session.
		_, raw, err := ws.ReadMessage()
		if err != nil {
			return
		}
		var m clientMsg
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		switch m.Type {
		case "power":
			hangUp()
			if mach != nil {
				mach.Stop()
				mach = nil
			}
			term := m.Terminal
			if term == "" {
				term = "3483"
			}
			if _, ok := emu.Models[term]; !ok {
				must(serverMsg{Type: "status", Text: fit79("The IBM " + term +
					" is not emulated yet")})
				continue
			}
			roms, _, err := board.ROMSource(s.cfg.RomDir, term)
			if err != nil {
				must(serverMsg{Type: "status", Text: fit79(err.Error())})
				continue
			}
			nm, err := emu.New(term, roms)
			if err != nil {
				must(serverMsg{Type: "status", Text: fit79(err.Error())})
				continue
			}
			mach = nm
			must(serverMsg{Type: "status", Text: "IBM " + term + " powered on"})
			var lastSound board.Sound
			mach.Start(func(snap *emu.Snapshot) {
				if snap.Sound != lastSound {
					// never dropped: a lost "tone off" would not end
					lastSound = snap.Sound
					must(serverMsg{Type: "sound", Tone: snap.Sound.ToneOn,
						Volume: int(snap.Sound.Volume), Clicks: snap.Sound.Clicks})
				}
				if snap.Font != nil {
					must(serverMsg{Type: "font", Font: base64.StdEncoding.EncodeToString(snap.Font)})
				}
				lossy(serverMsg{Type: "screen", Rows: snap.Rows, Cols: snap.Cols,
					CellW: snap.CellWidth, CellH: snap.CellHeight,
					CurRow: snap.CursorRow, CurCol: snap.CursorCol, CurOn: snap.CursorOn,
					CurBlock: snap.CursorBlock, CurBlink: snap.CursorBlink,
					CurTop: snap.CursorTop, CurBot: snap.CursorBot,
					Lines: snap.Text, Palette: snap.Palette[:], POST: int(snap.POST),
					Model: snap.Model,
					Cells: base64.StdEncoding.EncodeToString(snap.Cells)})
			})
		case "poweroff":
			hangUp()
			if mach != nil {
				mach.Stop()
				mach = nil
			}
			must(serverMsg{Type: "status", Text: "Powered off"})
		case "paste":
			if mach != nil {
				switch truncated, busy := mach.Paste(m.Text); {
				case busy:
					must(serverMsg{Type: "status", Text: "Paste ignored: the previous paste is still being typed"})
				case truncated:
					must(serverMsg{Type: "status", Text: fmt.Sprintf("Pasting only the first %d characters", emu.MaxPasteChars)})
				}
			}
		case "cursor":
			// a click on the screen puts the host session's cursor there,
			// as a 3274 does for cursor positioning. It is applied here,
			// before any key that follows it in the stream reaches the
			// control unit, so a bbs:// click (cursor, then PF22) sends
			// its AID with the cursor on the link.
			if host != nil {
				host.MoveCursor(m.Row, m.Col)
			}
		case "open":
			// a clicked web link, opened by the desktop app (OpenURL); a
			// plain server ignores it
			if s.cfg.OpenURL != nil {
				if link, ok := webLink(m.URL); ok {
					if err := s.cfg.OpenURL(link); err != nil {
						must(serverMsg{Type: "status", Text: fit79("Cannot open the link: " + err.Error())})
					}
				}
			}
		case "key":
			if mach != nil {
				if codes := emu.ScanCodes(m.Code, m.Down); codes != nil {
					mach.Key(codes)
				}
			}
		case "connect":
			if mach == nil {
				must(serverMsg{Type: "status", Text: "Switch the terminal on first"})
				continue
			}
			// The model is the terminal's own (set in its Setup, as on a
			// real 3483), not the browser's: the control unit reads it
			// from the terminal and announces it to the host.
			m.Model = strconv.Itoa(mach.Model())
			model := models[m.Model]
			hangUp()
			mach.Attach(nil)
			if s.cfg.Lock {
				// only the server's own host: never what the browser sent
				m.Host, m.Port = s.cfg.Host, strconv.Itoa(s.cfg.Port)
			}
			target := net.JoinHostPort(m.Host, m.Port)
			mdl, _ := strconv.Atoi(m.Model)
			cl := tn3270.NewClient(mdl, m.Codepage)
			must(serverMsg{Type: "status", Text: fit79("Connecting to " + target + " as " +
				cl.TerminalType() + " (" + model + ")")})
			host = cl
			sessWG.Add(1)
			go s.hostSession(cl, mach, m.Host, m.Port, target, &sessWG, must)
		case "ft_start", "ft_upload_chunk", "ft_cancel":
			ftMessage(m, host, must)
		case "disconnect":
			hangUp()
			if mach != nil {
				mach.Attach(nil)
			}
			must(serverMsg{Type: "status", Text: "Disconnected"})
		}
	}
}

// hostSession connects a TN3270 session, attaches it to the terminal's
// coax port through the emulated control unit, and runs it until the
// host or the user hangs up. Status texts stay within 79 columns.
func (s *Server) hostSession(cl *tn3270.Client, mach *emu.Machine, host, port, target string,
	wg *sync.WaitGroup, status func(serverMsg)) {
	defer wg.Done()
	if err := cl.Connect(host, port, s.cfg.HostTLS); err != nil {
		if errors.Is(err, tn3270.ErrHungUp) {
			return // the user hung up while the dial ran
		}
		status(serverMsg{Type: "status", Text: fit79("Cannot connect to " + target + ": " + shortErr(err))})
		return
	}
	mach.Attach(cl)
	status(serverMsg{Type: "status", Text: fit79("Connected to " + target)})
	// report the byte counts once a second while the session runs
	stopTraffic := make(chan struct{})
	var trafficWG sync.WaitGroup
	trafficWG.Add(1)
	go func() {
		defer trafficWG.Done()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-stopTraffic:
				return
			case <-tick.C:
				tx, rx := cl.Traffic()
				status(serverMsg{Type: "traffic", TX: tx, RX: rx})
			}
		}
	}()
	err := cl.Run()
	close(stopTraffic)
	trafficWG.Wait()
	tx, rx := cl.Traffic()
	status(serverMsg{Type: "traffic", TX: tx, RX: rx})
	mach.Attach(nil)
	if err != nil && !errors.Is(err, tn3270.ErrHungUp) {
		status(serverMsg{Type: "status", Text: fit79("Host session ended: " + shortErr(err))})
		return
	}
	status(serverMsg{Type: "status", Text: fit79("Disconnected from " + target)})
}

// shortErr keeps error texts short enough for a 79-column status line.
func shortErr(err error) string {
	t := err.Error()
	if len(t) > 50 {
		t = t[:47] + "..."
	}
	return t
}

// fit79 cuts a status text to 79 columns.
func fit79(t string) string {
	if r := []rune(t); len(r) > 79 {
		return string(r[:76]) + "..."
	}
	return t
}
