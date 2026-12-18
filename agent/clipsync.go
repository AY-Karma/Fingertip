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
	"time"

	"github.com/pion/webrtc/v4"
)

const clipChunk = 4000

func (s *session) clipLoop() {
	last := clipSeq()
	t := time.NewTicker(400 * time.Millisecond)
	defer t.Stop()
	id := 0
	for range t.C {
		s.mu.Lock()
		closed, dc, own := s.closed, s.dc, s.clipOwnSeq
		s.mu.Unlock()
		if closed {
			return
		}
		seq := clipSeq()
		if seq == last {
			continue
		}
		last = seq
		if seq == own || dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
			continue // our own write of the phone's text, or nowhere to send it
		}
		txt, ok := readClipboardText()
		if !ok || txt == "" {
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
			if dc.SendText(string(b)) != nil {
				break
			}
		}
	}
}

func (s *session) onClipChunk(m ctlMsg) {
	s.mu.Lock()
	if m.I == 0 {
		s.clipID, s.clipParts = m.ID, nil
	}
	if m.ID != s.clipID || m.I != len(s.clipParts) || m.N > maxClipChars/clipChunk+1 {
		s.clipParts = nil // out of order or too big: drop it
		s.mu.Unlock()
		return
	}
	s.clipParts = append(s.clipParts, m.S)
	if len(s.clipParts) < m.N {
		s.mu.Unlock()
		return
	}
	txt := strings.Join(s.clipParts, "")
	s.clipParts = nil
	s.mu.Unlock()

	if err := writeClipboardText(txt); err != nil {
		log.Printf("[s%d] clipboard: %v", s.id, err)
		return
	}
	s.mu.Lock()
	s.clipOwnSeq = clipSeq() // don't echo it back to the phone
	s.mu.Unlock()
	if m.Pst {
		s.in.combo([]uint16{vkControl}, 0, "v")
	}
}
