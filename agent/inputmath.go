package main

import (
	"math"
	"strings"
	"unicode/utf16"
)

// The arithmetic behind the mouse and keyboard input in input_windows.go.

// rect is a monitor on the virtual desktop, in physical pixels. As in Windows,
// right and bottom are just outside it.
type rect struct{ left, top, right, bottom int32 }

func (r rect) ok() bool { return r.right-r.left >= 2 && r.bottom-r.top >= 2 }

func (r rect) has(px, py int32) bool {
	return px >= r.left && px < r.right && py >= r.top && py < r.bottom
}

// pixel turns (x, y) in 0..1 over the monitor into a pixel on the virtual desktop.
func (r rect) pixel(x, y float64) (px, py int32) {
	return r.left + int32(clampF(x)*float64(r.right-r.left-1)+0.5),
		r.top + int32(clampF(y)*float64(r.bottom-r.top-1)+0.5)
}

// norm is the reverse. A cursor on another monitor gives values outside 0..1,
// so a zoomed-in phone shows the edge nearest to it.
func (r rect) norm(px, py int32) (x, y float64) {
	return float64(px-r.left) / float64(r.right-r.left-1), float64(py-r.top) / float64(r.bottom-r.top-1)
}

// absCoord is the 0..65535 value SendInput needs for pixel k of size pixels.
// Windows turns it back into a pixel with value*size/65536, rounded down. The
// documentation reads more like value*(size-1)/65535, rounded. This lands well
// inside the pixel either way; rounding for only the second one missed some
// pixels near the left and top edges by one, and a slow move got stuck there.
func absCoord(k, size int32) int32 {
	n := float64(size)
	return clamp32(int32((float64(k)+0.25+0.5*float64(k)/n)*65536/n+0.5), 0, 65535)
}

// addClamped is a+b, stopping at the limits instead of wrapping around.
func addClamped(a, b int32) int32 {
	return int32(min(max(int64(a)+int64(b), math.MinInt32), math.MaxInt32))
}

// charKey reads VkKeyScanW's answer for r: the key, and the modifiers it needs
// (1 Shift, 2 Ctrl, 4 Alt). A Russian or Greek layout has no key for "c", but
// Ctrl+C is still the key a US keyboard has there, and it has the letter's code.
func charKey(r rune, res uint16) (vk, mods uint16, ok bool) {
	if res != 0xffff {
		return res & 0xff, res >> 8, true
	}
	switch {
	case r >= 'a' && r <= 'z':
		return uint16(r - 'a' + 'A'), 0, true
	case r >= 'A' && r <= 'Z':
		return uint16(r), 1, true
	case r >= '0' && r <= '9':
		return uint16(r), 0, true
	}
	return 0, 0, false
}

// oneEnter makes every line end a single "\n", so "\r\n" isn't typed as two Enters.
func oneEnter(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// textParts turns s into UTF-16 in parts of at most n units, never cutting a
// character that takes two.
func textParts(s string, n int) (parts [][]uint16) {
	u := utf16.Encode([]rune(s))
	for len(u) > n {
		cut := n
		if utf16.IsSurrogate(rune(u[cut-1])) && u[cut-1] < 0xdc00 {
			cut--
		}
		parts, u = append(parts, u[:cut]), u[cut:]
	}
	if len(u) > 0 {
		parts = append(parts, u)
	}
	return parts
}

// windowsLines makes every line end "\r\n", which Windows expects of clipboard
// text. Phones send "\n", and older programs then show one long line.
func windowsLines(s string) string { return strings.ReplaceAll(oneEnter(s), "\n", "\r\n") }

func clamp32(v, lo, hi int32) int32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampF(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
