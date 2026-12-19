package main

import (
	"testing"
	"time"
)

func runRate(q quality, seconds int) int {
	ladder := []encCfg{{20000, 60}, {14000, 60}, {10000, 60}, {7000, 60}}
	rc := rateCtl{upWait: 6}
	now := time.Now()
	for i := 0; i < seconds; i++ {
		rc.update(q, ladder, false, now.Add(time.Duration(i)*time.Second))
	}
	return rc.idx
}

// A mostly still screen sends few frames; the phone reports the gaps as freezes.
func TestStillScreenKeepsQuality(t *testing.T) {
	if i := runRate(quality{Pk: 40, Jb: 60, Rtt: 5, Fz: 1, Kbps: 300}, 60); i != 0 {
		t.Fatalf("stepped down to %d on a clean link", i)
	}
}

// With only the pointer moving, one or two lost packets are a large share of
// very little. They say nothing about the link.
func TestFewLostPacketsKeepQuality(t *testing.T) {
	if i := runRate(quality{Pk: 58, Ls: 3, Nk: 3, Jb: 20, Rtt: 5, Fz: 1, Kbps: 500}, 60); i != 0 {
		t.Fatalf("stepped down to %d over 3 lost packets", i)
	}
	if i := runRate(quality{Pk: 60, Ls: 60, Nk: 60, Jb: 20, Rtt: 5, Kbps: 500}, 4); i == 0 {
		t.Fatal("losing half of everything should step down")
	}
}

func TestRealFreezeStepsDown(t *testing.T) {
	if i := runRate(quality{Pk: 1500, Nk: 20, Jb: 60, Rtt: 5, Fz: 1, Kbps: 18000}, 4); i == 0 {
		t.Fatal("freezes with resends should step down")
	}
}

func TestLossStepsDown(t *testing.T) {
	if i := runRate(quality{Pk: 1500, Ls: 100, Jb: 60, Rtt: 5, Kbps: 18000}, 4); i == 0 {
		t.Fatal("6% loss should step down")
	}
}

// Typing uses little data; quality must still climb back after a bad spell.
func TestLightTrafficStepsBackUp(t *testing.T) {
	ladder := []encCfg{{20000, 60}, {14000, 60}}
	rc := rateCtl{idx: 1, upWait: 6}
	now := time.Now()
	for i := 0; i < 30; i++ {
		rc.update(quality{Pk: 60, Jb: 20, Rtt: 5, Kbps: 600}, ladder, false, now.Add(time.Duration(i)*time.Second))
	}
	if rc.idx != 0 {
		t.Fatal("stuck on the lower step with a clean link")
	}
}

func TestQualityFollowsBitrate(t *testing.T) {
	// The steps that were measured: picture target and colour extra.
	for kbps, want := range map[int][2]int{20000: {29, -9}, 7000: {33, -6}, 3600: {35, -3}, 1600: {38, -1}, 50000: {29, -9}} {
		if cq, colour := (encCfg{kbps, 60}).quality(); cq != want[0] || colour != want[1] {
			t.Errorf("%d kbit/s: got %d and %d, want %v", kbps, cq, colour, want)
		}
	}
}
