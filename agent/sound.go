package main

// The PC's sound on the phone.
//
// Windows hands over what it plays (sound_windows.go). It goes out in packets of
// 10 ms (soundcode.go) on a data channel of its own, and the phone plays them with
// a small buffer of its own (web/player.js). All of that runs only while the phone
// wants to hear the PC.
//
// It isn't a WebRTC sound track on purpose. Browsers buffer those as long as they
// like, an iPhone up to 1.5 s here, and a page can't limit that. The picture and the
// pointer never wait for the sound: it's the sound that has to keep up.

import (
	"encoding/json"
	"log"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
)

const (
	soundRate   = 48000
	soundAlign  = 4                          // bytes per sample: stereo, 16 bit
	soundTicks  = soundRate / 100            // samples in one packet: 10 ms, as Windows hands them over
	soundBytes  = soundTicks * soundAlign    // the same in bytes, before coding
	quietFor    = soundRate * soundAlign / 2 // bytes of pure silence before sending stops: half a second
	soundQueue  = 30 * soundPacket           // bytes on the way to the phone, at most
	soundTries  = 5                          // starts in a row that fail before giving up
	soundStable = 10 * time.Second
)

// Where the sound plays.
const (
	onPC    = "pc" // the phone gets none: nothing runs
	onPhone = "phone"
	onBoth  = "both"
)

// soundState carries out the phone's choice away from the control channel, so a
// slow audio driver or program start can't hold up clicks.
type soundState struct {
	out soundSender // one for the whole connection, so packet numbers never start again

	askMu  sync.Mutex // the phone's newest choice, while an earlier one is carried out
	asked  string
	asking bool

	mu       sync.Mutex
	want     string
	stop     chan struct{} // ends the running capture; nil: none runs
	done     chan struct{} // closed once it has ended
	ended    bool          // for good
	device   string        // the output being listened to now
	silenced []string      // outputs muted here, to unmute again

	// Set by tests, which must leave the PC's sound alone.
	capture func(stop <-chan struct{}, opened func(string), got func([]byte)) error
	mute    func(id string, mute bool) (bool, error)
}

// request is set without waiting for it. Of several choices the newest counts.
func (a *soundState) request(where string, tell func(error)) {
	a.askMu.Lock()
	defer a.askMu.Unlock()
	a.asked = where
	if a.asking || where == "" {
		return
	}
	a.asking = true
	go func() {
		for {
			a.askMu.Lock()
			next := a.asked
			a.asked = ""
			a.asking = next != ""
			a.askMu.Unlock()
			if next == "" {
				return
			}
			a.set(next, tell)
		}
	}()
}

// set chooses where the sound plays. tell hears about it if that fails.
func (a *soundState) set(where string, tell func(error)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ended || (where != onPC && where != onPhone && where != onBoth) {
		return
	}
	a.want = where
	if where == onPC {
		if a.stop != nil {
			close(a.stop)
			a.stop = nil
		}
		a.unmuteLocked()
		return
	}
	if where == onPhone {
		a.silenceLocked()
	} else {
		a.unmuteLocked()
	}
	if a.stop == nil {
		before := a.done
		a.stop, a.done = make(chan struct{}), make(chan struct{})
		go a.run(before, a.stop, a.done, tell)
	}
}

// end stops the sound for good and lets the PC play again. It returns once that
// is done, because Fingertip may be quitting.
func (a *soundState) end() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ended, a.want = true, onPC
	if a.stop != nil {
		close(a.stop)
		a.stop = nil
	}
	a.unmuteLocked()
}

func (a *soundState) muter() func(string, bool) (bool, error) {
	if a.mute != nil {
		return a.mute
	}
	return muteOutput
}

// silenceLocked mutes the PC's output. What the phone gets isn't affected by it.
func (a *soundState) silenceLocked() {
	if a.device == "" || slices.Contains(a.silenced, a.device) {
		return
	}
	// Written down first: if Fingertip is killed, the next start unmutes the PC.
	ours := muted.take(append(slices.Clone(a.silenced), a.device), a.device)
	changed, err := a.muter()(a.device, true)
	if err != nil {
		log.Printf("sound: can't mute the PC: %v", err)
	}
	if changed || ours { // one that the user muted stays muted afterwards
		a.silenced = append(a.silenced, a.device)
	} else {
		muted.take(a.silenced, "")
	}
}

func (a *soundState) unmuteLocked() {
	if len(a.silenced) == 0 {
		return
	}
	muted.release(a.silenced, a.muter())
	a.silenced = nil
}

// silencedFile lists the outputs that Fingertip muted, while it has any muted.
// Empty: not kept (tests).
var silencedFile string

const (
	unmuteEvery = 10 * time.Second
	unmuteTries = 360 // an hour; after that only a start of Fingertip tries again
)

// mutedOutputs knows every output that Fingertip muted. One that is unplugged
// can't be unmuted, and comes back muted. So those are tried again until it works.
type mutedOutputs struct {
	mu      sync.Mutex
	now     []string // by the connected phone's choice
	left    []string // to be unmuted
	tries   int
	waiting bool
}

var muted mutedOutputs

// take notes what the connected phone has muted. ours says whether id was still
// muted from before.
func (m *mutedOutputs) take(now []string, id string) (ours bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := slices.Index(m.left, id); i >= 0 {
		m.left, ours = slices.Delete(m.left, i, i+1), true
	}
	m.now = slices.Clone(now)
	m.saveLocked()
	return ours
}

// release unmutes, later if it can't be done now.
func (m *mutedOutputs) release(ids []string, mute func(string, bool) (bool, error)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.now, m.tries = nil, 0
	for _, id := range ids {
		if !slices.Contains(m.left, id) {
			m.left = append(m.left, id)
		}
	}
	m.unmuteLocked(mute)
}

func (m *mutedOutputs) unmuteLocked(mute func(string, bool) (bool, error)) {
	m.left = slices.DeleteFunc(m.left, func(id string) bool {
		_, err := mute(id, false)
		if err != nil && m.tries == 0 {
			log.Printf("sound: can't unmute an output now, trying again later: %v", err)
		}
		return err == nil
	})
	m.saveLocked()
	if m.tries++; len(m.left) == 0 || m.waiting || m.tries > unmuteTries {
		return
	}
	m.waiting = true
	time.AfterFunc(unmuteEvery, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.waiting = false
		if len(m.left) > 0 {
			m.unmuteLocked(mute)
		}
	})
}

func (m *mutedOutputs) saveLocked() {
	if silencedFile == "" {
		return
	}
	ids := slices.Concat(m.now, m.left)
	if len(ids) == 0 {
		os.Remove(silencedFile)
		return
	}
	b, _ := json.Marshal(ids)
	if err := os.WriteFile(silencedFile, b, 0o600); err != nil {
		log.Printf("sound: %v", err)
	}
}

// unmuteLeftovers puts right what a copy that was killed left muted.
func unmuteLeftovers(mute func(string, bool) (bool, error)) {
	b, err := os.ReadFile(silencedFile)
	if err != nil {
		return
	}
	var ids []string
	json.Unmarshal(b, &ids)
	muted.release(ids, mute)
}

// run keeps the sound going until stop closes: a new capture when the PC plays
// through another device.
func (a *soundState) run(before, stop, done chan struct{}, tell func(error)) {
	defer close(done)
	if before != nil {
		<-before // the last one still uses a.out
	}
	capture := captureSound
	if a.capture != nil {
		capture = a.capture
	}
	for fails := 0; ; {
		began := time.Now()
		err := capture(stop, a.opened, a.out.add)
		a.out.add(nil)
		a.mu.Lock()
		a.device = "" // the next one mutes the PC once it runs
		a.mu.Unlock()
		select {
		case <-stop:
			return
		default:
		}
		if time.Since(began) > soundStable {
			fails = 0
		}
		if fails++; fails >= soundTries {
			log.Printf("sound stopped: %v", err)
			a.mu.Lock()
			mine := a.stop == stop
			if mine {
				a.stop, a.want = nil, onPC
				a.unmuteLocked()
			}
			a.mu.Unlock()
			if mine {
				tell(err)
			}
			return
		} else if fails > 1 { // better on the PC than nowhere
			a.mu.Lock()
			a.unmuteLocked()
			a.mu.Unlock()
		}
		select {
		case <-stop:
			return
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// opened notes the output device, and mutes it if only the phone should play.
func (a *soundState) opened(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.device = id
	if a.want == onPhone {
		a.silenceLocked()
	}
}

// soundLink is the phone's data channel for sound. It resends nothing and keeps no
// order: sound that is late is no use.
type soundLink interface {
	Send([]byte) error
	BufferedAmount() uint64
	ReadyState() webrtc.DataChannelState
}

// soundSender cuts the sound into packets. Long silence isn't sent: many programs
// keep playing it, and it would take Wi-Fi for nothing.
type soundSender struct {
	link  atomic.Pointer[soundLink] // nil until the phone has opened it
	code  *soundCoder
	num   uint32
	sound uint16 // counts sounds; the phone doesn't take the silence between two for a gap
	on    bool   // in the middle of one
	quiet int    // bytes of silence in a row
	part  []byte // the packet being filled
}

// add takes what the PC plays. nil: nothing has played for a moment.
func (o *soundSender) add(pcm []byte) {
	silent := true
	for _, b := range pcm {
		if b != 0 {
			silent = false
			break
		}
	}
	if o.quiet += len(pcm); !silent {
		o.quiet = 0
	}
	if pcm == nil || (silent && (!o.on || o.quiet > quietFor)) {
		if o.on && len(o.part) > 0 { // or it would wait for the next sound
			o.send(append(o.part, make([]byte, soundBytes-len(o.part))...))
		}
		o.on, o.part = false, o.part[:0]
		return
	}
	if !o.on {
		o.on = true
		o.sound++
		o.code = newSoundCoder()
	}
	for len(pcm) > 0 {
		n := min(len(pcm), soundBytes-len(o.part))
		o.part, pcm = append(o.part, pcm[:n]...), pcm[n:]
		if len(o.part) == soundBytes {
			o.send(o.part)
			o.part = o.part[:0]
		}
	}
}

func (o *soundSender) send(pcm []byte) {
	o.num++
	b := o.code.packet(o.num, o.sound, pcm)
	// What waits while the Wi-Fi is stuck would only come late.
	if l := o.link.Load(); l != nil && (*l).ReadyState() == webrtc.DataChannelStateOpen && (*l).BufferedAmount() < soundQueue {
		(*l).Send(b)
	}
}

// tellSound says that the sound couldn't be played, so the phone's buttons are right.
func (s *session) tellSound(err error) {
	s.mu.Lock()
	dc := s.dc
	s.mu.Unlock()
	if dc != nil {
		b, _ := json.Marshal(map[string]any{"t": "sound", "ok": false, "s": err.Error()})
		dc.SendText(string(b))
	}
}
