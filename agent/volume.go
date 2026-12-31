package main

import (
	"encoding/json"
	"log"
	"sync"

	"github.com/pion/webrtc/v4"
)

// volumeState carries out the phone's volume requests away from the control
// channel, so a slow audio driver can't hold up clicks. While one is running,
// newer ones merge: only the slider's latest position matters.
type volumeState struct {
	mu   sync.Mutex
	set  *float64
	mute *bool
	busy bool // a worker is running
	ask  bool // something to do
}

// request sets the volume and mute where given, then tells the phone what they
// are. With neither it only tells.
func (v *volumeState) request(dc *webrtc.DataChannel, set *float64, mute *bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if set != nil {
		v.set = set
	}
	if mute != nil {
		v.mute = mute
	}
	v.ask = true
	if !v.busy {
		v.busy = true
		go v.work(dc)
	}
}

func (v *volumeState) work(dc *webrtc.DataChannel) {
	for {
		v.mu.Lock()
		if !v.ask {
			v.busy = false
			v.mu.Unlock()
			return
		}
		set, mute := v.set, v.mute
		v.set, v.mute, v.ask = nil, nil, false
		v.mu.Unlock()
		level, muted, err := changeVolume(set, mute)
		if err != nil {
			log.Printf("volume: %v", err)
		}
		b, _ := json.Marshal(map[string]any{"t": "vol", "ok": err == nil, "x": level, "d": muted})
		dc.SendText(string(b))
	}
}
