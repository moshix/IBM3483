// Copyright 2026 by moshix. All rights reserved.

package web

// ft.go carries IND$FILE file transfers between the browser and the host
// session (the engine is tn3270's, ported from ../tsu's web3270, and so is
// this message protocol, with the server's messages under "ft"):
//
//	browser -> server  ft_start         the transfer's options
//	                   ft_upload_chunk  a slice of the file to upload
//	                   ft_cancel        abort at the host (force: at once)
//	server -> browser  {type:"ft", ft:{kind: ...}}
//	                   want      send up to bytes more of the upload
//	                   begin     a download starts (fileName)
//	                   chunk     downloaded data (base64), in order
//	                   end       the download is over (success: keep it)
//	                   progress  bytes so far
//	                   complete  the verdict and message (79 columns)
//
// Downloads and uploads are streamed: memory stays bounded whatever the
// file's size.

import (
	"encoding/base64"
	"strings"
	"sync"
	"time"

	"ibm3483/internal/tn3270"
)

// ftClientMsg holds the file transfer fields of a browser message
// (embedded in clientMsg).
type ftClientMsg struct {
	Direction      string `json:"direction,omitempty"` // "send" or "receive"
	HostFile       string `json:"hostFile,omitempty"`
	HostType       string `json:"hostType,omitempty"` // "tso", "vm", "cics"
	ASCII          bool   `json:"ascii,omitempty"`
	CR             bool   `json:"cr,omitempty"`
	Remap          bool   `json:"remap,omitempty"`
	Append         bool   `json:"append,omitempty"`
	RecFm          string `json:"recfm,omitempty"` // "default", "fixed", "variable", "undefined"
	LRECL          int    `json:"lrecl,omitempty"`
	BlkSize        int    `json:"blksize,omitempty"`
	Units          string `json:"units,omitempty"` // "default", "tracks", "cylinders", "avblock"
	PrimarySpace   int    `json:"primarySpace,omitempty"`
	SecondarySpace int    `json:"secondarySpace,omitempty"`
	Avblock        int    `json:"avblock,omitempty"`
	BufferSize     int    `json:"bufferSize,omitempty"`
	// ft_upload_chunk: a base64 slice of the file; ChunkEOF marks the last
	ChunkData string `json:"chunkData,omitempty"`
	ChunkEOF  bool   `json:"chunkEOF,omitempty"`
	// ft_cancel: Force ends the transfer at once instead of aborting it
	// at the host's next request
	Force bool `json:"force,omitempty"`
}

// ftServerMsg is a file transfer message to the browser (serverMsg.FT).
type ftServerMsg struct {
	Kind      string `json:"kind"` // see the table at the top
	Bytes     int64  `json:"bytes,omitempty"`
	Direction string `json:"direction,omitempty"` // "send" or "receive"
	Success   bool   `json:"success,omitempty"`
	Message   string `json:"message,omitempty"`
	FileName  string `json:"fileName,omitempty"`
	Data      string `json:"data,omitempty"`
}

// ftConfig turns the browser's options into the engine's.
func ftConfig(m ftClientMsg) tn3270.FTConfig {
	cfg := tn3270.FTConfig{
		HostFilename:   m.HostFile,
		ASCII:          m.ASCII,
		CR:             m.CR,
		Remap:          m.Remap,
		Append:         m.Append,
		LRECL:          m.LRECL,
		BlkSize:        m.BlkSize,
		PrimarySpace:   m.PrimarySpace,
		SecondarySpace: m.SecondarySpace,
		Avblock:        m.Avblock,
		DFTBufferSize:  m.BufferSize,
	}
	if strings.EqualFold(m.Direction, "send") {
		cfg.Direction = tn3270.FTSend
	}
	switch strings.ToLower(m.HostType) {
	case "vm":
		cfg.HostType = tn3270.HostVM
	case "cics":
		cfg.HostType = tn3270.HostCICS
	}
	switch strings.ToLower(m.RecFm) {
	case "fixed":
		cfg.RecFm = tn3270.RecFmFixed
	case "variable":
		cfg.RecFm = tn3270.RecFmVariable
	case "undefined":
		cfg.RecFm = tn3270.RecFmUndefined
	}
	switch strings.ToLower(m.Units) {
	case "tracks":
		cfg.Units = tn3270.UnitsTracks
	case "cylinders":
		cfg.Units = tn3270.UnitsCylinders
	case "avblock":
		cfg.Units = tn3270.UnitsAvblock
	}
	return cfg
}

// ftChunkBytes is how much downloaded data goes into one message: DFT
// and CUT records are small, a message each would cost base64 and JSON
// overhead per record.
const ftChunkBytes = 256 * 1024

// ftProgressInterval throttles progress messages (a record can be a few
// hundred bytes; ten updates a second are more than anyone reads).
const ftProgressInterval = 100 * time.Millisecond

// ftEvents implements tn3270.FTEvents for one transfer: it streams the
// download to the browser and forwards upload requests. Messages go
// through the connection's single writer (send blocks while the browser
// is behind, which is the backpressure that bounds memory).
type ftEvents struct {
	send     func(serverMsg)
	fileName string // the suggested name of a download

	mu           sync.Mutex
	buf          []byte // downloaded bytes not yet sent
	begun        bool   // "begin" was sent
	ended        bool   // OnComplete ran: nothing more is sent
	lastProgress time.Time
}

func newFTEvents(send func(serverMsg), cfg tn3270.FTConfig) *ftEvents {
	name := downloadFileName(cfg.HostFilename)
	if cfg.ASCII {
		name += ".txt"
	}
	return &ftEvents{send: send, fileName: name}
}

func (e *ftEvents) msg(m ftServerMsg) { e.send(serverMsg{Type: "ft", FT: &m}) }

func (e *ftEvents) OnProgress(n int64, dir tn3270.FTDirection) {
	e.mu.Lock()
	now := time.Now()
	if e.ended || now.Sub(e.lastProgress) < ftProgressInterval {
		e.mu.Unlock()
		return
	}
	e.lastProgress = now
	e.mu.Unlock()
	d := "receive"
	if dir == tn3270.FTSend {
		d = "send"
	}
	e.msg(ftServerMsg{Kind: "progress", Bytes: n, Direction: d})
}

func (e *ftEvents) OnDownloadData(data []byte) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ended {
		return
	}
	if !e.begun {
		e.begun = true
		e.msg(ftServerMsg{Kind: "begin", FileName: e.fileName})
	}
	e.buf = append(e.buf, data...)
	if len(e.buf) >= ftChunkBytes {
		e.flushLocked()
	}
}

// flushLocked sends the pending bytes as one chunk; e.mu is held.
func (e *ftEvents) flushLocked() {
	if len(e.buf) == 0 {
		return
	}
	e.msg(ftServerMsg{Kind: "chunk", Data: base64.StdEncoding.EncodeToString(e.buf)})
	e.buf = e.buf[:0]
}

func (e *ftEvents) OnUploadWant(n int) {
	e.mu.Lock()
	ended := e.ended
	e.mu.Unlock()
	if !ended {
		e.msg(ftServerMsg{Kind: "want", Bytes: int64(n)})
	}
}

// OnComplete ends the download stream first (a failed transfer tells the
// browser to discard what it has), then reports the verdict.
func (e *ftEvents) OnComplete(ok bool, message string, n int64) {
	e.mu.Lock()
	if e.ended {
		e.mu.Unlock()
		return
	}
	e.ended = true
	if e.begun {
		if ok {
			e.flushLocked()
		}
		e.buf = nil
		e.msg(ftServerMsg{Kind: "end", Success: ok})
	}
	e.mu.Unlock()
	e.msg(ftServerMsg{Kind: "complete", Success: ok, Message: fit79(message), Bytes: n})
}

// downloadFileName turns a host dataset name into a file name a browser
// can save: separators, blanks (VM's "PROFILE EXEC A") and characters
// illegal on common file systems become underscores. As in ../tsu.
func downloadFileName(host string) string {
	name := strings.Map(func(r rune) rune {
		switch {
		case strings.ContainsRune(`/\:*?"<>| `, r):
			return '_'
		case r < 0x20 || r == 0x7F:
			return -1
		}
		return r
	}, host)
	name = strings.Trim(name, "._")
	if len(name) > 100 {
		name = name[:100]
	}
	if name == "" {
		name = "download.bin"
	}
	return name
}

// ftMessage handles a browser's file transfer message for the host
// session cl (nil when not connected).
func ftMessage(m clientMsg, cl *tn3270.Client, send func(serverMsg)) {
	switch m.Type {
	case "ft_start":
		cfg := ftConfig(m.ftClientMsg)
		ev := newFTEvents(send, cfg)
		if cl == nil {
			ev.OnComplete(false, "Transfer failed: connect to a host first", 0)
			return
		}
		if _, err := cl.StartTransfer(cfg, ev); err != nil {
			ev.OnComplete(false, "Transfer failed: "+err.Error(), 0)
		}
	case "ft_upload_chunk":
		ft := transferOf(cl)
		if ft == nil {
			return // a late chunk of a cancelled transfer
		}
		data, err := base64.StdEncoding.DecodeString(m.ChunkData)
		if err != nil {
			ft.Abort("Transfer failed: invalid upload data")
			return
		}
		ft.AddSendData(data, m.ChunkEOF)
	case "ft_cancel":
		if ft := transferOf(cl); ft != nil {
			if m.Force {
				ft.Abort("Transfer cancelled")
			} else {
				ft.Cancel()
			}
		}
	}
}

func transferOf(cl *tn3270.Client) *tn3270.FTSession {
	if cl == nil {
		return nil
	}
	return cl.Transfer()
}
