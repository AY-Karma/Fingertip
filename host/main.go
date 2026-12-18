// PROTOTYPE - Phase 0 latency spike. THROWAWAY CODE: no tests, minimal error
// handling, single client. It answers one question (can iPhone Safari + WebRTC
// hit < 80 ms glass-to-glass?) and should not be built on. See ../PHASE0.md.
package main

import (
	"bufio"
	"embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mdp/qrterminal/v3"
	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/pion/webrtc/v4/pkg/media/h264reader"
)

//go:embed web
var webFS embed.FS

var (
	flagFFmpeg  = flag.String("ffmpeg", "", "path to ffmpeg.exe (default: PATH, then WinGet locations)")
	flagHTTP    = flag.Int("http", 8080, "HTTP port")
	flagHTTPS   = flag.Int("https", 8443, "HTTPS port (self-signed)")
	flagUDP     = flag.Int("udp", 8189, "single UDP port for all WebRTC media (ICE mux)")
	flagFPS     = flag.Int("fps", 60, "capture framerate")
	flagOutput  = flag.Int("output", 0, "ddagrab output_idx (monitor)")
	flagBitrate = flag.String("bitrate", "8M", "NVENC CBR bitrate")
	flagBufsize = flag.String("bufsize", "140k", "NVENC VBV buffer (~1 frame: even packet flow over Wi-Fi, no bursts)")
	flagGOP     = flag.Int("gop", 30, "keyframe interval in frames (with -intrarefresh: the refresh period)")
	flagIR      = flag.Bool("intrarefresh", true, "periodic intra refresh: picture self-heals every -gop frames without big keyframe bursts")
	flagFraming = flag.String("framing", "flv", "ffmpeg->host framing: flv (exact frame boundaries) or annexb (h264reader; adds ~1 frame of delay)")
	flagHWDL    = flag.Bool("hwdownload", false, "insert hwdownload,format=bgra before NVENC (fallback if zero-copy d3d11->nvenc fails)")
)

func main() {
	flag.Parse()
	ff := findFFmpeg()
	log.Printf("PROTOTYPE phase0 host. ffmpeg: %s", ff)
	log.Printf("ffmpeg args: %s", strings.Join(ffmpegArgs(), " "))

	api := newAPI()
	ips := lanIPs()

	mux := http.NewServeMux()
	sub, _ := fs.Sub(webFS, "web")
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		serveFile(w, sub, "index.html")
	})
	mux.HandleFunc("/clock", func(w http.ResponseWriter, r *http.Request) { serveFile(w, sub, "clock.html") })
	mux.HandleFunc("/offer", func(w http.ResponseWriter, r *http.Request) { handleOffer(w, r, api, ff) })

	go func() { log.Fatal(http.ListenAndServe(fmt.Sprintf(":%d", *flagHTTP), mux)) }()
	go func() {
		cert, err := selfSignedCert(ips)
		if err != nil {
			log.Printf("https disabled: %v", err)
			return
		}
		srv := &http.Server{Addr: fmt.Sprintf(":%d", *flagHTTPS), Handler: mux, TLSConfig: tlsConfig(cert)}
		log.Fatal(srv.ListenAndServeTLS("", ""))
	}()

	fmt.Println()
	fmt.Println("================ PROTOTYPE: Phase 0 latency spike ================")
	if len(ips) == 0 {
		fmt.Println("No private IPv4 found - are you on Wi-Fi?")
	}
	for i, ip := range ips {
		tag := ""
		if i == 0 {
			tag = "  <- best guess (Wi-Fi)"
		}
		fmt.Printf("  phone:  http://%s:%d/    https://%s:%d/%s\n", ip.ip, *flagHTTP, ip.ip, *flagHTTPS, tag)
		fmt.Printf("          (%s)\n", ip.name)
	}
	fmt.Printf("  laptop: open http://localhost:%d/clock fullscreen (F11)\n", *flagHTTP)
	fmt.Printf("  WebRTC media: UDP %d   (firewall: allow TCP %d,%d and UDP %d inbound)\n", *flagUDP, *flagHTTP, *flagHTTPS, *flagUDP)
	if len(ips) > 0 {
		u := fmt.Sprintf("http://%s:%d/", ips[0].ip, *flagHTTP)
		fmt.Println("  Scan with the iPhone camera:", u)
		qrterminal.GenerateWithConfig(u, qrterminal.Config{
			Level: qrterminal.L, Writer: os.Stdout, HalfBlocks: true,
			BlackChar: qrterminal.BLACK_BLACK, WhiteBlackChar: qrterminal.WHITE_BLACK,
			WhiteChar: qrterminal.WHITE_WHITE, BlackWhiteChar: qrterminal.BLACK_WHITE, QuietZone: 2,
		})
	}
	fmt.Println("  Ctrl+C to stop (ffmpeg is killed with the host).")
	fmt.Println("==================================================================")

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	<-sig
	log.Printf("shutting down")
	closeCurrent()
}

func serveFile(w http.ResponseWriter, f fs.FS, name string) {
	b, _ := fs.ReadFile(f, name)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

// ---------- WebRTC ----------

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
		log.Fatalf("udp mux on %d: %v", *flagUDP, err)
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

	mu      sync.Mutex
	cmd     *exec.Cmd
	closed  bool
	frames  atomic.Int64
	bytes   atomic.Int64
	plis    atomic.Int64
	started time.Time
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
		http.Error(w, "POST only", 405)
		return
	}
	var offer webrtc.SessionDescription
	if err := json.NewDecoder(r.Body).Decode(&offer); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	closeCurrent() // single client: new offer kicks the old one

	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	track, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{
		MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
	}, "video", "phase0")
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	sender, err := pc.AddTrack(track)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	curMu.Lock()
	nextID++
	s := &session{id: nextID, pc: pc, track: track, ff: ff}
	cur = s
	curMu.Unlock()

	go func() { // drain RTCP (needed for NACK interceptor), count PLIs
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

	pc.OnICEConnectionStateChange(func(st webrtc.ICEConnectionState) {
		log.Printf("[s%d] ice: %s", s.id, st)
	})
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		log.Printf("[s%d] pc: %s", s.id, st)
		switch st {
		case webrtc.PeerConnectionStateConnected:
			if p, err := pc.SCTP().Transport().ICETransport().GetSelectedCandidatePair(); err == nil && p != nil {
				log.Printf("[s%d] selected pair: local %s  remote %s", s.id, p.Local, p.Remote)
			}
			go s.startFFmpeg()
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed, webrtc.PeerConnectionStateDisconnected:
			go s.close(st.String())
		}
	})
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		log.Printf("[s%d] datachannel %q", s.id, dc.Label())
		dc.OnMessage(func(m webrtc.DataChannelMessage) { handleCtl(s, dc, m.Data) })
	})

	if err := pc.SetRemoteDescription(offer); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	gather := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	<-gather
	log.Printf("[s%d] answered offer from %s", s.id, r.RemoteAddr)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(pc.LocalDescription())
}

func handleCtl(s *session, dc *webrtc.DataChannel, data []byte) {
	var msg struct {
		Type string  `json:"type"`
		T0   float64 `json:"t0"`
		X    float64 `json:"x"`
		Y    float64 `json:"y"`
	}
	if json.Unmarshal(data, &msg) != nil {
		return
	}
	switch msg.Type {
	case "ping":
		host := float64(time.Now().UnixMicro()) / 1000
		b, _ := json.Marshal(map[string]any{"type": "pong", "t0": msg.T0, "host": host})
		dc.SendText(string(b))
	case "tap":
		log.Printf("[s%d] tap %.3f,%.3f", s.id, msg.X, msg.Y)
		tap(msg.X, msg.Y)
	}
}

// ---------- FFmpeg ----------

func ffmpegArgs() []string {
	a := []string{"-hide_banner", "-loglevel", "warning",
		"-fflags", "nobuffer", "-probesize", "32", "-analyzeduration", "0",
		"-f", "lavfi", "-i", fmt.Sprintf("ddagrab=output_idx=%d:framerate=%d:draw_mouse=1", *flagOutput, *flagFPS)}
	if *flagHWDL {
		a = append(a, "-vf", "hwdownload,format=bgra")
	}
	a = append(a, "-c:v", "h264_nvenc", "-preset", "p1", "-tune", "ull", "-zerolatency", "1", "-delay", "0",
		"-rc", "cbr", "-b:v", *flagBitrate, "-maxrate", *flagBitrate, "-bufsize", *flagBufsize,
		"-bf", "0", "-g", strconv.Itoa(*flagGOP), "-profile:v", "baseline")
	if *flagIR {
		a = append(a, "-intra-refresh", "1", "-single-slice-intra-refresh", "1")
	}
	if *flagFraming == "annexb" {
		a = append(a, "-bsf:v", "dump_extra=freq=keyframe", "-flush_packets", "1", "-f", "h264", "pipe:1")
	} else {
		a = append(a, "-flush_packets", "1", "-flvflags", "no_duration_filesize", "-f", "flv", "pipe:1")
	}
	return a
}

func (s *session) startFFmpeg() {
	s.mu.Lock()
	if s.closed || s.cmd != nil {
		s.mu.Unlock()
		return
	}
	cmd := exec.Command(s.ff, ffmpegArgs()...)
	cmd.Stderr = prefixWriter{fmt.Sprintf("[s%d ffmpeg] ", s.id)}
	out, err := cmd.StdoutPipe()
	if err != nil {
		s.mu.Unlock()
		log.Printf("[s%d] pipe: %v", s.id, err)
		return
	}
	if err := cmd.Start(); err != nil {
		s.mu.Unlock()
		log.Printf("[s%d] ffmpeg start: %v", s.id, err)
		return
	}
	attachToJob(cmd.Process) // ffmpeg dies if the host dies
	s.cmd = cmd
	s.started = time.Now()
	s.mu.Unlock()
	log.Printf("[s%d] ffmpeg started pid %d", s.id, cmd.Process.Pid)

	go s.statsLoop()

	var last time.Time
	first := true
	emit := func(au []byte) {
		now := time.Now()
		d := time.Second / time.Duration(*flagFPS)
		if !last.IsZero() {
			d = now.Sub(last)
		}
		last = now
		if first {
			first = false
			log.Printf("[s%d] first frame after %v (%d bytes, keyframe=%v)", s.id, now.Sub(s.started).Round(time.Millisecond), len(au), hasNAL(au, 5))
		}
		s.frames.Add(1)
		s.bytes.Add(int64(len(au)))
		if err := s.track.WriteSample(media.Sample{Data: au, Duration: d}); err != nil && !errors.Is(err, io.ErrClosedPipe) {
			log.Printf("[s%d] write sample: %v", s.id, err)
		}
	}
	if *flagFraming == "annexb" {
		err = pumpAnnexB(out, emit)
	} else {
		err = pumpFLV(out, emit)
	}
	log.Printf("[s%d] ffmpeg output ended: %v", s.id, err)
	cmd.Wait()
}

func (s *session) statsLoop() {
	var lf, lb int64
	for range time.Tick(2 * time.Second) {
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if closed {
			return
		}
		f, b := s.frames.Load(), s.bytes.Load()
		log.Printf("[s%d] sending %.1f fps  %.2f Mbit/s  (PLIs from client: %d)", s.id, float64(f-lf)/2, float64(b-lb)*8/2/1e6, s.plis.Load())
		lf, lb = f, b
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
	if cmd != nil && cmd.Process != nil {
		cmd.Process.Kill()
		log.Printf("[s%d] ffmpeg pid %d killed", s.id, cmd.Process.Pid)
	}
	s.pc.Close()
	curMu.Lock()
	if cur == s {
		cur = nil
	}
	curMu.Unlock()
}

// pumpAnnexB: the brief's original approach. h264reader only returns a NAL once
// it sees the NEXT start code, so each frame waits for the following frame
// (~16.7 ms at 60 fps). Kept behind -framing annexb for comparison.
func pumpAnnexB(r io.Reader, emit func([]byte)) error {
	rd, err := h264reader.NewReader(r)
	if err != nil {
		return err
	}
	var au []byte
	for {
		nal, err := rd.NextNAL()
		if err != nil {
			return err
		}
		if nal.UnitType == h264reader.NalUnitTypeAUD {
			continue
		}
		au = append(au, 0, 0, 0, 1)
		au = append(au, nal.Data...)
		if nal.UnitType == h264reader.NalUnitTypeCodedSliceNonIdr || nal.UnitType == h264reader.NalUnitTypeCodedSliceIdr {
			emit(au)
			au = nil
		}
	}
}

// pumpFLV: FLV tags are length-prefixed, so a frame is emitted the instant its
// last byte arrives. Converts AVCC -> Annex-B and prepends SPS/PPS to IDRs.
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
	if p := filepath.Join(la, "Microsoft", "WinGet", "Links", "ffmpeg.exe"); fileExists(p) {
		return p
	}
	if m, _ := filepath.Glob(filepath.Join(la, "Microsoft", "WinGet", "Packages", "Gyan.FFmpeg*", "*", "bin", "ffmpeg.exe")); len(m) > 0 {
		return m[0]
	}
	log.Fatal("ffmpeg not found; pass -ffmpeg C:\\path\\to\\ffmpeg.exe")
	return ""
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// ---------- network helpers ----------

type lanIP struct {
	ip   net.IP
	name string
}

// lanIPs returns private IPv4s, Wi-Fi-looking interfaces first, virtual adapters last.
func lanIPs() []lanIP {
	var wifi, other, virt []lanIP
	ifs, _ := net.Interfaces()
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil || !n.IP.IsPrivate() {
				continue
			}
			e := lanIP{n.IP.To4(), ifc.Name}
			low := strings.ToLower(ifc.Name)
			switch {
			case strings.Contains(low, "wi-fi") || strings.Contains(low, "wlan") || strings.Contains(low, "wireless"):
				wifi = append(wifi, e)
			case strings.Contains(low, "vethernet") || strings.Contains(low, "virtual") || strings.Contains(low, "vmware") || strings.Contains(low, "wsl") || strings.Contains(low, "loopback"):
				virt = append(virt, e)
			default:
				other = append(other, e)
			}
		}
	}
	return append(append(wifi, other...), virt...)
}
