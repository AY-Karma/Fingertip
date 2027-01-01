package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

// madeUpLink sends frames through a linkMeter and answers like a browser every
// 60 ms. speed is what the link carries (kbit/s) and away when nothing passes.
type madeUpLink struct {
	m     linkMeter
	free  int64 // us, when the last packet is through
	seq   uint16
	acked uint16
	at    []int64 // arrival by packet number
}

func (l *madeUpLink) frame(now int64, size int, speed float64, away func(int64) int64) {
	for ; size > 0; size -= 1200 {
		n := min(size, 1200)
		l.m.out[l.m.next%4096] = sentPacket{at: now, num: l.m.next, size: uint16(n)}
		l.m.next++
		l.free = max(l.free, away(now)) + int64(float64(n)*8000/speed)
		l.at = append(l.at, l.free+5_000_000) // the phone's clock is 5 s ahead
	}
}

func (l *madeUpLink) answer(now int64) (linkView, bool) {
	cc := &rtcp.TransportLayerCC{BaseSequenceNumber: l.acked}
	var last int64
	for int(l.acked) < len(l.at) && l.at[l.acked]-5_000_000 <= now {
		at := l.at[l.acked]
		if last == 0 {
			cc.ReferenceTime = uint32(at / 64000)
			last = at / 64000 * 64000
		}
		cc.RecvDeltas = append(cc.RecvDeltas, &rtcp.RecvDelta{Type: rtcp.TypeTCCPacketReceivedLargeDelta, Delta: at - last})
		last = at
		l.acked++
	}
	cc.PacketStatusCount = uint16(len(cc.RecvDeltas))
	cc.PacketChunks = []rtcp.PacketStatusChunk{&rtcp.RunLengthChunk{PacketStatusSymbol: rtcp.TypeTCCPacketReceivedLargeDelta, RunLength: cc.PacketStatusCount}}
	return l.m.answer(cc, clockStart.Add(time.Duration(now)*time.Microsecond))
}

// play streams 60 frames a second, fewer with the brake on, and returns the brake
// level in each 100 ms and the time a lower step was asked for (0: never).
func play(t *testing.T, secs int, kbps float64, speed func(int64) float64, away func(int64) int64) (levels []int, stepAt int64, below float64, queue float64) {
	l, b := &madeUpLink{}, brake{}
	next := int64(1000)
	for now := int64(1000); now < int64(secs)*1e6; now += 1000 {
		if now >= next {
			l.frame(now, int(kbps*1000/8/60), speed(now), away)
			next += int64(1e6 / 60 / brakeRates[b.level])
		}
		if now%60_000 == 0 {
			if v, ok := l.answer(now); ok {
				queue = max(queue, v.queue)
				if s := b.update(v, kbps, clockStart.Add(time.Duration(now)*time.Microsecond)); s > 0 && stepAt == 0 {
					stepAt, below = now, s
				}
			}
		}
		if now%100_000 == 0 {
			levels = append(levels, b.level)
		}
	}
	return
}

func never(now int64) int64 { return now }

func TestQueueIsSeenAndBraked(t *testing.T) {
	levels, stepAt, below, _ := play(t, 6, 9000, func(now int64) float64 {
		if now > 3e6 {
			return 6000
		}
		return 40000
	}, never)
	first := slices.IndexFunc(levels, func(l int) bool { return l > 0 })
	if first < 29 || first > 34 {
		t.Errorf("braked at %d00 ms, want within 400 ms of 3000", first+1)
	}
	if stepAt < 3e6 || stepAt > 5.5e6 || below < 4500 || below > 5700 {
		t.Errorf("asked to go below %.0f kbit/s at %d ms, want about 5100 soon after 3000", below, stepAt/1000)
	}
}

func TestGoodLinkIsLeftAlone(t *testing.T) {
	levels, stepAt, _, _ := play(t, 10, 20000, func(int64) float64 { return 60000 }, never)
	if slices.Max(levels) > 0 || stepAt != 0 {
		t.Errorf("brake %v, step at %d", levels, stepAt)
	}
}

// The Wi-Fi is away for 300 ms every 2 seconds but quick otherwise. Slowing down
// wouldn't bring it back.
func TestSpikesDontLowerQuality(t *testing.T) {
	away := func(now int64) int64 {
		if in := now % 2e6; now > 2e6 && in < 300_000 {
			return now - in + 300_000
		}
		return now
	}
	levels, stepAt, _, queue := play(t, 12, 9000, func(int64) float64 { return 60000 }, away)
	on := 0
	for _, l := range levels {
		if l > 0 {
			on++
		}
	}
	if stepAt != 0 || on > len(levels)/5 || queue < 100 {
		t.Errorf("step at %d ms, braked %d of %d times, longest queue %.0f ms", stepAt/1000, on, len(levels), queue)
	}
}

// A link that is just too slow must not make the frame rate go up and down.
func TestBrakeDoesntFlap(t *testing.T) {
	b, now, changes, last := brake{}, time.Now(), 0, 0
	for i := range 600 { // 36 s; the queue is back whenever the brake lets go
		v := linkView{queue: 5, sent: 9000 * brakeRates[b.level]}
		if b.level == 0 {
			v.queue = 60
		}
		if i%40 == 0 {
			v.cap = 8000
		}
		b.update(v, 9000, now.Add(time.Duration(i)*60*time.Millisecond))
		if b.level != last {
			changes++
			last = b.level
		}
	}
	if changes > 24 {
		t.Errorf("%d changes in 36 s", changes)
	}
}

func TestPacketNumbersAndResends(t *testing.T) {
	m, sent := &linkMeter{}, 0
	w := m.BindLocalStream(&interceptor.StreamInfo{SSRC: 1, RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{URI: twccURI, ID: 3}, {URI: playoutURI, ID: 4}}},
		interceptor.RTPWriterFunc(func(h *rtp.Header, _ []byte, _ interceptor.Attributes) (int, error) {
			if n := h.GetExtension(3); len(n) != 2 || int(n[1]) != sent%256 {
				t.Errorf("packet %d is numbered %v", sent, n)
			}
			if d := h.GetExtension(4); !slices.Equal(d, []byte{0, 0, 0}) {
				t.Errorf("playout delay %v", d)
			}
			sent++
			return 0, nil
		}))
	write := func(seq uint16) { w.Write(&rtp.Header{SSRC: 1, SequenceNumber: seq}, make([]byte, 1000), nil) }
	for i := range 100 {
		write(uint16(65500 + i)) // past the wrap
	}
	if sent != 100 {
		t.Fatalf("%d of 100 packets sent", sent)
	}
	m.last, m.lastAt = linkView{queue: 300, cap: 4000}, time.Now()
	for i := range 100 {
		write(uint16(65500 + i))
	}
	if sent > 135 {
		t.Errorf("%d resends at once into a full link", sent-100)
	}
	m.last.queue = 10
	was := sent
	for i := range 50 {
		write(uint16(65500 + i))
	}
	if sent != was+50 {
		t.Error("resends held back on a clear link")
	}
}

func TestBrakeWithoutEffect(t *testing.T) {
	for fps, want := range map[int]bool{60: true, 31: false, 0: false} {
		now := time.Now()
		e, bt, failed := &encoder{cfg: encCfg{5000, 60}, level: 1, levelAt: now}, brakeTest{}, false
		for ms := 0; ms < 4000; ms += 60 {
			failed = failed || bt.failed(e, int64(fps*ms/1000), now.Add(time.Duration(ms)*time.Millisecond))
		}
		if failed != want {
			t.Errorf("%d fps at half rate: failed %v, want %v", fps, failed, want)
		}
	}
}

// AMD and Intel can't be tested here, so they must get what they always got.
func TestBrakeOnlyWhereTested(t *testing.T) {
	brakeWorks.Store(true)
	defer brakeWorks.Store(false)
	for kind, want := range map[string]bool{"nvenc": true, "x264": true, "amf": false, "qsv": false} {
		if got := strings.Contains(strings.Join(ffmpegArgs(kind, encCfg{5000, 60}, false), " "), "setpts@brake"); got != want {
			t.Errorf("%s: brake %v, want %v", kind, got, want)
		}
	}
}

func TestStepsFollowTheMeasuredSpeed(t *testing.T) {
	ladder := []encCfg{{20000, 60}, {14000, 60}, {10000, 60}, {7000, 60}, {5000, 60}, {3600, 60}}
	now := time.Now()
	rc := rateCtl{upWait: 6}
	if why := rc.fit(5100, linkView{}, ladder, now); why == "" || rc.idx != 4 {
		t.Fatalf("on step %d (%s), want 4 (5 Mbit/s below 5.1)", rc.idx, why)
	}
	ok := quality{Pk: 800, Jb: 5, Rtt: 4, Kbps: 4500, Sent: 4500, Watched: true}
	up := func(room float64, secs int) int {
		rc := rc
		q := ok
		q.Room = room
		for i := range secs {
			rc.update(q, ladder, false, now.Add(time.Duration(i+1)*time.Second))
		}
		return rc.idx
	}
	if i := up(40000, 3); i != 1 {
		t.Errorf("room for 40 Mbit/s: on step %d after 3 s, want 1", i)
	}
	if i := up(6000, 20); i != 4 {
		t.Errorf("room for 6 Mbit/s: tried step %d, which needs 7", i)
	}
}

// The picture waits for the sound only while asked to.
func TestPictureHold(t *testing.T) {
	defer pictureHold.Store(0)
	var got []byte
	w := (&linkMeter{}).BindLocalStream(&interceptor.StreamInfo{SSRC: 1, RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{URI: playoutURI, ID: 4}}},
		interceptor.RTPWriterFunc(func(h *rtp.Header, _ []byte, _ interceptor.Attributes) (int, error) {
			got = h.GetExtension(4)
			return 0, nil
		}))
	for ms, want := range map[uint32][]byte{0: {0, 0, 0}, 80: {0, 0x80, 8}, 300: {1, 0xe0, 30}} {
		pictureHold.Store(ms / 10)
		w.Write(&rtp.Header{Version: 2, SSRC: 1}, nil, nil)
		if !bytes.Equal(got, want) {
			t.Errorf("%d ms: %x, want %x", ms, got, want)
		}
	}
}
