package main

// Clipboard sync between the PC and the phone (plain text only).
//
// PC -> phone: anything copied on the PC while the phone is connected is sent
// to it. (What was already on the clipboard before connecting is not, so it
// can't overwrite something you just copied on the phone.)
// Phone -> PC: the phone sends text, which goes on the PC clipboard and is
// optionally pasted with Ctrl+V.
//
// Text travels in chunks of 4000 characters to stay well under data channel
// message limits.

import (
	"encoding/json"
	"log"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/pion/webrtc/v4"
)

const (
	clipChunk  = 4000
	clipTries  = 5        // looks at a clipboard another app keeps open
	clipUnsent = 64 << 10 // bytes of clipboard text that may wait to go out
)

// clipMu is held while the phone's text goes on the clipboard, so clipLoop can't
// see the new clipboard before clipOwnSeq says whose it is, and send it back.
var clipMu sync.Mutex

func (s *session) clipLoop() {
	last := clipSeq()
	t := time.NewTicker(400 * time.Millisecond)
	defer t.Stop()
	id, tries := 0, 0
	for range t.C {
		clipMu.Lock()
		seq := clipSeq()
		s.mu.Lock()
		closed, dc, own := s.closed, s.dc, s.clipOwnSeq
		s.mu.Unlock()
		clipMu.Unlock()
		if closed {
			return
		}
		if seq == own {
			last = seq // our own write of the phone's text
		}
		if seq == last || dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
			continue // nothing new, or nowhere to send it yet
		}
		txt, ok := readClipboardText()
		if tries++; !ok && tries < clipTries {
			continue // look again at the next tick
		}
		last, tries = seq, 0
		clipMu.Lock()
		s.mu.Lock()
		phones := s.clipOwnSeq != own
		s.mu.Unlock()
		clipMu.Unlock()
		if txt == "" && !phones && hasCopiedFiles() {
			dc.SendText(`{"t":"files"}`) // the phone can get them (files.go)
		}
		if txt == "" || phones { // no text, or the phone's text arrived just now
			continue
		}
		r := []rune(txt)
		if len(r) > maxClipChars {
			log.Printf("[s%d] clipboard too large to send to the phone (%d characters)", s.id, len(r))
			continue
		}
		id++
		n := (len(r) + clipChunk - 1) / clipChunk
		for i := 0; i < n; i++ {
			b, _ := json.Marshal(map[string]any{"t": "clip", "id": id, "i": i, "n": n,
				"s": string(r[i*clipChunk : min(len(r), (i+1)*clipChunk)])})
			if !s.waitToSend(dc) || dc.SendText(string(b)) != nil {
				break
			}
		}
	}
}

// waitToSend holds back the rest of a large clipboard while the link is behind.
// Answers to pings and the cursor position use the same channel and would have
// to wait for all of it.
func (s *session) waitToSend(dc *webrtc.DataChannel) bool {
	for dc.BufferedAmount() > clipUnsent {
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if closed || dc.ReadyState() != webrtc.DataChannelStateOpen {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

// addClipChunk collects the phone's text, and returns it once it's complete.
func (s *session) addClipChunk(m ctlMsg) (txt string, done bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.I == 0 {
		s.clipID, s.clipParts = m.ID, nil
	}
	if m.ID != s.clipID || m.I != len(s.clipParts) || m.N < 1 || m.N > maxClipChars/clipChunk ||
		utf8.RuneCountInString(m.S) > clipChunk {
		s.clipParts = nil // out of order or too big: drop it
		return "", false
	}
	s.clipParts = append(s.clipParts, m.S)
	if len(s.clipParts) < m.N {
		return "", false
	}
	txt = strings.Join(s.clipParts, "")
	s.clipParts = nil
	return txt, true
}

func (s *session) onClipChunk(m ctlMsg) {
	txt, done := s.addClipChunk(m)
	if !done {
		return
	}
	clipMu.Lock()
	err := writeClipboardText(txt)
	if err == nil {
		seq := clipSeq()
		s.mu.Lock()
		s.clipOwnSeq = seq // don't echo it back to the phone
		s.mu.Unlock()
	}
	clipMu.Unlock()
	if err != nil {
		log.Printf("[s%d] clipboard: %v", s.id, err)
		return
	}
	if m.Pst {
		s.in.combo([]uint16{vkControl}, 0, "v")
	}
}
