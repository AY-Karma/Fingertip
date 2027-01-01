package main

// Capture + encode, and keeping the stream healthy on a changing Wi-Fi link.
//
// After unrecoverable packet loss the phone needs a keyframe. FFmpeg has no
// command for that, but it does take filter commands while it runs: askKeyframe
// moves the stream's clock an hour ahead, and -force_key_frames makes a keyframe
// whenever an hour has passed. The phone gets it in about 0.1 s.
//
// FFmpeg can't change bitrate while it runs, so that is done by starting a fresh
// FFmpeg next to the running one. The old one keeps streaming until the new one
// delivers its first frame (always a keyframe), then it is stopped. The picture
// never pauses. It is also the way to a keyframe when the first way can't work:
// on a still screen (no frames to turn into one) and on encoders not tested with it.
//
// Before any of that comes the brake (linkwatch.go): capturing fewer frames for as
// long as packets have to wait. setBrake does it with a filter command too.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

type encCfg struct{ kbps, fps int }

func (c encCfg) String() string {
	return fmt.Sprintf("%.1f Mbit/s @ %d fps", float64(c.kbps)/1000, c.fps)
}

// quality is what the encoder aims for at this bitrate step: a target for the
// picture (lower is sharper) and an extra for colour, which makes coloured text
// as clean as black text. Measured against the old constant bitrate at each step
// on scrolling, typing and video: never less sharp in brightness or colour.
// Slower steps aim lower, so a whole new screen still crosses a weak link quickly.
func (c encCfg) quality() (picture, colour int) {
	steps := max(0, math.Log2(20000/float64(c.kbps)))
	return 29 + int(math.Round(2.5*steps)), -max(0, int(math.Round(9-2.3*steps)))
}

type encoder struct { // cfg is fixed, the rest guarded by the session's mu
	cfg     encCfg
	cmd     *exec.Cmd // nil until it has started
	stdin   io.Writer // takes keyframe requests; nil if this encoder can't
	jumps   int       // keyframes asked for so far
	started time.Time
	mouse   bool      // the pointer is in the video (see cursor.go)
	level   int       // of the brake, as last asked for
	levelAt time.Time // when that was
}

func (e *encoder) kill() {
	if e != nil && e.cmd != nil && e.cmd.Process != nil {
		e.cmd.Process.Kill()
	}
}

// keyframeArgs let askKeyframe work. FFmpeg looks at its input 10 times a second
// at most, and only when it wakes up, hence the short -stats_period.
var keyframeArgs = []string{"-forced-idr", "1", "-force_key_frames", "expr:if(isnan(prev_forced_t),1,gte(t,prev_forced_t+3600))"}

func canAskKeyframe(kind string) bool { return kind == "nvenc" || kind == "x264" }

func (e *encoder) askKeyframe() bool {
	if e.stdin == nil {
		return false
	}
	e.jumps++
	name := "setpts"
	if brakeWorks.Load() {
		name = "setpts@clock"
	}
	_, err := fmt.Fprintf(e.stdin, "c%s -1 expr PTS+%d/TB\n", name, e.jumps*3600)
	return err == nil
}

// How the brake works: a copy of each frame's time goes down a side branch that
// ends in nothing, and is held up there. FFmpeg can't capture the next frame until
// that is over. So unlike with dropping frames, the last change before the screen
// goes still always gets through.
//
// brakeWorks is false if this FFmpeg can't do it (tryEncoder finds out) and on
// encoders it isn't tested with. brakeOff is set if frames kept coming regardless
// (brakeTest). The stream then runs as it did without a brake.
var brakeWorks, brakeOff atomic.Bool

func canBrake(kind string) bool { return kind == "nvenc" || kind == "x264" }
func brakes(kind string) bool   { return canBrake(kind) && brakeWorks.Load() }

// brakeExpr is the time until which a frame is held up. Off, that has always
// passed. On, it's a fixed time after the frame before, so the first change after a
// pause isn't held up at all.
func brakeExpr(fps, level int) string {
	if level == 0 {
		return "PTS-1/TB"
	}
	return fmt.Sprintf("max(PTS,PREV_OUTPTS+%.4f/TB)", 1/(float64(fps)*brakeRates[level]))
}

func (e *encoder) setBrake(level int) {
	if e != nil && e.stdin != nil && e.level != level {
		e.level, e.levelAt = level, time.Now()
		fmt.Fprintf(e.stdin, "csetpts@brake -1 expr %s\n", brakeExpr(e.cfg.fps, level))
	}
}

// brakeTest counts frames while the brake is on.
type brakeTest struct {
	of     time.Time // the levelAt it is about
	from   time.Time
	frames int64
	misses int // in a row
}

// failed says whether the brake has clearly had no effect, three times in a row.
func (t *brakeTest) failed(e *encoder, frames int64, now time.Time) bool {
	switch {
	case e.level == 0:
		t.of = time.Time{}
	case !t.of.Equal(e.levelAt): // changed: give it time to take effect
		t.of, t.from = e.levelAt, time.Time{}
	case t.from.IsZero():
		if now.Sub(e.levelAt) > 300*time.Millisecond {
			t.from, t.frames = now, frames
		}
	case now.Sub(t.from) > 500*time.Millisecond:
		fps := float64(frames-t.frames) / now.Sub(t.from).Seconds()
		if fps > 1.6*float64(e.cfg.fps)*brakeRates[e.level] {
			t.misses++
		} else {
			t.misses = 0
		}
		t.from, t.frames = now, frames
	}
	return t.misses >= 3
}

// The PC's video encoder, picked once, at startup: the first of these that works.
// Hardware encoders cost almost no CPU; x264 (the CPU) is the fallback for
// PCs without one, and runs at 30 fps unless -fps says otherwise.
var encoderKinds = []struct{ id, label string }{
	{"nvenc", "NVIDIA NVENC"},
	{"amf", "AMD AMF"},
	{"qsv", "Intel Quick Sync"},
	{"x264", "CPU (x264, uses more CPU)"},
}

func ffmpegArgs(kind string, c encCfg, mouse bool) []string {
	return ffmpegArgsFor(kind, c, mouse, brakes(kind), []string{
		// FLV is length-prefixed, so each frame is forwarded the moment it is complete.
		"-flush_packets", "1", "-flvflags", "no_duration_filesize", "-f", "flv", "pipe:1"})
}

func ffmpegArgsFor(kind string, c encCfg, mouse, brake bool, output []string) []string {
	rate := strconv.Itoa(c.kbps) + "k"
	// VBV of one frame (e.g. 20 Mbit/s @ 60 fps = 333 kbit) keeps every frame about
	// the same size, so Wi-Fi never sees bursts.
	buf := strconv.Itoa(c.kbps*1000/c.fps + 1)
	if *flagBufsize != "" {
		buf = *flagBufsize
	}
	gop := strconv.Itoa(max(*flagGOP, 30))
	cq, colour := c.quality()
	rc := []string{"-b:v", rate, "-maxrate", rate, "-bufsize", buf, "-bf", "0"}
	// dup_frames=0: when nothing on screen changes, no frames are captured,
	// encoded or sent, so a still desktop costs almost nothing.
	grab := fmt.Sprintf("ddagrab=output_idx=%d:framerate=%d:draw_mouse=%d:dup_frames=0", *flagOutput, c.fps, pick(mouse, 1, 0))
	a := []string{"-hide_banner", "-loglevel", "warning", "-stats_period", "0.05"}
	toCPU := "" // frames come back from the GPU to the CPU
	if kind == "x264" {
		toCPU = ",hwdownload,format=bgra,format=yuv420p"
	}
	if brake {
		a = append(a, "-filter_complex", grab+",split[v][t];[v]setpts@clock=PTS"+toCPU+"[o];"+
			"[t]setpts@brake='PTS-gt(N,0)/TB',realtime=limit=100000,nullsink", "-map", "[o]")
	} else {
		a = append(a, "-fflags", "nobuffer", "-probesize", "32", "-analyzeduration", "0", "-f", "lavfi", "-i", grab)
		if canAskKeyframe(kind) {
			a = append(a, "-vf", "setpts=PTS"+toCPU)
		}
	}
	switch kind {
	case "nvenc": // takes the captured GPU frames directly
		// The next preset takes 1.2 ms more per frame. On the lower steps it wins that
		// back by sending less, is sharper, and keeps to the bitrate: at 1.6 Mbit/s
		// p1 sent 2.8 while scrolling, p2 1.9.
		preset := "p1"
		if c.kbps <= 5000 {
			preset = "p2"
		}
		a = append(a, "-c:v", "h264_nvenc", "-preset", preset, "-tune", "ull", "-zerolatency", "1", "-delay", "0", "-bf", "0", "-profile:v", "baseline")
		// Aim for a quality, with the bitrate as the ceiling: each frame costs only
		// what changed on screen. A constant bitrate spent 20 Mbit/s on a blinking
		// caret, and still showed a new window blurry at first.
		a = append(a, "-rc", "vbr", "-cq", strconv.Itoa(cq), "-qp_cb_offset", strconv.Itoa(colour), "-qp_cr_offset", strconv.Itoa(colour), "-b:v", "0", "-maxrate", rate, "-bufsize", buf)
		if *flagGOP > 0 {
			a = append(a, "-g", gop, "-intra-refresh", "1", "-single-slice-intra-refresh", "1")
		} else { // browsers recover from loss with a resend or a keyframe request, never from a rolling refresh
			a = append(a, "-g", "36000")
		}
	case "amf": // takes GPU frames directly; no intra refresh, so a long GOP and keyframes on request
		a = append(a, "-c:v", "h264_amf", "-usage", "ultralowlatency", "-quality", "speed", "-rc", "cbr")
		a = append(a, rc...)
		a = append(a, "-g", "6000", "-profile:v", "constrained_baseline")
	case "qsv":
		a = append(a, "-vf", "hwmap=derive_device=qsv,format=qsv",
			"-c:v", "h264_qsv", "-preset", "veryfast", "-look_ahead", "0", "-async_depth", "1")
		a = append(a, rc...)
		a = append(a, "-g", gop, "-profile:v", "baseline", "-int_ref_type", "1", "-int_ref_cycle_size", gop)
	case "x264":
		a = append(a, "-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-bf", "0", "-profile:v", "baseline")
		// Same idea as NVENC above. x264's scale sits about 10 lower for the same
		// look, and its colour needs a third of the extra.
		a = append(a, "-crf", strconv.Itoa(cq-10), "-x264-params", fmt.Sprintf("chroma-qp-offset=%d", colour/3), "-maxrate", rate, "-bufsize", buf, "-g", "36000")
	}
	if canAskKeyframe(kind) {
		a = append(a, keyframeArgs...)
	}
	return append(a, output...)
}

// pickEncoder tries each encoder with one real captured frame and returns the
// first that works (about half a second each). It returns "" when none does, which
// also happens while the screen is locked. A screen that is off or still gives no
// frame at all. Unless it is being nudged, that says nothing about the encoder, so
// the others aren't tried.
func pickEncoder(ff string, nudged bool) string {
	want := strings.ToLower(*flagEncoder)
	again := encoderKinds[:0:0] // failed to capture, which says nothing about the encoder
	for _, k := range encoderKinds {
		if want != "auto" && want != k.id {
			continue
		}
		err := tryEncoder(ff, k.id)
		if errors.Is(err, errNoFrame) && !nudged {
			return ""
		}
		if err != nil {
			if want != "auto" {
				log.Printf("encoder %s doesn't work right now: %v", k.id, err)
			}
			if strings.Contains(err.Error(), "ddagrab") { // FFmpeg names the capture filter then
				again = append(again, k)
			}
			continue
		}
		// The screen may have been locked until a moment ago. Ask again before settling
		// for the CPU, or a PC with a graphics card would stay on it.
		for _, better := range again {
			if k.id == "x264" && tryEncoder(ff, better.id) == nil {
				k = better
				break
			}
		}
		log.Printf("video encoder: %s", k.label)
		return k.id
	}
	return ""
}

var errNoFrame = errors.New("the capture gave no picture within 10 s")

// tryEncoder also finds out whether the brake can be used.
func tryEncoder(ff, kind string) error {
	if canBrake(kind) {
		err := tryArgs(ff, kind, true)
		brakeWorks.Store(err == nil)
		if err == nil || !strings.Contains(err.Error(), "filter") || strings.Contains(err.Error(), "ddagrab") {
			return err
		}
	}
	return tryArgs(ff, kind, false)
}

func tryArgs(ff, kind string, brake bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	args := ffmpegArgsFor(kind, encCfg{4000, 30}, true, brake, []string{"-frames:v", "1", "-f", "null", "-"})
	out, err := exec.CommandContext(ctx, ff, args...).CombinedOutput()
	if err != nil && ctx.Err() != nil {
		return errNoFrame
	}
	if err != nil {
		return fmt.Errorf("%w %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

var (
	pickMu        sync.Mutex             // held while encoders are tried
	chosenEncoder atomic.Pointer[string] // nil until one has worked
)

// ensureEncoder returns the PC's encoder, picking it if that hasn't worked yet.
// With nudge, for when someone is waiting, it moves the mouse 1 px and back until
// there is a picture. That also helps a try that is already under way.
func ensureEncoder(ff string, nudge bool) string {
	if k := chosenEncoder.Load(); k != nil {
		return *k
	}
	if nudge {
		done := make(chan struct{})
		defer close(done)
		go func() {
			for {
				select {
				case <-done:
					return
				case <-time.After(300 * time.Millisecond):
					wakeDisplay()
				}
			}
		}()
	}
	pickMu.Lock()
	defer pickMu.Unlock()
	if k := chosenEncoder.Load(); k != nil { // picked while waiting
		return *k
	}
	k := pickEncoder(ff, nudge)
	if k != "" {
		chosenEncoder.Store(&k)
	}
	return k
}

// parseKbps reads "20M", "8000k" or "8000000".
func parseKbps(text string) (int, error) {
	s := strings.TrimSpace(text)
	mult := 0.001
	switch {
	case strings.HasSuffix(s, "M"), strings.HasSuffix(s, "m"):
		mult, s = 1000, s[:len(s)-1]
	case strings.HasSuffix(s, "K"), strings.HasSuffix(s, "k"):
		mult, s = 1, s[:len(s)-1]
	}
	v, err := strconv.ParseFloat(s, 64)
	if v *= mult; err != nil || !(v >= 100 && v <= 1e6) { // also catches "20", which means 20 bits, and NaN
		return 0, fmt.Errorf("bad -bitrate %q (use e.g. 20M)", text)
	}
	return int(v), nil
}

// buildLadder: the quality steps the stream can move between. Resolution stays
// 1440p; only the bitrate drops, and on the last step the frame rate halves so
// each frame still gets enough bits to stay sharp.
func buildLadder(kind string) []encCfg {
	top, _ := parseKbps(*flagBitrate) // checked at startup
	fps := *flagFPS
	if kind == "x264" && !flagSet("fps") {
		fps = 30 // encoding on the CPU: half the frames, a quarter of the work of NVENC's 60
	}
	l := []encCfg{{top, fps}}
	if !*flagAdaptive {
		return l
	}
	for _, f := range []float64{0.7, 0.5, 0.35, 0.25, 0.18, 0.12} {
		k := int(float64(top) * f)
		if k < 2000 {
			break
		}
		l = append(l, encCfg{k, fps})
	}
	if fps >= 40 {
		last := l[len(l)-1].kbps
		l = append(l, encCfg{min(last, max(1500, last*2/3)), fps / 2})
	}
	return l
}

// lastRung remembers the quality step the previous connection ended on, so a
// quick reconnect on a poor link doesn't start by flooding it. After 5 minutes
// it's forgotten and a new connection starts at the top. Guarded by curMu.
var (
	lastRung   int
	lastRungAt time.Time
)

func startRung() int {
	if time.Since(lastRungAt) > 5*time.Minute {
		return 0
	}
	return lastRung
}

// linkRung is the step a new connection starts on at most, from the speed of the
// PC's own link. On Wi-Fi everything crosses the air twice (PC to router, router
// to phone) next to everyone else's traffic. A 287 Mbit/s link on 2.4 GHz moved
// about 40 one way, which leaves about 17 for the stream. Starting above that
// fills the router's queue, and the first seconds lag. It climbs from there if
// the link turns out to be better.
func linkRung(ladder []encCfg, mbps float64) int {
	if mbps <= 0 {
		return 0
	}
	for i, c := range ladder {
		if c.kbps <= 5000 || float64(c.kbps) <= mbps*60 {
			return i
		}
	}
	return 0
}

// switchEncoder moves the stream to cfg (see the comment at the top of this file).
func (s *session) switchEncoder(cfg encCfg, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wantCfg = cfg
	if s.closed || s.next != nil {
		return // the switch in flight checks wantCfg when it lands
	}
	s.startLocked(why)
}

// answerPLI handles a browser's request for a keyframe. Browsers also send one
// when no frame came for about 3 seconds, which is normal on a still screen. If
// the phone shows the last frame that was sent, nothing is missing.
func (s *session) answerPLI() {
	s.mu.Lock()
	upToDate := s.shownTS != 0 && s.shownTS == lastSentTS.Load()
	s.mu.Unlock()
	if upToDate && time.Since(time.Unix(0, s.lastFrame.Load())) > time.Second {
		return
	}
	s.requestKeyframe("phone lost part of the picture")
}

// requestKeyframe sends the phone a keyframe, at most once a second.
func (s *session) requestKeyframe(why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.live == nil || s.next != nil || time.Since(s.lastSwitch) < time.Second || time.Since(s.lastKey) < time.Second {
		return
	}
	s.keyframes++
	asked := time.Now()
	s.lastKey = asked
	// Only a moving picture has a next frame to turn into a keyframe.
	if time.Since(time.Unix(0, s.lastFrame.Load())) > 50*time.Millisecond || !s.live.askKeyframe() {
		s.startLocked(why)
		return
	}
	log.Printf("[s%d] keyframe asked (%s)", s.id, why)
	time.AfterFunc(250*time.Millisecond, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.closed && s.live != nil && s.next == nil && s.lastIDR.Load() < asked.UnixNano() {
			s.startLocked("no keyframe yet")
		}
	})
}

// setScreen turns the picture off or on while the phone stays connected. Off
// stops FFmpeg, so the PC captures, encodes and sends nothing; input still works.
func (s *session) setScreen(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.screenOff == !on {
		return
	}
	s.screenOff = !on
	if on {
		s.startLocked("screen turned on")
		return
	}
	log.Printf("[s%d] screen turned off: capture stopped", s.id)
	s.live.kill()
	s.next.kill()
	s.live, s.next = nil, nil
}

// startLocked reserves the place for the next encoder and starts it in the
// background. Starting a program takes Windows tens of ms, and every frame of the
// running stream needs s.mu.
func (s *session) startLocked(why string) {
	if s.screenOff {
		return // setScreen starts it when the picture is wanted again
	}
	e := &encoder{cfg: s.wantCfg, mouse: s.mouseInVideo}
	s.next = e
	s.lastSwitch = time.Now()
	go s.launch(e, why)
}

// starting is held (shared) while an FFmpeg starts. Quitting takes it for good
// (main.go), which waits for those and lets no other start: one that starts at
// that moment isn't in the job object yet and would stay behind.
var starting sync.RWMutex

// While the PC is locked or asks for permission (UAC), every capture fails at
// once, and the phone keeps reconnecting. The first tries come right after each
// other, because the screen may just be waking up. Then they slow down, whatever
// the phone does, so a locked PC isn't kept busy.
const (
	freeMisses = 6
	missPause  = 5 * time.Second
)

var (
	misses    atomic.Int32 // captures that failed since the last picture, in any session
	lastStart atomic.Int64 // Unix ns
)

// launch starts FFmpeg for e and reads it until it ends.
func (s *session) launch(e *encoder, why string) {
	if misses.Load() >= freeMisses {
		time.Sleep(time.Until(time.Unix(0, lastStart.Load()).Add(missPause)))
		s.mu.Lock()
		wanted := s.next == e && !s.closed
		s.mu.Unlock()
		if !wanted {
			return
		}
	}
	lastStart.Store(time.Now().UnixNano())
	start := startFFmpeg
	if s.start != nil {
		start = s.start
	}
	starting.RLock()
	cmd, stdin, out, err := start(s.ff, ffmpegArgs(s.enc, e.cfg, e.mouse), canAskKeyframe(s.enc), &prefixWriter{p: fmt.Sprintf("[s%d ffmpeg] ", s.id)})
	starting.RUnlock()
	if err != nil {
		log.Printf("[s%d] ffmpeg: %v", s.id, err)
		s.encoderEnded(e, err)
		return
	}
	s.mu.Lock()
	wanted := s.next == e && !s.closed // the phone may have left or turned the picture off meanwhile
	if wanted {
		e.cmd, e.stdin, e.started = cmd, stdin, time.Now()
		s.lastSwitch = e.started
	}
	s.mu.Unlock()
	if wanted {
		log.Printf("[s%d] encoder %s (%s)", s.id, e.cfg, why)
		go s.nudgeUntilFirstFrame(e)
		time.AfterFunc(4*time.Second, func() { // a replacement that never delivers a frame is dropped
			s.mu.Lock()
			stuck := s.next == e
			if stuck {
				s.next = nil
			}
			s.mu.Unlock()
			if stuck {
				log.Printf("[s%d] new encoder gave no picture; keeping the old one", s.id)
				cmd.Process.Kill()
			}
		})
		err = pumpFLV(out, func(au []byte) { s.onFrame(e, au) })
	}
	cmd.Process.Kill() // still running if its output made no sense; Wait would never return
	cmd.Wait()
	s.encoderEnded(e, err)
}

type ffmpegStarter func(ff string, args []string, commands bool, stderr io.Writer) (*exec.Cmd, io.Writer, io.ReadCloser, error)

func startFFmpeg(ff string, args []string, commands bool, stderr io.Writer) (cmd *exec.Cmd, stdin io.Writer, out io.ReadCloser, err error) {
	cmd = exec.Command(ff, args...)
	cmd.Stderr = stderr
	if out, err = cmd.StdoutPipe(); err != nil {
		return
	}
	if commands {
		if stdin, err = cmd.StdinPipe(); err != nil {
			out.Close()
			return
		}
	}
	if err = cmd.Start(); err == nil {
		attachToJob(cmd.Process) // ffmpeg dies with the agent
	}
	return
}

// nudgeUntilFirstFrame moves the mouse 1 px and back until the new encoder has a
// picture. On a completely still screen Windows gives the capture no first frame
// until something changes, and the phone would stay black.
func (s *session) nudgeUntilFirstFrame(e *encoder) {
	for range 37 { // until launch gives up on it, 4 s after the start
		time.Sleep(100 * time.Millisecond)
		s.mu.Lock()
		waiting := s.next == e && !s.closed
		s.mu.Unlock()
		if !waiting {
			return
		}
		if time.Since(e.started) > 300*time.Millisecond { // FFmpeg isn't capturing before that
			wakeDisplay()
		}
	}
}

func (s *session) encoderEnded(e *encoder, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.next == e {
		s.next = nil
	}
	if s.live == e {
		s.live = nil
	}
	if s.closed || s.screenOff || s.live != nil || s.next != nil {
		return // stopped or replaced on purpose, or a replacement is already starting
	}
	s.captureFailedLocked(err)
}

// captureFailedLocked deals with a stream that died on its own (e.g. the display
// mode changed). It starts it again, unless it keeps failing.
func (s *session) captureFailedLocked(err error) {
	now := time.Now()
	misses.Add(1)
	s.failures = append(s.failures, now)
	for len(s.failures) > 0 && now.Sub(s.failures[0]) > 20*time.Second {
		s.failures = s.failures[1:]
	}
	if len(s.failures) >= 3 {
		log.Printf("[s%d] capture keeps stopping (%v); disconnecting so the phone reconnects", s.id, err)
		go s.close("capture failed")
		return
	}
	s.startLocked(fmt.Sprintf("capture stopped (%v), restarting", err))
}

func (s *session) onFrame(e *encoder, au []byte) {
	// writeMu makes the hand-over atomic: once the new encoder's IDR is out, no
	// frame from the old one may follow it.
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	var old *encoder
	switched := false
	if s.next == e && !s.closed {
		old, s.live, s.next, switched = s.live, e, nil, true
		s.brake.full = min(s.brake.full, float64(e.cfg.kbps))
		e.setBrake(s.brake.level)
		if s.wantCfg != e.cfg { // the target moved while this one was starting
			s.startLocked("catching up")
		}
	}
	live := s.live == e && !s.closed
	dc := s.dc
	s.mu.Unlock()
	if switched {
		misses.Store(0)
	}
	old.kill()
	if switched && dc != nil {
		s.sendRate()
	}
	if !live {
		return
	}
	now := time.Now()
	s.lastFrame.Store(now.UnixNano())
	key := len(au) > 4 && au[4]&0x1f == 7 // only keyframes start with an SPS
	if key {
		s.lastIDR.Store(now.UnixNano())
	}
	var since time.Duration // the frame before this one
	if !s.lastWrite.IsZero() {
		since = now.Sub(s.lastWrite)
	}
	s.lastWrite = now
	if !s.connected { // handshake still running: hold the frames (from the newest keyframe on)
		if switched || key {
			s.pending, s.pendingLost = s.pending[:0], false
		} else if len(s.pending) >= 240 {
			// Every frame builds on the ones before it, so a gap would show as a garbled
			// picture. Drop them all; markConnected asks for a keyframe instead.
			s.pending, s.pendingLost = nil, true
		}
		if !s.pendingLost {
			s.pending = append(s.pending, media.Sample{Data: au, Duration: since})
		}
		return
	}
	if !s.shown {
		s.shown = true
		log.Printf("[s%d] first frame out %d ms after the phone asked", s.id, time.Since(s.offerAt).Milliseconds())
	}
	s.frames.Add(1)
	s.bytes.Add(int64(len(au)))
	if err := s.writeFrame(au, since); err != nil && !errors.Is(err, io.ErrClosedPipe) {
		log.Printf("[s%d] write: %v", s.id, err)
	}
}

// writeFrame sends a frame stamped with its own time. Pion adds a sample's
// duration to the clock after the sample, which would stamp every frame with the
// time of the one before. After a pause that looks like a very late frame, and
// the phone answers by holding back the frames that follow (tens to hundreds of
// ms once typing and scrolling mix). So the clock is moved first, by an empty sample.
func (s *session) writeFrame(au []byte, since time.Duration) error {
	s.track.WriteSample(media.Sample{Duration: since})
	err := s.track.WriteSample(media.Sample{Data: au})
	if s.tail != nil {
		s.tail.Stop()
	}
	s.tail = time.AfterFunc(tailWait, func() { s.closeTail(au, 2) })
	s.tailOf = &au[0]
	return err
}

// tailWait is longer than the time between frames, so it only passes when the
// screen goes still.
const tailWait = 50 * time.Millisecond

// closeTail sends an empty packet after the last frame before a pause. A browser
// only notices a lost packet when a later one arrives, so without this a loss at
// the end of that frame left the old picture on the phone for about 3 seconds.
func (s *session) closeTail(au []byte, times int) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.tailOf != &au[0] { // another frame went out
		return
	}
	s.track.GeneratePadding(1)
	if times > 1 { // that one can get lost too
		s.tail = time.AfterFunc(tailWait, func() { s.closeTail(au, times-1) })
	}
}

// ---------- adaptive bitrate ----------
//
// The phone reports what it actually received once a second. Packet loss and
// queueing delay (ping time above the link's best) are the signs of a link
// that's too full; on Wi-Fi, delay usually climbs before packets are lost.
// Step down fast (after 2 bad seconds, or at once when it's severe) and step
// up slowly (after several clean seconds of real traffic), waiting longer
// each time a step up turns out to be too much. Only that step has to wait
// longer; the ones below it are known to fit.

type rateCtl struct {
	idx      int
	bad      int
	goodBusy float64
	upWait   int // clean busy seconds needed before trying tooMuch again
	tried    int // upWait when the last step up was made
	tooMuch  int // the last step that a step up showed to be too much
	lastUp   time.Time
	lastDown time.Time
	rtts     []float64
	out      bool      // the Wi-Fi is gone for a moment
	outAt    time.Time // when that last began
}

// quality is one report from the phone, covering about a second.
type quality struct {
	Pk   float64 `json:"pk"`   // packets received
	Ls   float64 `json:"ls"`   // packets lost for good
	Nk   float64 `json:"nk"`   // retransmissions asked for
	Jb   float64 `json:"jb"`   // jitter buffer delay, ms
	Rtt  float64 `json:"rtt"`  // ping time, ms
	Fz   float64 `json:"fz"`   // picture freezes
	Kbps float64 `json:"kbps"` // received video rate
	Gap  float64 `json:"gap"`  // time since the last packet came in, ms
	Ts   uint32  `json:"ts"`   // RTP time of the frame on the phone's screen, 0 if unknown
	Sent float64 `json:"-"`    // video rate the PC sent in that time

	Watched bool    `json:"-"` // the brake and fit deal with delay (linkwatch.go)
	Braked  bool    `json:"-"` // fewer frames are captured now
	Room    float64 `json:"-"` // what the link was seen to carry, kbit/s; 0: unknown
}

// onLink is called several times a second while the stream runs (see linkwatch.go).
func (s *session) onLink(v linkView) {
	filePace.heard(v.queue, time.Now())
	v = filePace.whole(v, time.Now())
	s.mu.Lock()
	if s.closed || s.live == nil || len(s.ladder) < 2 || !brakes(s.enc) || brakeOff.Load() {
		s.mu.Unlock()
		return
	}
	now := time.Now()
	s.linkSeen = now
	below := s.brake.update(v, float64(s.live.cfg.kbps), now)
	s.live.setBrake(s.brake.level)
	why := ""
	if s.next == nil && now.Sub(s.lastSwitch) > time.Second {
		why = s.rc.fit(below, v, s.ladder, now)
	}
	cfg := s.ladder[s.rc.idx]
	if s.brakeTest.failed(s.live, s.frames.Load(), now) {
		log.Printf("[s%d] the encoder doesn't slow down when asked; doing without that", s.id)
		brakeOff.Store(true)
		s.live.setBrake(0)
		s.brake = brake{}
	}
	s.mu.Unlock()
	if why != "" {
		s.switchEncoder(cfg, why)
	}
}

func (s *session) onQuality(q quality) {
	filePace.pinged(q.Rtt, time.Now())
	s.mu.Lock()
	s.shownTS = q.Ts
	if s.closed || s.screenOff || len(s.ladder) < 2 {
		s.mu.Unlock()
		return
	}
	now, sent := time.Now(), s.bytes.Load()
	if dt := now.Sub(s.lastReport).Seconds(); dt > 0.3 && dt < 5 { // 0: reports bunched up on the way, unknown
		q.Sent = float64(sent-s.sentBefore) * 8 / 1000 / dt
	}
	s.sentBefore, s.lastReport = sent, now
	settling := s.next != nil || time.Since(s.lastSwitch) < 2*time.Second
	q.Room = s.brake.room(now)
	q.Braked, q.Watched = s.brake.level > 0, !s.linkSeen.IsZero() && !brakeOff.Load() && now.Sub(s.linkSeen) < 2*time.Second
	why := s.rc.update(q, s.ladder, settling, time.Now())
	cfg := s.ladder[s.rc.idx]
	s.mu.Unlock()
	if why != "" {
		s.switchEncoder(cfg, why)
	}
}

// fit goes straight to the step that a link of this speed carries, if any.
func (rc *rateCtl) fit(below float64, v linkView, ladder []encCfg, now time.Time) string {
	if below <= 0 || rc.idx == len(ladder)-1 {
		return ""
	}
	from := rc.idx
	for rc.idx++; rc.idx < len(ladder)-1 && float64(ladder[rc.idx].kbps) > below; {
		rc.idx++
	}
	rc.stepped(from, now)
	return fmt.Sprintf("Wi-Fi too slow: it carries %.1f Mbit/s, delay +%.0f ms", below/850, v.queue)
}

// stepped notes that the quality went down from this step.
func (rc *rateCtl) stepped(from int, now time.Time) {
	rc.bad, rc.goodBusy = 0, 0
	if now.Sub(rc.lastUp) < 20*time.Second { // that step up was too much: wait longer next time
		rc.upWait, rc.tooMuch = min(rc.tried*2, 120), from
	}
	rc.lastDown = now
}

func (rc *rateCtl) update(q quality, ladder []encCfg, settling bool, now time.Time) string {
	if q.Rtt > 0 {
		rc.rtts = append(rc.rtts, q.Rtt)
		if len(rc.rtts) > 30 {
			rc.rtts = rc.rtts[1:]
		}
	}
	base := q.Rtt
	for _, r := range rc.rtts {
		base = min(base, r)
	}
	queue := q.Rtt - base // extra delay from packets queueing on the link
	// A mostly still screen sends few packets, and one or two lost among them say
	// nothing about the link, so the shares are taken of at least 300.
	n := max(300, q.Pk+q.Ls)
	loss, nack := q.Ls/n, q.Nk/n
	cur := ladder[rc.idx]
	load := max(q.Kbps, q.Sent)
	busy := load >= 0.3*float64(cur.kbps)
	// Wi-Fi, 2.4 GHz above all, has short delays that aren't our doing: a
	// neighbour, Bluetooth, the phone looking for other networks. Sending less
	// only helps if we're what fills the link.
	// On a full link packets keep coming, late. When none come at all the Wi-Fi is
	// gone for a moment, and lowering the quality doesn't bring it back. Wait it
	// out, up to and including the first report after it. Twice in 10 seconds is a
	// bad link all the same.
	gone := q.Gap > 250 && queue > 150
	if rc.out {
		rc.out = gone
		return ""
	}
	if gone && busy && now.Sub(rc.outAt) > 10*time.Second {
		rc.out, rc.outAt, rc.bad = true, now, 0
		return ""
	}
	if !busy {
		queue, q.Jb = 0, 0
	}
	good := loss < 0.01 && nack < 0.02 && queue < 20 && q.Jb < 80 && !q.Braked
	if q.Watched { // delay is dealt with already, and sooner
		queue, q.Jb = 0, min(q.Jb, 200)
	}
	// The phone also counts a freeze when a still screen simply sends no frames for
	// a moment. It only means trouble together with resends, loss or delay.
	froze := q.Fz > 0 && (loss > 0.01 || nack > 0.01 || queue > 40)
	// One long delay while everything still arrives is a passing spike. With more
	// going out than coming in, the link is full.
	long := queue > 150 || q.Jb > 250
	full := q.Kbps > 0 && q.Sent > 1.25*q.Kbps
	// A full buffer alone means uneven arrival, not a full link, which would delay
	// the pings too. Sending less doesn't empty it: on 2026-12-31 the quality went
	// from 5 to 1.6 Mbit/s while the buffer stayed at 121-131 ms.
	held := q.Jb > 120 && (queue > 40 || loss > 0.01 || nack > 0.02)
	severe := loss > 0.12 || (long && full)
	bad := severe || long || loss > 0.03 || nack > 0.08 || (queue > 40 && q.Rtt > 50) || held || froze
	good = good && !froze
	if settling { // a switch is under way; judge the new setting once it's running
		rc.bad, rc.goodBusy = 0, 0
		return ""
	}
	if bad {
		rc.bad++
		rc.goodBusy = 0
	} else {
		rc.bad = 0
	}
	if (severe || rc.bad >= 2) && rc.idx < len(ladder)-1 {
		step, from := 1, rc.idx
		if severe || long {
			step = 2
		}
		rc.idx = min(len(ladder)-1, rc.idx+step)
		// More went out than came in: what came in is all the link can carry. Go
		// straight below it instead of feeling the way down while the queue grows.
		if full {
			for rc.idx < len(ladder)-1 && float64(ladder[rc.idx].kbps) > 0.85*q.Kbps {
				rc.idx++
			}
		}
		rc.stepped(from, now)
		return fmt.Sprintf("Wi-Fi struggling: loss %.1f%%, resends %.1f%%, delay +%.0f ms, buffer %.0f ms, freezes %.0f",
			loss*100, nack*100, queue, q.Jb, q.Fz)
	}
	switch {
	case good && busy:
		rc.goodBusy++
	case good && q.Pk > 0: // light traffic proves less about the link, so it counts for less
		rc.goodBusy += 0.25
	case !good:
		rc.goodBusy = 0
	} // seconds with nothing sent (still screen) neither count nor reset
	wait := rc.upWait
	if rc.idx-1 > rc.tooMuch { // below the step that failed there's no reason to wait long
		wait = min(wait, 6)
	}
	// Seen to have room for more, or not even for the next step.
	next := rc.idx - 1
	if q.Room > 0 && rc.idx > 0 {
		if float64(ladder[next].kbps) > 0.9*q.Room {
			wait = max(wait, 30)
		} else if next > rc.tooMuch && float64(ladder[next].kbps) < 0.6*q.Room {
			wait = min(wait, 2)
			for next > rc.tooMuch+1 && float64(ladder[next-1].kbps) < 0.6*q.Room {
				next--
			}
		}
	}
	if rc.idx > 0 && rc.goodBusy >= float64(wait) {
		rc.tried = rc.upWait
		rc.idx = next
		rc.goodBusy = 0
		rc.lastUp = now
		if rc.idx <= rc.tooMuch && now.Sub(rc.lastDown) > time.Minute {
			rc.upWait = max(6, rc.upWait/2)
		}
		return "Wi-Fi clear, stepping up"
	}
	return ""
}

func flagSet(name string) bool {
	set := false
	flag.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

// markConnected sends any frames made during the handshake, then streams live.
func (s *session) markConnected() {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.connected {
		return
	}
	for _, smp := range s.pending {
		s.writeFrame(smp.Data, smp.Duration)
	}
	if len(s.pending) > 0 && !s.shown {
		s.shown = true
		log.Printf("[s%d] first frame out %d ms after the phone asked", s.id, time.Since(s.offerAt).Milliseconds())
	}
	s.pending, s.connected = nil, true
	if s.pendingLost {
		s.requestKeyframe("the handshake took long")
	}
}

// sendRate tells the phone the current quality step (for the stats and the yellow dot).
func (s *session) sendRate() {
	s.mu.Lock()
	dc, live := s.dc, s.live
	s.mu.Unlock()
	if dc == nil || live == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
		return
	}
	b, _ := json.Marshal(map[string]any{"t": "rate", "kbps": live.cfg.kbps, "fps": live.cfg.fps, "top": s.ladder[0].kbps, "enc": s.enc})
	dc.SendText(string(b))
}
