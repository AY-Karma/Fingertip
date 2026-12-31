package main

import (
	"math"
	"testing"
	"time"
)

// Changes the PC's real volume by a little for a moment, then puts it back.
func TestChangeVolume(t *testing.T) {
	was, muted, err := changeVolume(nil, nil)
	if err != nil {
		t.Skip("no sound output here: ", err)
	}
	defer func() { changeVolume(&was, &muted) }()
	want := was - 0.05
	if want < 0 {
		want = was + 0.05
	}
	t0 := time.Now()
	got, m, err := changeVolume(&want, nil)
	t.Logf("one change took %v", time.Since(t0))
	if err != nil || math.Abs(got-want) > 0.011 || m != muted {
		t.Fatalf("set %.2f: got %.2f, muted %v, %v", want, got, m, err)
	}
	flip := !muted
	if got, m, err := changeVolume(nil, &flip); err != nil || m != flip || math.Abs(got-want) > 0.011 {
		t.Fatalf("mute %v: got %v at %.2f, %v", flip, m, got, err)
	}
}
