package main

// Seeing a queue build up on the Wi-Fi within a tenth of a second or so.
//
// Every video packet carries a number, and browsers answer several times a second
// with the time each one arrived (transport-wide congestion control, part of
// WebRTC, so the phone page has nothing to do). Compared with when they left, that
// shows how long packets wait on the way, and how fast the link really carries
// them. A still screen sends no packets, so it gets no answers either.

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

const (
	twccURI = "http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01"
	// Playout delay 0 tells the browser to show each picture as soon as it's
	// complete. Otherwise it keeps a buffer that fits the largest frame it has seen.
	// One whole new picture made that 100 ms on a 40 Mbit/s link and 400 ms on 4,
	// for minutes. (Only 0 to 0 does this. A limit of 60 ms was worse than nothing.)
	playoutURI = "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay"
)

// linkView is what the last answers from the phone say about the link.
type linkView struct {
	queue float64 // extra time the newest packets spent on the way, ms
	sent  float64 // what the PC sends, kbit/s
	cap   float64 // what the link carries when it's busy, kbit/s; 0: not known
}

type (
	linkWatch struct{ interceptor.NoOp }
	linkKey   struct{} // of the linkView among the attributes of an RTCP packet
)

func (linkWatch) NewInterceptor(string) (interceptor.Interceptor, error) {
	return &linkMeter{}, nil
}

// linkMeter measures one connection.
type linkMeter struct {
	interceptor.NoOp
	mu      sync.Mutex
	next    uint16
	newest  sentPacket       // of the video's own numbers, which resends repeat
	out     [4096]sentPacket // by packet number, the newest ones
	got     []arrival        // those that arrived lately, oldest first
	lastNum uint16           // the newest of them
	// The shortest trip lately stands for an empty link. It's kept for the running
	// half minute and the one before, because the two clocks drift apart slowly.
	base, baseBefore int64
	baseSince        time.Time

	last             linkView // the newest one
	lastAt, resentAt time.Time
	budget           float64 // bytes that may be resent now
}

// mayResend keeps resends to a quarter of what the link carries while packets
// wait. When the router's buffer runs over, the phone asks for everything that got
// lost, again and again. Answering all of that kept the link full, and the picture
// stood still for 6 s.
func (m *linkMeter) mayResend(size int, now time.Time) bool {
	if m.last.queue < 100 || m.last.cap == 0 || now.Sub(m.lastAt) > time.Second {
		return true
	}
	m.budget = min(30_000, m.budget+now.Sub(m.resentAt).Seconds()*m.last.cap*1000/8/4)
	m.resentAt = now
	if m.budget < float64(size) {
		return false
	}
	m.budget -= float64(size)
	return true
}

type sentPacket struct {
	at    int64 // us, on the PC's clock
	num   uint16
	size  uint16
	again bool // a resend
}

type arrival struct {
	sent, at int64 // us, each on its own clock
	size     int
	again    bool
}

// pictureHold is how long the phone shows pictures late, in 10 ms, to match the
// sound it plays. Browsers keep sound back against unsteady Wi-Fi, and pictures not
// at all. 0, the usual: every picture is shown at once.
var pictureHold atomic.Uint32

const maxHold = 300 // ms

var clockStart = time.Now() // the monotonic clock, so setting the PC's time does no harm

func (m *linkMeter) BindLocalStream(info *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	if isSound(info) {
		return w // a trickle; the video tells more about the link
	}
	var id, playout uint8 // 0: the phone doesn't know it
	for _, e := range info.RTPHeaderExtensions {
		switch e.URI {
		case twccURI:
			id = uint8(e.ID)
		case playoutURI:
			playout = uint8(e.ID)
		}
	}
	return interceptor.RTPWriterFunc(func(h *rtp.Header, b []byte, a interceptor.Attributes) (int, error) {
		if playout != 0 {
			d := pictureHold.Load() // the least and the most, 12 bits each
			if err := h.SetExtension(playout, []byte{byte(d >> 4), byte(d<<4 | d>>8), byte(d)}); err != nil {
				return 0, err
			}
		}
		if id == 0 {
			return w.Write(h, b, a)
		}
		m.mu.Lock()
		again := h.SSRC != info.SSRC || (m.newest.at != 0 && int16(h.SequenceNumber-m.newest.num) <= 0)
		if !again {
			m.newest = sentPacket{at: 1, num: h.SequenceNumber}
		} else if !m.mayResend(len(b), time.Now()) {
			m.mu.Unlock()
			return len(b), nil // the phone asks again if it still wants it
		}
		n := m.next
		m.next++
		m.out[n%uint16(len(m.out))] = sentPacket{time.Since(clockStart).Microseconds(), n, uint16(len(b) + 40), again}
		m.mu.Unlock()
		if err := h.SetExtension(id, []byte{byte(n >> 8), byte(n)}); err != nil {
			return 0, err
		}
		return w.Write(h, b, a)
	})
}

func (m *linkMeter) BindRTCPReader(r interceptor.RTCPReader) interceptor.RTCPReader {
	return interceptor.RTCPReaderFunc(func(b []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
		n, a, err := r.Read(b, a)
		if err != nil {
			return n, a, err
		}
		if a == nil {
			a = interceptor.Attributes{}
		}
		pkts, err := a.GetRTCPPackets(b[:n])
		if err != nil {
			return n, a, nil // whoever reads it next will say so
		}
		for _, p := range pkts {
			if cc, ok := p.(*rtcp.TransportLayerCC); ok {
				if v, ok := m.answer(cc, time.Now()); ok {
					a.Set(linkKey{}, v)
				}
			}
		}
		return n, a, nil
	})
}

// answer reads one of the phone's lists of arrivals.
func (m *linkMeter) answer(cc *rtcp.TransportLayerCC, now time.Time) (linkView, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	at, num, delta, fresh := int64(cc.ReferenceTime)*64000, cc.BaseSequenceNumber, 0, len(m.got)
	each := func(symbol uint16) {
		if symbol == rtcp.TypeTCCPacketReceivedSmallDelta || symbol == rtcp.TypeTCCPacketReceivedLargeDelta {
			if delta < len(cc.RecvDeltas) {
				at += cc.RecvDeltas[delta].Delta
				delta++
				if p := m.out[num%uint16(len(m.out))]; p.num == num && p.at != 0 {
					m.got = append(m.got, arrival{p.at, at, int(p.size), p.again})
					m.lastNum = num
				}
			}
		}
		num++
	}
	for left, chunks := int(cc.PacketStatusCount), cc.PacketChunks; left > 0 && len(chunks) > 0; chunks = chunks[1:] {
		switch c := chunks[0].(type) {
		case *rtcp.RunLengthChunk:
			for range min(left, int(c.RunLength)) {
				each(c.PacketStatusSymbol)
			}
			left -= int(c.RunLength)
		case *rtcp.StatusVectorChunk:
			for _, s := range c.SymbolList[:min(left, len(c.SymbolList))] {
				each(s)
			}
			left -= len(c.SymbolList)
		default:
			return linkView{}, false
		}
	}
	if len(m.got) == fresh {
		return linkView{}, false
	}
	v := m.view(now)
	if c := m.last.cap; v.cap == 0 && now.Sub(m.lastAt) < time.Second {
		m.last = v
		m.last.cap = c
	} else {
		m.last = v
	}
	m.lastAt = now
	return v, true
}

// linkWindow is how far back the speeds are measured, long enough for about ten
// frames at 30 fps.
const linkWindow = 350_000 // us

func (m *linkMeter) view(now time.Time) (v linkView) {
	last := m.got[len(m.got)-1]
	for len(m.got) > 0 && (last.sent-m.got[0].sent > linkWindow || last.sent < m.got[0].sent-linkWindow) {
		m.got = m.got[1:]
	}
	// The trip of the newest frame's quickest packet: the ones after it also wait
	// for their own frame.
	trip, bytes := last.at-last.sent, 0
	for _, p := range m.got {
		if last.sent-p.sent < 20_000 {
			trip = min(trip, p.at-p.sent)
		}
		if !p.again {
			bytes += p.size
		}
	}
	if m.baseSince.IsZero() || trip < m.base-60e6 || trip > m.base+60e6 { // the first one, or the phone's clock was set anew
		m.base, m.baseBefore, m.baseSince = trip, trip, now
	} else if now.Sub(m.baseSince) > 30*time.Second {
		m.base, m.baseBefore, m.baseSince = trip, m.base, now
	}
	m.base = min(m.base, trip)
	base := min(m.base, m.baseBefore)
	v.queue = float64(trip-base) / 1000
	if span := last.sent - m.got[0].sent; span > linkWindow/3 {
		v.sent = float64(bytes) * 8000 / float64(span)
	}
	// A packet that left before the one ahead of it had arrived was waiting for the
	// link, so the time between the two is what the link needed for it. A long
	// silence is the Wi-Fi being away for a moment, not being slow.
	var took int64
	moved := 0
	for i := 1; i < len(m.got); i++ {
		a, p := m.got[i-1], m.got[i]
		if d := p.at - a.at; d >= 0 && d < 40_000 && p.sent+base+1000 < a.at {
			took += d
			moved += p.size
		}
	}
	if moved > 12_000 && took > 4000 {
		v.cap = float64(moved) * 8000 / float64(took)
	}
	// Packets that should have been there by now are still in the queue. After a
	// big frame this tells a second sooner than waiting for them to arrive.
	speed := v.cap
	if speed == 0 && now.Sub(m.lastAt) < time.Second {
		speed = m.last.cap
	}
	if speed > 0 {
		behind := 0
		for n := m.lastNum + 1; n != m.next; n++ {
			p := m.out[n%uint16(len(m.out))]
			if p.num != n || p.at+base > last.at {
				break
			}
			behind += int(p.size)
		}
		v.queue = max(v.queue, float64(behind)*8/speed)
	}
	return v
}

// ---------- the brake ----------
//
// Capturing fewer frames takes effect in about 0.1 s, needs no new encoder and no
// new whole picture, and leaves every frame as sharp as it was. So that comes
// first when packets start to wait. A lower bitrate step follows only if the link
// stays too slow for the present one.

// brakeRates are the parts of the full frame rate the brake can go down to.
var brakeRates = []float64{1, 1. / 2, 1. / 3, 1. / 5, 1. / 12}

type brake struct {
	level    int
	changed  time.Time // when the level last did
	caps     []float64 // the link's speed as seen lately, for room
	full     float64   // what the stream would send without the brake, kbit/s
	cap      float64   // the link's speed when last seen, kbit/s
	capAt    time.Time // when that was
	fell     time.Time // when that was last still falling: what it carries isn't clear yet
	clear    time.Time // since when nothing waits; zero: something does
	tight    time.Time // since when the link is too slow for the full frame rate; zero: it isn't
	released time.Time
	hold     time.Duration // how long it must be clear before letting go
}

const (
	brakeQueue = 40.0 // ms of waiting that counts as a queue
	clearQueue = 20.0
	shortHold  = 300 * time.Millisecond
	longHold   = 4 * time.Second
)

// update takes a new look at the link. It returns the speed to stay below if a
// lower bitrate step is needed, else 0. The present step sends most kbit/s at most;
// for a moment a whole new picture takes it above that.
func (b *brake) update(v linkView, most float64, now time.Time) (stepBelow float64) {
	if v.sent > 0 && now.Sub(b.changed) > 500*time.Millisecond { // before that, v.sent is still partly from the level before
		b.full = min(most, v.sent/brakeRates[b.level])
	}
	if v.cap > 0 {
		if v.cap < 0.93*b.cap {
			b.fell = now
		}
		b.cap, b.capAt = v.cap, now
		if b.caps = append(b.caps, v.cap); len(b.caps) > 30 {
			b.caps = b.caps[1:]
		}
	}
	if b.full == 0 {
		b.full = most // just connected
	}
	known := b.cap > 0 && now.Sub(b.capAt) < 2*time.Second
	if b.hold == 0 || (b.level == 0 && now.Sub(b.released) > 10*time.Second) {
		b.hold = shortHold
	}
	slow := known && b.full > 0.9*b.cap
	if !slow {
		b.tight = time.Time{}
	} else if b.tight.IsZero() && v.queue > brakeQueue {
		b.tight = now
	}
	if v.queue > clearQueue {
		b.clear = time.Time{}
	} else if b.clear.IsZero() {
		b.clear = now
	}
	if v.queue > brakeQueue {
		// How slow must it be for the queue to be gone in half a second?
		want := b.level
		if known {
			for want < len(brakeRates)-1 && b.full*brakeRates[want] > b.cap*max(0.1, 1-v.queue/500) {
				want++
			}
		}
		if want > b.level {
			if b.level == 0 && now.Sub(b.released) < 2*time.Second { // let go too soon
				b.hold = min(2*b.hold, longHold)
			}
			b.level, b.changed = want, now
		}
	} else if b.level > 0 && !b.clear.IsZero() && now.Sub(b.clear) >= b.hold {
		to := b.level
		for to > 0 && (!known || b.full*brakeRates[to-1] < 0.9*b.cap) {
			to--
		}
		if to < b.level {
			b.level = to
			b.clear, b.released, b.changed = now, now, now
		}
	}
	if !b.tight.IsZero() {
		wait := 1500 * time.Millisecond
		if b.full*brakeRates[1] > 0.8*b.cap { // half the frames is too much as well
			wait = 300 * time.Millisecond
		}
		if on := now.Sub(b.tight); on > wait && (now.Sub(b.fell) > 100*time.Millisecond || on > wait+500*time.Millisecond) {
			b.tight = time.Time{}
			return 0.85 * b.cap
		}
	}
	return 0
}

// room is what the link has carried over the last 2 seconds or so: the lower
// quarter of what was seen, or 0 if that isn't known.
func (b *brake) room(now time.Time) float64 {
	if len(b.caps) < 10 || now.Sub(b.capAt) > 2*time.Second {
		return 0
	}
	c := slices.Clone(b.caps)
	slices.Sort(c)
	return c[len(c)/4]
}
