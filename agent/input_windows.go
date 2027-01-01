package main

import (
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32                 = windows.NewLazySystemDLL("user32.dll")
	procSendInput          = user32.NewProc("SendInput")
	procGetCursorPos       = user32.NewProc("GetCursorPos")
	procGetSystemMetrics   = user32.NewProc("GetSystemMetrics")
	procMapVirtualKeyW     = user32.NewProc("MapVirtualKeyW")
	procVkKeyScanW         = user32.NewProc("VkKeyScanW")
	procSetDpiAwarenessCtx = user32.NewProc("SetProcessDpiAwarenessContext")
)

// INPUT structs, laid out for 64-bit Windows (40 bytes each).
type mouseInput struct {
	typ       uint32
	_         uint32
	dx, dy    int32
	mouseData uint32
	flags     uint32
	time      uint32
	extra     uintptr
}

type keyInput struct {
	typ   uint32
	_     uint32
	vk    uint16
	scan  uint16
	flags uint32
	time  uint32
	_     uint32
	extra uintptr
	_     [8]byte
}

// Building fails here if a layout ever differs from what Windows expects.
var (
	_ [40]byte = [unsafe.Sizeof(mouseInput{})]byte{}
	_ [32]byte = [unsafe.Offsetof(mouseInput{}.extra)]byte{}
	_ [40]byte = [unsafe.Sizeof(keyInput{})]byte{}
	_ [24]byte = [unsafe.Offsetof(keyInput{}.extra)]byte{}
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	mMove       = 0x0001
	mLeftDown   = 0x0002
	mLeftUp     = 0x0004
	mRightDown  = 0x0008
	mRightUp    = 0x0010
	mMiddleDown = 0x0020
	mMiddleUp   = 0x0040
	mWheel      = 0x0800
	mHWheel     = 0x1000
	mVirtualDsk = 0x4000
	mAbsolute   = 0x8000

	kExtended = 0x0001
	kUp       = 0x0002
	kUnicode  = 0x0004

	vkShift   = 0x10
	vkControl = 0x11
	vkMenu    = 0x12
	vkReturn  = 0x0D

	smCXScreen        = 0
	smCYScreen        = 1
	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79
)

// initDPI makes coordinates physical pixels, matching the captured video.
func initDPI() {
	if procSetDpiAwarenessCtx.Find() == nil {
		procSetDpiAwarenessCtx.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)
	}
}

func metric(i uintptr) int32 {
	r, _, _ := procGetSystemMetrics.Call(i)
	return int32(r)
}

var lastBlocked atomic.Int64 // when logBlocked last wrote, Unix seconds

// logBlocked notes that Windows refused input, at most every 10 s: on the lock
// screen that happens for every move and scroll.
func logBlocked(what string, n uintptr, want int, err error) {
	now, last := time.Now().Unix(), lastBlocked.Load()
	if now-last >= 10 && lastBlocked.CompareAndSwap(last, now) {
		log.Printf("SendInput (%s) %d/%d: %v (blocked by an admin window or the lock screen?)", what, n, want, err)
	}
}

// In a variable so that tests can replace it, like sendKeys and cursorPos below.
var sendMouse = func(in ...mouseInput) {
	for i := range in {
		in[i].typ = inputMouse
	}
	n, _, err := procSendInput.Call(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
	if int(n) != len(in) {
		logBlocked("mouse", n, len(in), err)
	}
}

// sendKeys reports whether Windows took all of them.
var sendKeys = func(in []keyInput) bool {
	if len(in) == 0 {
		return true
	}
	for i := range in {
		in[i].typ = inputKeyboard
	}
	n, _, err := procSendInput.Call(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
	if int(n) != len(in) {
		logBlocked("keys", n, len(in), err)
		return false
	}
	return true
}

// moveTo puts the cursor at physical pixel (px, py) on the virtual desktop.
func moveTo(px, py int32) {
	vx, vy := metric(smXVirtualScreen), metric(smYVirtualScreen)
	vw, vh := metric(smCXVirtualScreen), metric(smCYVirtualScreen)
	if vw < 2 || vh < 2 {
		return
	}
	px = clamp32(px, vx, vx+vw-1)
	py = clamp32(py, vy, vy+vh-1)
	sendMouse(mouseInput{dx: absCoord(px-vx, vw), dy: absCoord(py-vy, vh), flags: mMove | mAbsolute | mVirtualDsk})
}

var cursorPos = func() (x, y int32, ok bool) {
	var p struct{ X, Y int32 }
	r, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	return p.X, p.Y, r != 0
}

func moveRelative(dx, dy int32) {
	if x, y, ok := cursorPos(); ok {
		moveTo(addClamped(x, dx), addClamped(y, dy))
	}
}

// moveAbsolute: (x, y) in 0..1 over the captured monitor.
func moveAbsolute(x, y float64) {
	moveTo(capturedMonitor().pixel(x, y))
}

// cursorNorm: cursor position in 0..1 over the captured monitor.
func cursorNorm() (float64, float64, bool) {
	px, py, ok := cursorPos()
	m := capturedMonitor()
	if !ok || !m.ok() {
		return 0, 0, false
	}
	x, y := m.norm(px, py)
	return x, y, true
}

func wheel(dx, dy int32) {
	var in []mouseInput
	if dy != 0 {
		in = append(in, mouseInput{mouseData: uint32(dy), flags: mWheel})
	}
	if dx != 0 {
		in = append(in, mouseInput{mouseData: uint32(dx), flags: mHWheel})
	}
	if len(in) > 0 {
		sendMouse(in...)
	}
}

func isExtended(vk uint16) bool {
	switch vk {
	case 0x21, 0x22, 0x23, 0x24, 0x25, 0x26, 0x27, 0x28, // PgUp PgDn End Home arrows
		0x2D, 0x2E, // Ins Del
		0x5B, 0x5C, 0x5D, // Win keys, Apps
		0xA3, 0xA5: // right Ctrl, right Alt
		return true
	}
	return false
}

func keyEvent(vk uint16, down bool) keyInput {
	scan, _, _ := procMapVirtualKeyW.Call(uintptr(vk), 0)
	var f uint32
	if isExtended(vk) {
		f |= kExtended
	}
	if !down {
		f |= kUp
	}
	return keyInput{vk: vk, scan: uint16(scan), flags: f}
}

// typeText types arbitrary Unicode text, as if pasted key by key. Long text goes
// in parts with a short wait, because Windows drops what doesn't fit its queue.
func typeText(s string) {
	for i, part := range textParts(oneEnter(s), 2000) {
		if i > 0 {
			time.Sleep(50 * time.Millisecond)
		}
		in := make([]keyInput, 0, 2*len(part))
		for _, u := range part {
			if u == '\n' || u == '\r' {
				in = append(in, keyEvent(vkReturn, true), keyEvent(vkReturn, false))
				continue
			}
			in = append(in, keyInput{scan: u, flags: kUnicode}, keyInput{scan: u, flags: kUnicode | kUp})
		}
		if !sendKeys(in) {
			return // the rest would continue in the wrong place
		}
	}
}

// inputState remembers what the phone is holding down, so a dropped
// connection never leaves a stuck key or button on the PC. It sends while holding
// mu, or a release at the same moment could reach Windows before the press.
type inputState struct {
	mu      sync.Mutex
	buttons map[string]bool
	keys    map[uint16]bool
}

func (st *inputState) button(b string, down bool) {
	var f uint32
	switch b {
	case "l":
		f = pick(down, mLeftDown, mLeftUp)
	case "r":
		f = pick(down, mRightDown, mRightUp)
	case "m":
		f = pick(down, mMiddleDown, mMiddleUp)
	default:
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.buttons == nil {
		st.buttons = map[string]bool{}
	}
	if down {
		st.buttons[b] = true
	} else {
		delete(st.buttons, b)
	}
	sendMouse(mouseInput{flags: f})
}

func (st *inputState) key(vk uint16, down bool) {
	if vk == 0 {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.keys == nil {
		st.keys = map[uint16]bool{}
	}
	if down {
		st.keys[vk] = true
	} else {
		delete(st.keys, vk)
	}
	sendKeys([]keyInput{keyEvent(vk, down)})
}

// combo presses mods, then the key (or the key that types character ch),
// then releases everything in reverse order: e.g. Ctrl+C, Win+D, Alt+Tab.
func (st *inputState) combo(mods []uint16, vk uint16, ch string) {
	all := append([]uint16{}, mods...)
	if ch != "" && vk == 0 {
		r := []rune(ch)[0]
		u := utf16.Encode([]rune{r})
		res, _, _ := procVkKeyScanW.Call(uintptr(u[0]))
		key, shift, ok := charKey(r, uint16(res))
		if !ok {
			log.Printf("no key for %q on this keyboard layout", ch)
			return
		}
		vk = key
		if shift&1 != 0 && !contains(all, vkShift) {
			all = append(all, vkShift)
		}
		if shift&2 != 0 && !contains(all, vkControl) {
			all = append(all, vkControl)
		}
		if shift&4 != 0 && !contains(all, vkMenu) {
			all = append(all, vkMenu)
		}
	}
	if vk == 0 {
		return
	}
	var in []keyInput
	for _, m := range all {
		in = append(in, keyEvent(m, true))
	}
	in = append(in, keyEvent(vk, true), keyEvent(vk, false))
	for i := len(all) - 1; i >= 0; i-- {
		in = append(in, keyEvent(all[i], false))
	}
	sendKeys(in)
}

func (st *inputState) releaseAll() {
	st.mu.Lock()
	defer st.mu.Unlock()
	btns, keys := st.buttons, st.keys
	st.buttons, st.keys = nil, nil
	for b := range btns {
		switch b {
		case "l":
			sendMouse(mouseInput{flags: mLeftUp})
		case "r":
			sendMouse(mouseInput{flags: mRightUp})
		case "m":
			sendMouse(mouseInput{flags: mMiddleUp})
		}
	}
	var in []keyInput
	for vk := range keys {
		in = append(in, keyEvent(vk, false))
	}
	sendKeys(in)
}

func pick(c bool, a, b uint32) uint32 {
	if c {
		return a
	}
	return b
}

func contains(s []uint16, v uint16) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// ---------- process job: ffmpeg dies when the agent dies ----------

var job windows.Handle

func init() {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return
	}
	job = h
}

func attachToJob(p *os.Process) {
	if job == 0 {
		return
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(p.Pid))
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(job, h); err != nil {
		log.Printf("job assign: %v", err)
	}
}
