package main

// The PC's sound on the phone.
//
// Windows hands over what it plays (sound_windows.go), a small FFmpeg turns it
// into Opus, and it goes out as a second WebRTC track. All of that runs only while
// the phone wants to hear the PC. The track is always part of the connection,
// because adding one later takes a new handshake, but an unused one sends nothing.
//
// It's a media stream of its own on purpose. Browsers hold back the picture to
// keep a stream's sound and picture in step, and Fingertip's picture never waits.

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

const (
	soundRate   = 48000
	soundAlign  = 4                             // bytes per sample: stereo, 16 bit
	soundFrame  = 20                            // ms in one packet; shorter ones would take more turns on the Wi-Fi
	soundTicks  = soundRate / 1000 * soundFrame // samples in one packet
	soundKbps   = 128
	quietFor    = soundRate * soundAlign / 2 // bytes of pure silence before sending stops: half a second
	soundTries  = 5                          // starts in a row that fail before giving up
	soundStable = 10 * time.Second
	soundStart  = 5 * time.Second // FFmpeg's first packet takes longer: it hangs
	soundHang   = 2 * time.Second // and so does one that takes no sound for this long
)

// Where the sound plays.
const (
	onPC    = "pc" // the phone gets none: nothing runs
	onPhone = "phone"
	onBoth  = "both"
)

var (
	errNoSoundTrack = errors.New("the phone's browser takes no sound")
	errSoundStopped = errors.New("stopped")
)

// soundState carries out the phone's choice away from the control channel, so a
// slow audio driver or program start can't hold up clicks.
type soundState struct {
	track *webrtc.TrackLocalStaticRTP // nil: this phone can't play it

	askMu  sync.Mutex // the phone's newest choice, while an earlier one is carried out
	asked  string
	asking bool

	mu       sync.Mutex
	want     string
	stop     chan struct{} // ends the running capture; nil: none runs
	done     chan struct{} // closed once it has ended
	ended    bool          // for good
	device   string        // the output being listened to now
	out      *soundSender  // one for the whole connection: the phone drops packet numbers it has had
	silenced []string      // outputs muted here, to unmute again

	// Set by tests, which must leave the PC's sound alone.
	capture func(stop <-chan struct{}, opened func(string), got func([]byte)) error
	mute    func(id string, mute bool) (bool, error)
}

// addSoundTrack answers the phone's offer to play sound. It comes after the offer
// was read, so a phone that didn't ask for sound gets the same answer as before.
func addSoundTrack(pc *webrtc.PeerConnection, offer webrtc.SessionDescription) *webrtc.TrackLocalStaticRTP {
	if !strings.Contains(offer.SDP, "m=audio") {
		return nil
	}
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: soundRate, Channels: 2}, "sound", "fingertip-sound")
	if err != nil {
		return nil
	}
	sender, err := pc.AddTrack(track)
	if err != nil {
		log.Printf("sound: %v", err)
		return nil
	}
	go func() {
		for b := make([]byte, 1500); ; {
			if _, _, err := sender.Read(b); err != nil {
				return
			}
		}
	}()
	return track
}

// request is set without waiting for it. Of several choices the newest counts.
func (a *soundState) request(ff, where string, tell func(error)) {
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
			a.set(ff, next, tell)
		}
	}()
}

// set chooses where the sound plays. tell hears about it if that fails.
func (a *soundState) set(ff, where string, tell func(error)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ended || (where != onPC && where != onPhone && where != onBoth) {
		return
	}
	if where != onPC && a.track == nil {
		go tell(errNoSoundTrack)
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
		if a.out == nil {
			a.out = &soundSender{track: a.track}
		}
		before := a.done
		a.stop, a.done = make(chan struct{}), make(chan struct{})
		go a.run(ff, before, a.stop, a.done, tell)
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
// through another device, a new FFmpeg if that one ends.
func (a *soundState) run(ff string, before, stop, done chan struct{}, tell func(error)) {
	defer close(done)
	if before != nil {
		<-before // the last one still uses a.out
	}
	for fails := 0; ; {
		began := time.Now()
		err := a.stream(ff, stop, a.out)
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

// soundArgs: FFmpeg reads raw samples in blocks of 85 ms. As a WAV file they can be
// given in blocks of one packet.
func soundArgs() []string {
	return []string{"-hide_banner", "-loglevel", "error", "-nostats",
		"-probesize", "32", "-analyzeduration", "0", "-fflags", "nobuffer",
		"-f", "wav", "-ignore_length", "1", "-max_size", fmt.Sprint(soundTicks * soundAlign), "-i", "pipe:0",
		"-c:a", "libopus", "-b:a", fmt.Sprintf("%dk", soundKbps), "-application", "lowdelay", "-frame_duration", fmt.Sprint(soundFrame),
		"-flush_packets", "1", "-flvflags", "no_duration_filesize", "-f", "flv", "pipe:1"}
}

func wavHead() []byte {
	b := append([]byte("RIFF\xff\xff\xff\xffWAVEfmt "), 16, 0, 0, 0, 1, 0, 2, 0)
	b = binary.LittleEndian.AppendUint32(b, soundRate)
	b = binary.LittleEndian.AppendUint32(b, soundRate*soundAlign)
	return append(b, soundAlign, 0, 16, 0, 'd', 'a', 't', 'a', 0xff, 0xff, 0xff, 0xff)
}

func (a *soundState) stream(ff string, stop <-chan struct{}, out *soundSender) error {
	starting.RLock()
	cmd, in, stdout, err := startFFmpeg(ff, soundArgs(), true, &prefixWriter{p: "[sound ffmpeg] "})
	starting.RUnlock()
	if err != nil {
		return err
	}
	var once sync.Once
	kill := func() { once.Do(func() { cmd.Process.Kill() }) }
	read := make(chan error, 1)
	first := make(chan struct{})
	var warm atomic.Int64 // packets of silence that only got FFmpeg going
	warm.Store(math.MaxInt64)
	go func() {
		n := int64(0)
		err := pumpOpus(stdout, func(frame []byte) {
			if n++; n == 1 {
				close(first)
			}
			if n == 1 || n > warm.Load() { // one of the silent ones wakes the phone's player; more would count as a delay to keep
				out.send(frame, time.Now())
			}
		})
		kill()
		cmd.Wait()
		read <- err
	}()
	over := make(chan struct{})
	defer close(over)
	go func() { // a write to an FFmpeg that hangs would never return
		select {
		case <-stop:
			kill()
		case <-over:
		}
	}()
	defer func() { kill(); <-read }()
	// FFmpeg gives nothing until it has read about 0.4 s. It gets silence for that,
	// because real sound would come out late.
	if _, err := in.Write(wavHead()); err != nil {
		return ffmpegEnded(err)
	}
	slow := time.AfterFunc(soundStart, kill)
	defer slow.Stop()
	silent := int64(0)
	for warming := true; warming; {
		if _, err := in.Write(soundPad[:]); err != nil {
			return ffmpegEnded(err)
		}
		silent++
		select {
		case <-first:
			warming = false
		case <-stop:
			return errSoundStopped
		case err := <-read:
			read <- err
			return ffmpegEnded(err)
		case <-time.After(5 * time.Millisecond):
		}
	}
	slow.Stop()
	warm.Store(silent)

	capture := captureSound
	if a.capture != nil {
		capture = a.capture
	}
	quit := make(chan struct{})
	var werr error
	feed := feeder{w: &hangGuard{w: in, t: time.AfterFunc(soundHang, kill)}}
	fail := sync.OnceFunc(func() { close(quit) })
	go func() {
		select {
		case <-stop:
		case <-over:
		}
		fail()
	}()
	err = capture(quit, a.opened, func(pcm []byte) {
		if werr == nil {
			if werr = feed.add(pcm); werr != nil {
				fail()
			}
		}
	})
	if werr != nil {
		return ffmpegEnded(werr)
	}
	return err
}

// hangGuard ends an FFmpeg that stops reading. The write to it would never return.
type hangGuard struct {
	w io.Writer
	t *time.Timer
}

func (g *hangGuard) Write(b []byte) (int, error) {
	g.t.Reset(soundHang)
	defer g.t.Stop()
	return g.w.Write(b)
}

func ffmpegEnded(err error) error { return fmt.Errorf("the sound encoder ended: %w", err) }

// opened notes the output device, and mutes it if only the phone should play.
func (a *soundState) opened(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.device = id
	if a.want == onPhone {
		a.silenceLocked()
	}
}

// feeder passes the sound on to FFmpeg, but not long silence: many programs keep
// playing it, and it would take processor time and Wi-Fi for nothing.
type feeder struct {
	w       io.Writer
	quiet   int // bytes of silence in a row
	partial int // bytes of the packet being filled
	ended   bool
}

var soundPad [soundTicks * soundAlign]byte

func (f *feeder) add(pcm []byte) error {
	silent := true
	for _, b := range pcm {
		if b != 0 {
			silent = false
			break
		}
	}
	if pcm != nil && !silent {
		f.quiet = 0
	} else if pcm != nil {
		if f.quiet >= quietFor {
			return nil
		}
		f.quiet += len(pcm)
	}
	if pcm == nil || f.quiet >= quietFor { // the end of a sound: fill up its last packet, or it would wait for the next sound
		if pcm == nil {
			f.quiet = quietFor
		}
		if f.ended {
			return nil
		}
		f.ended = true
		_, err := f.w.Write(soundPad[:(len(soundPad)-f.partial)%len(soundPad)])
		if f.partial = 0; err == nil {
			_, err = f.w.Write(soundPad[:]) // FFmpeg holds back one packet
		}
		return err
	}
	f.partial, f.ended = (f.partial+len(pcm))%len(soundPad), false
	_, err := f.w.Write(pcm)
	return err
}

// soundSender numbers and times the packets. After silence the time jumps ahead
// by as much as has passed, or the phone would take the new sound for late.
type soundSender struct {
	track interface{ WriteRTP(*rtp.Packet) error }
	seq   uint16
	ts    uint32
	last  time.Time
}

func (o *soundSender) send(frame []byte, now time.Time) {
	gap := now.Sub(o.last)
	resumed := o.last.IsZero() || gap > 200*time.Millisecond
	if !o.last.IsZero() {
		o.ts += soundTicks
		if resumed {
			o.ts += uint32(gap.Milliseconds()-soundFrame) * (soundRate / 1000)
		}
	}
	o.seq++
	o.last = now
	o.track.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, Marker: resumed, SequenceNumber: o.seq, Timestamp: o.ts}, Payload: frame})
}

// pumpOpus takes the Opus packets out of FFmpeg's FLV output.
func pumpOpus(r io.Reader, emit func([]byte)) error {
	br := bufio.NewReader(r)
	head := make([]byte, 13)
	if _, err := io.ReadFull(br, head); err != nil {
		return err
	}
	if string(head[:3]) != "FLV" {
		return fmt.Errorf("not FLV: %x", head)
	}
	for {
		if _, err := io.ReadFull(br, head[:11]); err != nil {
			return err
		}
		size := int(head[1])<<16 | int(head[2])<<8 | int(head[3])
		body := make([]byte, size+4) // + PreviousTagSize
		if _, err := io.ReadFull(br, body); err != nil {
			return err
		}
		// Enhanced FLV: 9 (by name), 1 (a coded frame), then the codec's name.
		if body = body[:size]; head[0]&0x1f == 8 && size > 5 && body[0] == 0x91 && string(body[1:5]) == "Opus" {
			emit(body[5:])
		}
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
