package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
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
				os.Stderr.WriteString("[Parsed_ddagrab_0 @ 0] no capture\n")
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
	track, _ := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264}, "video", "fingertip")
	s := &session{pc: pc, track: track, ff: ff, enc: "x264", in: &inputState{}, ladder: []encCfg{cfg}, wantCfg: cfg}
	misses.Store(0)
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

// A locked PC fails every capture. A phone that reconnects without a pause must
// not keep it busy, and the encoder must still be the same afterwards.
func TestLockedScreenIsQuiet(t *testing.T) {
	kind := "nvenc"
	old := chosenEncoder.Swap(&kind)
	defer chosenEncoder.Store(old)
	t.Setenv("FAKE_FFMPEG", "only libx264") // what the graphics driver's reset looks like
	var starts atomic.Int32
	noCapture := func(string, []string, bool, io.Writer) (*exec.Cmd, io.Writer, io.ReadCloser, error) {
		starts.Add(1)
		return nil, nil, nil, errors.New("no capture")
	}
	var s *session
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); {
		n := misses.Load()
		s = captureSession(t, os.Args[0])
		misses.Store(n) // captureSession forgets them
		s.start = noCapture
		s.switchEncoder(s.wantCfg, "test")
		for range 20 {
			if time.Sleep(5 * time.Millisecond); s.ended.Load() {
				break
			}
		}
		s.close("reconnecting")
	}
	if n := starts.Load(); n > freeMisses {
		t.Errorf("%d FFmpegs in 2 s", n)
	}
	if k := *chosenEncoder.Load(); k != "nvenc" {
		t.Errorf("changed to %s", k)
	}
	e := &encoder{}
	s = captureSession(t, "")
	misses.Store(freeMisses)
	s.next = e
	s.onFrame(e, []byte{0, 0, 0, 1, 0x67})
	if misses.Load() != 0 {
		t.Error("still slow once there's a picture")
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

// slowStarter makes starting FFmpeg take as long as Windows with a virus scanner
// can, and remembers what was started.
type slowStarter struct {
	delay time.Duration
	mu    sync.Mutex
	cmds  []*exec.Cmd
}

func (l *slowStarter) start(ff string, args []string, commands bool, stderr io.Writer) (*exec.Cmd, io.Writer, io.ReadCloser, error) {
	time.Sleep(l.delay)
	cmd, in, out, err := startFFmpeg(ff, args, commands, stderr)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cmds = append(l.cmds, cmd)
	return cmd, in, out, err
}

// waitGone waits until n FFmpegs have started and all of them have stopped.
func (l *slowStarter) waitGone(t *testing.T, n int) {
	t.Helper()
	waitFor(t, "FFmpegs to start and stop", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, c := range l.cmds {
			err := c.Process.Signal(os.Kill)
			if !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.EINVAL) { // EINVAL: Windows, once Wait is done
				return false
			}
		}
		return len(l.cmds) == n
	})
}

// Starting the next FFmpeg must not hold up the frames of the running one.
func TestSwitchDoesNotStall(t *testing.T) {
	t.Setenv("FAKE_FFMPEG", "silent")
	s := captureSession(t, os.Args[0])
	s.start = (&slowStarter{delay: 200 * time.Millisecond}).start
	e := &encoder{}
	s.live, s.connected, s.shown = e, true, true
	go s.switchEncoder(encCfg{10000, 60}, "test")
	var worst time.Duration
	for end := time.Now().Add(300 * time.Millisecond); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		t0 := time.Now()
		s.onFrame(e, []byte{0, 0, 0, 1, 0x41, 1})
		worst = max(worst, time.Since(t0))
	}
	t.Logf("longest wait for a frame: %v", worst)
	if worst > 100*time.Millisecond {
		t.Error("frames waited for FFmpeg to start")
	}
}

// Whatever happens while FFmpeg is starting, none may be left running unused.
func TestStopWhileStarting(t *testing.T) {
	t.Setenv("FAKE_FFMPEG", "silent")
	slow := &slowStarter{delay: 100 * time.Millisecond}
	s := captureSession(t, os.Args[0])
	s.start = slow.start
	s.switchEncoder(s.wantCfg, "test")
	s.close("left at once")
	slow.waitGone(t, 1)

	s = captureSession(t, os.Args[0])
	s.start = slow.start
	s.switchEncoder(s.wantCfg, "test")
	s.switchEncoder(encCfg{5000, 60}, "changed at once") // waits for the first one's picture
	s.setScreen(false)
	s.setScreen(true)
	waitFor(t, "the picture to come back on", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.next != nil && s.next.cmd != nil && s.next.cfg.kbps == 5000 && s.live == nil && len(s.failures) == 0
	})
	s.close("done")
	slow.waitGone(t, 3)
}

// A dead media socket must be replaced, or no phone could connect again.
func TestSocketReplaced(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("not on loopback, so Windows Firewall would ask")
	}
	defer func(p int) { *flagUDP = p }(*flagUDP)
	c, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	*flagUDP = c.LocalAddr().(*net.UDPAddr).Port
	c.Close()
	rtc := &rtcAPI{}
	a, err := rtc.get()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { rtc.mux.Close() }()
	if b, _ := rtc.get(); b != a {
		t.Error("made again for no reason")
	}
	if len(rtc.conns) == 0 {
		t.Skip("no network")
	}
	rtc.conns[0].Close() // what Pion does after a read error
	if b, err := rtc.get(); err != nil || b == a || !rtc.alive() {
		t.Errorf("still on the dead socket (%v)", err)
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
	t.Setenv("FAKE_FFMPEG", "late "+t.TempDir()) // unlocked just as the CPU's turn came
	if k := pickEncoder(ff, true); k != "nvenc" {
		t.Errorf("picked %s on a PC with NVENC", k)
	}
	t.Setenv("FAKE_FFMPEG", "only h264_amf")
	if k := pickEncoder(ff, true); k != "amf" {
		t.Errorf("picked %s on a PC with AMF", k)
	}
	*flagEncoder = "nvenc" // forced, and failing for now
	t.Setenv("FAKE_FFMPEG", "only nothing")
	chosenEncoder.Store(nil)
	if k := ensureEncoder(ff, true); k != "" {
		t.Errorf("%s doesn't work", k)
	}
	t.Setenv("FAKE_FFMPEG", "only h264_nvenc")
	if k := ensureEncoder(ff, true); k != "nvenc" {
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

func TestWriteWhole(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Fingertip") // made when it's missing
	path := filepath.Join(dir, "devices.json")
	for _, want := range []string{"first, and longer", "second"} {
		if err := writeWhole(path, []byte(want)); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(path); string(got) != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "*")); len(m) != 1 {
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

func TestFindFFmpeg(t *testing.T) {
	defer func(f string) { *flagFFmpeg = f }(*flagFFmpeg)
	dir := t.TempDir()
	path := filepath.Join(dir, "ffmpeg.exe")
	if err := os.WriteFile(path, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	for _, given := range []string{path, "ffmpeg.exe"} { // both as given
		if *flagFFmpeg = given; findFFmpeg() != given {
			t.Errorf("-ffmpeg %s gave %s", given, findFFmpeg())
		}
	}
	if err := os.Rename(path, filepath.Join(dir, "ffmpeg")); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" { // PATH finds only .exe there
		return
	}
	if *flagFFmpeg = path; findFFmpeg() != filepath.Join(dir, "ffmpeg") {
		t.Errorf("a moved ffmpeg wasn't found: %s", findFFmpeg())
	}
}

// Selecting text in the console blocks writing to it. The stream must go on.
func TestBlockedConsole(t *testing.T) {
	r, w := io.Pipe() // blocks until somebody reads
	c := newConsoleLog(w)
	t0 := time.Now()
	for i := range 100 {
		c.Write([]byte{byte(i)})
	}
	if d := time.Since(t0); d > time.Second {
		t.Errorf("logging took %v", d)
	}
	got := make([]byte, 100)
	io.ReadFull(r, got)
	for i := range got {
		if got[i] != byte(i) {
			t.Fatalf("line %d is missing or out of order", i)
		}
	}
}

// On a link that never carries the top step, the picture should sit on the best
// one that fits and only rarely try the top again: each try costs seconds of lag.
func TestSteadyLinkSettles(t *testing.T) {
	ladder := []encCfg{{20000, 60}, {14000, 60}, {10000, 60}, {7000, 60}}
	rc := rateCtl{upWait: 6}
	now, tries, best, switched := time.Now(), 0, 0, -9
	const secs = 3600
	for i := range secs {
		kbps := float64(ladder[rc.idx].kbps)
		q := quality{Pk: 1500, Rtt: 5, Jb: 20, Kbps: min(kbps, 17000), Sent: kbps}
		if kbps > 17000 {
			q.Rtt, q.Nk, q.Kbps = 300, 300, 15000
		}
		if rc.idx == 1 {
			best++
		}
		was := rc.idx
		if rc.update(q, ladder, i-switched < 2, now.Add(time.Duration(i)*time.Second)) != "" {
			switched = i
			if rc.idx == 0 && was > 0 {
				tries++
			}
		}
	}
	t.Logf("%d tries in an hour, %d%% of the time on the best step", tries, best*100/secs)
	if tries > 32 || best < secs*85/100 {
		t.Error("too restless")
	}
}
