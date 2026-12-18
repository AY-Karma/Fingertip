package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

func newAPI() *webrtc.API {
	m := &webrtc.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		log.Fatal(err)
	}
	ir := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(m, ir); err != nil { // NACK responder etc.
		log.Fatal(err)
	}
	se := webrtc.SettingEngine{}
	udpMux, err := ice.NewMultiUDPMuxFromPort(*flagUDP, ice.UDPMuxFromPortWithNetworks(ice.NetworkTypeUDP4))
	if err != nil {
		log.Fatalf("UDP port %d busy (is another copy running?): %v", *flagUDP, err)
	}
	se.SetICEUDPMux(udpMux)
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeQueryOnly) // resolve Safari's .local candidates
	return webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(ir), webrtc.WithSettingEngine(se))
}

type session struct {
	id    int
	pc    *webrtc.PeerConnection
	track *webrtc.TrackLocalStaticSample
	ff    string
	in    *inputState

	mu     sync.Mutex
	cmd    *exec.Cmd
	dc     *webrtc.DataChannel
	closed bool
	frames atomic.Int64
	bytes  atomic.Int64
	plis   atomic.Int64
}

var (
	curMu  sync.Mutex
	cur    *session
	nextID int
)

func closeCurrent() {
	curMu.Lock()
	s := cur
	cur = nil
	curMu.Unlock()
	if s != nil {
		s.close("replaced/shutdown")
	}
}

func handleOffer(w http.ResponseWriter, r *http.Request, api *webrtc.API, ff string) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var offer webrtc.SessionDescription
	if err := json.NewDecoder(r.Body).Decode(&offer); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	closeCurrent() // one phone at a time: a new connection replaces the old one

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
	curMu.Lock()
	nextID++
	s := &session{id: nextID, pc: pc, track: track, ff: ff, in: &inputState{}}
	cur = s
	curMu.Unlock()

	go func() { // drain RTCP (feeds the NACK responder), count keyframe requests
		for {
			pkts, _, err := sender.ReadRTCP()
			if err != nil {
				return
			}
			for _, p := range pkts {
				if _, ok := p.(*rtcp.PictureLossIndication); ok {
					s.plis.Add(1)
				}
			}
		}
	}()

	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		log.Printf("[s%d] %s", s.id, st)
		switch st {
		case webrtc.PeerConnectionStateConnected:
			go s.runFFmpeg()
			go s.cursorLoop()
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed, webrtc.PeerConnectionStateDisconnected:
			go s.close(st.String())
		}
	})
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() != "ctl" {
			return
		}
		s.mu.Lock()
		s.dc = dc
		s.mu.Unlock()
		dc.OnMessage(func(m webrtc.DataChannelMessage) { s.handleCtl(dc, m.Data) })
	})

	if err := pc.SetRemoteDescription(offer); err != nil {
		s.close("bad offer")
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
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
	log.Printf("[s%d] phone connected from %s", s.id, r.RemoteAddr)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(pc.LocalDescription())
}

// ctlMsg is every message the phone sends on the "ctl" data channel.
type ctlMsg struct {
	T    string   `json:"t"`
	X    float64  `json:"x"`
	Y    float64  `json:"y"`
	DX   float64  `json:"dx"`
	DY   float64  `json:"dy"`
	B    string   `json:"b"`
	D    bool     `json:"d"`
	VK   uint16   `json:"vk"`
	S    string   `json:"s"`
	Mods []uint16 `json:"mods"`
	T0   float64  `json:"t0"`
}

func (s *session) handleCtl(dc *webrtc.DataChannel, data []byte) {
	var m ctlMsg
	if json.Unmarshal(data, &m) != nil {
		return
	}
	switch m.T {
	case "ping":
		b, _ := json.Marshal(map[string]any{"t": "pong", "t0": m.T0, "host": float64(time.Now().UnixMicro()) / 1000})
		dc.SendText(string(b))
	case "mv": // relative move in screen pixels (trackpad mode)
		moveRelative(int32(m.DX), int32(m.DY))
	case "abs": // absolute position, 0..1 over the captured monitor (touch mode)
		moveAbsolute(m.X, m.Y)
	case "btn":
		s.in.button(m.B, m.D)
	case "wh": // scroll; positive DY = wheel up, positive DX = right
		wheel(int32(m.DX), int32(m.DY))
	case "key": // one key down or up
		s.in.key(m.VK, m.D)
	case "combo": // press mods + key (or the key for character S), release all
		s.in.combo(m.Mods, m.VK, m.S)
	case "txt":
		typeText(m.S)
	case "release":
		s.in.releaseAll()
	}
}

// cursorLoop tells the phone where the mouse is, so a zoomed-in view can follow it.
func (s *session) cursorLoop() {
	var lx, ly float64 = -1, -1
	t := time.NewTicker(33 * time.Millisecond)
	defer t.Stop()
	for range t.C {
		s.mu.Lock()
		closed, dc := s.closed, s.dc
		s.mu.Unlock()
		if closed {
			return
		}
		if dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
			continue
		}
		x, y, ok := cursorNorm()
		if !ok || (x == lx && y == ly) {
			continue
		}
		lx, ly = x, y
		dc.SendText(fmt.Sprintf(`{"t":"cur","x":%.5f,"y":%.5f}`, x, y))
	}
}

func (s *session) close(why string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	cmd := s.cmd
	s.mu.Unlock()
	log.Printf("[s%d] closing (%s)", s.id, why)
	s.in.releaseAll() // never leave a key or mouse button stuck down
	if cmd != nil && cmd.Process != nil {
		cmd.Process.Kill()
	}
	s.pc.Close()
	curMu.Lock()
	if cur == s {
		cur = nil
	}
	curMu.Unlock()
}

// ---------- capture + encode ----------

func ffmpegArgs() []string {
	return []string{"-hide_banner", "-loglevel", "warning",
		"-fflags", "nobuffer", "-probesize", "32", "-analyzeduration", "0",
		// dup_frames=0: when nothing on screen changes, no frames are captured,
		// encoded or sent, so a still desktop costs almost nothing.
		"-f", "lavfi", "-i", fmt.Sprintf("ddagrab=output_idx=%d:framerate=%d:draw_mouse=1:dup_frames=0", *flagOutput, *flagFPS),
		"-c:v", "h264_nvenc", "-preset", "p1", "-tune", "ull", "-zerolatency", "1", "-delay", "0",
		"-rc", "cbr", "-b:v", *flagBitrate, "-maxrate", *flagBitrate, "-bufsize", bufsize(),
		"-bf", "0", "-g", strconv.Itoa(*flagGOP), "-profile:v", "baseline",
		"-intra-refresh", "1", "-single-slice-intra-refresh", "1",
		// FLV is length-prefixed, so each frame is forwarded the moment it is complete.
		"-flush_packets", "1", "-flvflags", "no_duration_filesize", "-f", "flv", "pipe:1"}
}

// bufsize: -bufsize if given, else one frame's worth of -bitrate (e.g. 8M @ 60 fps = 133k),
// so every frame is about the same size and Wi-Fi never sees bursts.
func bufsize() string {
	if *flagBufsize != "" {
		return *flagBufsize
	}
	s := strings.TrimSpace(*flagBitrate)
	mult := 1.0
	switch {
	case strings.HasSuffix(s, "M"), strings.HasSuffix(s, "m"):
		mult, s = 1e6, s[:len(s)-1]
	case strings.HasSuffix(s, "k"), strings.HasSuffix(s, "K"):
		mult, s = 1e3, s[:len(s)-1]
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v <= 0 || *flagFPS <= 0 {
		return "140k"
	}
	return strconv.Itoa(int(v*mult/float64(*flagFPS))+1)
}

func (s *session) runFFmpeg() {
	s.mu.Lock()
	if s.closed || s.cmd != nil {
		s.mu.Unlock()
		return
	}
	cmd := exec.Command(s.ff, ffmpegArgs()...)
	cmd.Stderr = prefixWriter{fmt.Sprintf("[s%d ffmpeg] ", s.id)}
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		s.mu.Unlock()
		log.Printf("[s%d] ffmpeg: %v", s.id, err)
		return
	}
	attachToJob(cmd.Process) // ffmpeg dies with the agent
	s.cmd = cmd
	s.mu.Unlock()

	var last time.Time
	err = pumpFLV(out, func(au []byte) {
		now := time.Now()
		d := time.Second / time.Duration(*flagFPS)
		if !last.IsZero() {
			d = now.Sub(last)
		}
		last = now
		s.frames.Add(1)
		s.bytes.Add(int64(len(au)))
		if err := s.track.WriteSample(media.Sample{Data: au, Duration: d}); err != nil && !errors.Is(err, io.ErrClosedPipe) {
			log.Printf("[s%d] write: %v", s.id, err)
		}
	})
	cmd.Wait()
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if !closed {
		log.Printf("[s%d] capture stopped unexpectedly (%v); disconnecting so the phone reconnects", s.id, err)
		s.close("capture ended")
	}
}

// pumpFLV turns ffmpeg's FLV output into Annex-B access units, one per frame.
func pumpFLV(r io.Reader, emit func([]byte)) error {
	br := bufio.NewReaderSize(r, 1<<20)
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
			au := avccToAnnexB(data)
			if key && !hasNAL(au, 7) {
				au = append(append([]byte{}, spspps...), au...)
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

func avccToAnnexB(d []byte) []byte {
	var out []byte
	for len(d) >= 4 {
		l := int(binary.BigEndian.Uint32(d))
		d = d[4:]
		if l > len(d) || l == 0 {
			break
		}
		if d[0]&0x1f != 9 { // drop AUD
			out = append(out, 0, 0, 0, 1)
			out = append(out, d[:l]...)
		}
		d = d[l:]
	}
	return out
}

func hasNAL(annexb []byte, typ byte) bool {
	for i := 0; i+4 < len(annexb); i++ {
		if annexb[i] == 0 && annexb[i+1] == 0 && annexb[i+2] == 1 && annexb[i+3]&0x1f == typ {
			return true
		}
	}
	return false
}

type prefixWriter struct{ p string }

func (w prefixWriter) Write(b []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimRight(string(b), "\r\n"), "\n") {
		log.Print(w.p + strings.TrimRight(line, "\r"))
	}
	return len(b), nil
}

func findFFmpeg() string {
	if *flagFFmpeg != "" {
		return *flagFFmpeg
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
	log.Fatal("ffmpeg not found; install it (winget install Gyan.FFmpeg) or pass -ffmpeg C:\\path\\to\\ffmpeg.exe")
	return ""
}
