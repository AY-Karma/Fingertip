package main

// Fingertip's window: the QR code, how it's going, what to fix, the always-ready
// switch and the paired phones. It is made of ordinary Windows controls, so the
// Tab key and screen readers work, and it exists only while it is open. A page in
// the browser would have been less code, but any website or phone could then try
// to reach its controls. A window has no address.

import (
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"fingertip/internal/autostart"
	"fingertip/internal/firewall"

	"golang.org/x/sys/windows"
	"rsc.io/qr"
)

// ---------- what it shows ----------

type uiModel struct {
	Head     headline
	URL, Alt string // Alt is the same page by the PC's name
	Network  string
	Problems []problem
	Always   bool
	Away     awayStatus
	Phones   []uiPhone
	More     int // phones that don't fit
}

type uiPhone struct{ Name, Detail, Hash string }

// status is what the window and the icon by the clock know about the program.
var status struct {
	sync.Mutex
	pair      *pairing // nil until started
	ff        string
	ready     bool
	noFFmpeg  bool
	noEncoder bool
	opened    time.Time // when the window opened
	trouble   bool      // the last check found something to fix
	looked    time.Time // when that was
}

// lookAgain wakes main when it waits for a port or for FFmpeg.
var lookAgain = make(chan struct{}, 1)

func phoneTitle(hash string, phones []pairedPhone) string {
	for _, p := range phones {
		if p.Hash == hash {
			return p.Name
		}
	}
	return "A phone"
}

// makeModel looks everything up. It takes some 30 ms, so not on the window's thread.
func makeModel() uiModel {
	f := gatherFacts()
	status.Lock()
	pair, ready, opened := status.pair, status.ready, status.opened
	f.NoFFmpeg, f.NoEncoder = status.noFFmpeg, status.noEncoder
	status.Unlock()
	var phones []pairedPhone
	if pair != nil {
		phones = pair.phones()
	}
	f.Paired = len(phones)
	if ready && !opened.IsZero() {
		f.Waiting = time.Since(opened)
	}
	found := findProblems(f)
	live := connectedPhone()
	m := uiModel{Head: makeHeadline(f, found, !ready, phoneTitle(live, phones)), Network: f.NetworkName, Problems: found, Always: task().Get(ownPath()).On()}
	if ready { // before that it isn't known
		m.Away = away.status()
	}
	status.Lock()
	status.trouble, status.looked = m.Head.Mood == bad, time.Now()
	status.Unlock()
	if ips := lanIPs(); len(ips) > 0 && ready {
		m.URL = fmt.Sprintf("http://%s:%d", ips[0].ip, *flagHTTP)
		if host, err := os.Hostname(); err == nil {
			m.Alt = fmt.Sprintf("http://%s.local:%d", host, *flagHTTP)
		}
	}
	most := 4 // so that the window fits on a small screen
	if len(found) > 0 {
		most = 2
	}
	for i, p := range phones {
		if i == most {
			m.More = len(phones) - most
			break
		}
		detail := fmt.Sprintf("Paired %s, asks again on %s", p.Added.Local().Format("2 Jan"), p.Until.Local().Format("2 Jan"))
		if p.Hash == live && live != "" {
			detail = "Connected now"
		}
		m.Phones = append(m.Phones, uiPhone{p.Name, detail, p.Hash})
	}
	return m
}

func task() autostart.Task { return autostart.Task{Name: *flagTask} }

func launcherPath() string { return filepath.Join(filepath.Dir(ownPath()), "fingertip-hidden.exe") }

// checkEncoder finds out whether this PC can turn its screen into video. The open
// window is something to capture, so the mouse isn't nudged for it. A screen that
// is locked, off or still says nothing about the encoder.
func checkEncoder() {
	status.Lock()
	ff := status.ff
	status.Unlock()
	if ff == "" || chosenEncoder.Load() != nil || screenLocked() {
		return
	}
	broken := false
	if ensureEncoder(ff, false) == "" && !screenLocked() {
		err := tryEncoder(ff, "x264")
		broken = err != nil && err != errNoFrame
		if broken {
			log.Printf("no video encoder works: %v", err)
		}
	}
	status.Lock()
	status.noEncoder = broken
	status.Unlock()
}

// ---------- Windows ----------

var (
	gdi32                 = windows.NewLazySystemDLL("gdi32.dll")
	gdiplus               = windows.NewLazySystemDLL("gdiplus.dll")
	dwmapi                = windows.NewLazySystemDLL("dwmapi.dll")
	procDwmSetAttribute   = dwmapi.NewProc("DwmSetWindowAttribute")
	procDestroyWindow     = user32.NewProc("DestroyWindow")
	procShowWindow        = user32.NewProc("ShowWindow")
	procIsIconic          = user32.NewProc("IsIconic")
	procSetWindowPos      = user32.NewProc("SetWindowPos")
	procAdjustRectForDpi  = user32.NewProc("AdjustWindowRectExForDpi")
	procGetDpiForWindow   = user32.NewProc("GetDpiForWindow")
	procGetWindowRect     = user32.NewProc("GetWindowRect")
	procMonitorFromWindow = user32.NewProc("MonitorFromWindow")
	procInvalidateRect    = user32.NewProc("InvalidateRect")
	procBeginPaint        = user32.NewProc("BeginPaint")
	procEndPaint          = user32.NewProc("EndPaint")
	procGetDC             = user32.NewProc("GetDC")
	procReleaseDC         = user32.NewProc("ReleaseDC")
	procFillRect          = user32.NewProc("FillRect")
	procDrawText          = user32.NewProc("DrawTextW")
	procIsDialogMessage   = user32.NewProc("IsDialogMessageW")
	procSendMessage       = user32.NewProc("SendMessageW")
	procGetFocus          = user32.NewProc("GetFocus")
	procSetFocus          = user32.NewProc("SetFocus")
	procGetDlgCtrlID      = user32.NewProc("GetDlgCtrlID")
	procLoadCursor        = user32.NewProc("LoadCursorW")
	procFindWindow        = user32.NewProc("FindWindowW")
	procAllowForeground   = user32.NewProc("AllowSetForegroundWindow")
	procDestroyIcon       = user32.NewProc("DestroyIcon")
	procCreateFont        = gdi32.NewProc("CreateFontW")
	procCreateSolidBrush  = gdi32.NewProc("CreateSolidBrush")
	procDeleteObject      = gdi32.NewProc("DeleteObject")
	procSelectObject      = gdi32.NewProc("SelectObject")
	procSetTextColor      = gdi32.NewProc("SetTextColor")
	procSetBkColor        = gdi32.NewProc("SetBkColor")
	procSetBkMode         = gdi32.NewProc("SetBkMode")
	procCreateCompatDC    = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatBmp   = gdi32.NewProc("CreateCompatibleBitmap")
	procDeleteDC          = gdi32.NewProc("DeleteDC")
	procBitBlt            = gdi32.NewProc("BitBlt")
	procGdipStartup       = gdiplus.NewProc("GdiplusStartup")
	procGdipShutdown      = gdiplus.NewProc("GdiplusShutdown")
	procGdipFromHDC       = gdiplus.NewProc("GdipCreateFromHDC")
	procGdipDelete        = gdiplus.NewProc("GdipDeleteGraphics")
	procGdipSmoothing     = gdiplus.NewProc("GdipSetSmoothingMode")
	procGdipSolid         = gdiplus.NewProc("GdipCreateSolidFill")
	procGdipDeleteBrush   = gdiplus.NewProc("GdipDeleteBrush")
	procGdipPath          = gdiplus.NewProc("GdipCreatePath")
	procGdipDeletePath    = gdiplus.NewProc("GdipDeletePath")
	procGdipArc           = gdiplus.NewProc("GdipAddPathArcI")
	procGdipFillPath      = gdiplus.NewProc("GdipFillPath")
)

const (
	wmDestroy    = 0x0002
	wmPaint      = 0x000F
	wmEraseBkgnd = 0x0014
	wmDrawItem   = 0x002B
	wmSetFont    = 0x0030
	wmCommand    = 0x0111
	wmCtlStatic  = 0x0138
	wmDpiChanged = 0x02E0
	wmOpen       = 0x8002 // ours, to the icon's window: open the window
	wmModel      = 0x8003 // ours: a new model is ready
)

// Colours as Windows has them: 0xBBGGRR. The same ones as on the phone.
const (
	colBack   = 0x120e0d
	colCard   = 0x231f1c
	colText   = 0xf5f3f2
	colDim    = 0xbdb3ad
	colBlue   = 0xe06f2f
	colGrey   = 0x4a403c
	colGreen  = 0x6fc34a
	colYellow = 0x4db8ff
	colWhite  = 0xffffff
	colBlack  = 0x000000
)

type buttonLook int

const (
	lookPrimary buttonLook = iota
	lookQuiet
	lookSwitch // a whole card with a switch
)

type uiButton struct {
	key  string // stays the same when the window is laid out again
	look buttonLook
	on   bool
	back uint32
	text string
	note string // switch only
	do   func()
}

type uiLabel struct{ color, back uint32 }

type uiCard struct {
	r      rect
	color  uint32
	radius int32
}

type drawItem struct { // DRAWITEMSTRUCT
	ctlType, ctlID, itemID, action, state uint32
	hwnd, hdc                             uintptr
	r                                     rect
	data                                  uintptr
}

// Building fails here if a layout ever differs from what Windows expects.
var _ [64]byte = [unsafe.Sizeof(drawItem{})]byte{}

type uiWindow struct { // everything here belongs to the window's thread
	hwnd    uintptr
	dpi     int32
	model   uiModel
	filled  bool
	kids    []uintptr
	buttons map[uintptr]uiButton
	labels  map[uintptr]uiLabel
	cards   []uiCard
	dot     rect
	qrAt    rect
	code    *qr.Code
	fonts   map[[2]int32]uintptr // by size and weight
	brushes map[uint32]uintptr
	icons   []uintptr
	gdip    uintptr
	quit    func() // stops Fingertip
}

var (
	theWindow  *uiWindow
	newModel   atomic.Pointer[uiModel]
	looking    atomic.Bool
	windowProc = sync.OnceValue(func() uintptr { return windows.NewCallback(handleWindow) })
)

// openWindow shows the window, making it if needed. Call it on the icon's thread:
// that one handles the messages.
func openWindow(quit func()) {
	if w := theWindow; w != nil {
		if r, _, _ := procIsIconic.Call(w.hwnd); r != 0 {
			procShowWindow.Call(w.hwnd, windows.SW_RESTORE)
		}
		procSetForegroundWindow.Call(w.hwnd)
		return
	}
	w := newWindow(quit)
	if w == nil {
		return
	}
	status.Lock()
	status.opened = time.Now()
	status.Unlock()
	w.apply(uiModel{Head: headline{"Starting…", "This takes a few seconds.", calm}, Always: task().Get(ownPath()).On()})
	w.center()
	procShowWindow.Call(w.hwnd, windows.SW_SHOWNORMAL)
	procSetForegroundWindow.Call(w.hwnd)
	w.refresh()
	procSetTimer.Call(w.hwnd, 1, 3000, 0)
	go func() { // while it's open and nothing works, keep trying
		for hwnd := w.hwnd; ; {
			checkEncoder()
			time.Sleep(20 * time.Second)
			if chosenEncoder.Load() != nil || openHwnd.Load() != hwnd {
				return
			}
		}
	}()
}

var openHwnd atomic.Uintptr // of the open window, for other threads

func newWindow(quit func()) *uiWindow {
	w := &uiWindow{quit: quit, fonts: map[[2]int32]uintptr{}, brushes: map[uint32]uintptr{}}
	class := utf16z("FingertipWindow")
	const arrow = 32512
	cursor, _, _ := procLoadCursor.Call(0, arrow)
	wc := wndClassEx{wndProc: windowProc(), className: class, cursor: cursor}
	wc.size = uint32(unsafe.Sizeof(wc))
	procRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc))) // fails the second time, which is fine
	const style, useDefault = 0x02CA0000, 0x80000000       // title, close, minimise, clip children; no resizing
	theWindow = w
	hwnd, _, err := procCreateWindowEx.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(utf16z("Fingertip"))), style, useDefault, useDefault, 100, 100, 0, 0, 0, 0)
	if hwnd == 0 {
		theWindow = nil
		log.Printf("no window: %v", err)
		return nil
	}
	w.hwnd = hwnd
	openHwnd.Store(hwnd)
	dpi, _, _ := procGetDpiForWindow.Call(hwnd)
	w.dpi = max(int32(dpi), 96)
	dark, caption := uint32(1), uint32(colBack)
	procDwmSetAttribute.Call(hwnd, 20, uintptr(unsafe.Pointer(&dark)), 4) // older Windows ignores these
	procDwmSetAttribute.Call(hwnd, 35, uintptr(unsafe.Pointer(&caption)), 4)
	in := struct { // GdiplusStartupInput
		version uint32
		debug   uintptr
		a, b    int32
	}{version: 1}
	procGdipStartup.Call(uintptr(unsafe.Pointer(&w.gdip)), uintptr(unsafe.Pointer(&in)), 0)
	const setIcon = 0x0080
	for which, name := range []string{"web/favicon-32.png", "web/icon-192.png"} {
		if icon := loadIcon(name, []int32{metric(smCXSmIcon), metric(smCXIcon)}[which]); icon != 0 {
			w.icons = append(w.icons, icon)
			procSendMessage.Call(hwnd, setIcon, uintptr(which), icon)
		}
	}
	return w
}

// refresh looks everything up in the background and then updates the window.
func (w *uiWindow) refresh() {
	hwnd := w.hwnd
	if !looking.CompareAndSwap(false, true) {
		return
	}
	go func() {
		m := makeModel()
		newModel.Store(&m)
		looking.Store(false)
		procPostMessage.Call(hwnd, wmModel, 0, 0)
	}()
}

func handleWindow(hwnd, msg, wp, lp uintptr) uintptr {
	w := theWindow
	if w != nil && (w.hwnd == hwnd || w.hwnd == 0) {
		switch msg {
		case wmTimer:
			w.refresh()
			return 0
		case wmModel:
			if m := newModel.Load(); m != nil && (!w.filled || !reflect.DeepEqual(*m, w.model)) {
				w.apply(*m)
			}
			return 0
		case wmCommand:
			w.command(wp&0xffff, lp)
			return 0
		case wmDrawItem:
			w.drawButton(*(**drawItem)(unsafe.Pointer(&lp))) // lp is a pointer from Windows
			return 1
		case wmCtlStatic:
			l := w.labels[lp]
			procSetTextColor.Call(wp, uintptr(l.color))
			procSetBkColor.Call(wp, uintptr(l.back))
			return w.brush(l.back)
		case wmEraseBkgnd:
			return 1 // paint does it all, without flicker
		case wmPaint:
			w.paint()
			return 0
		case wmDpiChanged:
			w.dpi = int32(wp & 0xffff)
			w.freeFonts()
			w.apply(w.model)
			return 0
		case wmClose:
			procDestroyWindow.Call(hwnd)
			return 0
		case wmDestroy:
			theWindow = nil
			openHwnd.Store(0)
			w.free()
			return 0
		}
	}
	r, _, _ := procDefWindowProc.Call(hwnd, msg, wp, lp)
	return r
}

func (w *uiWindow) command(id, from uintptr) {
	const ok, cancel = 1, 2 // Enter and Esc, from IsDialogMessage
	switch id {
	case cancel:
		procPostMessage.Call(w.hwnd, wmClose, 0, 0)
		return
	case ok:
		from, _, _ = procGetFocus.Call()
	}
	if b, ok := w.buttons[from]; ok && b.do != nil {
		b.do()
	}
}

func (w *uiWindow) free() {
	w.freeFonts()
	for _, b := range w.brushes {
		procDeleteObject.Call(b)
	}
	for _, i := range w.icons {
		procDestroyIcon.Call(i)
	}
	if w.gdip != 0 {
		procGdipShutdown.Call(w.gdip)
	}
	newModel.Store(nil)
	time.AfterFunc(2*time.Second, debug.FreeOSMemory)
}

func (w *uiWindow) freeFonts() {
	for _, f := range w.fonts {
		procDeleteObject.Call(f)
	}
	clear(w.fonts)
}

// px turns a length at normal size into pixels on this screen.
func (w *uiWindow) px(n int32) int32 { return n * w.dpi / 96 }

func (w *uiWindow) brush(color uint32) uintptr {
	b := w.brushes[color]
	if b == 0 {
		b, _, _ = procCreateSolidBrush.Call(uintptr(color))
		w.brushes[color] = b
	}
	return b
}

func (w *uiWindow) font(size, weight int32) uintptr {
	k := [2]int32{size, weight}
	f := w.fonts[k]
	if f == 0 {
		const clearType = 5
		f, _, _ = procCreateFont.Call(uintptr(-w.px(size)), 0, 0, 0, uintptr(weight), 0, 0, 0, 1, 0, 0, clearType, 0, uintptr(unsafe.Pointer(utf16z("Segoe UI"))))
		w.fonts[k] = f
	}
	return f
}

const (
	dtCenter, dtVCenter, dtWordBreak, dtSingleLine, dtCalcRect, dtNoPrefix = 0x1, 0x4, 0x10, 0x20, 0x400, 0x800
	dtEndEllipsis                                                          = 0x8000
)

// textHeight is how much room text takes, in pixels.
func (w *uiWindow) textHeight(text string, size, weight, width int32) int32 {
	dc, _, _ := procGetDC.Call(w.hwnd)
	defer procReleaseDC.Call(w.hwnd, dc)
	old, _, _ := procSelectObject.Call(dc, w.font(size, weight))
	defer procSelectObject.Call(dc, old)
	r := rect{0, 0, width, 0}
	procDrawText.Call(dc, uintptr(unsafe.Pointer(utf16z(text))), ^uintptr(0), uintptr(unsafe.Pointer(&r)), dtCalcRect|dtWordBreak|dtNoPrefix)
	return r.bottom
}

func (w *uiWindow) child(class, text string, style uintptr, x, y, wd, h int32) uintptr {
	const child, visible = 0x40000000, 0x10000000
	k, _, _ := procCreateWindowEx.Call(0, uintptr(unsafe.Pointer(utf16z(class))), uintptr(unsafe.Pointer(utf16z(text))),
		child|visible|style, uintptr(x), uintptr(y), uintptr(wd), uintptr(h), w.hwnd, uintptr(100+len(w.kids)), 0, 0)
	w.kids = append(w.kids, k)
	return k
}

// label adds text and returns the y below it.
func (w *uiWindow) label(text string, size, weight int32, color, back uint32, x, y, wd int32, center bool) int32 {
	style := uintptr(0x80) // SS_NOPREFIX
	if center {
		style |= 1
	}
	h := w.textHeight(text, size, weight, wd)
	k := w.child("STATIC", text, style, x, y, wd, h)
	procSendMessage.Call(k, wmSetFont, w.font(size, weight), 0)
	w.labels[k] = uiLabel{color, back}
	return y + h
}

func (w *uiWindow) button(b uiButton, x, y, wd, h int32) {
	const ownerDraw, tabStop = 0xB, 0x10000
	name := b.text
	if b.look == lookSwitch { // for screen readers
		name = b.text + map[bool]string{true: ", on. ", false: ", off. "}[b.on] + b.note
	}
	w.buttons[w.child("BUTTON", name, ownerDraw|tabStop, x, y, wd, h)] = b
}

// apply lays the window out for a model.
func (w *uiWindow) apply(m uiModel) {
	focus, _, _ := procGetFocus.Call()
	focused := w.buttons[focus].key
	old := w.kids
	w.model, w.filled = m, true
	w.kids, w.cards = nil, nil
	w.buttons, w.labels = map[uintptr]uiButton{}, map[uintptr]uiLabel{}
	for _, k := range old {
		procDestroyWindow.Call(k)
	}
	px := w.px
	const inner = 16
	width, left, right := px(760), px(24), px(316)
	leftW, rightW := px(264), px(420)

	// Status.
	w.dot = rect{left, px(33), left + px(12), px(45)}
	y := w.label(m.Head.Title, 22, 600, colText, colBack, px(46), px(20), px(690), false)
	y = w.label(m.Head.Text, 14, 400, colDim, colBack, px(46), y+px(1), px(690), false)
	top := y + px(20)

	// Left: the code.
	w.code = nil
	w.qrAt = rect{left, top, left + leftW, top + leftW}
	y = w.qrAt.bottom + px(14)
	if m.URL != "" {
		w.code, _ = qr.Encode(m.URL, qr.M)
		w.cards = append(w.cards, uiCard{w.qrAt, colWhite, px(14)})
		what := "Scan with your phone's camera"
		if len(m.Phones) > 0 {
			what = "To add another phone, scan this"
		}
		y = w.label(what, 14, 600, colText, colBack, left, y, leftW, true)
		y = w.label("or open "+m.URL, 13, 400, colDim, colBack, left, y+px(3), leftW, true)
		if m.Network != "" {
			y = w.label("Your phone must be on “"+m.Network+"” too.", 13, 400, colDim, colBack, left, y+px(3), leftW, true)
		}
	} else {
		w.cards = append(w.cards, uiCard{w.qrAt, colCard, px(14)})
		text := "The code for your phone appears here."
		h := w.textHeight(text, 14, 400, leftW-px(40))
		w.label(text, 14, 400, colDim, colCard, left+px(20), top+(leftW-h)/2, leftW-px(40), true)
	}
	leftEnd := y

	// Right: one thing to fix. The next one shows when this is done.
	y = top
	pad := px(inner)
	for _, p := range m.Problems[:min(1, len(m.Problems))] {
		at, card := y, len(w.cards)
		mark := uint32(colYellow)
		if p.Tip {
			mark = colText
		}
		w.cards = append(w.cards, uiCard{color: colCard, radius: px(12)})
		y = w.label(p.Title, 15, 600, mark, colCard, right+pad, y+px(13), rightW-2*pad, false)
		y = w.label(p.Text, 14, 400, colDim, colCard, right+pad, y+px(3), rightW-2*pad, false)
		if p.Button != "" {
			look := lookPrimary
			if p.Tip {
				look = lookQuiet
			}
			w.button(uiButton{key: p.ID, look: look, back: colCard, text: p.Button, do: func() { w.act(p) }}, right+pad, y+px(11), px(200), px(34))
			y += px(45)
		}
		y += pad
		w.cards[card].r = rect{right, at, right + rightW, y}
		y += px(12)
	}

	card := func(key, title, note string, on bool, do func()) {
		h := px(13) + w.textHeight(title, 15, 600, rightW) + px(3) + w.textHeight(note, 14, 400, rightW-px(96)) + pad
		w.cards = append(w.cards, uiCard{rect{right, y, right + rightW, y + h}, colCard, px(12)})
		w.button(uiButton{key: key, look: lookSwitch, on: on, back: colCard, text: title, note: note, do: do}, right+px(4), y+px(4), rightW-px(8), h-px(8))
		y += h + px(12)
	}
	card("always", "Always ready", "Starts with Windows. Connect whenever you like.", m.Always, w.toggleAlways)
	note := "Off. Uses your own Tailscale network."
	if m.Away.On {
		note = m.Away.Text
	}
	card("away", "Away from home", note, m.Away.On, w.toggleAway)
	if m.Away.URL != "" { // a phone needs it once
		w.button(uiButton{key: "awayurl", look: lookQuiet, back: colBack, text: "Show the address for your phone", do: w.showAway}, right, y, rightW, px(32))
		y += px(44)
	}

	// Paired phones.
	at, last := y, len(w.cards)
	w.cards = append(w.cards, uiCard{color: colCard, radius: px(12)})
	y = w.label("Paired phones", 15, 600, colText, colCard, right+pad, y+px(13), rightW-2*pad, false)
	if len(m.Phones) == 0 {
		y = w.label("None yet. This PC asks you before a phone can connect.", 14, 400, colDim, colCard, right+pad, y+px(3), rightW-2*pad, false)
	}
	for _, p := range m.Phones {
		y += px(9)
		w.button(uiButton{key: p.Hash, look: lookQuiet, back: colCard, text: "Unpair", do: func() { w.unpair(p) }}, right+rightW-pad-px(80), y+px(4), px(80), px(30))
		y = w.label(p.Name, 14, 600, colText, colCard, right+pad, y, rightW-2*pad-px(90), false)
		y = w.label(p.Detail, 13, 400, colDim, colCard, right+pad, y, rightW-2*pad-px(90), false)
	}
	if m.More > 0 {
		y = w.label(fmt.Sprintf("and %d more", m.More), 13, 400, colDim, colCard, right+pad, y+px(8), rightW-2*pad, false)
	}
	y += pad
	w.cards[last].r = rect{right, at, right + rightW, y}

	// Foot.
	y = max(y, leftEnd) + px(18)
	w.button(uiButton{key: "stop", look: lookQuiet, back: colBack, text: "Stop Fingertip", do: w.stop}, right+rightW-px(130), y, px(130), px(32))
	w.label("You can close this window. Fingertip keeps running, with its icon by the clock.", 13, 400, colDim, colBack, left, y+px(7), px(540), false)
	w.resize(width, y+px(32)+px(18))
	for k, b := range w.buttons {
		if focused != "" && b.key == focused {
			procSetFocus.Call(k)
		}
	}
	procInvalidateRect.Call(w.hwnd, 0, 0)
}

const noMove, noZorder, noActivate, noSize = 0x2, 0x4, 0x10, 0x1

func (w *uiWindow) resize(cw, ch int32) {
	const style = 0x02CA0000
	r := rect{0, 0, cw, ch}
	procAdjustRectForDpi.Call(uintptr(unsafe.Pointer(&r)), style, 0, 0, uintptr(w.dpi))
	procSetWindowPos.Call(w.hwnd, 0, 0, 0, uintptr(r.right-r.left), uintptr(r.bottom-r.top), noMove|noZorder|noActivate)
}

func (w *uiWindow) center() {
	var r rect
	procGetWindowRect.Call(w.hwnd, uintptr(unsafe.Pointer(&r)))
	m, _, _ := procMonitorFromWindow.Call(w.hwnd, 1)
	mi := monitorInfo{size: uint32(unsafe.Sizeof(monitorInfo{}))}
	if ok, _, _ := procGetMonitorInfoW.Call(m, uintptr(unsafe.Pointer(&mi))); ok == 0 {
		return
	}
	x := (mi.work.left + mi.work.right - (r.right - r.left)) / 2
	y := max(mi.work.top, (mi.work.top+mi.work.bottom-(r.bottom-r.top))/2)
	procSetWindowPos.Call(w.hwnd, 0, uintptr(x), uintptr(y), 0, 0, noSize|noZorder|noActivate)
}

// ---------- drawing ----------

// rounded fills a rectangle with round corners, with smooth edges.
func rounded(dc uintptr, r rect, radius int32, color uint32) {
	var g, brush, path uintptr
	if s, _, _ := procGdipFromHDC.Call(dc, uintptr(unsafe.Pointer(&g))); s != 0 {
		return
	}
	defer procGdipDelete.Call(g)
	const antiAlias = 4
	procGdipSmoothing.Call(g, antiAlias)
	argb := 0xff000000 | color&0xff<<16 | color&0xff00 | color>>16&0xff
	procGdipSolid.Call(uintptr(argb), uintptr(unsafe.Pointer(&brush)))
	defer procGdipDeleteBrush.Call(brush)
	procGdipPath.Call(0, uintptr(unsafe.Pointer(&path)))
	defer procGdipDeletePath.Call(path)
	d := 2 * radius
	right, bottom := r.right-d-1, r.bottom-d-1
	for i, at := range [][2]int32{{r.left, r.top}, {right, r.top}, {right, bottom}, {r.left, bottom}} {
		procGdipArc.Call(path, uintptr(at[0]), uintptr(at[1]), uintptr(d), uintptr(d), uintptr(math.Float32bits(float32(180+90*i))), uintptr(math.Float32bits(90)))
	}
	procGdipFillPath.Call(g, brush, path)
}

func (w *uiWindow) fill(dc uintptr, r rect, color uint32) {
	procFillRect.Call(dc, uintptr(unsafe.Pointer(&r)), w.brush(color))
}

func (w *uiWindow) paint() {
	var ps struct { // PAINTSTRUCT
		hdc     uintptr
		erase   int32
		r       rect
		_, _    int32
		private [32]byte
	}
	dc, _, _ := procBeginPaint.Call(w.hwnd, uintptr(unsafe.Pointer(&ps)))
	defer procEndPaint.Call(w.hwnd, uintptr(unsafe.Pointer(&ps)))
	cw, ch := ps.r.right, ps.r.bottom
	if cw <= 0 || ch <= 0 {
		return
	}
	mem, _, _ := procCreateCompatDC.Call(dc)
	bmp, _, _ := procCreateCompatBmp.Call(dc, uintptr(cw), uintptr(ch))
	old, _, _ := procSelectObject.Call(mem, bmp)
	w.fill(mem, rect{0, 0, cw, ch}, colBack)
	for _, c := range w.cards {
		rounded(mem, c.r, c.radius, c.color)
	}
	mark := map[mood]uint32{calm: colBlue, good: colGreen, bad: colYellow}[w.model.Head.Mood]
	rounded(mem, w.dot, (w.dot.right-w.dot.left-1)/2, mark)
	if w.code != nil {
		n := int32(w.code.Size)
		cell := (w.qrAt.right - w.qrAt.left) / (n + 6) // whole pixels, with a white edge of 3 or more
		x0, y0 := (w.qrAt.left+w.qrAt.right-n*cell)/2, (w.qrAt.top+w.qrAt.bottom-n*cell)/2
		for y := range n {
			for x := range n {
				if w.code.Black(int(x), int(y)) {
					w.fill(mem, rect{x0 + x*cell, y0 + y*cell, x0 + (x+1)*cell, y0 + (y+1)*cell}, colBlack)
				}
			}
		}
	}
	const srcCopy = 0x00CC0020
	procBitBlt.Call(dc, 0, 0, uintptr(cw), uintptr(ch), mem, 0, 0, srcCopy)
	procSelectObject.Call(mem, old)
	procDeleteObject.Call(bmp)
	procDeleteDC.Call(mem)
}

func (w *uiWindow) text(dc uintptr, text string, size, weight int32, color uint32, r rect, format uintptr) {
	old, _, _ := procSelectObject.Call(dc, w.font(size, weight))
	const transparent = 1
	procSetBkMode.Call(dc, transparent)
	procSetTextColor.Call(dc, uintptr(color))
	procDrawText.Call(dc, uintptr(unsafe.Pointer(utf16z(text))), ^uintptr(0), uintptr(unsafe.Pointer(&r)), format|dtNoPrefix)
	procSelectObject.Call(dc, old)
}

func (w *uiWindow) drawButton(d *drawItem) {
	b, ok := w.buttons[d.hwnd]
	if !ok {
		return
	}
	const pressed, focused, noFocusRect = 0x1, 0x10, 0x200
	r := d.r
	w.fill(d.hdc, r, b.back)
	edge := w.px(2)
	if d.state&focused != 0 && d.state&noFocusRect == 0 { // reached with the Tab key
		rounded(d.hdc, r, w.px(9), colText)
	}
	in := rect{r.left + edge, r.top + edge, r.right - edge, r.bottom - edge}
	if b.look == lookSwitch {
		rounded(d.hdc, in, w.px(8), b.back)
		w.drawSwitch(d.hdc, r, b)
		return
	}
	color := uint32(colBlue)
	if b.look == lookQuiet {
		color = colGrey
	}
	if d.state&pressed != 0 {
		color = color >> 1 & 0x7f7f7f
	}
	rounded(d.hdc, in, w.px(7), color)
	w.text(d.hdc, b.text, 14, 600, colWhite, in, dtCenter|dtVCenter|dtSingleLine|dtEndEllipsis)
}

func (w *uiWindow) drawSwitch(dc uintptr, r rect, b uiButton) {
	px := w.px
	x, y := r.left+px(12), r.top+px(9)
	w.text(dc, b.text, 15, 600, colText, rect{x, y, r.right, r.bottom}, dtSingleLine)
	y += w.textHeight(b.text, 15, 600, r.right) + px(3)
	w.text(dc, b.note, 14, 400, colDim, rect{x, y, r.right - px(76), r.bottom}, dtWordBreak)
	sw, sh := px(46), px(26)
	s := rect{r.right - px(12) - sw, (r.top + r.bottom - sh) / 2, r.right - px(12), (r.top + r.bottom + sh) / 2}
	color, knob := uint32(colGrey), s.left+px(3)
	if b.on {
		color, knob = colBlue, s.right-sh+px(3)
	}
	rounded(dc, s, sh/2-1, color)
	size := sh - 2*px(3)
	rounded(dc, rect{knob, s.top + px(3), knob + size, s.top + px(3) + size}, size/2-1, colWhite)
}

// ---------- what the buttons do ----------

const (
	mbYesNo, mbWarning, mbDefaultNo, mbForeground, mbOKCancel, mbInfo = 0x4, 0x30, 0x100, 0x10000, 0x1, 0x40
	idOK, idYes                                                       = 1, 6
)

func messageBox(parent uintptr, text string, flags uintptr) uintptr {
	r, _, _ := procMessageBox.Call(parent, uintptr(unsafe.Pointer(utf16z(text))), uintptr(unsafe.Pointer(utf16z("Fingertip"))), flags|mbForeground)
	return r
}

func (w *uiWindow) act(p problem) {
	switch p.Do {
	case actGotIt:
		visitors.gotIt(p.ID)
	case actRetry:
		select {
		case lookAgain <- struct{}{}:
		default:
		}
	case actOpen:
		openLink(p.Arg)
	case actFirewall:
		w.allowPhones()
	}
	w.refresh()
}

// openLink opens one of the settings pages named in checks.go.
func openLink(link string) {
	if err := windows.ShellExecute(0, utf16z("open"), utf16z(link), nil, nil, windows.SW_SHOWNORMAL); err != nil {
		log.Printf("can't open %s: %v", link, err)
	}
}

// allowPhones never changes the firewall by itself: it says what will change,
// and then Windows asks for permission.
func (w *uiWindow) allowPhones() {
	f := gatherFacts()
	if f.Firewall != firewall.Closed && f.Firewall != firewall.Blocked {
		return // it has been allowed meanwhile
	}
	block := f.Firewall == firewall.Blocked
	cmd, err := firewall.AllowCommand(firewall.Netsh(), ownPath(), f.Kind, firewallNeeds(), block)
	if err != nil {
		messageBox(w.hwnd, "Fingertip can't do this: "+err.Error(), mbWarning)
		return
	}
	if messageBox(w.hwnd, firewallQuestion(ownPath(), f.Kind, block), mbOKCancel|mbInfo) != idOK {
		return
	}
	askAdmin(cmd) // the check notices when it worked
}

// askAdmin has Windows ask for permission to run a firewall command.
func askAdmin(cmd string) {
	go func() {
		runtime.LockOSThread() // ShellExecute may use COM
		defer runtime.UnlockOSThread()
		if windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED) == nil {
			defer windows.CoUninitialize()
		}
		log.Printf("firewall: asking Windows to run cmd.exe %s", cmd)
		if err := firewall.RunAsAdmin(cmd); err != nil {
			log.Printf("firewall: %v", err)
		}
	}()
}

func (w *uiWindow) toggleAlways() {
	hwnd, on := w.hwnd, !w.model.Always
	go func() {
		var err error
		if on {
			err = task().On(launcherPath(), ownPath())
		} else {
			err = task().Off(ownPath())
		}
		if err != nil {
			log.Printf("always ready: %v", err)
			messageBox(hwnd, "Windows didn't let Fingertip change this:\n\n"+err.Error(), mbWarning)
		}
		procPostMessage.Call(hwnd, wmTimer, 1, 0)
	}()
}

// toggleAway says first what turning it on does, as it reaches beyond this PC.
func (w *uiWindow) toggleAway() {
	status.Lock()
	ready := status.ready
	status.Unlock()
	if !ready {
		return
	}
	on := !w.model.Away.On
	if on {
		if _, err := findTailscale(); err != nil {
			messageBox(w.hwnd, awayTexts["missing"]+"\n\nThen turn this on again.", mbInfo)
			return
		}
		if messageBox(w.hwnd, "Phones signed in to your own Tailscale network will be able to reach this PC from anywhere. A new phone still needs a Yes here.\n\n"+
			"Tailscale puts this PC's name in a public list of certificates. If the name is private, rename the PC in Tailscale first.\n\nTurn it on?", mbOKCancel|mbInfo) != idOK {
			return
		}
	}
	if err := away.set(on); err != nil {
		messageBox(w.hwnd, "Fingertip can't remember this for next time:\n\n"+err.Error(), mbWarning)
	}
	if on {
		w.allowAway()
	}
	w.refresh()
}

// allowAway asks for the firewall rule the video needs, unless it's there.
func (w *uiWindow) allowAway() {
	st, err := firewall.Read()
	if err != nil || st.HasAway(ownPath()) {
		return
	}
	cmd, err := firewall.AwayCommand(firewall.Netsh(), ownPath(), *flagUDP)
	if err != nil {
		messageBox(w.hwnd, "Fingertip can't do this: "+err.Error(), mbWarning)
		return
	}
	if messageBox(w.hwnd, fmt.Sprintf("The video needs a way through Windows Firewall. Windows will ask for permission. This is all that changes:\n\n"+
		"%s may receive connections on port %d (TCP and UDP), only from Tailscale's addresses (100.64.0.0/10).\n\nThe rule stays when you turn this off, but Fingertip then ignores those addresses. Uninstalling removes it.", ownPath(), *flagUDP), mbOKCancel|mbInfo) == idOK {
		askAdmin(cmd)
	}
}

func (w *uiWindow) showAway() {
	messageBox(w.hwnd, "Open this address on your phone, with Tailscale connected there:\n\n"+w.model.Away.URL+"\n\nIt works at home too, and needs no certificate. Add it to your Home Screen, then pair.", mbInfo)
}

func (w *uiWindow) unpair(p uiPhone) {
	if messageBox(w.hwnd, "Unpair this "+p.Name+"?\n\nIt can't connect any more until someone at this PC allows it again.", mbYesNo|mbWarning|mbDefaultNo) != idYes {
		return
	}
	status.Lock()
	pair := status.pair
	status.Unlock()
	if pair == nil {
		return
	}
	if err := pair.unpair(p.Hash); err != nil {
		messageBox(w.hwnd, "That didn't work, so the phone is still paired:\n\n"+err.Error(), mbWarning)
	}
	w.refresh()
}

func (w *uiWindow) stop() {
	if stopFingertip(w.hwnd) {
		w.quit()
	}
}

// ---------- finding a copy that already runs ----------

// trayClass names the icon's window, which a second copy looks for. A copy on
// other ports is another Fingertip.
func trayClass() string {
	if *flagHTTPS == 8443 {
		return "FingertipTray"
	}
	return fmt.Sprintf("FingertipTray%d", *flagHTTPS)
}

func findTray() uintptr {
	h, _, _ := procFindWindow.Call(uintptr(unsafe.Pointer(utf16z(trayClass()))), 0)
	return h
}

// openOther asks the copy that already runs to open its window.
func openOther(wait time.Duration) bool {
	for end := time.Now().Add(wait); ; time.Sleep(100 * time.Millisecond) {
		if h := findTray(); h != 0 {
			var pid uint32
			windows.GetWindowThreadProcessId(windows.HWND(h), &pid)
			procAllowForeground.Call(uintptr(pid)) // Windows lets only the program in front hand that on
			procPostMessage.Call(h, wmOpen, 0, 0)
			return true
		}
		if !time.Now().Before(end) {
			return false
		}
	}
}

// loadIcon makes an icon from a picture in the web folder.
func loadIcon(name string, side int32) uintptr {
	png, err := webFS.ReadFile(name)
	if err != nil {
		return 0
	}
	const iconVersion = 0x00030000
	icon, _, err := procCreateIcon.Call(uintptr(unsafe.Pointer(&png[0])), uintptr(len(png)), 1, iconVersion, uintptr(side), uintptr(side), 0)
	if icon == 0 {
		log.Printf("no icon: %v", err)
	}
	return icon
}

const smCXIcon, smCXSmIcon = 11, 49
