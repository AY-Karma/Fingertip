package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Reading the mouse pointer from Windows: where it is and what it looks like.

var (
	procGetCursorInfo    = user32.NewProc("GetCursorInfo")
	procGetClipCursor    = user32.NewProc("GetClipCursor")
	procGetIconInfo      = user32.NewProc("GetIconInfo")
	procLoadCursorW      = user32.NewProc("LoadCursorW")
	procMonitorFromRect  = user32.NewProc("MonitorFromRect")
	procGetDpiForMonitor = windows.NewLazySystemDLL("shcore.dll").NewProc("GetDpiForMonitor")
	procGetObjectW       = gdi32.NewProc("GetObjectW")
	procGetDIBits        = gdi32.NewProc("GetDIBits")
)

type cursorInfo struct { // CURSORINFO
	size, flags uint32
	handle      windows.Handle
	x, y        int32
}

type iconInfo struct { // ICONINFO
	icon         int32
	hotX, hotY   uint32
	mask, colour windows.Handle
}

type bitmap struct { // BITMAP
	typ, w, h, stride int32
	planes, bits      uint16
	data              uintptr
}

type bitmapInfo struct { // BITMAPINFOHEADER and room for a palette
	size         uint32
	w, h         int32
	planes, bits uint16
	compression  uint32
	_            [5]uint32
	_            [256]uint32
}

// Building fails here if a layout ever differs from what Windows expects.
var (
	_ [24]byte = [unsafe.Sizeof(cursorInfo{})]byte{}
	_ [32]byte = [unsafe.Sizeof(iconInfo{})]byte{}
	_ [32]byte = [unsafe.Sizeof(bitmap{})]byte{}
	_ [40]byte = [unsafe.Offsetof(bitmapInfo{}.h) + 32]byte{}
)

// mousePointer and the other functions kept in variables can be replaced, so that
// tests never touch the real mouse.

// mousePointer is where the pointer is, its shape's handle, and whether it's
// shown. Apps hide it while you type or watch a video.
var mousePointer = func() (x, y int32, shape windows.Handle, shown, ok bool) {
	ci := cursorInfo{size: uint32(unsafe.Sizeof(cursorInfo{}))}
	r, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci)))
	return ci.x, ci.y, ci.handle, ci.flags&1 != 0 && ci.handle != 0, r != 0
}

// pixelsOf reads a bitmap as rows of blue, green, red, alpha, from the top.
func pixelsOf(h windows.Handle) (px []byte, width, height int) {
	var bm bitmap
	if r, _, _ := procGetObjectW.Call(uintptr(h), unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm))); r == 0 ||
		bm.w < 1 || bm.h < 1 || bm.w > 1024 || bm.h > 2048 {
		return nil, 0, 0
	}
	dc, _, _ := procGetDC.Call(0)
	if dc == 0 {
		return nil, 0, 0
	}
	defer procReleaseDC.Call(0, dc)
	px = make([]byte, 4*int(bm.w)*int(bm.h))
	bi := bitmapInfo{size: 40, w: bm.w, h: -bm.h, planes: 1, bits: 32} // below zero: from the top
	if r, _, _ := procGetDIBits.Call(dc, uintptr(h), 0, uintptr(bm.h), uintptr(unsafe.Pointer(&px[0])), uintptr(unsafe.Pointer(&bi)), 0); int32(r) != bm.h {
		return nil, 0, 0
	}
	return px, int(bm.w), int(bm.h)
}

// readShape gets a pointer's picture. The handle may be gone already.
func readShape(h windows.Handle) (s cursorShape, ok bool) {
	var ii iconInfo
	if r, _, _ := procGetIconInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&ii))); r == 0 {
		return s, false
	}
	defer procDeleteObject.Call(uintptr(ii.mask))
	mask, w, height := pixelsOf(ii.mask)
	if mask == nil {
		return s, false
	}
	var colour []byte
	if ii.colour != 0 {
		defer procDeleteObject.Call(uintptr(ii.colour))
		var cw, ch int
		if colour, cw, ch = pixelsOf(ii.colour); colour == nil || cw != w || ch != height {
			return s, false
		}
	}
	if s, ok = drawShape(mask, colour, w, int(ii.hotX), int(ii.hotY)); ok {
		s.scale = shownScale(h, w)
	}
	return s, ok
}

// clipRect is where the pointer can go: the whole desktop, or less while an app
// holds it, as games do.
var clipRect = func() (r rect, ok bool) {
	res, _, _ := procGetClipCursor.Call(uintptr(unsafe.Pointer(&r)))
	return r, res != 0
}

func systemCursor(id uintptr) windows.Handle {
	h, _, _ := procLoadCursorW.Call(0, id)
	return windows.Handle(h)
}

func arrowCursor() windows.Handle { return systemCursor(32512) }

// Windows' own pointers: arrow, text, busy, cross, up, sizes, no, hand, starting, help.
var systemCursors = []uintptr{32512, 32513, 32514, 32515, 32516, 32642, 32643, 32644, 32645, 32646, 32648, 32649, 32650, 32651}

// shownScale is how much larger Windows shows a pointer than the picture it hands
// out. It scales its own pointers with the monitor and with the size chosen in
// Settings, but hands out the plain one. An app's own pointers are left as they are.
func shownScale(h windows.Handle, w int) float64 {
	own := false
	for _, id := range systemCursors {
		own = own || systemCursor(id) == h
	}
	if !own {
		return 1
	}
	base := uint64(32)
	if k, err := registry.OpenKey(registry.CURRENT_USER, `Control Panel\Cursors`, registry.QUERY_VALUE); err == nil {
		if v, _, err := k.GetIntegerValue("CursorBaseSize"); err == nil && v >= 32 && v <= 256 {
			base = v
		}
		k.Close()
	}
	m := capturedMonitor()
	mon, _, _ := procMonitorFromRect.Call(uintptr(unsafe.Pointer(&m)), 2) // the nearest
	dpi, dpiY := uint32(96), uint32(96)
	if procGetDpiForMonitor.Find() == nil {
		procGetDpiForMonitor.Call(mon, 0, uintptr(unsafe.Pointer(&dpi)), uintptr(unsafe.Pointer(&dpiY)))
	}
	return max(1, float64(base)*float64(dpi)/96/float64(w))
}
