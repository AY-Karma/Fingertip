package main

import "sync"

// Pointer moves and scrolling come over their own data channel, which never
// waits for a lost packet. On the ordered "ctl" channel one lost packet held up
// every later move until it was resent, so the pointer froze and then jumped.
//
// Each message carries the totals since connecting, so the next one makes up for
// any that got lost. Clicks and keys stay on "ctl". A move made after a click
// says so (C, the number of clicks and keys before it) and waits for that click,
// so a drag always starts where the button went down. In Touch mode a message
// carries the finger's place on the screen (A) instead of a distance.
type pointerState struct {
	mu         sync.Mutex
	seq        int // newest totals applied
	acts       int // clicks and keys done
	x, y, u, w float64
	waiting    *ctlMsg // newest totals, made after a click that isn't here yet
	move       func(dx, dy int32)
	scroll     func(dx, dy int32)
	point      func(x, y float64)
}

// update takes new totals. Old and repeated ones are ignored.
func (p *pointerState) update(m ctlMsg) {
	p.mu.Lock()
	defer p.mu.Unlock()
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
	if dx != 0 || dy != 0 {
		p.move(int32(dx), int32(dy))
	}
	if du != 0 || dw != 0 {
		p.scroll(int32(du), int32(dw))
	}
	if len(m.A) == 2 {
		p.point(m.A[0], m.A[1])
	}
}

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
