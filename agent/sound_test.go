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

// heard is a phone that notes the packets it gets.
type heard struct {
	mu     sync.Mutex
	got    [][]byte
	queue  uint64
	closed bool
}

func (h *heard) Send(b []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.got = append(h.got, b)
	return nil
}
func (h *heard) BufferedAmount() uint64 { return h.queue }
func (h *heard) ReadyState() webrtc.DataChannelState {
	if h.closed {
		return webrtc.DataChannelStateClosed
	}
	return webrtc.DataChannelStateOpen
}

func soundTo(h *heard) *soundSender {
	o := &soundSender{}
	var l soundLink = h
	o.link.Store(&l)
	return o
}

// Silence stops the flow after a moment, every sound ends on a whole packet, and
// what the Wi-Fi can't take is dropped.
func TestSoundSender(t *testing.T) {
	h := &heard{}
	o := soundTo(h)
	quiet := func(ms int) {
		for range ms / 10 {
			o.add(make([]byte, soundBytes))
		}
	}
	quiet(1000)
	if len(h.got) != 0 {
		t.Error("silence is sent")
	}
	for range 7 {
		o.add(tone(5, 0.5))
	}
	o.add(nil)
	o.add(nil)
	if len(h.got) != 4 {
		t.Errorf("35 ms went out in %d packets, want 4", len(h.got))
	}
	o.add(tone(10, 0.5))
	quiet(10000)
	if n := len(h.got) - 5; n < 49 || n > 51 {
		t.Errorf("%d packets for 10 s of silence after a sound, want 50", n)
	}
	o.add(tone(10, 0.5))
	for i, b := range h.got {
		if len(b) != soundPacket || binary.BigEndian.Uint32(b) != uint32(i+1) {
			t.Fatalf("packet %d: %d bytes, number %d", i, len(b), binary.BigEndian.Uint32(b))
		}
	}
	if s := binary.BigEndian.Uint16(h.got[len(h.got)-1][4:]); s != 3 {
		t.Errorf("sound %d, want the third", s)
	}
	h.queue = soundQueue
	n := len(h.got)
	o.add(tone(10, 0.5))
	if len(h.got) != n {
		t.Error("sound piles up while the Wi-Fi is stuck")
	}
}

// web/player.js, as the phone runs it: the right sound, never far behind, whatever
// the Wi-Fi does.
func TestSoundPlayer(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no Node.js here")
	}
	h := &heard{}
	o := soundTo(h)
	pcm := tone(20000, 0.5)
	for i := 0; i < len(pcm); i += soundBytes {
		o.add(pcm[i : i+soundBytes])
	}
	file := filepath.Join(t.TempDir(), "packets")
	os.WriteFile(file, bytes.Join(h.got, nil), 0o600)
	out, err := exec.Command(node, "player_test.js", file).CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Error(err)
	}
}

func BenchmarkSoundCoder(b *testing.B) {
	c, pcm := newSoundCoder(), tone(10, 0.5)
	for b.Loop() {
		c.packet(1, 1, pcm)
	}
}

// Sound from the PC reaches the phone, only while it's wanted, and the PC's own
// speakers are muted and unmuted as chosen.
func TestSoundReachesPhone(t *testing.T) {
	silencedFile = filepath.Join(t.TempDir(), "muted.json")
	defer func() { silencedFile = "" }()
	var s soundState
	h := &heard{}
	var l soundLink = h
	s.out.link.Store(&l)
	var mu sync.Mutex
	count := func() int { h.mu.Lock(); defer h.mu.Unlock(); return len(h.got) }
	muted := map[string]bool{}
	s.mute = func(id string, m bool) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		was := muted[id]
		muted[id] = m
		return was != m, nil
	}
	isMuted := func() bool { mu.Lock(); defer mu.Unlock(); return muted["speakers"] }
	s.capture = func(stop <-chan struct{}, opened func(string), got func([]byte)) error {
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
	t0 := time.Now()
	s.set(onBoth, fail)
	waitFor(t, "sound", func() bool { return count() > 0 })
	t.Logf("first packet after %v", time.Since(t0))
	waitFor(t, "more", func() bool { return count() > 20 })
	if isMuted() {
		t.Error("PC muted although both should play")
	}
	s.set(onPhone, fail)
	if _, err := os.Stat(silencedFile); err != nil || !isMuted() {
		t.Error("PC not muted, or not written down")
	}
	s.set(onPC, fail)
	if isMuted() {
		t.Error("PC still muted")
	}
	<-s.done
	n := count()
	time.Sleep(100 * time.Millisecond)
	if count() != n {
		t.Error("sound goes on after it was turned off")
	}
	s.set(onPhone, fail) // and again, until the phone leaves
	waitFor(t, "sound again", func() bool { return count() > n+20 && isMuted() })
	s.end()
	if _, err := os.Stat(silencedFile); err == nil || isMuted() {
		t.Error("the PC stays muted after the phone left")
	}
	<-s.done
	for i, b := range h.got { // numbers must go on after a break, or the phone drops them as old
		if binary.BigEndian.Uint32(b) != uint32(i+1) {
			t.Fatalf("packet %d has number %d", i+1, binary.BigEndian.Uint32(b))
		}
	}
	s.set(onPhone, fail)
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

// TestRealSound plays a note too soft to hear and listens for it, also while the
// PC is muted. Only with FINGERTIP_SOUND set: it mutes the PC for a second.
func TestRealSound(t *testing.T) {
	if os.Getenv("FINGERTIP_SOUND") == "" {
		t.Skip("set FINGERTIP_SOUND to run it")
	}
	wav := filepath.Join(t.TempDir(), "note.wav")
	pcm := tone(6000, 0.002)
	head := binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(len(pcm)+36))
	head = append(append(head, "WAVEfmt "...), 16, 0, 0, 0, 1, 0, 2, 0)
	head = binary.LittleEndian.AppendUint32(head, soundRate)
	head = binary.LittleEndian.AppendUint32(head, soundRate*soundAlign)
	head = append(head, soundAlign, 0, 16, 0, 'd', 'a', 't', 'a')
	head = binary.LittleEndian.AppendUint32(head, uint32(len(pcm)))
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
