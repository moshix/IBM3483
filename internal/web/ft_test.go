// Copyright 2026 by moshix. All rights reserved.

package web

import (
	"bytes"
	"encoding/base64"
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"ibm3483/internal/tn3270"
)

// TestFTConfig: the browser's options become the engine's.
func TestFTConfig(t *testing.T) {
	cfg := ftConfig(ftClientMsg{Direction: "send", HostFile: "MY.DATA", HostType: "vm",
		RecFm: "fixed", Units: "cylinders", LRECL: 80, ASCII: true})
	if cfg.Direction != tn3270.FTSend || cfg.HostType != tn3270.HostVM ||
		cfg.RecFm != tn3270.RecFmFixed || cfg.Units != tn3270.UnitsCylinders ||
		cfg.LRECL != 80 || !cfg.ASCII || cfg.HostFilename != "MY.DATA" {
		t.Errorf("cfg = %+v", cfg)
	}
	if def := ftConfig(ftClientMsg{}); def.Direction != tn3270.FTReceive || def.HostType != tn3270.HostTSO {
		t.Errorf("defaults = %+v", def)
	}
}

func TestDownloadFileName(t *testing.T) {
	for in, want := range map[string]string{
		"MY.DATA.SET":    "MY.DATA.SET",
		"PROFILE EXEC A": "PROFILE_EXEC_A",
		"a/b\\c:d":       "a_b_c_d",
		"..":             "download.bin",
	} {
		if got := downloadFileName(in); got != want {
			t.Errorf("downloadFileName(%q) = %q, want %q", in, got, want)
		}
	}
}

// collect returns a send function that records the "ft" messages.
func collect() (func(serverMsg), chan ftServerMsg) {
	ch := make(chan ftServerMsg, 64)
	return func(m serverMsg) {
		if m.Type == "ft" && m.FT != nil {
			ch <- *m.FT
		}
	}, ch
}

func nextFT(t *testing.T, ch chan ftServerMsg) ftServerMsg {
	t.Helper()
	select {
	case m := <-ch:
		return m
	case <-time.After(3 * time.Second):
		t.Fatal("no file transfer message")
	}
	return ftServerMsg{}
}

// TestFTEventsStream: a download is begin, chunks of at most
// ftChunkBytes in order, end, complete; nothing follows the end.
func TestFTEventsStream(t *testing.T) {
	send, ch := collect()
	ev := newFTEvents(send, tn3270.FTConfig{HostFilename: "MY.DATA", ASCII: true})
	data := bytes.Repeat([]byte("0123456789"), ftChunkBytes/4) // 2.5 chunks
	for i := 0; i < len(data); i += 1000 {
		ev.OnDownloadData(data[i:min(i+1000, len(data))])
	}
	ev.OnComplete(true, "Transfer complete", int64(len(data)))
	ev.OnDownloadData([]byte("late")) // after the end: dropped
	if m := nextFT(t, ch); m.Kind != "begin" || m.FileName != "MY.DATA.txt" {
		t.Fatalf("first message %+v", m)
	}
	var got []byte
	for {
		m := nextFT(t, ch)
		if m.Kind == "end" {
			if !m.Success {
				t.Error("end without success")
			}
			break
		}
		b, _ := base64.StdEncoding.DecodeString(m.Data)
		if m.Kind != "chunk" || len(b) > ftChunkBytes+1000 {
			t.Fatalf("message %s of %d bytes", m.Kind, len(b))
		}
		got = append(got, b...)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("reassembled %d bytes, want %d", len(got), len(data))
	}
	if m := nextFT(t, ch); m.Kind != "complete" || !m.Success {
		t.Errorf("last message %+v", m)
	}
	select {
	case m := <-ch:
		t.Errorf("message after complete: %+v", m)
	default:
	}
}

// TestFTEventsFailure: a failed download ends unsuccessfully and its
// pending bytes are not sent; the message stays within 79 columns.
func TestFTEventsFailure(t *testing.T) {
	send, ch := collect()
	ev := newFTEvents(send, tn3270.FTConfig{HostFilename: "X"})
	ev.OnDownloadData([]byte("partial"))
	ev.OnComplete(false, strings.Repeat("host said no ", 10), 7)
	nextFT(t, ch) // begin
	if m := nextFT(t, ch); m.Kind != "end" || m.Success {
		t.Errorf("got %+v, want an unsuccessful end", m)
	}
	if m := nextFT(t, ch); m.Kind != "complete" || m.Success || len([]rune(m.Message)) > 79 {
		t.Errorf("complete %+v", m)
	}
}

// cutHost is a TN3270 host that runs one IND$FILE CUT download: after the
// IND$FILE command it sends HOST_ACK, one data frame ("HI\r\n"), EOF
// and XFER_COMPLETE, each after the client's acknowledgement.
func cutHost(t *testing.T, cmd chan<- []byte) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		const iac, do, will, sb, se, eor = 255, 253, 251, 250, 240, 239
		w := func(b ...byte) { conn.Write(b) }
		// readRec reads one record (to IAC EOR), dropping negotiation
		buf := make([]byte, 1)
		readRec := func() []byte {
			var rec []byte
			for {
				if _, err := conn.Read(buf); err != nil {
					return nil
				}
				if buf[0] != iac {
					rec = append(rec, buf[0])
					continue
				}
				conn.Read(buf)
				switch buf[0] {
				case eor:
					return rec
				case iac:
					rec = append(rec, iac)
				case sb: // skip to IAC SE
					for {
						conn.Read(buf)
						if buf[0] == se {
							break
						}
					}
				default:
					conn.Read(buf) // the option of DO/WILL/...
				}
			}
		}
		w(iac, do, 24)
		w(iac, sb, 24, 1, iac, se)
		w(iac, do, 25, iac, will, 25)
		w(iac, do, 0, iac, will, 0)
		time.Sleep(100 * time.Millisecond)
		// TSO READY: an unformatted screen, cursor on row 1 (address 80)
		w(0xF5, 0xC3, 0x11, 0x40, 0x40, 0xD9, 0xC5, 0xC1, 0xC4, 0xE8, 0x11, 0xC1, 0x50, 0x13, iac, eor)
		cmd <- readRec()
		// frame: EW, WCC, SBA 0, chars, then the skip field attribute
		// (SF protected numeric) at 1919
		frame := func(chars ...byte) {
			rec := append([]byte{0xF5, 0xC3, 0x11, 0x40, 0x40}, chars...)
			rec = append(rec, 0x11, 0x5D, 0x7F, 0x1D, 0xF0, iac, eor) // SBA 1919, SF 30
			conn.Write(rec)
			readRec() // the client's Enter
		}
		frame(0xC3, 0xC1, 0x81, 0x81) // HOST_ACK
		// data: length 6 ('a','g' in table6), quadrant '=' 7E: H I, then
		// quadrant '*' 5C: CR (N) LF (K)
		frame(0xC1, 0xC1, 0x81, 0x81, 0x87, 0x7E, 0xC8, 0xC9, 0x5C, 0xD5, 0xD2)
		frame(0xC1, 0xC2, 0x81, 0x81, 0x83, 0x5C, 0xA9) // EOF (length 2: 'c')
		frame(0xC3, 0xC3, 0x81, 0x89)                   // XFER_COMPLETE
		time.Sleep(time.Second)
	}()
	return ln.Addr().String()
}

// TestFTDownloadThroughClient: ft_start with a real tn3270 client types
// the IND$FILE command, and the CUT download reaches the browser as
// begin, chunk, end and a successful complete.
func TestFTDownloadThroughClient(t *testing.T) {
	cmd := make(chan []byte, 1)
	host, port, _ := net.SplitHostPort(cutHost(t, cmd))
	cl := tn3270.NewClient(2, "37")
	if err := cl.Connect(host, port, false); err != nil {
		t.Fatal(err)
	}
	defer cl.Disconnect()
	go cl.Run()
	deadline := time.Now().Add(3 * time.Second)
	for !strings.HasPrefix(cl.ScreenText(), "READY") {
		if time.Now().After(deadline) {
			t.Fatal("no READY screen")
		}
		time.Sleep(5 * time.Millisecond)
	}

	send, ch := collect()
	ftMessage(clientMsg{Type: "ft_start", ftClientMsg: ftClientMsg{HostFile: "MY.DATA",
		ASCII: true, CR: true, Remap: true}}, cl, send)
	select {
	case rec := <-cmd:
		// IND$FILE GET MY.DATA ASCII CRLF in EBCDIC, after READY
		if !bytes.Contains(rec, []byte{0xC9, 0xD5, 0xC4, 0x5B, 0xC6, 0xC9, 0xD3, 0xC5}) {
			t.Fatalf("command record % X", rec)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no IND$FILE command")
	}
	var got []byte
	for done := false; !done; {
		m := nextFT(t, ch)
		switch m.Kind {
		case "begin":
			if m.FileName != "MY.DATA.txt" {
				t.Errorf("file name %q", m.FileName)
			}
		case "chunk":
			b, _ := base64.StdEncoding.DecodeString(m.Data)
			got = append(got, b...)
		case "complete":
			if !m.Success {
				t.Fatalf("transfer failed: %s", m.Message)
			}
			done = true
		}
	}
	if string(got) != "HI\n" {
		t.Errorf("downloaded %q, want %q", got, "HI\n")
	}
	if cl.Transfer() != nil {
		t.Error("transfer still attached")
	}
}

// TestFTStartWithoutHost: ft_start before a connection fails at once.
func TestFTStartWithoutHost(t *testing.T) {
	send, ch := collect()
	ftMessage(clientMsg{Type: "ft_start", ftClientMsg: ftClientMsg{HostFile: "X"}}, nil, send)
	if m := nextFT(t, ch); m.Kind != "complete" || m.Success || !strings.Contains(m.Message, "connect") {
		t.Errorf("got %+v", m)
	}
}

// TestFTThroughWebSocket: the whole path, with the terminal's firmware
// running and its control unit reading the screen while the transfer
// writes it: ft_start over the WebSocket, a CUT download from the host,
// the "ft" messages back.
func TestFTThroughWebSocket(t *testing.T) {
	if testing.Short() {
		t.Skip("real-time end-to-end test")
	}
	if _, err := os.Stat("../../ibm3483ROM.bin"); err != nil {
		t.Skip("ibm3483ROM.bin not found")
	}
	cmd := make(chan []byte, 1)
	host, port, _ := net.SplitHostPort(cutHost(t, cmd))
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
	ws.WriteJSON(clientMsg{Type: "connect", Host: host, Port: port})
	waitScreen(t, msgs, "READY", func(m serverMsg) bool {
		return len(m.Lines) > 0 && strings.HasPrefix(m.Lines[0], "READY")
	})
	ws.WriteJSON(clientMsg{Type: "ft_start", ftClientMsg: ftClientMsg{HostFile: "MY.DATA",
		ASCII: true, CR: true, Remap: true}})
	var got []byte
	deadline := time.After(10 * time.Second)
	for done := false; !done; {
		select {
		case m := <-msgs:
			if m.Type != "ft" || m.FT == nil {
				continue
			}
			switch m.FT.Kind {
			case "chunk":
				b, _ := base64.StdEncoding.DecodeString(m.FT.Data)
				got = append(got, b...)
			case "complete":
				if !m.FT.Success {
					t.Fatalf("transfer failed: %s", m.FT.Message)
				}
				done = true
			}
		case <-deadline:
			t.Fatal("transfer did not complete")
		}
	}
	if string(got) != "HI\n" {
		t.Errorf("downloaded %q", got)
	}
	powerOffMsgs(ws, msgs)
}
