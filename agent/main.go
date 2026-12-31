// Fingertip agent: streams this Windows PC's screen to a phone browser (Safari
// home-screen web app) over WebRTC and applies the phone's touch and keyboard
// input. The design was validated in docs/phase0-latency-verdict.md.
package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"embed"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mdp/qrterminal/v3"
)

//go:embed web
var webFS embed.FS

// webBuild is a fingerprint of the phone app's files. When the agent is
// restarted with a changed app, the phone sees a new value and reloads itself.
var webBuild = func() string {
	h := sha256.New()
	fs.WalkDir(webFS, "web", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := webFS.ReadFile(p)
			h.Write([]byte(p))
			h.Write(b)
		}
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}()

var (
	flagFFmpeg   = flag.String("ffmpeg", "", "path to ffmpeg.exe (default: PATH, then WinGet locations)")
	flagHTTP     = flag.Int("http", 8080, "HTTP port, only for setting up a phone")
	flagHTTPS    = flag.Int("https", 8443, "HTTPS port (page + signaling)")
	flagUDP      = flag.Int("udp", 8189, "single UDP port for all WebRTC media")
	flagFPS      = flag.Int("fps", 60, "capture framerate")
	flagOutput   = flag.Int("output", 0, "monitor to capture (DXGI output index; 0 = primary)")
	flagBitrate  = flag.String("bitrate", "20M", "highest bitrate; a mostly still screen uses far less")
	flagBufsize  = flag.String("bufsize", "", "NVENC VBV buffer (default: one frame's worth of -bitrate, which keeps Wi-Fi traffic even)")
	flagGOP      = flag.Int("gop", 0, "rolling intra-refresh period in frames (0 = off; costs a lot of data)")
	flagEncoder  = flag.String("encoder", "auto", "video encoder: auto, nvenc (NVIDIA), amf (AMD), qsv (Intel) or x264 (CPU)")
	flagAdaptive = flag.Bool("adaptive", true, "lower the bitrate automatically when the Wi-Fi struggles (-bitrate is the maximum)")
	flagAwake    = flag.Bool("awake", false, "keep the PC from sleeping while it's plugged in or a phone is connected (off: Windows sleeps as usual)")
	flagBackgrnd = flag.Bool("background", false, "started at sign-in without a window: log to %APPDATA%\\Fingertip\\agent.log")
	flagNewToken = flag.Bool("new-token", false, "forget all paired phones")
)

func main() {
	flag.Parse()
	initDPI()
	if *flagBackgrnd {
		logToFile()
	} else {
		log.SetOutput(newConsoleLog(os.Stderr))
	}
	if err := checkFlags(); err != nil { // now, not when the first phone connects
		log.Fatal(err)
	}
	// Take the port first: a second copy stops here, before it touches the screen.
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", *flagHTTP))
	if err != nil {
		log.Fatalf("port %d busy (is another copy running?): %v", *flagHTTP, err)
	}
	secure, err := net.Listen("tcp", fmt.Sprintf(":%d", *flagHTTPS))
	if err != nil {
		log.Fatalf("port %d busy: %v", *flagHTTPS, err)
	}
	ff := findFFmpeg()
	if *flagBackgrnd { // nobody may be at the PC: be reachable first
		go func() {
			if ensureEncoder(ff, false) == "" {
				log.Print("can't capture the screen yet; trying again when a phone connects")
			}
		}()
	} else if ensureEncoder(ff, true) == "" {
		if want := strings.ToLower(*flagEncoder); want != "auto" {
			log.Fatalf("encoder %s doesn't work on this PC right now (see above); leave out -encoder to let Fingertip pick one", want)
		}
		log.Fatal("no video encoder works on this PC (not even x264); is the screen captureable? Try updating graphics drivers")
	}
	dir := filepath.Join(os.Getenv("APPDATA"), "Fingertip")
	ca, err := loadAuthority(dir)
	if err != nil {
		log.Fatalf("certificate: %v", err)
	}
	pair, err := loadPairing(filepath.Join(dir, "devices.json"), *flagNewToken, askAtPC)
	if err != nil {
		log.Fatalf("paired phones: %v", err)
	}
	rtc := &rtcAPI{}
	if _, err := rtc.get(); err != nil {
		log.Fatal(err)
	}
	if *flagAwake {
		go keepAwake()
	}
	ips := lanIPs()

	web, _ := fs.Sub(webFS, "web")
	mux := http.NewServeMux()
	mux.Handle("/", staticHandler(web, webBuild))
	mux.HandleFunc("/icon.png", func(w http.ResponseWriter, r *http.Request) { // older Home Screen icons
		http.Redirect(w, r, "/apple-touch-icon.png", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/bye", byeHandler(pair))
	mux.HandleFunc("/ready", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }) // setup.html looks for it
	mux.Handle("/pair", pair)
	// A wrong key is only noted. The key is 256 random bits, so guessing it is
	// hopeless at any speed, and a delay or a lockout could hit the real phone.
	var wrongKey rareLog
	mux.HandleFunc("/offer", func(w http.ResponseWriter, r *http.Request) {
		if ok, expired := pair.check(r.Header.Get("X-Pair-Key")); !ok {
			why := "not paired"
			if expired {
				why = "pairing expired" // app.js looks for this
			}
			wrongKey.note("a device that isn't paired (any more) tried to connect", r.RemoteAddr)
			http.Error(w, why, http.StatusUnauthorized)
			return
		}
		handleOffer(w, r, rtc, ff)
	})

	// Everything secret goes over HTTPS. Plain HTTP only explains how to set up a phone.
	// ReadTimeout ends a request whose body never arrives. It stops counting once the
	// body is in, so it doesn't limit how long an offer takes to answer.
	server := func(h http.Handler) *http.Server {
		return &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 32 << 10}
	}
	srv := server(mux)
	srv.TLSConfig = &tls.Config{GetCertificate: ca.certificate}
	srv.ErrorLog = log.New(&refusals{}, "", 0)
	go func() { log.Fatal(srv.ServeTLS(&localListener{Listener: secure}, "", "")) }()
	plain := server(setupHandler(web, ca.cert.Raw, *flagHTTPS))
	go func() { log.Fatal(plain.Serve(&localListener{Listener: ln})) }()

	fmt.Println()
	fmt.Println("==================== Fingertip ====================")
	if len(ips) == 0 {
		fmt.Println("  No Wi-Fi address found. Is this PC on Wi-Fi?")
	} else {
		u := fmt.Sprintf("http://%s:%d", ips[0].ip, *flagHTTP)
		fmt.Println("  New phone? Scan this with its camera and follow the steps.")
		fmt.Println("  It holds no secret: this PC asks you before a phone can connect.")
		qrterminal.GenerateWithConfig(u, qrterminal.Config{
			Level: qrterminal.L, Writer: os.Stdout, HalfBlocks: true,
			BlackChar: qrterminal.BLACK_BLACK, WhiteBlackChar: qrterminal.WHITE_BLACK,
			WhiteChar: qrterminal.WHITE_WHITE, BlackWhiteChar: qrterminal.BLACK_WHITE, QuietZone: 2,
		})
		fmt.Println("  " + u)
		for _, ip := range ips[1:] {
			fmt.Printf("  other address: http://%s:%d  (%s)\n", ip.ip, *flagHTTP, ip.name)
		}
	}
	fmt.Println("  Use the Wi-Fi band (2.4 or 5 GHz) with the stronger signal. Ctrl+C to stop.")
	fmt.Println("===================================================")

	sig := make(chan os.Signal, 1)
	// On Windows, SIGTERM is the window being closed, signing out or shutting down.
	// All of them must let go of keys and buttons the phone holds.
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	if *flagBackgrnd {
		go runTray(func() {
			select {
			case sig <- os.Interrupt:
			default: // already stopping
			}
		})
	}
	<-sig
	log.Printf("shutting down")
	closeCurrent("shutdown")
	starting.Lock()
}

// checkFlags finds settings that could never work.
func checkFlags() error {
	if _, err := parseKbps(*flagBitrate); err != nil {
		return err
	}
	if *flagFPS < 1 || *flagFPS > 1000 {
		return fmt.Errorf("bad -fps %d (use e.g. 60)", *flagFPS)
	}
	want := strings.ToLower(*flagEncoder)
	for _, k := range encoderKinds {
		if want == k.id {
			return nil
		}
	}
	if want != "auto" {
		return fmt.Errorf("unknown -encoder %q (use auto, nvenc, amf, qsv or x264)", *flagEncoder)
	}
	return nil
}

// consoleLog writes the log without ever holding up the stream. While somebody
// has text selected in a Windows console, writing to it blocks, and with it
// everything that wants to log.
type consoleLog struct {
	lines chan logLine
	stuck atomic.Bool
}

type logLine struct {
	text []byte
	done chan struct{}
}

func newConsoleLog(w io.Writer) *consoleLog {
	c := &consoleLog{lines: make(chan logLine, 1000)}
	go func() {
		for l := range c.lines {
			w.Write(l.text)
			c.stuck.Store(false)
			close(l.done)
		}
	}()
	return c
}

func (c *consoleLog) Write(b []byte) (int, error) {
	l := logLine{bytes.Clone(b), make(chan struct{})}
	select {
	case c.lines <- l:
	default:
		return len(b), nil // blocked for very long: drop it
	}
	if !c.stuck.Load() { // normally wait, so that log.Fatal's last words get out
		select {
		case <-l.done:
		case <-time.After(50 * time.Millisecond):
			c.stuck.Store(true)
		}
	}
	return len(b), nil
}

// refusals logs why a phone wouldn't make a secure connection. The setup page
// tries every 2 seconds, so the same reason is logged at most once a minute.
type refusals struct {
	mu   sync.Mutex
	last string
	at   time.Time
}

func (r *refusals) Write(b []byte) (int, error) {
	msg := strings.TrimSpace(string(b))
	key := msg
	if from, why, ok := strings.Cut(strings.TrimPrefix(msg, "http: TLS handshake error from "), ": "); ok {
		if host, _, err := net.SplitHostPort(from); err == nil {
			key = "secure connection refused by " + host + ": " + why
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if key != r.last || time.Since(r.at) > time.Minute {
		r.last, r.at = key, time.Now()
		log.Print(key)
	}
	return len(b), nil
}

// setupHandler is all that plain HTTP offers: the setup steps and the certificate.
func setupHandler(web fs.FS, cert []byte, port int) http.Handler {
	page, err := fs.ReadFile(web, "setup.html")
	if err != nil {
		log.Fatal(err)
	}
	page = []byte(strings.ReplaceAll(string(page), "{{PORT}}", fmt.Sprint(port)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(page)
		case "/fingertip.crt": // iPhones offer to install this type
			w.Header().Set("Content-Type", "application/x-x509-ca-cert")
			w.Header().Set("Content-Disposition", `attachment; filename="fingertip.crt"`)
			w.Write(cert)
		case "/offer", "/bye": // a phone page from before HTTPS
			http.Error(w, "Fingertip moved to a secure connection. Close this and open it again to set it up.", http.StatusGone)
		default:
			http.NotFound(w, r)
		}
	})
}

// logToFile keeps a small log for the copy that runs without a window.
func logToFile() {
	dir := filepath.Join(os.Getenv("APPDATA"), "Fingertip")
	os.MkdirAll(dir, 0o700)
	if l, err := openFileLog(filepath.Join(dir, "agent.log")); err == nil {
		log.SetOutput(l)
	}
}

const maxLog = 1 << 20

// fileLog starts a new file at 1 MB and keeps the one before it, so the log
// stays small also when Fingertip runs for months.
type fileLog struct {
	path string
	f    *os.File
	size int64
}

func openFileLog(path string) (*fileLog, error) {
	l := &fileLog{path: path}
	if st, err := os.Stat(path); err == nil && st.Size() > maxLog {
		os.Rename(path, path+".old")
	}
	return l, l.open()
}

func (l *fileLog) open() (err error) {
	l.f, err = os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	l.size = 0
	if err == nil {
		if st, err := l.f.Stat(); err == nil {
			l.size = st.Size()
		}
	}
	return err
}

// Write is only called by package log, one line at a time.
func (l *fileLog) Write(b []byte) (int, error) {
	if l.size > maxLog {
		l.f.Close() // Windows doesn't rename open files
		if os.Rename(l.path, l.path+".old") != nil {
			os.Truncate(l.path, 0) // something else has it open
		}
		l.open()
	}
	n, err := l.f.Write(b)
	l.size += int64(n)
	return n, err
}

// writeFileSafely writes next to the file and then swaps, so a crash or power cut
// leaves the old file or the new one, never half of it.
func writeFileSafely(path string, b []byte) error {
	tmp := path + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

type lanIP struct {
	ip   net.IP
	name string
}

// lanIPs returns private IPv4s, Wi-Fi first, virtual adapters last.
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
