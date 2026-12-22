package main

import (
	"log"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Where the captured monitor is on the desktop. With -output 0 that's the
// primary one. Any other number is looked up the way FFmpeg's ddagrab does it:
// that output of the first graphics adapter.

var (
	dxgi                   = windows.NewLazySystemDLL("dxgi.dll")
	procCreateDXGIFactory1 = dxgi.NewProc("CreateDXGIFactory1")
	procGetMonitorInfoW    = user32.NewProc("GetMonitorInfoW")

	iidDXGIFactory1 = windows.GUID{Data1: 0x770aae78, Data2: 0xf26f, Data3: 0x4dba,
		Data4: [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}

	monitorMu sync.Mutex
	monitor   struct {
		handle windows.Handle // 0: not found
		layout [6]int32       // the desktop when it was looked up
		at     time.Time
	}
)

// capturedMonitor is cheap enough to call for every move: it asks DXGI only when
// the desktop's layout changed. If anything fails it answers the primary monitor.
func capturedMonitor() rect {
	w, h := metric(smCXScreen), metric(smCYScreen)
	primary := rect{0, 0, w, h}
	if *flagOutput <= 0 {
		return primary
	}
	layout := [6]int32{w, h, metric(smXVirtualScreen), metric(smYVirtualScreen), metric(smCXVirtualScreen), metric(smCYVirtualScreen)}
	monitorMu.Lock()
	defer monitorMu.Unlock()
	m := &monitor
	if m.handle != 0 && m.layout == layout {
		if r, ok := monitorRect(m.handle); ok {
			return r
		}
	}
	if m.handle == 0 && m.layout == layout && time.Since(m.at) < 5*time.Second {
		return primary // it wasn't there a moment ago
	}
	first := m.at.IsZero()
	m.handle, m.layout = findMonitor(uintptr(*flagOutput)), layout
	m.at = time.Now()
	if r, ok := monitorRect(m.handle); ok {
		return r
	}
	m.handle = 0
	if first {
		log.Printf("can't find monitor %d; touches go to the primary one", *flagOutput)
	}
	return primary
}

type monitorInfo struct { // MONITORINFO
	size          uint32
	monitor, work rect
	flags         uint32
}

type outputDesc struct { // DXGI_OUTPUT_DESC
	name     [32]uint16
	desktop  rect
	attached int32
	rotation uint32
	monitor  windows.Handle
}

// Building fails here if a layout ever differs from what Windows expects.
var (
	_ [40]byte = [unsafe.Sizeof(monitorInfo{})]byte{}
	_ [96]byte = [unsafe.Sizeof(outputDesc{})]byte{}
	_ [88]byte = [unsafe.Offsetof(outputDesc{}.monitor)]byte{}
)

func monitorRect(h windows.Handle) (rect, bool) {
	if h == 0 {
		return rect{}, false
	}
	mi := monitorInfo{size: uint32(unsafe.Sizeof(monitorInfo{}))}
	r, _, _ := procGetMonitorInfoW.Call(uintptr(h), uintptr(unsafe.Pointer(&mi)))
	return mi.monitor, r != 0 && mi.monitor.ok()
}

// comCall calls method number i of a COM object and reports whether it succeeded.
// The directive keeps what args point to in place during the call, as in x/sys.
//
//go:uintptrescapes
func comCall(obj unsafe.Pointer, i int, args ...uintptr) bool {
	vtbl := *(**[8]uintptr)(obj)
	hr, _, _ := syscall.SyscallN(vtbl[i], append([]uintptr{uintptr(obj)}, args...)...)
	return int32(hr) >= 0
}

const (
	comRelease       = 2
	dxgiEnumAdapters = 7 // IDXGIFactory
	dxgiEnumOutputs  = 7 // IDXGIAdapter
	dxgiGetDesc      = 7 // IDXGIOutput
)

// findMonitor returns the monitor behind a DXGI output number, or 0. The factory
// is made anew each time because an old one doesn't notice layout changes.
func findMonitor(output uintptr) windows.Handle {
	if procCreateDXGIFactory1.Find() != nil {
		return 0
	}
	var factory, adapter, out unsafe.Pointer
	hr, _, _ := procCreateDXGIFactory1.Call(uintptr(unsafe.Pointer(&iidDXGIFactory1)), uintptr(unsafe.Pointer(&factory)))
	if int32(hr) < 0 || factory == nil {
		return 0
	}
	defer comCall(factory, comRelease)
	if !comCall(factory, dxgiEnumAdapters, 0, uintptr(unsafe.Pointer(&adapter))) || adapter == nil {
		return 0
	}
	defer comCall(adapter, comRelease)
	if !comCall(adapter, dxgiEnumOutputs, output, uintptr(unsafe.Pointer(&out))) || out == nil {
		return 0
	}
	defer comCall(out, comRelease)
	var desc outputDesc
	if !comCall(out, dxgiGetDesc, uintptr(unsafe.Pointer(&desc))) {
		return 0
	}
	return desc.monitor
}
