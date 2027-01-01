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
	flagWindow   = flag.Bool("window", false, "with -background: open Fingertip's window")
	flagListen   = flag.String("listen", "", "only listen on this address, such as 127.0.0.1; for tests, as Windows Firewall has no say in it")
	flagTask     = flag.String("task", "Fingertip", "name of the scheduled task behind \"Always ready\"; for tests")
	flagAway     = flag.String("away", "", "reach this PC from anywhere through your own Tailscale network: on or off (remembered), or a port to use instead of 443")
	flagNewToken = flag.Bool("new-token", false, "forget all paired phones")
)

func main() {
	flag.Parse()
	initDPI()
	if *flagBackgrnd {
		if handOver() {
			return
		}
		logToFile()
	} else {
		log.SetOutput(newConsoleLog(os.Stderr))
	}
	if err := checkFlags(); err != nil { // now, not when the first phone connects
		giveUp(err.Error())
	}
	sig := make(chan os.Signal, 1)
	// On Windows, SIGTERM is the window being closed, signing out or shutting down.
	// All of them must let go of keys and buttons the phone holds.
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)

	// Take the ports first: a second copy stops here, before it touches the screen.
	ln, secure, err := listen(!flagSet("http"))
	if err != nil && *flagBackgrnd && takenByFingertip() {
		if *flagWindow && !openOther(3*time.Second) {
			giveUp("Another copy of Fingertip is already running. Stop that one first, then open this one again.")
		}
		log.Printf("%v (another copy of Fingertip is running)", err)
		return
	}
	ff := findFFmpeg()
	if !*flagBackgrnd {
		if err != nil {
			log.Fatal(err)
		}
		if ff == "" {
			log.Fatal(noFFmpeg)
		}
	} else {
		go runTray(func() {
			select {
			case sig <- os.Interrupt:
			default: // already stopping
			}
		})
		// The window explains what's wrong. Go on as soon as it's solved.
		for last := ""; err != nil || ff == ""; ff = findFFmpeg() {
			why := noFFmpeg
			if err != nil {
				why = err.Error()
			}
			if why != last {
				log.Print(why)
				last = why
			}
			status.Lock()
			status.noFFmpeg, status.trouble = ff == "", true
			status.Unlock()
			select {
			case <-sig:
				return
			case <-lookAgain:
			case <-time.After(10 * time.Second):
			}
			if err != nil {
				ln, secure, err = listen(false)
			}
		}
		go func() { // nobody may be at the PC: be reachable first
			if ensureEncoder(ff, false) == "" {
				log.Print("can't capture the screen yet; trying again when a phone connects")
			}
		}()
	}
	if !*flagBackgrnd && ensureEncoder(ff, true) == "" {
		if want := strings.ToLower(*flagEncoder); want != "auto" {
			log.Fatalf("encoder %s doesn't work on this PC right now (see above); leave out -encoder to let Fingertip pick one", want)
		}
		log.Fatal("no video encoder works on this PC (not even x264); is the screen captureable? Try updating graphics drivers")
	}
	dir := filepath.Join(os.Getenv("APPDATA"), "Fingertip")
	silencedFile = filepath.Join(dir, "muted.json")
	unmuteLeftovers(muteOutput)
	ca, err := loadAuthority(dir)
	if err != nil {
		giveUp(fmt.Sprintf("certificate: %v", err))
	}
	pair, err := loadPairing(filepath.Join(dir, "devices.json"), *flagNewToken, askAtPC)
	if err != nil {
		giveUp(fmt.Sprintf("paired phones: %v", err))
	}
	rtc := &rtcAPI{}
	if *flagListen != "" { // the media port would be open to the network
		log.Printf("only listening on %s, so phones can't connect", *flagListen)
	} else if _, err := rtc.get(); err != nil {
		if !*flagBackgrnd {
			log.Fatal(err)
		}
		log.Print(err) // the window says which program is in the way; each connection tries again
	}
	if *flagAwake {
		go keepAwake()
	}

	web, _ := fs.Sub(webFS, "web")
	mux := http.NewServeMux()
	mux.Handle("/", staticHandler(web, webBuild))
	mux.HandleFunc("/icon.png", func(w http.ResponseWriter, r *http.Request) { // older Home Screen icons
		http.Redirect(w, r, "/apple-touch-icon.png", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/bye", byeHandler(pair))
	mux.HandleFunc("/ready", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }) // setup.html looks for it
	mux.Handle("/pair", pair)
	go removePartials(downloadsFolder)
	files := &fileShare{dir: downloadsFolder, copied: copiedFiles, pace: &filePace, allow: func(key string) bool { ok, _ := pair.check(key); return ok }}
	mux.Handle("/files", files)
	mux.Handle("/files/", files)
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
		w.Header().Set("X-Pair-Days", pair.daysLeft(r.Header.Get("X-Pair-Key"))) // the phone offers to renew in time
		handleOffer(w, r, rtc, ff)
		noteOffer(w.Header(), r.Header.Get("X-Pair-Key"))
		if screenLocked() {
			visitors.lockedOut()
		}
	})

	// Everything secret goes over HTTPS. Plain HTTP only explains how to set up a phone.
	// ReadTimeout ends a request whose body never arrives. It stops counting once the
	// body is in, so it doesn't limit how long an offer takes to answer.
	server := func(h http.Handler) *http.Server {
		return &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 32 << 10}
	}
	if err := startAway(dir, *flagAway, server, notePage(mux)); err != nil {
		giveUp(fmt.Sprintf("away from home: %v", err))
	}
	srv := server(notePage(mux))
	srv.TLSConfig = &tls.Config{GetCertificate: ca.certificate}
	srv.ErrorLog = log.New(&refusals{}, "", 0)
	go func() { log.Fatal(srv.ServeTLS(&localListener{Listener: watchListener{secure}}, "", "")) }()
	plain := server(notePage(setupLink(setupHandler(web, ca.cert.Raw, *flagHTTPS))))
	go func() { log.Fatal(plain.Serve(&localListener{Listener: watchListener{ln}})) }()

	status.Lock()
	status.pair, status.ff, status.ready = pair, ff, true
	status.noFFmpeg, status.trouble = false, false
	status.Unlock()
	if *flagBackgrnd {
		time.AfterFunc(5*time.Second, func() { makeModel() }) // so the icon can say that something needs doing
	} else {
		printWelcome()
	}

	<-sig
	log.Printf("shutting down")
	closeCurrent("shutdown")
	starting.Lock()
}

const noFFmpeg = "ffmpeg not found; install it (winget install Gyan.FFmpeg) or pass -ffmpeg C:\\path\\to\\ffmpeg.exe"

// giveUp ends Fingertip with a reason. Without a terminal, a message box says it.
func giveUp(why string) {
	if *flagWindow {
		messageBox(0, "Fingertip can't start:\n\n"+why, mbWarning)
	}
	log.Fatal(why)
}

// handOver returns true when another copy takes care of it. A copy that runs
// already only has to open its window. And if "Always ready" is on, its task
// should be the one to start Fingertip, or the task would try every minute.
func handOver() bool {
	plain := true
	flag.Visit(func(f *flag.Flag) {
		plain = plain && (f.Name == "window" || f.Name == "background" || f.Name == "task")
	})
	if findTray() != 0 {
		if *flagWindow && !plain && *flagListen == "" { // or -new-token would seem to have worked
			messageBox(0, "Fingertip is already running, so these options did nothing.\n\nChoose Stop Fingertip in its window first, then start it with them again.", mbWarning)
		}
		return !*flagWindow || openOther(0)
	}
	if !*flagWindow || !plain || !task().Get(ownPath()).On() {
		return false
	}
	return task().Run() == nil && openOther(10*time.Second)
}

var sparePorts = []int{8081, 8082, 8090}

// listen takes both ports. Port 8080 is a popular one, and only new phones need
// it, by a code that names the port. So with spare, another one will do.
func listen(spare bool) (ln, secure net.Listener, err error) {
	ln, err = net.Listen("tcp", listenAddr(*flagHTTP))
	if err != nil && spare && !takenByFingertip() {
		for _, p := range sparePorts {
			if other, e := net.Listen("tcp", listenAddr(p)); e == nil {
				log.Printf("port %d busy, using %d to set up phones", *flagHTTP, p)
				*flagHTTP, ln, err = p, other, nil
				break
			}
		}
	}
	if err != nil {
		return nil, nil, fmt.Errorf("port %d busy (is another copy running?): %w", *flagHTTP, err)
	}
	if secure, err = net.Listen("tcp", listenAddr(*flagHTTPS)); err != nil {
		ln.Close()
		return nil, nil, fmt.Errorf("port %d busy: %w", *flagHTTPS, err)
	}
	return ln, secure, nil
}

func listenAddr(port int) string { return net.JoinHostPort(*flagListen, fmt.Sprint(port)) }

func takenByFingertip() bool {
	for _, port := range []int{*flagHTTP, *flagHTTPS} {
		if pid := portOwner(6, port); pid != 0 && pid != processID && strings.EqualFold(filepath.Base(processPath(pid)), "fingertip.exe") {
			return true
		}
	}
	return false
}

// notePage tells the connection check that a phone opened a page.
func notePage(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			visitors.openedPage(r.RemoteAddr)
		}
		h.ServeHTTP(w, r)
	})
}

// printWelcome is for a copy started in a terminal. The others have the window.
func printWelcome() {
	ips := lanIPs()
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
	for _, p := range findProblems(gatherFacts()) {
		fmt.Printf("  ! %s. %s\n", p.Title, p.Text)
	}
	fmt.Println("  Use the Wi-Fi band (2.4 or 5 GHz) with the stronger signal. Ctrl+C to stop.")
	fmt.Println("===================================================")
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
