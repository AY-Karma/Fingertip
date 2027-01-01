package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// tone is ms of a 440 Hz note.
func tone(ms int, loud float64) []byte {
	var b []byte
	for i := range soundRate / 1000 * ms {
		v := uint16(int16(loud * 32767 * math.Sin(2*math.Pi*440*float64(i)/soundRate)))
		b = binary.LittleEndian.AppendUint16(binary.LittleEndian.AppendUint16(b, v), v)
	}
	return b
}

func needFFmpeg(t *testing.T) string {
	ff := findFFmpeg()
	if ff == "" {
		t.Skip("no ffmpeg here")
	}
	return ff
}

// Silence stops the flow after a moment, and every sound ends on a whole packet.
func TestSoundFeeder(t *testing.T) {
	var got bytes.Buffer
	f := feeder{w: &got}
	for range 7 {
		f.add(tone(10, 0.5)) // 70 ms: three and a half packets
	}
	f.add(nil)
	if got.Len() != 5*len(soundPad) { // and one more, to push out the last
		t.Errorf("after a sound: %d bytes, want 5 whole packets", got.Len())
	}
	f.add(nil)
	got.Reset()
	f.add(tone(10, 0.5))
	for range 1000 { // 10 s of a program playing silence
		f.add(make([]byte, 10*soundRate/1000*soundAlign))
	}
	if ms := got.Len() / (soundRate / 1000 * soundAlign); ms > 600 || got.Len()%len(soundPad) != 0 {
		t.Errorf("%d ms went out for 10 s of silence (%d bytes)", ms, got.Len())
	}
	got.Reset()
	f.add(tone(20, 0.5))
	if got.Len() != len(soundPad) {
		t.Error("sound after silence doesn't get through")
	}
}

type packets []*rtp.Packet

func (p *packets) WriteRTP(r *rtp.Packet) error { *p = append(*p, r); return nil }

func TestSoundTimes(t *testing.T) {
	var got packets
	o, at := soundSender{track: &got}, time.Now()
	for _, after := range []int{0, 20, 35, 5, 5000} { // the last one after 5 s of silence
		at = at.Add(time.Duration(after) * time.Millisecond)
		o.send([]byte{1}, at)
	}
	var steps []uint32
	for i := 1; i < len(got); i++ {
		steps = append(steps, (got[i].Timestamp-got[i-1].Timestamp)/48)
	}
	if want := []uint32{20, 20, 20, 5000}; !slices.Equal(steps, want) {
		t.Errorf("packets are %v ms apart, want %v", steps, want)
	}
	if !got[4].Marker || got[3].Marker || got[4].SequenceNumber != got[0].SequenceNumber+4 {
		t.Error("wrong marker or number")
	}
}

// Sound from the PC reaches the phone as Opus, only while it's wanted, and the
// PC's own speakers are muted and unmuted as chosen.
func TestSoundReachesPhone(t *testing.T) {
	ff := needFFmpeg(t)
	silencedFile = filepath.Join(t.TempDir(), "muted.json")
	defer func() { silencedFile = "" }()
	phone, err := loopbackAPI(t, true).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer phone.Close()
	for _, k := range []webrtc.RTPCodecType{webrtc.RTPCodecTypeVideo, webrtc.RTPCodecTypeAudio} {
		phone.AddTransceiverFromKind(k, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	}
	var mu sync.Mutex
	heard, stream := 0, ""
	count := func() int { mu.Lock(); defer mu.Unlock(); return heard }
	phone.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			if _, _, err := tr.ReadRTP(); err != nil {
				return
			}
			if tr.Codec().MimeType == webrtc.MimeTypeOpus {
				mu.Lock()
				heard++
				stream = tr.StreamID()
				mu.Unlock()
			}
		}
	})
	offer, _ := phone.CreateOffer(nil)
	g := webrtc.GatheringCompletePromise(phone)
	phone.SetLocalDescription(offer)
	<-g
	s, _ := agentSession(t, *phone.LocalDescription(), func(a webrtc.SessionDescription) {
		if err := phone.SetRemoteDescription(a); err != nil {
			t.Fatal(err)
		}
	})
	defer s.pc.Close()
	if s.sound.track == nil {
		t.Fatal("no sound track")
	}
	muted := map[string]bool{}
	s.sound.mute = func(id string, m bool) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		was := muted[id]
		muted[id] = m
		return was != m, nil
	}
	isMuted := func() bool { mu.Lock(); defer mu.Unlock(); return muted["speakers"] }
	s.sound.capture = func(stop <-chan struct{}, opened func(string), got func([]byte)) error {
		opened("speakers")
		for t := time.NewTicker(10 * time.Millisecond); ; {
			select {
			case <-stop:
				t.Stop()
				return nil
			case <-t.C:
				got(tone(10, 0.3))
			}
		}
	}
	fail := func(err error) { t.Error(err) }

	time.Sleep(200 * time.Millisecond)
	if count() != 0 {
		t.Error("sound before it was asked for")
	}
	t0 := time.Now()
	s.sound.set(ff, onBoth, fail)
	waitFor(t, "sound", func() bool { return count() > 50 })
	t.Logf("50 packets after %v", time.Since(t0))
	time.Sleep(3 * time.Second) // packet numbers must go on after a break, not start again
	if isMuted() {
		t.Error("PC muted although both should play")
	}
	if stream == "fingertip" {
		t.Error("sound and picture share a stream: the picture would wait for the sound")
	}
	s.sound.set(ff, onPhone, fail)
	if _, err := os.Stat(silencedFile); err != nil || !isMuted() {
		t.Error("PC not muted, or not written down")
	}
	s.sound.set(ff, onPC, fail)
	if isMuted() {
		t.Error("PC still muted")
	}
	<-s.sound.done
	time.Sleep(50 * time.Millisecond)
	n := count()
	time.Sleep(200 * time.Millisecond)
	if count() != n {
		t.Error("sound goes on after it was turned off")
	}
	t0 = time.Now()
	s.sound.set(ff, onPhone, fail) // and again, until the phone leaves
	waitFor(t, "sound again", func() bool { return count() > n+20 && isMuted() })
	if took := time.Since(t0); took > 2500*time.Millisecond {
		t.Errorf("sound comes back only after %v", took)
	}
	s.sound.end()
	if _, err := os.Stat(silencedFile); err == nil || isMuted() {
		t.Error("the PC stays muted after the phone left")
	}
	s.sound.set(ff, onPhone, fail)
	if isMuted() {
		t.Error("muted after the end")
	}
}

func TestUnmuteLeftovers(t *testing.T) {
	silencedFile = filepath.Join(t.TempDir(), "muted.json")
	defer func() { silencedFile = "" }()
	a := soundState{device: "speakers", mute: func(string, bool) (bool, error) { return true, nil }}
	a.silenceLocked() // and then it is killed
	var got []string
	unmuteLeftovers(func(id string, m bool) (bool, error) {
		if !m {
			got = append(got, id)
		}
		return true, nil
	})
	if _, err := os.Stat(silencedFile); err == nil || !slices.Equal(got, []string{"speakers"}) {
		t.Errorf("unmuted %v, file gone: %v", got, err != nil)
	}
}

// Headphones that are unplugged while muted get unmuted once they are back.
func TestUnmuteUnplugged(t *testing.T) {
	silencedFile = filepath.Join(t.TempDir(), "muted.json")
	defer func() { silencedFile, muted = "", mutedOutputs{} }()
	gone, isMuted := true, false
	mute := func(_ string, m bool) (bool, error) {
		if gone && !m {
			return false, os.ErrNotExist
		}
		was := isMuted
		isMuted = m
		return was != m, nil
	}
	a := soundState{device: "headset", mute: mute}
	a.silenceLocked()
	a.unmuteLocked()
	if _, err := os.Stat(silencedFile); err != nil {
		t.Error("forgotten although it is still muted")
	}
	muted = mutedOutputs{} // a new start
	unmuteLeftovers(mute)
	if _, err := os.Stat(silencedFile); err != nil {
		t.Error("forgotten at the next start")
	}
	a = soundState{device: "headset", mute: mute}
	a.silenceLocked() // it is back, and muted by Fingertip, not by the user
	gone = false
	a.unmuteLocked()
	if _, err := os.Stat(silencedFile); err == nil || isMuted {
		t.Error("still muted")
	}
}

type stuck struct{ end chan struct{} }

func (s stuck) Write([]byte) (int, error) { <-s.end; return 0, os.ErrClosed }

func TestHangingEncoder(t *testing.T) {
	end := make(chan struct{})
	g := hangGuard{w: stuck{end}, t: time.AfterFunc(soundHang, func() { close(end) })}
	t0 := time.Now()
	if _, err := g.Write(nil); err == nil || time.Since(t0) > soundHang+time.Second {
		t.Errorf("%v after %v", err, time.Since(t0))
	}
}

// TestRealSound plays a note too soft to hear and listens for it, also while the
// PC is muted. Only with FINGERTIP_SOUND set: it mutes the PC for a second.
func TestRealSound(t *testing.T) {
	if os.Getenv("FINGERTIP_SOUND") == "" {
		t.Skip("set FINGERTIP_SOUND to run it")
	}
	wav := filepath.Join(t.TempDir(), "note.wav")
	pcm := tone(6000, 0.002)
	head := wavHead()
	binary.LittleEndian.PutUint32(head[40:], uint32(len(pcm)))
	binary.LittleEndian.PutUint32(head[4:], uint32(len(pcm)+36))
	os.WriteFile(wav, append(head, pcm...), 0o600)
	play := exec.Command("powershell", "-NoProfile", "-Command", "(New-Object Media.SoundPlayer '"+wav+"').PlaySync()")
	play.Start()
	defer play.Wait()
	stop := make(chan struct{})
	var mu sync.Mutex
	var id string
	var peak int16
	var size, calls int
	done := make(chan error)
	go func() {
		done <- captureSound(stop, func(d string) { mu.Lock(); id = d; mu.Unlock() }, func(b []byte) {
			mu.Lock()
			defer mu.Unlock()
			calls++
			size += len(b)
			for i := 0; i+1 < len(b); i += 2 {
				peak = max(peak, int16(binary.LittleEndian.Uint16(b[i:])))
			}
		})
	}()
	look := func(what string) int16 {
		mu.Lock()
		peak, size, calls = 0, 0, 0
		mu.Unlock()
		time.Sleep(time.Second)
		mu.Lock()
		defer mu.Unlock()
		t.Logf("%s: peak %d of 32767, %d bytes in %d pieces in 1 s", what, peak, size, calls)
		return peak
	}
	time.Sleep(2 * time.Second)
	if look("playing") < 20 {
		t.Error("the note isn't heard")
	}
	t0 := time.Now()
	changed, err := muteOutput(id, true)
	t.Logf("muting: changed %v, %v, took %v", changed, err, time.Since(t0))
	if changed {
		defer muteOutput(id, false)
	}
	if look("PC muted") < 20 {
		t.Error("nothing is heard while the PC is muted")
	}
	close(stop)
	if err := <-done; err != nil {
		t.Error(err)
	}
}
