// probe is a developer smoke test that acts like the phone: it pairs with the
// agent, receives video for a few seconds, and exercises the control channel.
//
//	go run ./cmd/probe -pair    (once; prints a key)
//	go run ./cmd/probe -key <key>
//
// It nudges the mouse 3 px right and back, so the cursor ends where it started.
//
// With -full it also checks the reliability features: a keyframe request (PLI)
// gets a fresh keyframe, bad connection reports lower the bitrate, and the
// clipboard syncs both ways (this replaces the PC clipboard's text).
//
// With -touch it checks that the pointer lands exactly where it should: the four
// corners of the captured screen, and single steps away from two of them. It
// takes about 5 s, never clicks, and puts the cursor back. Don't move the mouse.
package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
)

func main() {
	url := flag.String("url", "https://localhost:8443", "agent base URL")
	key := flag.String("key", "", "this probe's key, from an earlier -pair")
	askPair := flag.Bool("pair", false, "pair first: click Yes on the PC. Prints the key")
	dur := flag.Duration("d", 4*time.Second, "receive duration")
	full := flag.Bool("full", false, "also test keyframe requests, adaptive bitrate and clipboard sync")
	screen := flag.Bool("screen", false, "also test turning the picture off and on")
	volume := flag.Bool("volume", false, "also test the volume slider (changes the PC volume for a moment)")
	touch := flag.Bool("touch", false, "also test where the pointer lands (moves the cursor, never clicks)")
	flag.Parse()
	http.DefaultTransport.(*http.Transport).TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // a test tool, on this PC
	if *askPair {
		*key = pairWith(*url)
	}

	// 1. An unpaired client must be refused.
	r, err := http.Post(*url+"/offer", "application/json", bytes.NewReader([]byte("{}")))
	if err != nil {
		log.Fatal(err)
	}
	r.Body.Close()
	fmt.Printf("unpaired offer:   HTTP %d (want 401)\n", r.StatusCode)

	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		log.Fatal(err)
	}
	defer pc.Close()
	pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	dc, _ := pc.CreateDataChannel("ctl", nil)

	var mu sync.Mutex
	var frames, bytesIn, pongs, curs, keyframes int
	var rates []string
	var frameTimes []time.Time
	var clips []string
	vols := make(chan string, 16) // "level muted ok"
	var at [2]float64             // the cursor, as the agent last reported it
	dc.OnOpen(func() {
		dc.SendText(`{"t":"follow","d":true}`) // as if zoomed in: send the mouse position
		for i := 0; i < 5; i++ {
			dc.SendText(fmt.Sprintf(`{"t":"ping","t0":%d}`, time.Now().UnixMilli()))
			time.Sleep(50 * time.Millisecond)
		}
		dc.SendText(`{"t":"mv","dx":3,"dy":0}`)
		time.Sleep(150 * time.Millisecond)
		dc.SendText(`{"t":"mv","dx":-3,"dy":0}`)
	})
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		var p struct {
			T         string
			S         string
			OK, D     bool
			X, Y      float64
			Kbps, Fps int
		}
		json.Unmarshal(m.Data, &p)
		mu.Lock()
		switch p.T {
		case "pong":
			pongs++
		case "cur":
			curs++
			at = [2]float64{p.X, p.Y}
		case "vol":
			select {
			case vols <- fmt.Sprintf("%.2f %v %v", p.X, p.D, p.OK):
			default:
			}
		case "rate":
			rates = append(rates, fmt.Sprintf("%d kbps @ %d", p.Kbps, p.Fps))
		case "clip":
			clips = append(clips, p.S)
		}
		mu.Unlock()
	})
	var ssrc uint32
	pc.OnTrack(func(t *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		mu.Lock()
		ssrc = uint32(t.SSRC())
		mu.Unlock()
		for {
			p, _, err := t.ReadRTP()
			if err != nil {
				return
			}
			mu.Lock()
			if isSPS(p.Payload) { // the agent sends SPS/PPS with every keyframe
				keyframes++
			}
			bytesIn += len(p.Payload)
			if p.Marker {
				frameTimes = append(frameTimes, time.Now())
				frames++
			}
			mu.Unlock()
		}
	})

	offer, _ := pc.CreateOffer(nil)
	g := webrtc.GatheringCompletePromise(pc)
	pc.SetLocalDescription(offer)
	<-g
	body, _ := json.Marshal(pc.LocalDescription())
	req, _ := http.NewRequest("POST", *url+"/offer", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Pair-Key", *key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("paired offer:     HTTP %d (want 200)\n", resp.StatusCode)
	if resp.StatusCode != 200 {
		return
	}
	var ans webrtc.SessionDescription
	json.NewDecoder(resp.Body).Decode(&ans)
	if err := pc.SetRemoteDescription(ans); err != nil {
		log.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond) // connect + ffmpeg warm-up
	mu.Lock()
	f0, b0 := frames, bytesIn
	mu.Unlock()
	time.Sleep(*dur)
	mu.Lock()
	defer mu.Unlock()
	s := dur.Seconds()
	fmt.Printf("video:            %.1f fps, %.2f Mbit/s\n", float64(frames-f0)/s, float64(bytesIn-b0)*8/s/1e6)
	fmt.Printf("control channel:  %d pongs (want 5), %d cursor updates (want >= 1)\n", pongs, curs)
	if *screen {
		count := func(d time.Duration) int { // frames received during d
			f := frames
			mu.Unlock()
			time.Sleep(d)
			mu.Lock()
			return frames - f
		}
		dc.SendText(`{"t":"screen","d":false}`)
		count(500 * time.Millisecond)
		fmt.Printf("screen off:       %d frames in 3 s (want 0)\n", count(3*time.Second))
		p := pongs
		dc.SendText(`{"t":"ping","t0":1}`)
		count(200 * time.Millisecond)
		fmt.Printf("  control works:  %v (want true)\n", pongs > p)
		dc.SendText(`{"t":"screen","d":true}`)
		fmt.Printf("screen on again:  %d frames in 3 s (want >= 1)\n", count(3*time.Second))
	}
	if *volume {
		ask := func(msg string) (x float64, muted, ok bool) {
			dc.SendText(msg)
			mu.Unlock()
			defer mu.Lock()
			select {
			case v := <-vols:
				fmt.Sscan(v, &x, &muted, &ok)
			case <-time.After(2 * time.Second):
			}
			return
		}
		was, wasMuted, ok := ask(`{"t":"vol"}`)
		want := was + 0.05
		if want > 1 {
			want = was - 0.05
		}
		got, m1, _ := ask(fmt.Sprintf(`{"t":"volset","x":%.2f}`, want))
		_, m2, _ := ask(`{"t":"mute","d":true}`)
		fmt.Printf("volume:           answered %v, %.2f -> %.2f (want %.2f), unmuted %v, muted %v (want true)\n", ok, was, got, want, !m1, m2)
		if ok {
			ask(fmt.Sprintf(`{"t":"volset","x":%.2f}`, was))
			ask(fmt.Sprintf(`{"t":"mute","d":%v}`, wasMuted))
		}
	}
	if *touch && curs == 0 {
		fmt.Println("pointer:          skipped, the agent never said where the cursor is")
	} else if *touch {
		mu.Unlock()
		checkPointer(func(s string) { dc.SendText(s) }, func() [2]float64 { mu.Lock(); defer mu.Unlock(); return at })
		mu.Lock()
	}
	if !*full {
		return
	}
	mu.Unlock()
	defer mu.Lock()

	// 2. A keyframe request must bring a new keyframe within ~1 s.
	get := func() (int, int, int) { mu.Lock(); defer mu.Unlock(); return keyframes, len(rates), len(clips) }
	k0, _, _ := get()
	pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: ssrc}})
	t0 := time.Now()
	for time.Since(t0) < 3*time.Second {
		if k, _, _ := get(); k > k0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	k1, _, _ := get()
	fmt.Printf("keyframe request: %d new keyframe(s) after %v (want >= 1, < 1.5 s)\n", k1-k0, time.Since(t0).Round(10*time.Millisecond))
	time.Sleep(500 * time.Millisecond)
	mu.Lock()
	var gap time.Duration
	n := 0
	for i := 1; i < len(frameTimes); i++ {
		if frameTimes[i].After(t0) {
			gap = max(gap, frameTimes[i].Sub(frameTimes[i-1]))
			n++
		}
	}
	mu.Unlock()
	fmt.Printf("during the switch: %d frames, longest gap %v (a still screen sends nothing, so gaps then are normal)\n", n, gap.Round(time.Millisecond))

	// 3. Bad connection reports must step the bitrate down.
	time.Sleep(2500 * time.Millisecond) // let the controller settle after that switch
	_, r0, _ := get()
	for i := 0; i < 3; i++ {
		dc.SendText(`{"t":"q","q":{"pk":900,"ls":90,"nk":120,"jb":140,"rtt":90,"fz":0,"kbps":15000}}`)
		time.Sleep(time.Second)
	}
	time.Sleep(1500 * time.Millisecond)
	mu.Lock()
	fmt.Printf("adaptive bitrate: steps %v (want a lower step after the bad reports; %d new)\n", rates, len(rates)-r0)
	mu.Unlock()

	// 4. Clipboard: phone -> PC, no echo back, then PC -> phone.
	tag := fmt.Sprintf("fingertip-probe-%d", time.Now().UnixNano())
	dc.SendText(fmt.Sprintf(`{"t":"clip","id":1,"i":0,"n":1,"s":%q,"paste":false}`, tag+"-to-pc"))
	time.Sleep(1200 * time.Millisecond)
	out, _ := exec.Command("powershell", "-NoProfile", "-Command", "Get-Clipboard").Output()
	_, _, c0 := get()
	fmt.Printf("clipboard to PC:  %v (want true); echoed back to phone: %d (want 0)\n", strings.TrimSpace(string(out)) == tag+"-to-pc", c0)
	exec.Command("powershell", "-NoProfile", "-Command", "Set-Clipboard -Value '"+tag+"-to-phone'").Run()
	time.Sleep(1200 * time.Millisecond)
	mu.Lock()
	got := len(clips) > 0 && clips[len(clips)-1] == tag+"-to-phone"
	mu.Unlock()
	fmt.Printf("clipboard to phone: %v (want true)\n", got)
}

// checkPointer moves the cursor with the phone's messages and compares where the
// agent then says it is. One pixel off shows in the 5 decimals it reports.
func checkPointer(send func(string), at func() [2]float64) {
	start := at()
	if start[0] < 0 || start[0] > 1 || start[1] < 0 || start[1] > 1 {
		fmt.Println("pointer:          skipped, the cursor is on another monitor and couldn't be put back. Move it to the captured one")
		return
	}
	// arrives waits until the cursor is where ok wants it.
	arrives := func(ok func([2]float64) bool) bool {
		for range 50 {
			if ok(at()) {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return false
	}
	goTo := func(x, y float64) bool {
		send(fmt.Sprintf(`{"t":"abs","x":%.5f,"y":%.5f}`, x, y))
		return arrives(func(p [2]float64) bool { return p == [2]float64{x, y} })
	}
	for _, c := range [][2]float64{{0, 0}, {1, 0}, {1, 1}, {0, 1}} {
		ok := goTo(c[0], c[1])
		fmt.Printf("pointer corner:   %v,%v exact: %v (want true)\n", c[0], c[1], ok)
	}
	for _, d := range []float64{1, -1} {
		corner := (1 - d) / 2 // from the top left, then from the bottom right
		goTo(corner, corner)
		steps := 0
		for range 60 {
			was := at()
			send(fmt.Sprintf(`{"t":"mv","dx":%v,"dy":%v}`, d, d))
			if arrives(func(p [2]float64) bool { return (p[0]-was[0])*d > 0 && (p[1]-was[1])*d > 0 }) {
				steps++
			}
		}
		fmt.Printf("1 px steps:       %d of 60 moved the pointer, from corner %v,%v (want 60)\n", steps, corner, corner)
	}
	fmt.Printf("pointer put back: %v (want true)\n", goTo(start[0], start[1]))
}

// isSPS reports whether an H.264 RTP payload carries an SPS (single NAL or STAP-A).
func isSPS(p []byte) bool {
	if len(p) < 1 {
		return false
	}
	switch p[0] & 0x1f {
	case 7:
		return true
	case 24: // STAP-A: [hdr][len16][nal]...
		for i := 1; i+2 < len(p); {
			l := int(p[i])<<8 | int(p[i+1])
			if p[i+2]&0x1f == 7 {
				return true
			}
			i += 2 + l
		}
	}
	return false
}

// pairWith asks the PC for a key, the way a phone does.
func pairWith(url string) string {
	call := func(method, id string) (out struct{ ID, Code, State, Key string }) {
		req, _ := http.NewRequest(method, url+"/pair", nil)
		req.Header.Set("X-Pair-Id", id)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			log.Fatal(err)
		}
		defer r.Body.Close()
		if r.StatusCode != 200 {
			log.Fatalf("pairing: HTTP %d", r.StatusCode)
		}
		json.NewDecoder(r.Body).Decode(&out)
		return out
	}
	q := call("POST", "new")
	fmt.Printf("pairing:          code %s, click Yes on the PC\n", q.Code)
	for {
		time.Sleep(500 * time.Millisecond)
		if a := call("GET", q.ID); a.State != "waiting" {
			if a.Key == "" {
				log.Fatalf("pairing: %s", a.State)
			}
			fmt.Printf("paired:           key %s\n", a.Key)
			return a.Key
		}
	}
}
