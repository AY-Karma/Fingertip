package main

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

// The tests use their own program as FFmpeg; this decides what it does then.
func init() {
	mode := os.Getenv("FAKE_FFMPEG")
	args := strings.Join(os.Args, " ")
	switch {
	case mode == "":
		return
	case strings.HasPrefix(mode, "garbage"): // output that isn't video, and then it hangs
		os.Stdout.WriteString("this is not an FLV file at all")
		time.Sleep(time.Minute)
	case strings.HasPrefix(mode, "silent"):
		time.Sleep(time.Minute)
	case strings.HasPrefix(mode, "only "): // just this encoder works
		if strings.Contains(args, mode[5:]) {
			os.Exit(0)
		}
	case strings.HasPrefix(mode, "late "): // nothing works at first: each encoder fails once
		for _, enc := range []string{"h264_nvenc", "h264_amf", "h264_qsv"} {
			if strings.Contains(args, enc) {
				f, err := os.OpenFile(filepath.Join(mode[5:], enc), os.O_CREATE|os.O_EXCL, 0o600)
				if err != nil {
					os.Exit(0)
				}
				f.Close()
				os.Exit(1)
			}
		}
		os.Exit(0)
	}
	os.Exit(1)
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(6 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("still waiting: " + what)
		}
	}
}

func captureSession(t *testing.T, ff string) *session {
	pc, err := loopbackAPI(t, false).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := encCfg{20000, 60}
	s := &session{pc: pc, ff: ff, enc: "x264", in: &inputState{}, ladder: []encCfg{cfg}, wantCfg: cfg}
	t.Cleanup(func() { s.close("test over") })
	return s
}

// If FFmpeg can't deliver a picture, the session must end so the phone
// reconnects, instead of staying black for good.
func TestCaptureFailureEndsSession(t *testing.T) {
	t.Setenv("FAKE_FFMPEG", "garbage")
	for name, ff := range map[string]string{"bad output": os.Args[0], "can't start": filepath.Join(t.TempDir(), "missing.exe")} {
		t.Run(name, func(t *testing.T) {
			s := captureSession(t, ff)
			s.switchEncoder(s.wantCfg, "test")
			waitFor(t, "session to end", s.ended.Load)
		})
	}
}

// While the phone isn't connected frames wait, but never with a gap in them.
func TestPendingFrames(t *testing.T) {
	idr, p := []byte{0, 0, 0, 1, 0x67, 1}, []byte{0, 0, 0, 1, 0x41, 1}
	var typed bytes.Buffer
	e := &encoder{stdin: &typed, cmd: &exec.Cmd{}}
	s := captureSession(t, "")
	s.live = e
	s.onFrame(e, idr)
	for range 100 {
		s.onFrame(e, p)
	}
	if len(s.pending) != 101 {
		t.Fatalf("%d frames kept, want 101", len(s.pending))
	}
	s.onFrame(e, idr)
	if len(s.pending) != 1 {
		t.Errorf("%d frames kept after a new keyframe, want 1", len(s.pending))
	}
	for range 300 {
		s.onFrame(e, p)
	}
	if len(s.pending) != 0 {
		t.Errorf("%d frames kept that don't reach up to now", len(s.pending))
	}
	s.markConnected()
	if !strings.Contains(typed.String(), "csetpts") {
		t.Error("no keyframe asked for once connected")
	}
}

func phoneWithCtl(t *testing.T) (*webrtc.PeerConnection, *webrtc.DataChannel, chan string) {
	pc, err := loopbackAPI(t, true).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	dc, err := pc.CreateDataChannel("ctl", nil)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 1000)
	dc.OnMessage(func(m webrtc.DataChannelMessage) { got <- string(m.Data) })
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	g := webrtc.GatheringCompletePromise(pc)
	pc.SetLocalDescription(offer)
	<-g
	return pc, dc, got
}

// Only an offer that works may end the running session, and then the old phone
// is told why.
func TestTakeOver(t *testing.T) {
	t.Setenv("FAKE_FFMPEG", "silent")
	kind := "x264"
	old := chosenEncoder.Swap(&kind)
	defer chosenEncoder.Store(old)
	var ips []string
	for _, ip := range lanIPs() {
		ips = append(ips, ip.ip.String())
	}
	sort.Strings(ips)
	rtc := &rtcAPI{api: loopbackAPI(t, false), addrs: strings.Join(ips, " ")}
	offer := func(body []byte) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handleOffer(w, httptest.NewRequest("POST", "/offer", bytes.NewReader(body)), rtc, os.Args[0])
		return w
	}
	defer closeCurrent("test over")
	connect := func() (*webrtc.DataChannel, chan string) {
		pc, dc, got := phoneWithCtl(t)
		b, _ := json.Marshal(pc.LocalDescription())
		w := offer(b)
		var ans webrtc.SessionDescription
		if err := json.Unmarshal(w.Body.Bytes(), &ans); err != nil {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if err := pc.SetRemoteDescription(ans); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "control channel", func() bool {
			curMu.Lock()
			defer curMu.Unlock()
			cur.mu.Lock()
			defer cur.mu.Unlock()
			return cur.dc != nil && dc.ReadyState() == webrtc.DataChannelStateOpen
		})
		return dc, got
	}
	_, got := connect()
	curMu.Lock()
	first := cur
	curMu.Unlock()
	for _, bad := range []string{`{`, `{"type":"offer","sdp":""}`, `{"type":"offer","sdp":"v=0\r\n"}`, `{"type":"answer","sdp":"v=0\r\n"}`} {
		if w := offer([]byte(bad)); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", bad, w.Code)
		}
	}
	if first.ended.Load() {
		t.Fatal("a bad offer ended the session")
	}
	connect()
	if !first.ended.Load() {
		t.Fatal("two sessions at once")
	}
	for deadline := time.After(5 * time.Second); ; {
		select {
		case m := <-got:
			if m == `{"t":"taken"}` {
				waitFor(t, "old connection to close", func() bool { return first.pc.ConnectionState() == webrtc.PeerConnectionStateClosed })
				return
			}
		case <-deadline:
			t.Fatal("the old phone wasn't told")
		}
	}
}

func TestPickEncoder(t *testing.T) {
	defer chosenEncoder.Store(chosenEncoder.Load())
	defer func(e string) { *flagEncoder = e }(*flagEncoder)
	ff := os.Args[0]
	set := func(kind string) { chosenEncoder.Store(&kind) }

	t.Setenv("FAKE_FFMPEG", "only h264_amf")
	set("nvenc") // the NVIDIA card was switched off
	repickEncoder(ff)
	if k := *chosenEncoder.Load(); k != "amf" {
		t.Errorf("still on %s", k)
	}
	t.Setenv("FAKE_FFMPEG", "only nothing") // locked screen: no reason to change
	repickEncoder(ff)
	if k := *chosenEncoder.Load(); k != "amf" {
		t.Errorf("changed to %s", k)
	}
	for _, prev := range []string{"", "nvenc"} { // unlocked just as the CPU's turn came
		t.Setenv("FAKE_FFMPEG", "late "+t.TempDir())
		if k := pickEncoder(ff, prev); k != "nvenc" {
			t.Errorf("picked %s on a PC with NVENC", k)
		}
	}
	*flagEncoder = "nvenc" // forced, and failing for now
	t.Setenv("FAKE_FFMPEG", "only nothing")
	chosenEncoder.Store(nil)
	if k := ensureEncoder(ff); k != "" {
		t.Errorf("%s doesn't work", k)
	}
	t.Setenv("FAKE_FFMPEG", "only h264_nvenc")
	if k := ensureEncoder(ff); k != "nvenc" {
		t.Errorf("picked %q once it works", k)
	}
}

func TestCheckFlags(t *testing.T) {
	defer func(b, e string, f int) { *flagBitrate, *flagEncoder, *flagFPS = b, e, f }(*flagBitrate, *flagEncoder, *flagFPS)
	for _, c := range []struct {
		bitrate, enc string
		fps          int
		ok           bool
	}{
		{"20M", "auto", 60, true}, {"8000k", "NVENC", 30, true}, {" 8000000 ", "x264", 1, true},
		{"20", "auto", 60, false}, {"NaN", "auto", 60, false}, {"-5M", "auto", 60, false}, {"fast", "auto", 60, false}, {"", "auto", 60, false},
		{"20M", "auto", 0, false}, {"20M", "auto", -1, false}, {"20M", "vp9", 60, false},
	} {
		*flagBitrate, *flagEncoder, *flagFPS = c.bitrate, c.enc, c.fps
		if err := checkFlags(); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c, err)
		}
	}
	*flagFPS = 60
	for _, b := range []string{"20M", "3M", "1M", "100k"} {
		*flagBitrate = b
		if l := buildLadder("nvenc"); !slices.IsSortedFunc(l, func(a, b encCfg) int { return b.kbps - a.kbps }) {
			t.Errorf("-bitrate %s: a step down sends more: %v", b, l)
		}
	}
}

func TestLoadToken(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	a := loadToken(false)
	if b := loadToken(false); b != a {
		t.Error("pairing lost at a restart")
	}
	if b := loadToken(true); b == a || b != loadToken(false) {
		t.Error("-new-token didn't replace the key")
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "Fingertip", "*")); len(m) != 1 {
		t.Errorf("left behind: %v", m)
	}
}

func TestHugeMoves(t *testing.T) {
	for v, want := range map[float64]int32{3: 3, -3: -3, 1e30: 1e6, -1e30: -1e6, math.MaxInt32 + 1: 1e6} {
		if got := toInt32(v); got != want {
			t.Errorf("%g became %d", v, got)
		}
	}
}
