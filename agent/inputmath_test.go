package main

import (
	"math"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestAbsCoord(t *testing.T) {
	for _, size := range []int32{2, 768, 1080, 1440, 1920, 2560, 3840, 4480, 5120, 7680, 11520} {
		for k := int32(0); k < size; k++ {
			a := int64(absCoord(k, size))
			if a < 0 || a > 65535 {
				t.Fatalf("pixel %d of %d: %d is out of range", k, size, a)
			}
			if got := a * int64(size) >> 16; got != int64(k) {
				t.Fatalf("pixel %d of %d: rounding down gives %d", k, size, got)
			}
			if got := math.Round(float64(a) * float64(size-1) / 65535); got != float64(k) {
				t.Fatalf("pixel %d of %d: rounding gives %v", k, size, got)
			}
		}
	}
}

func TestMonitorRect(t *testing.T) {
	r := rect{-1920, 200, 0, 1280} // left of the primary monitor, a bit lower
	for _, c := range []struct {
		x, y   float64
		px, py int32
	}{{0, 0, -1920, 200}, {1, 1, -1, 1279}, {-3, 7, -1920, 1279}, {0.5, 0.5, -960, 740}} {
		if px, py := r.pixel(c.x, c.y); px != c.px || py != c.py {
			t.Errorf("pixel(%v, %v) = %d, %d, want %d, %d", c.x, c.y, px, py, c.px, c.py)
		}
	}
	if x, y := r.norm(-1, 1279); x != 1 || y != 1 {
		t.Errorf("bottom right corner is %v, %v", x, y)
	}
	if x, _ := r.norm(500, 700); x <= 1 {
		t.Errorf("a cursor to the right of the monitor is at %v, want over 1", x)
	}
	if r.has(0, 700) || !r.has(-1, 700) || r.has(-1, 1280) {
		t.Error("has() is wrong at the edges")
	}
}

func TestAddClamped(t *testing.T) {
	for _, c := range [][3]int32{{5, -7, -2}, {100, math.MaxInt32, math.MaxInt32}, {-100, math.MinInt32, math.MinInt32}} {
		if got := addClamped(c[0], c[1]); got != c[2] {
			t.Errorf("addClamped(%d, %d) = %d, want %d", c[0], c[1], got, c[2])
		}
	}
}

func TestCharKey(t *testing.T) {
	for _, c := range []struct {
		r        rune
		res      uint16
		vk, mods uint16
		ok       bool
	}{
		{'c', 0x0043, 0x43, 0, true}, // US layout
		{'?', 0x01bf, 0xbf, 1, true}, // needs Shift
		{'@', 0x0651, 0x51, 6, true}, // German: AltGr+Q
		{'c', 0xffff, 0x43, 0, true}, // Russian layout
		{'Z', 0xffff, 0x5a, 1, true}, //
		{'7', 0xffff, 0x37, 0, true}, //
		{'é', 0xffff, 0, 0, false},   //
		{'🙂', 0xffff, 0, 0, false},   //
	} {
		if vk, mods, ok := charKey(c.r, c.res); vk != c.vk || mods != c.mods || ok != c.ok {
			t.Errorf("charKey(%q, %#x) = %#x, %d, %v", c.r, c.res, vk, mods, ok)
		}
	}
}

func TestLineEnds(t *testing.T) {
	if got := oneEnter("a\r\nb\nc\r"); got != "a\nb\nc\r" {
		t.Errorf("oneEnter: %q", got)
	}
	if got := windowsLines("a\nb\r\n\nc"); got != "a\r\nb\r\n\r\nc" {
		t.Errorf("windowsLines: %q", got)
	}
}

func TestTextParts(t *testing.T) {
	for _, c := range []struct {
		s     string
		sizes []int
	}{
		{"", nil},
		{"abcd", []int{4}},
		{"abcde", []int{4, 1}},
		{"abc🙂🙂", []int{3, 4}},
		{strings.Repeat("🙂", 4), []int{4, 4}},
	} {
		got := ""
		parts := textParts(c.s, 4)
		if len(parts) != len(c.sizes) {
			t.Fatalf("%q: %d parts", c.s, len(parts))
		}
		for i, p := range parts {
			if len(p) != c.sizes[i] {
				t.Errorf("%q: part %d has %d units", c.s, i, len(p))
			}
			got += string(utf16.Decode(p))
		}
		if got != c.s {
			t.Errorf("%q became %q", c.s, got)
		}
	}
}
