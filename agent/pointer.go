package main

import (
	"sync"

	"golang.org/x/sys/windows"
)

// Pointer moves and scrolling come over their own data channel, which never
// waits for a lost packet. On the ordered "ctl" channel one lost packet held up
// every later move until it was resent, so the pointer froze and then jumped.
//
// Each message carries the totals since connecting, so the next one makes up for
// any that got lost. Clicks and keys stay on "ctl". A move made after a click
// says so (C, the number of clicks and keys before it) and waits for that click,
// so a drag always starts where the button went down.
//
// Touch mode sends the place itself in the same messages (A). Its count tells a
// new place from one repeated along with a scroll, which must not move the pointer
// back if someone just used the PC's own mouse. The moves in the totals next to a new
// place were made before it, so the place alone counts, also when those got lost.
// In Trackpad mode a click brings the place where the phone showed the pointer.
type pointerState struct {
	mu         sync.Mutex
	seq        int // newest totals applied
	acts       int // clicks and keys done
	x, y, u, w float64
	puts       float64 // count of the newest place applied
	waiting    *ctlMsg // newest totals, made after a click that isn't here yet
	move       func(dx, dy int32)
	place      func(x, y float64) // 0..1 over the captured monitor
	scroll     func(dx, dy int32)

	// Where the moves so far should have put the pointer, on the desktop, and what
	// it could not leave then. See look.
	wantX, wantY int32
	bounds       rect
	asked        bool // the phone is still waiting to hear
}

// update takes new totals. Old and repeated ones are ignored.
func (p *pointerState) update(m ctlMsg) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = p.asked || m.Ask
	if m.C > p.acts {
		if p.waiting == nil || m.N > p.waiting.N {
			p.waiting = &m
		}
		return
	}
	p.apply(m)
}

func (p *pointerState) apply(m ctlMsg) {
	if m.N <= p.seq {
		return
	}
	dx, dy, du, dw := m.X-p.x, m.Y-p.y, m.U-p.u, m.W-p.w
	p.seq, p.x, p.y, p.u, p.w = m.N, m.X, m.Y, m.U, m.W
	if m.A != nil && m.A[2] > p.puts {
		p.puts = m.A[2]
		p.place(m.A[0], m.A[1])
		p.want(capturedMonitor().pixel(m.A[0], m.A[1]))
	} else if dx != 0 || dy != 0 {
		p.move(toInt32(dx), toInt32(dy))
		p.want(addClamped(p.wantX, toInt32(dx)), addClamped(p.wantY, toInt32(dy)))
	}
	if du != 0 || dw != 0 {
		p.scroll(toInt32(du), toInt32(dw))
	}
}

// toInt32 limits a distance from the phone to a million pixels, more than any
// desktop has. Go leaves converting a float that doesn't fit undefined: a huge
// move to the right could come out as one to the left.
func toInt32(v float64) int32 { return int32(max(-1e6, min(1e6, v))) }

// act does a click or key, then any move that was waiting for it.
func (p *pointerState) act(do func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	do()
	p.acts++
	if p.waiting != nil && p.waiting.C <= p.acts {
		m := *p.waiting
		p.waiting = nil
		p.apply(m)
	}
}

func (p *pointerState) want(x, y int32) {
	if p.bounds.ok() {
		x, y = clamp32(x, p.bounds.left, p.bounds.right-1), clamp32(y, p.bounds.top, p.bounds.bottom-1)
	}
	p.wantX, p.wantY = x, y
}

// look reads where the pointer is, together with how many of the phone's messages
// are in that. surprise means that those messages alone don't explain it, or that
// the phone asked. busy means a click or typing is going on: try again later. shape
// is 0 while hidden.
func (p *pointerState) look() (at cursorAt, shape windows.Handle, surprise, busy, ok bool) {
	if !p.mu.TryLock() {
		return at, 0, false, true, false
	}
	defer p.mu.Unlock()
	x, y, shape, shown, ok := mousePointer()
	bounds, ok2 := clipRect()
	m := capturedMonitor()
	if !ok || !ok2 || !m.ok() {
		return at, 0, false, false, false
	}
	if !shown {
		shape = 0
	}
	surprise = x != p.wantX || y != p.wantY || p.asked
	p.wantX, p.wantY, p.bounds, p.asked = x, y, bounds, false
	return cursorAt{N: p.seq, X: x - m.left, Y: y - m.top, W: m.right - m.left, H: m.bottom - m.top,
		Bounds: [4]int32{bounds.left - m.left, bounds.top - m.top, bounds.right - m.left, bounds.bottom - m.top}}, shape, surprise, false, true
}
