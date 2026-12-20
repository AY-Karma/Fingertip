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

// 2.4 GHz: pings jump now and then without us filling the link.
func TestSpikesOnLightTrafficKeepQuality(t *testing.T) {
	ladder := []encCfg{{20000, 60}, {14000, 60}, {10000, 60}, {7000, 60}}
	rc := rateCtl{upWait: 6}
	now := time.Now()
	for i := range 60 {
		q := quality{Pk: 120, Jb: 30, Rtt: 4, Kbps: 900, Sent: 900}
		if i%5 == 0 {
			q.Rtt, q.Jb, q.Fz = 210, 260, 1
		}
		rc.update(q, ladder, false, now.Add(time.Duration(i)*time.Second))
	}
	if rc.idx != 0 {
		t.Fatalf("stepped down to %d over delays it didn't cause", rc.idx)
	}
}

// A single spike in the middle of scrolling: everything still arrives.
func TestOneSpikeKeepsQuality(t *testing.T) {
	ladder := []encCfg{{20000, 60}, {14000, 60}, {10000, 60}}
	rc := rateCtl{upWait: 6}
	now := time.Now()
	for i := range 30 {
		q := quality{Pk: 900, Jb: 30, Rtt: 4, Kbps: 9000, Sent: 9200}
		if i%6 == 3 {
			q.Rtt = 200
		}
		rc.update(q, ladder, false, now.Add(time.Duration(i)*time.Second))
	}
	if rc.idx != 0 {
		t.Fatalf("stepped down to %d over single spikes", rc.idx)
	}
}

func TestFullLinkDropsBelowItAtOnce(t *testing.T) {
	ladder := []encCfg{{20000, 60}, {14000, 60}, {10000, 60}, {7000, 60}, {5000, 60}, {3600, 60}}
	rc := rateCtl{upWait: 6, rtts: []float64{4}}
	rc.update(quality{Pk: 700, Jb: 300, Rtt: 300, Kbps: 6500, Sent: 19000}, ladder, false, time.Now())
	if rc.idx != 4 {
		t.Fatalf("on step %d after one bad second, want 4 (5 Mbit/s on a link that carries 6.5)", rc.idx)
	}
}

func TestStartFitsTheLink(t *testing.T) {
	ladder := []encCfg{{20000, 60}, {14000, 60}, {10000, 60}, {7000, 60}, {5000, 60}, {3600, 60}}
	for mbps, want := range map[float64]int{0: 0, 1000: 0, 866: 0, 287: 1, 144: 3, 8.5: 4} {
		if got := linkRung(ladder, mbps); got != want {
			t.Errorf("link %v Mbit/s: step %d, want %d", mbps, got, want)
		}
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
