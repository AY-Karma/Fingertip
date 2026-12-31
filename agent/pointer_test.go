package main

import (
	"fmt"
	"slices"
	"testing"
)

func TestPointerOrder(t *testing.T) {
	var got []string
	p := &pointerState{
		move:   func(dx, dy int32) { got = append(got, fmt.Sprintf("move %d,%d", dx, dy)) },
		scroll: func(dx, dy int32) { got = append(got, fmt.Sprintf("scroll %d,%d", dx, dy)) },
	}
	press := func() { p.act(func() { got = append(got, "press") }) }
	p.update(ctlMsg{N: 1, X: 10})
	p.update(ctlMsg{N: 3, X: 30, Y: 5}) // 2 got lost: 3 makes up for it
	p.update(ctlMsg{N: 2, X: 20})       // and changes nothing when it comes late
	p.update(ctlMsg{N: 3, X: 30, Y: 5}) // a repeat changes nothing either
	p.update(ctlMsg{N: 6, C: 1, X: 60, Y: 5})
	p.update(ctlMsg{N: 5, C: 1, X: 50, Y: 5})
	p.update(ctlMsg{N: 4, X: 40, Y: 5}) // where the button goes down
	press()                             // the moves after it waited
	p.update(ctlMsg{N: 7, C: 1, X: 60, Y: 5, W: -120})
	want := []string{"move 10,0", "move 20,5", "move 10,0", "press", "move 20,0", "scroll 0,-120"}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestTouchDragOrder(t *testing.T) {
	var got []string
	p := &pointerState{point: func(x, y float64) { got = append(got, fmt.Sprintf("at %.1f,%.1f", x, y)) }}
	act := func(what string) { p.act(func() { got = append(got, what) }) }
	at := func(n, c int, x float64) { p.update(ctlMsg{N: n, C: c, A: []float64{x, x}}) }
	at(1, 1, 0.1) // before the press got here
	act("press")
	at(3, 1, 0.3)
	at(2, 1, 0.2) // late
	at(4, 1, 0.4) // sent again on the reliable channel before letting go
	act("release")
	at(4, 1, 0.4) // the first copy comes after the release: must change nothing
	want := []string{"press", "at 0.1,0.1", "at 0.3,0.3", "at 0.4,0.4", "release"}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}
