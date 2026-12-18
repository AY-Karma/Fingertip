package main

// Capture + encode, and keeping the stream healthy on a changing Wi-Fi link.
//
// FFmpeg can't change bitrate or emit a keyframe on request while it runs, so
// both are done by starting a fresh FFmpeg next to the running one. The old one
// keeps streaming until the new one delivers its first frame (always an IDR),
// then it is stopped. The picture never pauses, and the phone gets a clean
// keyframe, which is what it needs after unrecoverable packet loss (with
// intra-refresh there are no other keyframes, so without this a lost packet
// can freeze the picture for good).

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

type encCfg struct{ kbps, fps int }

func (c encCfg) String() string {
	return fmt.Sprintf("%.1f Mbit/s @ %d fps", float64(c.kbps)/1000, c.fps)
}

type encoder struct {
	cfg encCfg
	cmd *exec.Cmd
}

// The PC's video encoder, picked once at startup: the first of these that works.
// Hardware encoders cost almost no CPU; x264 (the CPU) is the fallback for
// PCs without one, and runs at 30 fps unless -fps says otherwise.
var encoderKinds = []struct{ id, label string }{
	{"nvenc", "NVIDIA NVENC"},
	{"amf", "AMD AMF"},
	{"qsv", "Intel Quick Sync"},
	{"x264", "CPU (x264, uses more CPU)"},
}

var chosenEncoder = "nvenc"

func ffmpegArgs(c encCfg) []string {
	return ffmpegArgsFor(chosenEncoder, c, []string{
		// FLV is length-prefixed, so each frame is forwarded the moment it is complete.
		"-flush_packets", "1", "-flvflags", "no_duration_filesize", "-f", "flv", "pipe:1"})
}

func ffmpegArgsFor(kind string, c encCfg, output []string) []string {
	rate := strconv.Itoa(c.kbps) + "k"
	// VBV of one frame (e.g. 20 Mbit/s @ 60 fps = 333 kbit) keeps every frame about
	// the same size, so Wi-Fi never sees bursts.
	buf := strconv.Itoa(c.kbps*1000/c.fps + 1)
	if *flagBufsize != "" {
		buf = *flagBufsize
	}
	gop := strconv.Itoa(*flagGOP)
	rc := []string{"-b:v", rate, "-maxrate", rate, "-bufsize", buf, "-bf", "0"}
	a := []string{"-hide_banner", "-loglevel", "warning",
		"-fflags", "nobuffer", "-probesize", "32", "-analyzeduration", "0",
		// dup_frames=0: when nothing on screen changes, no frames are captured,
		// encoded or sent, so a still desktop costs almost nothing.
		"-f", "lavfi", "-i", fmt.Sprintf("ddagrab=output_idx=%d:framerate=%d:draw_mouse=1:dup_frames=0", *flagOutput, c.fps)}
	switch kind {
	case "nvenc": // takes the captured GPU frames directly
		a = append(a, "-c:v", "h264_nvenc", "-preset", "p1", "-tune", "ull", "-zerolatency", "1", "-delay", "0", "-rc", "cbr")
		a = append(a, rc...)
		a = append(a, "-g", gop, "-profile:v", "baseline", "-intra-refresh", "1", "-single-slice-intra-refresh", "1")
	case "amf": // takes GPU frames directly; no intra refresh, so a long GOP and keyframes on request
		a = append(a, "-c:v", "h264_amf", "-usage", "ultralowlatency", "-quality", "speed", "-rc", "cbr")
		a = append(a, rc...)
		a = append(a, "-g", "6000", "-profile:v", "constrained_baseline")
	case "qsv":
		a = append(a, "-vf", "hwmap=derive_device=qsv,format=qsv",
			"-c:v", "h264_qsv", "-preset", "veryfast", "-look_ahead", "0", "-async_depth", "1")
		a = append(a, rc...)
		a = append(a, "-g", gop, "-profile:v", "baseline", "-int_ref_type", "1", "-int_ref_cycle_size", gop)
	case "x264": // frames come back from the GPU to the CPU
		a = append(a, "-vf", "hwdownload,format=bgra,format=yuv420p",
			"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency")
		a = append(a, rc...)
		a = append(a, "-g", gop, "-profile:v", "baseline", "-intra-refresh", "1")
	}
	return append(a, output...)
}

// pickEncoder tries each encoder with one real captured frame and keeps the
// first that works (about half a second each).
func pickEncoder(ff string) {
	want := strings.ToLower(*flagEncoder)
	for _, k := range encoderKinds {
		if want != "auto" && want != k.id {
			continue
		}
		args := ffmpegArgsFor(k.id, encCfg{4000, 30}, []string{"-frames:v", "1", "-f", "null", "-"})
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		out, err := exec.CommandContext(ctx, ff, args...).CombinedOutput()
		cancel()
		if err == nil {
			chosenEncoder = k.id
			log.Printf("video encoder: %s", k.label)
			return
		}
		if want != "auto" {
			log.Fatalf("encoder %s doesn't work on this PC: %s", k.id, strings.TrimSpace(string(out)))
		}
	}
	if want != "auto" {
		log.Fatalf("unknown -encoder %q (use auto, nvenc, amf, qsv or x264)", want)
	}
	log.Fatal("no video encoder works on this PC (not even x264); is the screen captureable? Try updating graphics drivers")
}

// parseKbps reads "20M", "8000k" or "8000000".
func parseKbps(s string) int {
	s = strings.TrimSpace(s)
	mult := 0.001
	switch {
	case strings.HasSuffix(s, "M"), strings.HasSuffix(s, "m"):
		mult, s = 1000, s[:len(s)-1]
	case strings.HasSuffix(s, "K"), strings.HasSuffix(s, "k"):
		mult, s = 1, s[:len(s)-1]
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v <= 0 {
		log.Fatalf("bad -bitrate %q (use e.g. 20M)", *flagBitrate)
	}
	return int(v * mult)
}

// buildLadder: the quality steps the stream can move between. Resolution stays
// 1440p; only the bitrate drops, and on the last step the frame rate halves so
// each frame still gets enough bits to stay sharp.
func buildLadder() []encCfg {
	top, fps := parseKbps(*flagBitrate), *flagFPS
	if chosenEncoder == "x264" && !flagSet("fps") {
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
		l = append(l, encCfg{max(1500, l[len(l)-1].kbps*2/3), fps / 2})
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

// requestKeyframe answers the phone's keyframe requests (PLI), at most once a second.
func (s *session) requestKeyframe(why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.live == nil || s.next != nil || time.Since(s.lastSwitch) < time.Second {
		return
	}
	s.keyframes++
	s.startLocked(why)
}

func (s *session) startLocked(why string) {
	e := &encoder{cfg: s.wantCfg}
	cmd := exec.Command(s.ff, ffmpegArgs(e.cfg)...)
	cmd.Stderr = prefixWriter{fmt.Sprintf("[s%d ffmpeg] ", s.id)}
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		log.Printf("[s%d] ffmpeg: %v", s.id, err)
		return
	}
	attachToJob(cmd.Process) // ffmpeg dies with the agent
	e.cmd = cmd
	s.next = e
	s.lastSwitch = time.Now()
	log.Printf("[s%d] encoder %s (%s)", s.id, e.cfg, why)
	go s.runEncoder(e, out)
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
}

func (s *session) runEncoder(e *encoder, out io.Reader) {
	err := pumpFLV(out, func(au []byte) { s.onFrame(e, au) })
	e.cmd.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.next == e {
		s.next = nil
	}
	if s.live == e {
		s.live = nil
	}
	if s.closed || s.live != nil || s.next != nil {
		return // replaced on purpose, or a replacement is already starting
	}
	// The stream died on its own (e.g. the display mode changed). Start it
	// again, unless it keeps failing.
	now := time.Now()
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
	if s.next == e {
		old, s.live, s.next, switched = s.live, e, nil, true
		if s.wantCfg != e.cfg { // the target moved while this one was starting
			s.startLocked("catching up")
		}
	}
	live := s.live == e
	dc := s.dc
	s.mu.Unlock()
	if old != nil {
		old.cmd.Process.Kill()
	}
	if switched && dc != nil {
		s.sendRate()
	}
	if !live {
		return
	}
	now := time.Now()
	d := time.Second / time.Duration(e.cfg.fps)
	if !s.lastWrite.IsZero() {
		d = now.Sub(s.lastWrite)
	}
	s.lastWrite = now
	if !s.connected { // handshake still running: hold the frames (from the newest keyframe on)
		if switched {
			s.pending = s.pending[:0]
		}
		if len(s.pending) < 240 {
			s.pending = append(s.pending, media.Sample{Data: au, Duration: d})
		}
		return
	}
	if !s.shown {
		s.shown = true
		log.Printf("[s%d] first frame out %d ms after the phone asked", s.id, time.Since(s.offerAt).Milliseconds())
	}
	s.frames.Add(1)
	s.bytes.Add(int64(len(au)))
	if err := s.track.WriteSample(media.Sample{Data: au, Duration: d}); err != nil && !errors.Is(err, io.ErrClosedPipe) {
		log.Printf("[s%d] write: %v", s.id, err)
	}
}

// ---------- adaptive bitrate ----------
//
// The phone reports what it actually received once a second. Packet loss and
// queueing delay (ping time above the link's best) are the signs of a link
// that's too full; on Wi-Fi, delay usually climbs before packets are lost.
// Step down fast (after 2 bad seconds, or at once when it's severe) and step
// up slowly (after several clean seconds of real traffic), waiting longer
// each time a step up turns out to be too much.

type rateCtl struct {
	idx      int
	bad      int
	goodBusy int
	upWait   int // clean busy seconds needed before trying the next step up
	lastUp   time.Time
	lastDown time.Time
	rtts     []float64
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
}

func (s *session) onQuality(q quality) {
	s.mu.Lock()
	if s.closed || len(s.ladder) < 2 {
		s.mu.Unlock()
		return
	}
	settling := s.next != nil || time.Since(s.lastSwitch) < 2*time.Second
	why := s.rc.update(q, s.ladder, settling, time.Now())
	cfg := s.ladder[s.rc.idx]
	s.mu.Unlock()
	if why != "" {
		s.switchEncoder(cfg, why)
	}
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
	loss, nack := 0.0, 0.0
	if n := q.Pk + q.Ls; n >= 30 { // too few packets to judge on a still screen
		loss, nack = q.Ls/n, q.Nk/n
	}
	cur := ladder[rc.idx]
	busy := q.Kbps >= 0.3*float64(cur.kbps)
	severe := loss > 0.12 || queue > 150 || q.Jb > 250
	bad := severe || loss > 0.03 || nack > 0.08 || (queue > 40 && q.Rtt > 50) || q.Jb > 120 || q.Fz > 0
	good := loss < 0.01 && nack < 0.02 && queue < 20 && q.Jb < 80 && q.Fz == 0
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
		step := 1
		if severe {
			step = 2
		}
		rc.idx = min(len(ladder)-1, rc.idx+step)
		rc.bad = 0
		if now.Sub(rc.lastUp) < 20*time.Second { // that step up was too much: wait longer next time
			rc.upWait = min(rc.upWait*2, 120)
		}
		rc.lastDown = now
		return fmt.Sprintf("Wi-Fi struggling: loss %.1f%%, resends %.1f%%, delay +%.0f ms, buffer %.0f ms",
			loss*100, nack*100, queue, q.Jb)
	}
	switch {
	case good && busy:
		rc.goodBusy++
	case !good:
		rc.goodBusy = 0
	} // idle seconds (still screen) neither count nor reset
	if rc.idx > 0 && rc.goodBusy >= rc.upWait {
		rc.idx--
		rc.goodBusy = 0
		rc.lastUp = now
		if now.Sub(rc.lastDown) > time.Minute {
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
		s.track.WriteSample(smp)
	}
	if len(s.pending) > 0 && !s.shown {
		s.shown = true
		log.Printf("[s%d] first frame out %d ms after the phone asked", s.id, time.Since(s.offerAt).Milliseconds())
	}
	s.pending, s.connected = nil, true
}

// sendRate tells the phone the current quality step (for the stats and the yellow dot).
func (s *session) sendRate() {
	s.mu.Lock()
	dc, live := s.dc, s.live
	s.mu.Unlock()
	if dc == nil || live == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
		return
	}
	b, _ := json.Marshal(map[string]any{"t": "rate", "kbps": live.cfg.kbps, "fps": live.cfg.fps, "top": s.ladder[0].kbps})
	dc.SendText(string(b))
}
