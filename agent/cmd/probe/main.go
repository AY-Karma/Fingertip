// probe is a developer smoke test that acts like the phone: it pairs with the
// agent, receives video for a few seconds, and exercises the control channel.
//
//	go run ./cmd/probe -key <pairing key>
//
// It nudges the mouse 3 px right and back, so the cursor ends where it started.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"
)

func main() {
	url := flag.String("url", "http://localhost:8080", "agent base URL")
	key := flag.String("key", "", "pairing key (from %APPDATA%\\Fingertip\\config.json)")
	dur := flag.Duration("d", 4*time.Second, "receive duration")
	flag.Parse()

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
	var frames, bytesIn, pongs, curs int
	dc.OnOpen(func() {
		for i := 0; i < 5; i++ {
			dc.SendText(fmt.Sprintf(`{"t":"ping","t0":%d}`, time.Now().UnixMilli()))
			time.Sleep(50 * time.Millisecond)
		}
		dc.SendText(`{"t":"mv","dx":3,"dy":0}`)
		time.Sleep(150 * time.Millisecond)
		dc.SendText(`{"t":"mv","dx":-3,"dy":0}`)
	})
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		var p struct{ T string }
		json.Unmarshal(m.Data, &p)
		mu.Lock()
		switch p.T {
		case "pong":
			pongs++
		case "cur":
			curs++
		}
		mu.Unlock()
	})
	pc.OnTrack(func(t *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			p, _, err := t.ReadRTP()
			if err != nil {
				return
			}
			mu.Lock()
			bytesIn += len(p.Payload)
			if p.Marker {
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
}
