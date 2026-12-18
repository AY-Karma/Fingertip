// Fingertip agent: streams this Windows PC's screen to an iPhone (Safari
// home-screen web app) over WebRTC and applies the phone's touch and keyboard
// input. The design was validated in docs/phase0-latency-verdict.md.
package main

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/mdp/qrterminal/v3"
)

//go:embed web
var webFS embed.FS

var (
	flagFFmpeg   = flag.String("ffmpeg", "", "path to ffmpeg.exe (default: PATH, then WinGet locations)")
	flagHTTP     = flag.Int("http", 8080, "HTTP port (page + signaling)")
	flagUDP      = flag.Int("udp", 8189, "single UDP port for all WebRTC media")
	flagFPS      = flag.Int("fps", 60, "capture framerate")
	flagOutput   = flag.Int("output", 0, "monitor to capture (DXGI output index; 0 = primary)")
	flagBitrate  = flag.String("bitrate", "8M", "NVENC CBR bitrate")
	flagBufsize  = flag.String("bufsize", "", "NVENC VBV buffer (default: one frame's worth of -bitrate, which keeps Wi-Fi traffic even)")
	flagGOP      = flag.Int("gop", 30, "intra-refresh period in frames (picture self-heals this often)")
	flagNewToken = flag.Bool("new-token", false, "forget paired phones and make a new pairing code")
)

func main() {
	flag.Parse()
	mime.AddExtensionType(".webmanifest", "application/manifest+json")
	initDPI()
	ff := findFFmpeg()
	token := loadToken(*flagNewToken)
	api := newAPI()
	ips := lanIPs()

	web, _ := fs.Sub(webFS, "web")
	static := http.FileServer(http.FS(web))
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		if r.URL.Path == "/clock" {
			r.URL.Path = "/clock.html"
		}
		static.ServeHTTP(w, r)
	})
	mux.HandleFunc("/icon.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(iconPNG())
	})
	mux.HandleFunc("/offer", func(w http.ResponseWriter, r *http.Request) {
		k := r.Header.Get("X-Pair-Key")
		if subtle.ConstantTimeCompare([]byte(k), []byte(token)) != 1 {
			http.Error(w, "not paired: scan the QR code shown on the PC", http.StatusUnauthorized)
			return
		}
		handleOffer(w, r, api, ff)
	})

	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", *flagHTTP))
	if err != nil {
		log.Fatalf("port %d busy (is another copy running?): %v", *flagHTTP, err)
	}
	go func() { log.Fatal(http.Serve(ln, mux)) }()

	fmt.Println()
	fmt.Println("==================== Fingertip ====================")
	if len(ips) == 0 {
		fmt.Println("  No Wi-Fi address found. Is this PC on Wi-Fi?")
	} else {
		u := fmt.Sprintf("http://%s:%d/?k=%s", ips[0].ip, *flagHTTP, token)
		fmt.Println("  Scan with the iPhone camera, then in Safari:")
		fmt.Println("  Share > Add to Home Screen.")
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

// iconPNG draws the home-screen icon: a dark tile with a screen outline.
func iconPNG() []byte {
	const n = 180
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	bg := color.RGBA{0x14, 0x16, 0x1c, 0xff}
	fg := color.RGBA{0x5b, 0x9c, 0xff, 0xff}
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			c := bg
			inScreen := x >= 34 && x < 146 && y >= 46 && y < 118
			inside := x >= 44 && x < 136 && y >= 56 && y < 108
			stand := x >= 80 && x < 100 && y >= 118 && y < 132
			base := x >= 62 && x < 118 && y >= 132 && y < 140
			if (inScreen && !inside) || stand || base {
				c = fg
			}
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	return buf.Bytes()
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
