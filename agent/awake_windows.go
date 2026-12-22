package main

// Being reachable while nobody is at the PC: turn the screen back on when a
// phone connects (a screen that's off can't be captured) and, only when the
// user asks for it with -awake, keep the PC from sleeping.

import (
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32Power               = windows.NewLazySystemDLL("kernel32.dll")
	procSetThreadExecutionState = kernel32Power.NewProc("SetThreadExecutionState")
	procGetSystemPowerStatus    = kernel32Power.NewProc("GetSystemPowerStatus")
)

const (
	esSystemRequired  = 0x00000001
	esDisplayRequired = 0x00000002
	esContinuous      = 0x80000000
)

func pluggedIn() bool {
	var st struct {
		ACLine, BatteryFlag, BatteryPercent, Saver byte
		LifeTime, FullLifeTime                     uint32
	}
	r, _, _ := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&st)))
	return r != 0 && st.ACLine == 1
}

func phoneConnected() bool {
	curMu.Lock()
	defer curMu.Unlock()
	return cur != nil
}

// keepAwake runs only with -awake. It stops Windows from sleeping while the PC is plugged in or a phone
// is connected. The screen may still turn off unless a phone is watching.
// Windows ties the request to the calling thread and drops it when that ends.
func keepAwake() {
	runtime.LockOSThread()
	last := uintptr(0)
	for {
		st := uintptr(esContinuous)
		if phoneConnected() {
			st |= esSystemRequired | esDisplayRequired
		} else if pluggedIn() {
			st |= esSystemRequired
		}
		if st != last {
			procSetThreadExecutionState.Call(st)
			last = st
		}
		time.Sleep(5 * time.Second)
	}
}

// wakeDisplay turns a sleeping screen on, the way nudging the mouse does.
func wakeDisplay() {
	sendMouse(mouseInput{dx: 1, flags: mMove}, mouseInput{dx: -1, flags: mMove})
	if *flagOutput > 0 {
		go visitCaptured()
	}
}

var (
	visitMu   sync.Mutex // held during a visit
	lastVisit time.Time
)

// visitCaptured shows the cursor on a second monitor for a moment, if it's on
// another one. A still screen gives the capture its first picture only when
// something on that screen changes (nudgeUntilFirstFrame, which asks every
// 100 ms). It never touches the cursor while a mouse button is down.
func visitCaptured() {
	if !visitMu.TryLock() {
		return // a second visit would take the first one's spot for the cursor's own
	}
	defer visitMu.Unlock()
	if time.Since(lastVisit) < 500*time.Millisecond {
		return
	}
	m := capturedMonitor()
	x, y, ok := cursorPos()
	if !ok || !m.ok() || m.has(x, y) || mouseHeld() {
		return
	}
	lastVisit = time.Now()
	cx, cy := m.pixel(0.5, 0.5)
	moveTo(cx, cy)
	time.Sleep(50 * time.Millisecond) // long enough to be captured
	nx, ny, ok := cursorPos()
	moved := nx-cx > 1 || cx-nx > 1 || ny-cy > 1 || cy-ny > 1
	if ok && !moved && !mouseHeld() {
		moveTo(x, y)
	}
}
