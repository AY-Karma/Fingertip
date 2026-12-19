// Fingertip agent: streams this Windows PC's screen to a phone browser (Safari
// home-screen web app) over WebRTC and applies the phone's touch and keyboard
// input. The design was validated in docs/phase0-latency-verdict.md.
package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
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
	flagHTTP     = flag.Int("http", 8080, "HTTP port (page + signaling)")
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
	flagNewToken = flag.Bool("new-token", false, "forget paired phones and make a new pairing code")
)

func main() {
	flag.Parse()
	initDPI()
	if *flagBackgrnd {
		logToFile()
	}
	// Take the port first: a second copy stops here, before it touches the screen.
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", *flagHTTP))
	if err != nil {
		log.Fatalf("port %d busy (is another copy running?): %v", *flagHTTP, err)
	}
	ff := findFFmpeg()
	if !ensureEncoder(ff) {
		if !*flagBackgrnd {
			log.Fatal("no video encoder works on this PC (not even x264); is the screen captureable? Try updating graphics drivers")
		}
		log.Print("can't capture the screen yet; trying again when a phone connects")
	}
	token := loadToken(*flagNewToken)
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
	mux.HandleFunc("/bye", byeHandler(token))
	mux.HandleFunc("/offer", func(w http.ResponseWriter, r *http.Request) {
		k := r.Header.Get("X-Pair-Key")
		if subtle.ConstantTimeCompare([]byte(k), []byte(token)) != 1 {
			http.Error(w, "not paired: scan the QR code shown on the PC", http.StatusUnauthorized)
			return
		}
		handleOffer(w, r, rtc, ff)
	})

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute}
	go func() { log.Fatal(srv.Serve(&localListener{Listener: ln})) }()

	fmt.Println()
	fmt.Println("==================== Fingertip ====================")
	if len(ips) == 0 {
		fmt.Println("  No Wi-Fi address found. Is this PC on Wi-Fi?")
	} else {
		u := fmt.Sprintf("http://%s:%d/?k=%s", ips[0].ip, *flagHTTP, token)
		fmt.Println("  Scan with the phone camera; it opens in your default browser.")
		fmt.Println("  Then add it to your Home Screen (Settings in the app shows how).")
		qrterminal.GenerateWithConfig(u, qrterminal.Config{
			Level: qrterminal.L, Writer: os.Stdout, HalfBlocks: true,
			BlackChar: qrterminal.BLACK_BLACK, WhiteBlackChar: qrterminal.WHITE_BLACK,
			WhiteChar: qrterminal.WHITE_WHITE, BlackWhiteChar: qrterminal.BLACK_WHITE, QuietZone: 2,
		})
		fmt.Println("  " + u)
		for _, ip := range ips[1:] {
			fmt.Printf("  other address: http://%s:%d/?k=%s  (%s)\n", ip.ip, *flagHTTP, token, ip.name)
		}
	}
	fmt.Println("  Keep the phone on 5 GHz Wi-Fi. Ctrl+C to stop.")
	fmt.Println("===================================================")

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	<-sig
	log.Printf("shutting down")
	closeCurrent()
}

// logToFile keeps a small log for the copy that runs without a window.
func logToFile() {
	dir := filepath.Join(os.Getenv("APPDATA"), "Fingertip")
	os.MkdirAll(dir, 0o700)
	path := filepath.Join(dir, "agent.log")
	if st, err := os.Stat(path); err == nil && st.Size() > 1<<20 {
		os.Rename(path, path+".old")
	}
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		log.SetOutput(f)
	}
}

// loadToken returns the pairing key kept in %APPDATA%\Fingertip\config.json,
// creating it on first run. Phones store it, so pairing survives restarts.
func loadToken(fresh bool) string {
	dir := filepath.Join(os.Getenv("APPDATA"), "Fingertip")
	path := filepath.Join(dir, "config.json")
	var cfg struct {
		Token string `json:"token"`
	}
	if !fresh {
		if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &cfg) == nil && len(cfg.Token) >= 16 {
			return cfg.Token
		}
	}
	b := make([]byte, 12)
	rand.Read(b)
	cfg.Token = hex.EncodeToString(b)
	os.MkdirAll(dir, 0o700)
	out, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.WriteFile(path, out, 0o600); err != nil {
		log.Printf("could not save pairing key (%v); phones must re-pair next run", err)
	}
	return cfg.Token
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
