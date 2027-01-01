package main

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/interceptor/pkg/report"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/transport/v5"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// rtcAPI hands out the WebRTC API for the PC's current network addresses. The
// media socket is bound to the addresses that exist when it's made, so it is
// made again when they change: Fingertip can start before the Wi-Fi is up, and
// the router can hand out a new address later.
type rtcAPI struct {
	mu    sync.Mutex
	api   *webrtc.API
	mux   io.Closer
	addrs string
	conns []transport.UDPConn // the mux's sockets
}

// alive tells whether the sockets still work. Pion stops for good at the first
// error on one and closes it, for example when the network adapter is reset.
// With the same address afterwards nothing else would show it, and no phone
// could connect until Fingertip is restarted.
func (a *rtcAPI) alive() bool {
	for _, c := range a.conns {
		if c.SetWriteDeadline(time.Time{}) != nil {
			return false
		}
	}
	return true
}

// socketList remembers the sockets Pion opens.
type socketList struct {
	transport.Net
	conns []transport.UDPConn
}

func (l *socketList) ListenUDP(network string, addr *net.UDPAddr) (transport.UDPConn, error) {
	c, err := l.Net.ListenUDP(network, addr)
	if err == nil {
		l.conns = append(l.conns, c)
	}
	return c, err
}

func (a *rtcAPI) get() (*webrtc.API, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ifs, _ := net.InterfaceAddrs()
	addrs := strings.Join(mediaIPs(lanIPs(), ifs), " ")
	if a.api != nil && addrs == a.addrs && a.alive() {
		return a.api, nil
	}
	if a.mux != nil {
		log.Printf("network changed or restarted, now on %s", addrs)
		a.mux.Close()
		a.api, a.mux = nil, nil
	}
	api, mux, conns, err := newAPI()
	if err != nil {
		return nil, err
	}
	a.api, a.mux, a.addrs, a.conns = api, mux, addrs, conns
	return api, nil
}

func newAPI() (*webrtc.API, io.Closer, []transport.UDPConn, error) {
	m, ir, err := mediaSetup()
	if err != nil {
		return nil, nil, nil, err
	}
	se := webrtc.SettingEngine{}
	mn, err := newMediaNet()
	if err != nil {
		return nil, nil, nil, err
	}
	socks := &socketList{Net: mn}
	udpMux, err := ice.NewMultiUDPMuxFromPort(*flagUDP, ice.UDPMuxFromPortWithNetworks(ice.NetworkTypeUDP4), ice.UDPMuxFromPortWithNet(socks), ice.UDPMuxFromPortWithIPFilter(offered))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("UDP port %d busy (is another copy running?): %w", *flagUDP, err)
	}
	se.SetICEUDPMux(udpMux)
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	var closer io.Closer = udpMux
	if tcpMux := awayTCP(*flagUDP); tcpMux != nil { // only over Tailscale, see there
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeTCP4})
		se.SetICETCPMux(tcpMux)
		se.DisableActiveTCP(true)
		closer = closeBoth{udpMux, tcpMux}
	}
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeQueryOnly) // resolve Safari's .local candidates
	// Notice a phone that vanished without saying bye (app frozen, Wi-Fi gone)
	// within ~3 s instead of ~5 s, so the PC stops capturing sooner.
	se.SetICETimeouts(3*time.Second, 6*time.Second, time.Second)
	// After a gap in the Wi-Fi, try the data channels again every second at least.
	// By default the wait doubles each time, up to a minute.
	se.SetSCTPRTOMax(time.Second)
	return webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(ir), webrtc.WithSettingEngine(se)), closer, socks.conns, nil
}

// mediaSetup lists the codecs and the per-packet helpers. Pion's defaults also
// watch incoming media and keep statistics; the agent only sends and reads
// neither, so just the two helpers that matter to a sender run: resends and
// sender reports.
func mediaSetup() (*webrtc.MediaEngine, *interceptor.Registry, error) {
	m := &webrtc.MediaEngine{}
	ir := &interceptor.Registry{}
	// It keeps the last 4096 packets (~2 s at 20 Mbit/s), so resends still work
	// when a busy 2.4 GHz link has long delays.
	resend, err := nack.NewResponderInterceptor(nack.ResponderSize(4096))
	if err != nil {
		return nil, nil, err
	}
	reports, err := report.NewSenderInterceptor()
	if err != nil {
		return nil, nil, err
	}
	ir.Add(linkWatch{}) // first, so it sees resends as well
	ir.Add(resend)
	ir.Add(reports)
	ir.Add(sentClock{&interceptor.NoOp{}})
	if err := m.RegisterDefaultCodecs(); err != nil {
		return nil, nil, err
	}
	// The rest keeps the answer the phone gets the same as with Pion's defaults.
	m.RegisterFeedback(webrtc.RTCPFeedback{Type: "nack"}, webrtc.RTPCodecTypeVideo)
	m.RegisterFeedback(webrtc.RTCPFeedback{Type: "nack", Parameter: "pli"}, webrtc.RTPCodecTypeVideo)
	m.RegisterFeedback(webrtc.RTCPFeedback{Type: webrtc.TypeRTCPFBTransportCC}, webrtc.RTPCodecTypeVideo)
	if err := webrtc.ConfigureSimulcastExtensionHeaders(m); err != nil {
		return nil, nil, err
	}
	if err := m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: playoutURI}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, nil, err
	}
	return m, ir, m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{
		URI: twccURI}, webrtc.RTPCodecTypeVideo)
}

// sentClock notes the RTP time of the last frame that was sent, to compare with
// the last one the phone showed (see requestKeyframe). One phone at a time.
type sentClock struct{ *interceptor.NoOp }

var lastSentTS atomic.Uint32

func (c sentClock) NewInterceptor(string) (interceptor.Interceptor, error) { return c, nil }

func (sentClock) BindLocalStream(info *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	if isSound(info) {
		return w
	}
	return interceptor.RTPWriterFunc(func(h *rtp.Header, b []byte, a interceptor.Attributes) (int, error) {
		lastSentTS.Store(h.Timestamp)
		return w.Write(h, b, a)
	})
}

func isSound(info *interceptor.StreamInfo) bool { return strings.HasPrefix(info.MimeType, "audio/") }

type session struct {
	id           int
	pc           *webrtc.PeerConnection
	track        *webrtc.TrackLocalStaticSample
	ff, enc      string // FFmpeg's path and the video encoder it uses
	in           *inputState
	ptr          *pointerState // pointer moves (pointer.go)
	vol          volumeState   // the volume slider (volume.go)
	sound        soundState    // the PC's sound on the phone (sound.go)
	unprioritize func()        // ends the Wi-Fi priority (wifi_windows.go); guarded by mu
	sentBefore   int64         // bytes sent up to the last quality report; guarded by mu
	lastReport   time.Time     // of the phone's last quality report; guarded by mu

	mu     sync.Mutex
	dc     *webrtc.DataChannel
	ptrDc  *webrtc.DataChannel // the one that doesn't resend
	closed bool
	ended  atomic.Bool // same as closed, for input: mu can be held while FFmpeg starts
	frames atomic.Int64
	bytes  atomic.Int64
	plis   atomic.Int64
	follow atomic.Bool // see cursorLoop

	// The pointer (cursor.go).
	phoneDraws   bool // the phone can draw it; fixed
	mouseInVideo bool // nobody else can, so new encoders put it in the video; guarded by mu

	// encoder (encoder.go); guarded by mu
	live, next *encoder // streaming now / starting up to replace it
	wantCfg    encCfg
	screenOff  bool          // the phone wants input only, no picture (setScreen)
	start      ffmpegStarter // set by tests only
	lastSwitch time.Time
	failures   []time.Time
	keyframes  int
	lastKey    time.Time    // when a keyframe was last asked for
	lastFrame  atomic.Int64 // last frame from the live encoder, Unix ns
	lastIDR    atomic.Int64 // last keyframe among them, Unix ns
	shownTS    uint32       // RTP time of the last frame the phone showed; 0: unknown
	ladder     []encCfg
	rc         rateCtl
	brake      brake       // linkwatch.go
	linkSeen   time.Time   // when that last had news
	brakeTest  brakeTest   // encoder.go
	writeMu    sync.Mutex  // serialises frame writes and encoder hand-over
	lastWrite  time.Time   // guarded by writeMu
	tail       *time.Timer // see closeTail; guarded by writeMu
	tailOf     *byte       // the frame it is for
	// The encoder starts as soon as the offer arrives, in parallel with the
	// connection handshake. Frames made before the phone is connected wait in
	// pending (guarded by writeMu) and go out the moment it is.
	connected   bool
	pending     []media.Sample
	pendingLost bool // too many to keep: a new keyframe is needed once connected
	offerAt     time.Time
	shown       bool // first frame delivered (for the log)

	// clipboard (clipsync.go); guarded by mu
	clipOwnSeq uint32 // clipboard sequence number after we wrote the phone's text
	clipID     int    // phone -> PC transfer being assembled
	clipParts  []string
}

var (
	curMu  sync.Mutex
	cur    *session
	nextID int
)

// replaced is why a session ends when a new connection takes over.
const replaced = "replaced by a new connection"

func closeCurrent(why string) {
	curMu.Lock()
	s := cur
	cur = nil
	curMu.Unlock()
	if s != nil {
		s.close(why)
	}
}

func handleOffer(w http.ResponseWriter, r *http.Request, rtc *rtcAPI, ff string) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var offer webrtc.SessionDescription
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&offer); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var link string
	var mbps float64
	linked := make(chan struct{}) // asking Windows takes a few ms, so do it next to the rest
	go func() {
		link, mbps = linkOf(r)
		close(linked)
	}()
	wakeDisplay()
	enc := ensureEncoder(ff, true)
	if enc == "" {
		http.Error(w, "the PC's screen can't be captured right now (is it locked?)", http.StatusServiceUnavailable)
		return
	}
	api, err := rtc.get()
	if err != nil {
		log.Print(err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	track, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{
		MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
	}, "video", "fingertip")
	if err != nil {
		pc.Close()
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	sender, err := pc.AddTrack(track)
	if err != nil {
		pc.Close()
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := pc.SetRemoteDescription(offer); err != nil {
		pc.Close()
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	sound := addSoundTrack(pc, offer)
	if r.Context().Err() != nil { // the phone gave up, and may be connected again already
		pc.Close()
		return
	}
	// One phone at a time: a new connection replaces the old one. Only now, so an
	// offer that can't work doesn't end a session that does.
	closeCurrent(replaced)
	<-linked
	curMu.Lock()
	nextID++
	s := &session{id: nextID, pc: pc, track: track, ff: ff, enc: enc, in: &inputState{}, ptr: &pointerState{move: moveRelative, place: moveAbsolute, scroll: wheel}, ladder: buildLadder(enc), offerAt: time.Now()}
	s.rc = rateCtl{idx: max(min(startRung(), len(s.ladder)-1), linkRung(s.ladder, mbps), awayRung(s.ladder, link)), upWait: 6}
	s.wantCfg = s.ladder[s.rc.idx]
	s.sound.track = sound
	s.screenOff = r.Header.Get("X-Screen") == "off"
	s.phoneDraws = r.Header.Get("X-Cursor") == "on" && canReadPointer()
	s.mouseInVideo = !s.phoneDraws
	old := cur
	cur = s
	curMu.Unlock()
	log.Printf("[s%d] the PC's link sends at %.0f Mbit/s", s.id, mbps)
	if _, ok := fromAway(r); ok {
		log.Printf("[s%d] over Tailscale, way to the phone: %s", s.id, cmp.Or(link, "unknown"))
	}
	if old != nil { // two offers at the same time
		old.close(replaced)
	}
	go s.switchEncoder(s.wantCfg, "phone connecting") // warm up while the handshake runs

	go func() { // drain RTCP (feeds the NACK responder), answer keyframe requests
		for {
			pkts, attrs, err := sender.ReadRTCP()
			if err != nil {
				return
			}
			if v, ok := attrs.Get(linkKey{}).(linkView); ok {
				s.onLink(v)
			}
			for _, p := range pkts {
				switch p.(type) {
				case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
					s.plis.Add(1)
					s.answerPLI()
				}
			}
		}
	}()

	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		log.Printf("[s%d] %s", s.id, st)
		switch st {
		case webrtc.PeerConnectionStateConnected:
			go s.prioritize()
			go s.markConnected()
			filePace.setLive(true)
			pictureHold.Store(0)
			go s.cursorLoop()
			go s.clipLoop()
		case webrtc.PeerConnectionStateDisconnected:
			// Often a short gap in the Wi-Fi. The connection can pick up where it
			// was, which is faster than a new one; "failed" follows if it doesn't.
			s.in.releaseAll()
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			go s.close(st.String())
		}
	})
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() == "ptr" {
			s.mu.Lock()
			s.ptrDc = dc
			s.mu.Unlock()
			dc.OnMessage(func(m webrtc.DataChannelMessage) { s.handleCtl(dc, m.Data) })
			return
		}
		if dc.Label() != "ctl" {
			return
		}
		s.mu.Lock()
		s.dc = dc
		s.mu.Unlock()
		dc.OnMessage(func(m webrtc.DataChannelMessage) { s.handleCtl(dc, m.Data) })
		dc.OnOpen(func() { s.sendRate() })
	})

	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		s.close("answer failed")
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	gather := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		s.close("answer failed")
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	<-gather
	if r.Context().Err() != nil {
		s.close("phone gave up")
		return
	}
	log.Printf("[s%d] phone connected from %s", s.id, r.RemoteAddr)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Session", strconv.Itoa(s.id)) // the phone quotes it when it says bye
	w.Header().Set("X-Build", webBuild)             // the phone reloads itself when this changes
	w.Header().Set("X-Link", link)                  // home, direct, relay or empty
	json.NewEncoder(w).Encode(pc.LocalDescription())
}

// ctlMsg is every message the phone sends on the "ctl" data channel.
type ctlMsg struct {
	T    string      `json:"t"`
	X    float64     `json:"x"`
	Y    float64     `json:"y"`
	DX   float64     `json:"dx"`
	DY   float64     `json:"dy"`
	B    string      `json:"b"`
	D    bool        `json:"d"`
	VK   uint16      `json:"vk"`
	S    string      `json:"s"`
	Mods []uint16    `json:"mods"`
	T0   float64     `json:"t0"`
	U    float64     `json:"u"` // "p": scroll totals; X and Y are the move totals, N counts messages
	W    float64     `json:"w"`
	C    int         `json:"c"`  // "p": clicks and keys sent before it
	A    *[3]float64 `json:"a"`  // "p": place on the captured monitor, 0..1 each, and how many places so far
	Q    quality     `json:"q"`  // "q": connection report
	ID   int         `json:"id"` // "clip": transfer id, chunk index, chunk count
	I    int         `json:"i"`
	N    int         `json:"n"`
	Pst  bool        `json:"paste"` // "clip": also press Ctrl+V once it's on the clipboard

	Ask bool `json:"ask"` // "p": the phone missed the answer (cursor.go)
}

func (s *session) handleCtl(dc *webrtc.DataChannel, data []byte) {
	var m ctlMsg
	if s.ended.Load() || json.Unmarshal(data, &m) != nil {
		return
	}
	defer func() {
		if s.ended.Load() { // it ended meanwhile: this may have pressed something after close let go
			s.in.releaseAll()
		}
	}()
	switch m.T {
	case "ping":
		b, _ := json.Marshal(map[string]any{"t": "pong", "t0": m.T0, "host": float64(time.Now().UnixMicro()) / 1000})
		dc.SendText(string(b))
	case "p": // pointer and scrolling; see pointer.go
		s.ptr.update(m)
	case "mv": // relative move in screen pixels (trackpad mode)
		moveRelative(toInt32(m.DX), toInt32(m.DY))
	case "abs": // absolute position, 0..1 over the captured monitor (the probe)
		moveAbsolute(m.X, m.Y)
	case "btn":
		s.ptr.act(func() { s.in.button(m.B, m.D) })
	case "wh": // scroll; positive DY = wheel up, positive DX = right
		wheel(toInt32(m.DX), toInt32(m.DY))
	case "key": // one key down or up
		s.ptr.act(func() { s.in.key(m.VK, m.D) })
	case "combo": // press mods + key (or the key for character S), release all
		s.ptr.act(func() { s.in.combo(m.Mods, m.VK, m.S) })
	case "txt":
		s.ptr.act(func() { typeText(m.S) })
	case "release":
		s.in.releaseAll()
	case "bye": // the app went to the background or closed: stop capturing now
		go s.close("phone left")
	case "q": // connection report, about once a second
		s.onQuality(m.Q)
	case "hold": // the phone's sound is this late (ms), so the picture waits for it
		hold := uint32(min(maxHold, max(0, m.X)) / 10)
		pictureHold.Store(hold)
		log.Printf("[s%d] in step: the phone's sound waits %.0f ms, its picture %.0f ms; holding the picture back %d ms", s.id, m.Y, m.DY, hold*10)
	case "net": // the ping time while the picture is off, for file transfers
		filePace.pinged(m.X, time.Now())
	case "kf": // the phone's picture is stuck
		s.requestKeyframe("phone picture stuck")
	case "follow": // the phone is zoomed in and wants to know where the mouse is
		s.follow.Store(m.D)
	case "screen": // picture on or off; input works either way
		s.setScreen(m.D)
	case "vol": // the volume slider opened: tell it where the PC is
		s.vol.request(dc, nil, nil)
	case "volset": // like Windows' own slider, moving it also unmutes
		off := false
		s.vol.request(dc, &m.X, &off)
	case "mute":
		s.vol.request(dc, nil, &m.D)
	case "sound": // where the PC's sound plays: "pc", "phone" or "both"
		log.Printf("[s%d] sound on: %.10s", s.id, m.S)
		s.sound.request(s.ff, m.S, s.tellSound)
	case "clip": // phone clipboard -> PC clipboard
		s.onClipChunk(m)
	}
}

func (s *session) close(why string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.ended.Store(true)
	live, next, dc := s.live, s.next, s.dc // one that is still starting sees closed and stops itself
	rung, unprioritize := s.rc.idx, s.unprioritize
	s.mu.Unlock()
	log.Printf("[s%d] closing (%s)", s.id, why)
	s.in.releaseAll() // never leave a key or mouse button stuck down
	live.kill()
	next.kill()
	s.sound.end()
	if unprioritize != nil {
		unprioritize()
	}
	if why == replaced && dc != nil && dc.SendText(`{"t":"taken"}`) == nil {
		// Tell the old phone, so it doesn't reconnect and take the PC back. Capture and
		// input have stopped already, so the new phone doesn't wait for this.
		go func() {
			for end := time.Now().Add(time.Second); dc.BufferedAmount() > 0 && time.Now().Before(end); { // until it has arrived
				time.Sleep(10 * time.Millisecond)
			}
			s.pc.Close()
		}()
	} else {
		s.pc.Close()
	}
	curMu.Lock()
	if cur == s {
		cur = nil
	}
	if cur == nil {
		filePace.setLive(false)
		pictureHold.Store(0)
	}
	lastRung, lastRungAt = rung, time.Now()
	curMu.Unlock()
	time.AfterFunc(30*time.Second, freeIdleMemory)
}

// freeIdleMemory gives a finished session's memory back to Windows. It does
// nothing while a phone is connected, so it can't disturb a stream, and it
// comes late enough that a quick reconnect finds the memory still there.
func freeIdleMemory() {
	curMu.Lock()
	idle := cur == nil
	curMu.Unlock()
	if idle {
		runtime.GC() // buffers in sync.Pools survive one collection
		debug.FreeOSMemory()
	}
}

// ---------- FLV -> H.264 access units ----------

// pumpFLV turns ffmpeg's FLV output into Annex-B access units, one per frame.
// Each frame gets its own memory, so emit may keep it (session.pending does).
func pumpFLV(r io.Reader, emit func([]byte)) error {
	br := bufio.NewReaderSize(r, 1<<16) // ffmpeg writes at most 32 KB at a time
	hdr := make([]byte, 13)
	if _, err := io.ReadFull(br, hdr); err != nil {
		return err
	}
	if string(hdr[:3]) != "FLV" {
		return fmt.Errorf("not FLV: %x", hdr)
	}
	var spspps []byte
	th := make([]byte, 11)
	for {
		if _, err := io.ReadFull(br, th); err != nil {
			return err
		}
		size := int(th[1])<<16 | int(th[2])<<8 | int(th[3])
		body := make([]byte, size+4) // + PreviousTagSize
		if _, err := io.ReadFull(br, body); err != nil {
			return err
		}
		body = body[:size]
		if th[0]&0x1f != 9 || size < 5 || body[0]&0x0f != 7 { // video, AVC
			continue
		}
		key := body[0]>>4 == 1
		data := body[5:]
		switch body[1] {
		case 0: // AVCDecoderConfigurationRecord
			spspps = avcConfigToAnnexB(data)
		case 1:
			au, hasSPS := avccToAnnexB(data)
			if key && !hasSPS {
				au = append(spspps[:len(spspps):len(spspps)], au...)
			}
			if len(au) > 0 {
				emit(au)
			}
		}
	}
}

func avcConfigToAnnexB(d []byte) []byte {
	var out []byte
	if len(d) < 6 {
		return nil
	}
	p := 5
	n := int(d[p] & 0x1f)
	p++
	for k := 0; k < 2; k++ { // SPS set, then PPS set
		for i := 0; i < n && p+2 <= len(d); i++ {
			l := int(binary.BigEndian.Uint16(d[p:]))
			p += 2
			if p+l > len(d) {
				return out
			}
			out = append(out, 0, 0, 0, 1)
			out = append(out, d[p:p+l]...)
			p += l
		}
		if p >= len(d) {
			break
		}
		n = int(d[p])
		p++
	}
	return out
}

// avccToAnnexB turns a frame's 4-byte NAL lengths into 4-byte start codes, in
// place: d is overwritten and the result shares its memory. It also reports
// whether the frame carries its own SPS.
func avccToAnnexB(d []byte) (au []byte, hasSPS bool) {
	w := 0 // end of what is kept; only behind p once something was dropped
	for p := 0; p+4 <= len(d); {
		l := int(binary.BigEndian.Uint32(d[p:]))
		if l == 0 || l > len(d)-p-4 {
			break
		}
		typ := d[p+4] & 0x1f
		if typ != 9 { // drop AUD
			if w != p {
				copy(d[w+4:], d[p+4:p+4+l])
			}
			d[w], d[w+1], d[w+2], d[w+3] = 0, 0, 0, 1
			w += 4 + l
			hasSPS = hasSPS || typ == 7
		}
		p += 4 + l
	}
	return d[:w], hasSPS
}

type prefixWriter struct {
	p    string
	part []byte // a line still missing its end
}

func (w *prefixWriter) Write(b []byte) (int, error) {
	w.part = append(w.part, b...)
	for {
		i := bytes.IndexByte(w.part, '\n')
		if i < 0 {
			return len(b), nil
		}
		line := strings.TrimSpace(string(w.part[:i]))
		w.part = w.part[i+1:]
		if line == "" || strings.HasPrefix(line, "Enter command") || strings.HasPrefix(line, "Command reply") {
			continue // ffmpeg talking back when askKeyframe types a command
		}
		log.Print(w.p + line)
	}
}

func findFFmpeg() string {
	if *flagFFmpeg != "" {
		if _, err := exec.LookPath(*flagFFmpeg); err == nil { // a path, or a name to find in PATH
			return *flagFFmpeg
		}
		// Autostart keeps the path from when it was turned on, and an update of FFmpeg can move it.
		log.Printf("no ffmpeg at %s, looking in the usual places", *flagFFmpeg)
	}
	// A portable copy next to fingertip.exe wins (see package.ps1), then PATH, then WinGet.
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		for _, p := range []string{filepath.Join(dir, "ffmpeg.exe"), filepath.Join(dir, "ffmpeg", "ffmpeg.exe")} {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p
	}
	la := os.Getenv("LOCALAPPDATA")
	candidates := []string{filepath.Join(la, "Microsoft", "WinGet", "Links", "ffmpeg.exe")}
	m1, _ := filepath.Glob(filepath.Join(la, "Microsoft", "WinGet", "Packages", "Gyan.FFmpeg*", "*", "bin", "ffmpeg.exe"))
	m2, _ := filepath.Glob(filepath.Join(la, "phase0-tools", "ffmpeg", "*", "bin", "ffmpeg.exe"))
	for _, p := range append(append(candidates, m1...), m2...) {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "" // main says so
}

// byeHandler lets the phone end its session with a beacon as it is hidden, in
// case the data channel message can't get out first. It only closes the
// session the phone names, so a late beacon can't end a newer connection.
func byeHandler(pair *pairing) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var m struct{ K, S string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&m) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		// A phone whose pairing ran out while connected may still leave.
		if ok, expired := pair.check(m.K); !ok && !expired {
			http.Error(w, "not paired", http.StatusUnauthorized)
			return
		}
		id, _ := strconv.Atoi(m.S)
		curMu.Lock()
		s := cur
		curMu.Unlock()
		if s != nil && s.id == id {
			go s.close("phone left")
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
