// PROTOTYPE - fake "phone": offers via /offer, receives the H.264 track for a
// few seconds, counts frames/bytes, does clock pings. Optionally dumps the
// depacketized stream to an .h264 file for ffprobe. Throwaway.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media/h264writer"
)

func main() {
	url := flag.String("url", "http://localhost:8080", "host base URL")
	dur := flag.Duration("d", 5*time.Second, "receive duration")
	dump := flag.String("dump", "", "write received H.264 (Annex-B) here")
	flag.Parse()

	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		log.Fatal(err)
	}
	defer pc.Close()
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		log.Fatal(err)
	}
	dc, _ := pc.CreateDataChannel("ctl", nil)

	var mu sync.Mutex
	bestRTT, offset := math.Inf(1), 0.0
	pings := 0
	nowMs := func() float64 { return float64(time.Now().UnixMicro()) / 1000 }
	dc.OnOpen(func() {
		for i := 0; i < 20; i++ {
			b, _ := json.Marshal(map[string]any{"type": "ping", "t0": nowMs()})
			dc.SendText(string(b))
			time.Sleep(100 * time.Millisecond)
		}
	})
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		var p struct {
			T0, Host float64
		}
		json.Unmarshal(m.Data, &p)
		rtt := nowMs() - p.T0
		mu.Lock()
		pings++
		if rtt < bestRTT {
			bestRTT, offset = rtt, p.Host-(p.T0+rtt/2)
		}
		mu.Unlock()
	})

	type stats struct {
		pkts, bytes, frames int
		firstAt             time.Time
		firstKey            bool
		maxGap              time.Duration
		codec               string
	}
	var st stats
	start := time.Now()
	pc.OnTrack(func(t *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		mu.Lock()
		st.codec = t.Codec().MimeType + " " + t.Codec().SDPFmtpLine
		mu.Unlock()
		var w *h264writer.H264Writer
		if *dump != "" {
			w, _ = h264writer.New(*dump)
			defer w.Close()
		}
		var lastFrame time.Time
		for {
			p, _, err := t.ReadRTP()
			if err != nil {
				return
			}
			now := time.Now()
			mu.Lock()
			st.pkts++
			st.bytes += len(p.Payload)
			if st.firstAt.IsZero() {
				st.firstAt = now
				// SPS (7) as STAP-A or single NAL => stream starts on a keyframe
				st.firstKey = len(p.Payload) > 0 && (p.Payload[0]&0x1f == 7 || p.Payload[0]&0x1f == 24)
			}
			if p.Marker {
				st.frames++
				if !lastFrame.IsZero() && now.Sub(lastFrame) > st.maxGap {
					st.maxGap = now.Sub(lastFrame)
				}
				lastFrame = now
			}
			mu.Unlock()
			if w != nil {
				w.WriteRTP(p)
			}
		}
	})

	offer, _ := pc.CreateOffer(nil)
	g := webrtc.GatheringCompletePromise(pc)
	pc.SetLocalDescription(offer)
	<-g
	body, _ := json.Marshal(pc.LocalDescription())
	resp, err := http.Post(*url+"/offer", "application/json", bytes.NewReader(body))
	if err != nil {
		log.Fatal(err)
	}
	var ans webrtc.SessionDescription
	json.NewDecoder(resp.Body).Decode(&ans)
	if err := pc.SetRemoteDescription(ans); err != nil {
		log.Fatal(err)
	}
	connected := make(chan struct{})
	var once sync.Once
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		log.Printf("probe pc: %s", s)
		if s == webrtc.PeerConnectionStateConnected {
			once.Do(func() { close(connected) })
		}
	})
	select {
	case <-connected:
	case <-time.After(10 * time.Second):
		log.Fatal("not connected after 10s")
	}
	tConn := time.Now()
	// warm-up until first packet, then measure a clean window
	for i := 0; i < 50; i++ {
		mu.Lock()
		f := !st.firstAt.IsZero()
		mu.Unlock()
		if f {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	mu.Lock()
	f0, b0 := st.frames, st.bytes
	mu.Unlock()
	time.Sleep(*dur)
	mu.Lock()
	defer mu.Unlock()
	secs := dur.Seconds()
	fmt.Printf("codec:              %s\n", st.codec)
	fmt.Printf("offer->connected:   %v\n", tConn.Sub(start).Round(time.Millisecond))
	if !st.firstAt.IsZero() {
		fmt.Printf("connected->1st pkt: %v (first packet looks like SPS/STAP-A: %v)\n", st.firstAt.Sub(tConn).Round(time.Millisecond), st.firstKey)
	}
	fmt.Printf("frames/s:           %.1f over %.0fs (total frames %d, packets %d)\n", float64(st.frames-f0)/secs, secs, st.frames, st.pkts)
	fmt.Printf("bitrate:            %.2f Mbit/s\n", float64(st.bytes-b0)*8/secs/1e6)
	fmt.Printf("max inter-frame gap:%v\n", st.maxGap.Round(time.Millisecond))
	fmt.Printf("clock pings:        %d, best RTT %.2f ms, offset %.2f ms (same machine => ~0)\n", pings, bestRTT, offset)
	_ = os.Stdout
}
