package main

// Cost of the streaming path, measured with made-up video. Everything stays on
// 127.0.0.1, so Windows never asks about the firewall.
//
//	go test -run xxx -bench .                    the FLV path alone
//	FINGERTIP_PERF=10s go test -run StreamCost -v   a whole stream, sent to a
//	                                             second process for that long

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

const perfFrame = 20_000_000 / 60 / 8 // bytes in one frame at 20 Mbit/s and 60 fps

func flvTag(typ byte, body []byte) []byte {
	n := len(body)
	t := append([]byte{typ, byte(n >> 16), byte(n >> 8), byte(n), 0, 0, 0, 0, 0, 0, 0}, body...)
	return binary.BigEndian.AppendUint32(t, uint32(n+11))
}

func nal(typ byte, size int, rnd *rand.Rand) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(size))
	b = append(b, 0x60|typ)
	for len(b) < 4+size {
		b = append(b, byte(1+rnd.Intn(255))) // no zeros, so no accidental start codes
	}
	return b
}

// flvHead is what FFmpeg sends first: file header, metadata, SPS/PPS.
func flvHead() []byte {
	out := append([]byte("FLV\x01\x01\x00\x00\x00\x09"), 0, 0, 0, 0)
	out = append(out, flvTag(18, make([]byte, 300))...)
	cfg := []byte{0x17, 0, 0, 0, 0, 1, 0x42, 0xc0, 0x33, 0xff, 0xe1, 0, 4, 0x67, 0x42, 0xc0, 0x33, 1, 0, 4, 0x68, 0xce, 0x3c, 0x80}
	return append(out, flvTag(9, cfg)...)
}

func flvFrame(key bool, size int, rnd *rand.Rand) []byte {
	head := byte(0x27)
	typ := byte(1)
	if key {
		head, typ = 0x17, 5
	}
	return flvTag(9, append([]byte{head, 1, 0, 0, 0}, nal(typ, size, rnd)...))
}

// flvSource plays a header and then frames, one per interval (0: no waiting).
type flvSource struct {
	head   []byte
	frames [][]byte
	left   int
	every  time.Duration
	next   time.Time
	cur    []byte
	i      int
	born   time.Time // when the newest frame became readable
}

func (f *flvSource) Read(p []byte) (int, error) {
	if len(f.cur) == 0 {
		switch {
		case f.head != nil:
			f.cur, f.head = f.head, nil
		case f.left == 0:
			return 0, io.EOF
		default:
			if f.every > 0 {
				if f.next.IsZero() {
					f.next = time.Now()
				}
				f.next = f.next.Add(f.every)
				time.Sleep(time.Until(f.next))
			}
			f.cur, f.born = f.frames[f.i%len(f.frames)], time.Now()
			f.i++
			f.left--
		}
	}
	n := copy(p, f.cur)
	f.cur = f.cur[n:]
	return n, nil
}

func newSource(frames int, every time.Duration) *flvSource {
	rnd := rand.New(rand.NewSource(1))
	f := &flvSource{head: flvHead(), left: frames, every: every}
	for i := 0; i < 8; i++ {
		f.frames = append(f.frames, flvFrame(false, perfFrame, rnd))
	}
	return f
}

func TestPumpFLV(t *testing.T) {
	rnd := rand.New(rand.NewSource(2))
	sc := []byte{0, 0, 0, 1}
	aud, slice, idr := nal(9, 2, rnd), nal(1, 5000, rnd), nal(5, 9000, rnd)
	ownSPS := nal(7, 10, rnd)
	tag := func(head byte, nals ...[]byte) []byte {
		return flvTag(9, append([]byte{head, 1, 0, 0, 0}, bytes.Join(nals, nil)...))
	}
	annexB := func(nals ...[]byte) (out []byte) {
		for _, n := range nals {
			out = append(append(out, sc...), n[4:]...)
		}
		return
	}
	spspps := append(append(append([]byte{}, sc...), 0x67, 0x42, 0xc0, 0x33), append(sc, 0x68, 0xce, 0x3c, 0x80)...)
	cut := append([]byte{}, slice...)
	cut[2] = 0xff // claims more bytes than there are
	in := bytes.Join([][]byte{flvHead(),
		tag(0x17, idr), tag(0x27, slice), tag(0x27, aud, slice, aud, slice), tag(0x17, aud, ownSPS, idr),
		flvTag(8, []byte{1, 2, 3}), tag(0x27, slice, cut), tag(0x27, aud), tag(0x17, idr)}, nil)
	want := [][]byte{append(spspps[:len(spspps):len(spspps)], annexB(idr)...), annexB(slice), annexB(slice, slice),
		annexB(ownSPS, idr), annexB(slice), append(spspps[:len(spspps):len(spspps)], annexB(idr)...)}
	var got [][]byte // kept without copying, like session.pending
	pumpFLV(bytes.NewReader(in), func(au []byte) { got = append(got, au) })
	if len(got) != len(want) {
		t.Fatalf("got %d frames, want %d", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Errorf("frame %d differs (%d bytes, want %d)", i, len(got[i]), len(want[i]))
		}
	}
}

// A phone that lost a packet asks for it again and must get it.
func TestResend(t *testing.T) {
	pc := phoneOffer(t)
	type got struct {
		seq     uint16
		resent  bool
		payload string
	}
	pkts := make(chan got, 5000)
	var ssrc atomic.Uint32
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		ssrc.Store(uint32(tr.SSRC()))
		for {
			p, a, err := tr.ReadRTP()
			if err != nil {
				return
			}
			pkts <- got{p.SequenceNumber, a.Get(webrtc.AttributeRtxSsrc) != nil, string(p.Payload)}
		}
	})
	s, e := agentSession(t, *pc.LocalDescription(), func(a webrtc.SessionDescription) {
		if err := pc.SetRemoteDescription(a); err != nil {
			t.Fatal(err)
		}
	})
	defer s.pc.Close()
	// Pion hands over resent packets along with later ones, so keep streaming.
	go pumpFLV(newSource(100, 10*time.Millisecond), func(au []byte) { s.onFrame(e, au) })
	var first got
	seen := 0
	for deadline := time.After(5 * time.Second); ; {
		select {
		case p := <-pkts:
			seen++
			if seen == 20 {
				first = p
				pc.WriteRTCP([]rtcp.Packet{&rtcp.TransportLayerNack{MediaSSRC: ssrc.Load(), Nacks: rtcp.NackPairsFromSequenceNumbers([]uint16{p.seq})}})
			} else if seen > 20 && p.resent {
				if p.seq != first.seq || p.payload != first.payload {
					t.Fatal("the resent packet isn't the one asked for")
				}
				return
			}
		case <-deadline:
			t.Fatalf("no resend (%d packets seen)", seen)
		}
	}
}

// Every frame must carry its own time, also after a pause. A phone that sees
// late-looking frames delays the ones after them.
func TestFrameTimes(t *testing.T) {
	pc := phoneOffer(t)
	stamps := make(chan uint32, 20)
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			if p.Marker {
				stamps <- p.Timestamp
			}
		}
	})
	s, e := agentSession(t, *pc.LocalDescription(), func(a webrtc.SessionDescription) {
		if err := pc.SetRemoteDescription(a); err != nil {
			t.Fatal(err)
		}
	})
	defer s.pc.Close()
	frame := []byte{0, 0, 0, 1, 0x41, 1, 2, 3}
	var last uint32
	var sent time.Time
	for i, pause := range []time.Duration{0, 20, 300, 20, 100, 20} {
		time.Sleep(pause * time.Millisecond)
		now := time.Now()
		s.onFrame(e, frame)
		select {
		case ts := <-stamps:
			got, want := time.Duration(ts-last)*time.Second/90000, now.Sub(sent)
			if i > 0 && (got-want).Abs() > 5*time.Millisecond {
				t.Errorf("frame %d came %v after the one before, stamped %v", i, want, got)
			}
			last, sent = ts, now
		case <-time.After(5 * time.Second):
			t.Fatal("frame missing")
		}
	}
}

// A frame still on its way when the phone leaves must not bring the session
// back: that would start an FFmpeg nobody stops.
func TestLateFrameAfterClose(t *testing.T) {
	e := &encoder{cfg: encCfg{20000, 60}}
	s := &session{closed: true, next: e, wantCfg: encCfg{14000, 60}}
	s.onFrame(e, []byte{0, 0, 0, 1, 0x67})
	if s.live != nil || s.next != e {
		t.Fatal("the closed session took a new encoder")
	}
}

// The phone must be told the same as with Pion's default setup.
func TestAnswerUnchanged(t *testing.T) {
	offer := *phoneOffer(t).LocalDescription()
	lines := func(m *webrtc.MediaEngine, ir *interceptor.Registry, err error) (out []string) {
		if err != nil {
			t.Fatal(err)
		}
		se := webrtc.SettingEngine{}
		se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled) // its port makes Windows Firewall ask
		se.SetIncludeLoopbackCandidate(true)
		se.SetIPFilter(net.IP.IsLoopback)
		pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(ir), webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			t.Fatal(err)
		}
		defer pc.Close()
		track, _ := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264}, "video", "fingertip")
		pc.AddTrack(track)
		pc.SetRemoteDescription(offer)
		a, err := pc.CreateAnswer(nil) // never applied, so no sockets are opened
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(a.SDP, "\r\n") {
			if strings.HasPrefix(l, "m=") || strings.HasPrefix(l, "a=rtpmap") || strings.HasPrefix(l, "a=fmtp") ||
				strings.HasPrefix(l, "a=rtcp-fb") || strings.HasPrefix(l, "a=extmap") {
				out = append(out, l)
			}
		}
		slices.Sort(out) // Pion lists the extensions in random order
		return
	}
	m, ir := &webrtc.MediaEngine{}, &interceptor.Registry{}
	m.RegisterDefaultCodecs()
	m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: playoutURI}, webrtc.RTPCodecTypeVideo) // ours, on purpose
	want := lines(m, ir, webrtc.RegisterDefaultInterceptors(m, ir))
	if got := lines(mediaSetup()); len(want) < 10 || !slices.Equal(got, want) {
		t.Errorf("answer changed:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func BenchmarkPumpFLV(b *testing.B) {
	b.ReportAllocs()
	b.SetBytes(perfFrame)
	n := 0
	pumpFLV(newSource(b.N, 0), func(au []byte) { n += len(au) })
	if n < b.N*perfFrame {
		b.Fatal("frames missing")
	}
}

func BenchmarkCursorNorm(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		cursorNorm()
	}
}

func BenchmarkClipSeq(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		clipSeq()
	}
}

// loopbackAPI is the agent's WebRTC setup (or, for the phone's side, a plain
// one that asks for everything a browser would), but only on 127.0.0.1.
func loopbackAPI(t testing.TB, phone bool) *webrtc.API {
	mux, err := ice.NewMultiUDPMuxFromPort(0, ice.UDPMuxFromPortWithNetworks(ice.NetworkTypeUDP4),
		ice.UDPMuxFromPortWithLoopback(), ice.UDPMuxFromPortWithIPFilter(net.IP.IsLoopback))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mux.Close() })
	se := webrtc.SettingEngine{}
	se.SetICEUDPMux(mux)
	se.SetIncludeLoopbackCandidate(true)
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled) // its port makes Windows Firewall ask
	se.SetIPFilter(net.IP.IsLoopback)
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	var m *webrtc.MediaEngine
	var ir *interceptor.Registry
	if phone {
		m, ir = &webrtc.MediaEngine{}, &interceptor.Registry{}
		if err := m.RegisterDefaultCodecs(); err != nil {
			t.Fatal(err)
		}
		if err := webrtc.RegisterDefaultInterceptors(m, ir); err != nil {
			t.Fatal(err)
		}
		if os.Getenv("FINGERTIP_GCM") == "" {
			se.SetSRTPProtectionProfiles(0x0001) // AES128_CM_HMAC_SHA1_80, the one every browser has
		}
	} else if m, ir, err = mediaSetup(); err != nil {
		t.Fatal(err)
	}
	return webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(ir), webrtc.WithSettingEngine(se))
}

// phoneOffer makes the phone's side of a connection: a video receiver and the
// control channel.
func phoneOffer(t testing.TB) *webrtc.PeerConnection {
	pc, err := loopbackAPI(t, true).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	pc.CreateDataChannel("ctl", nil)
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	g := webrtc.GatheringCompletePromise(pc)
	pc.SetLocalDescription(offer)
	<-g
	return pc
}

// agentSession answers an offer the way handleOffer does, without the HTTP
// part, FFmpeg, mouse or clipboard. It is returned once connected.
func agentSession(t testing.TB, offer webrtc.SessionDescription, answer func(webrtc.SessionDescription)) (*session, *encoder) {
	pc, err := loopbackAPI(t, false).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	track, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{
		MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
	}, "video", "fingertip")
	if err != nil {
		t.Fatal(err)
	}
	sender, err := pc.AddTrack(track)
	if err != nil {
		t.Fatal(err)
	}
	e := &encoder{cfg: encCfg{20000, 60}, cmd: &exec.Cmd{}}
	s := &session{pc: pc, track: track, in: &inputState{}, live: e, ladder: []encCfg{e.cfg}, wantCfg: e.cfg, connected: true, shown: true}
	go func() {
		for {
			if _, _, err := sender.ReadRTCP(); err != nil {
				return
			}
		}
	}()
	up := make(chan struct{})
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		if st == webrtc.PeerConnectionStateConnected {
			close(up)
		}
	})
	if err := pc.SetRemoteDescription(offer); err != nil {
		t.Fatal(err)
	}
	s.sound.track = addSoundTrack(pc, offer)
	ans, err := pc.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	g := webrtc.GatheringCompletePromise(pc)
	pc.SetLocalDescription(ans)
	<-g
	answer(*pc.LocalDescription())
	select {
	case <-up:
	case <-time.After(10 * time.Second):
		t.Fatal("did not connect")
	}
	return s, e
}

// TestPerfPhone is the second process of TestStreamCost, not a test by itself.
func TestPerfPhone(t *testing.T) {
	if os.Getenv("FINGERTIP_PERF_PHONE") == "" {
		t.Skip("helper process")
	}
	pc := phoneOffer(t)
	var frames, packets atomic.Int64
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			packets.Add(1)
			if p.Marker {
				frames.Add(1)
			}
		}
	})
	b, _ := json.Marshal(pc.LocalDescription())
	fmt.Printf("OFFER %s\n", b)
	in := bufio.NewReaderSize(os.Stdin, 1<<16)
	line, _ := in.ReadBytes('\n')
	var ans webrtc.SessionDescription
	if err := json.Unmarshal(line, &ans); err != nil {
		t.Fatal(err)
	}
	if err := pc.SetRemoteDescription(ans); err != nil {
		t.Fatal(err)
	}
	in.ReadByte() // until the other side is done
	fmt.Printf("GOT %d frames, %d packets\n", frames.Load(), packets.Load())
}

// TestStreamCost streams 20 Mbit/s at 60 fps to another process and reports
// what this side used. Use -cpuprofile to see where it goes.
func TestStreamCost(t *testing.T) {
	dur, _ := time.ParseDuration(os.Getenv("FINGERTIP_PERF"))
	if dur <= 0 {
		t.Skip("set FINGERTIP_PERF=10s to run")
	}
	t.Logf("start: private %s", mb(privateBytes()))
	cmd := exec.Command(os.Args[0], "-test.run=^TestPerfPhone$")
	cmd.Env = append(os.Environ(), "FINGERTIP_PERF_PHONE=1")
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	rd := bufio.NewReaderSize(out, 1<<16)
	var offer webrtc.SessionDescription
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if js, ok := strings.CutPrefix(line, "OFFER "); ok {
			if err := json.Unmarshal([]byte(js), &offer); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	s, e := agentSession(t, offer, func(a webrtc.SessionDescription) {
		b, _ := json.Marshal(a)
		in.Write(append(b, '\n'))
	})
	src := newSource(int(dur.Seconds()*60), time.Second/60)
	runtime.GC()
	t.Logf("connected: private %s", mb(privateBytes()))
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	c0, t0 := cpuTime(), time.Now()
	lat := make([]time.Duration, 0, src.left)
	pumpFLV(src, func(au []byte) {
		s.onFrame(e, au)
		lat = append(lat, time.Since(src.born)) // frame readable -> last packet handed to Windows
	})
	c1, el := cpuTime(), time.Since(t0)
	runtime.ReadMemStats(&m1)
	n := float64(s.frames.Load())
	t.Logf("%.0f frames in %.1f s: CPU %.2f%% of one thread, %.0f us/frame", n, el.Seconds(), 100*(c1-c0).Seconds()/el.Seconds(), float64((c1-c0).Microseconds())/n)
	slices.Sort(lat)
	pc := func(p float64) int64 { return lat[int(p*float64(len(lat)-1))].Microseconds() }
	t.Logf("frame in -> last packet out: p50 %d us, p95 %d, p99 %d, p99.9 %d, max %d", pc(.5), pc(.95), pc(.99), pc(.999), pc(1))
	t.Logf("per frame: %.0f allocs, %.0f KB; %d GCs", float64(m1.Mallocs-m0.Mallocs)/n, float64(m1.TotalAlloc-m0.TotalAlloc)/n/1024, m1.NumGC-m0.NumGC)
	t.Logf("streaming: heap %s, private %s", mb(m1.HeapInuse), mb(privateBytes()))
	in.Close()
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			break
		}
		if strings.HasPrefix(line, "GOT") {
			t.Log("phone: " + strings.TrimSpace(line))
		}
	}
	s.close("test over")
	time.Sleep(time.Second)
	runtime.ReadMemStats(&m1)
	t.Logf("session closed: heap %s, private %s", mb(m1.HeapInuse), mb(privateBytes()))
	t0 = time.Now()
	freeIdleMemory()
	el = time.Since(t0)
	runtime.ReadMemStats(&m1)
	t.Logf("memory given back in %s: heap %s, private %s, %d goroutines", el, mb(m1.HeapInuse), mb(privateBytes()), runtime.NumGoroutine())
}

func mb(n uint64) string { return fmt.Sprintf("%.1f MB", float64(n)/(1<<20)) }

func privateBytes() uint64 {
	var c struct {
		cb, faults                                                   uint32
		peakWS, ws, qpPaged, qPaged, qpNon, qNon, pagefile, peakPage uintptr
	}
	c.cb = uint32(unsafe.Sizeof(c))
	kernel32.NewProc("K32GetProcessMemoryInfo").Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&c)), uintptr(c.cb))
	return uint64(c.pagefile)
}

func cpuTime() time.Duration {
	var c, e, k, u windows.Filetime
	windows.GetProcessTimes(windows.CurrentProcess(), &c, &e, &k, &u)
	d := func(f windows.Filetime) time.Duration {
		return time.Duration(int64(f.HighDateTime)<<32|int64(f.LowDateTime)) * 100
	}
	return d(k) + d(u)
}
