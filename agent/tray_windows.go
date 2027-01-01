package main

// The icon next to the clock (Windows keeps new ones in its "hidden icons"
// menu) for the copy that runs without a window: it shows that Fingertip is
// there and whether a phone is connected, opens the window, and can stop it.

import (
	"log"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	shell32                   = windows.NewLazySystemDLL("shell32.dll")
	procShellNotifyIcon       = shell32.NewProc("Shell_NotifyIconW")
	procRegisterClassEx       = user32.NewProc("RegisterClassExW")
	procCreateWindowEx        = user32.NewProc("CreateWindowExW")
	procDefWindowProc         = user32.NewProc("DefWindowProcW")
	procGetMessage            = user32.NewProc("GetMessageW")
	procDispatchMessage       = user32.NewProc("DispatchMessageW")
	procPostMessage           = user32.NewProc("PostMessageW")
	procRegisterWindowMessage = user32.NewProc("RegisterWindowMessageW")
	procCreateIcon            = user32.NewProc("CreateIconFromResourceEx")
	procSetTimer              = user32.NewProc("SetTimer")
	procCreatePopupMenu       = user32.NewProc("CreatePopupMenu")
	procAppendMenu            = user32.NewProc("AppendMenuW")
	procTrackPopupMenu        = user32.NewProc("TrackPopupMenu")
	procDestroyMenu           = user32.NewProc("DestroyMenu")
	procSetForegroundWindow   = user32.NewProc("SetForegroundWindow")
	procMessageBox            = user32.NewProc("MessageBoxW")
)

const (
	wmNull       = 0x0000
	wmClose      = 0x0010
	wmEndSession = 0x0016
	wmTimer      = 0x0113
	wmLButtonUp  = 0x0202
	wmRButtonUp  = 0x0205
	wmTray       = 0x8001 // ours: something happened on the icon

	nimAdd, nimModify, nimDelete = 0, 1, 2
	trayStop, trayOpen           = 1, 2 // menu commands
)

type notifyIconData struct { // NOTIFYICONDATAW
	size                       uint32
	hwnd                       uintptr
	id, flags, callbackMessage uint32
	icon                       uintptr
	tip                        [128]uint16
	state, stateMask           uint32
	info                       [256]uint16
	version                    uint32
	infoTitle                  [64]uint16
	infoFlags                  uint32
	guid                       windows.GUID
	balloonIcon                uintptr
}

type wndClassEx struct { // WNDCLASSEXW
	size, style                        uint32
	wndProc                            uintptr
	clsExtra, wndExtra                 int32
	instance, icon, cursor, background uintptr
	menuName, className                *uint16
	iconSm                             uintptr
}

// Building fails here if a layout ever differs from what Windows expects.
var (
	_ [976]byte = [unsafe.Sizeof(notifyIconData{})]byte{}
	_ [80]byte  = [unsafe.Sizeof(wndClassEx{})]byte{}
)

func trayStatus() string {
	if phoneConnected() {
		return "Phone connected"
	}
	status.Lock()
	defer status.Unlock()
	if status.trouble {
		return "Needs attention, click to see"
	}
	return "Ready, no phone connected"
}

// runTray shows the icon and handles it until the program ends. quit is called
// when Fingertip should stop.
func runTray(quit func()) {
	runtime.LockOSThread() // a window belongs to its thread
	icon := loadIcon("web/favicon-32.png", metric(smCXSmIcon))
	taskbarCreated, _, _ := procRegisterWindowMessage.Call(uintptr(unsafe.Pointer(utf16z("TaskbarCreated"))))

	nid := notifyIconData{id: 1, flags: 1 | 2 | 4, callbackMessage: wmTray, icon: icon} // message, icon, tip
	nid.size = uint32(unsafe.Sizeof(nid))
	notify := func(what uintptr) bool {
		r, _, _ := procShellNotifyIcon.Call(what, uintptr(unsafe.Pointer(&nid)))
		return r != 0
	}
	shown, tip := false, ""
	// refresh also adds the icon: at sign-in the taskbar may not be there yet.
	refresh := func() {
		now := trayStatus()
		if shown && now == tip {
			return
		}
		tip = now
		nid.tip = [128]uint16{}
		copy(nid.tip[:127], windows.StringToUTF16("Fingertip: "+tip))
		if shown {
			shown = notify(nimModify)
		} else {
			shown = notify(nimAdd)
		}
	}

	stop := func() {
		notify(nimDelete)
		quit()
	}
	proc := func(hwnd, msg, wp, lp uintptr) uintptr {
		switch {
		case msg == wmTimer:
			refresh()
			status.Lock()
			again := status.ready && status.trouble && theWindow == nil && time.Since(status.looked) > time.Minute
			status.Unlock()
			if again && looking.CompareAndSwap(false, true) { // it may have been solved since
				go func() {
					makeModel()
					looking.Store(false)
				}()
			}
			return 0
		case msg == wmOpen || msg == wmTray && lp == wmLButtonUp:
			openWindow(stop)
			return 0
		case msg == wmTray && lp == wmRButtonUp:
			switch trayMenu(hwnd) {
			case trayOpen:
				openWindow(stop)
			case trayStop:
				if stopFingertip(hwnd) {
					stop()
				}
			}
			return 0
		case msg == wmClose: // run.ps1 or setup is replacing this copy
			stop()
			return 0
		case msg == wmEndSession && wp != 0: // signing out or shutting down
			closeCurrent("shutdown")
			return 0
		case msg == taskbarCreated && msg != 0: // Explorer restarted: its icons are gone
			shown = false
			refresh()
			return 0
		}
		r, _, _ := procDefWindowProc.Call(hwnd, msg, wp, lp)
		return r
	}
	class := utf16z(trayClass())
	wc := wndClassEx{wndProc: windows.NewCallback(proc), className: class}
	wc.size = uint32(unsafe.Sizeof(wc))
	procRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc)))
	// Never made visible, and a "tool window", so it can't turn up in Alt+Tab. A
	// message-only window wouldn't hear about Explorer restarting.
	const toolWindow, popup = 0x80, 0x80000000
	hwnd, _, err := procCreateWindowEx.Call(toolWindow, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(utf16z("Fingertip"))), popup, 0, 0, 0, 0, 0, 0, 0, 0)
	if hwnd == 0 {
		log.Printf("no tray icon: %v", err)
		return
	}
	nid.hwnd = hwnd
	refresh()
	procSetTimer.Call(hwnd, 1, 2000, 0)
	if *flagWindow {
		openWindow(stop)
	}
	var m struct {
		hwnd    uintptr
		message uint32
		wp, lp  uintptr
		time    uint32
		x, y    int32
		private uint32
	}
	for {
		if r, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 {
			return
		}
		if w := theWindow; w != nil { // the Tab key, Enter and Esc
			if r, _, _ := procIsDialogMessage.Call(w.hwnd, uintptr(unsafe.Pointer(&m))); r != 0 {
				continue
			}
		}
		procDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// trayMenu shows the menu at the mouse and returns the command picked, or 0.
func trayMenu(hwnd uintptr) uintptr {
	menu, _, _ := procCreatePopupMenu.Call()
	defer procDestroyMenu.Call(menu)
	const grayed, separator = 0x1, 0x800
	procAppendMenu.Call(menu, grayed, 0, uintptr(unsafe.Pointer(utf16z("Fingertip: "+trayStatus()))))
	procAppendMenu.Call(menu, separator, 0, 0)
	procAppendMenu.Call(menu, 0, trayOpen, uintptr(unsafe.Pointer(utf16z("Open Fingertip"))))
	procAppendMenu.Call(menu, 0, trayStop, uintptr(unsafe.Pointer(utf16z("Stop Fingertip..."))))
	x, y, _ := cursorPos()
	procSetForegroundWindow.Call(hwnd) // or it stays open when you click elsewhere
	const rightButton, bottomAlign, noNotify, returnCmd = 0x2, 0x20, 0x80, 0x100
	cmd, _, _ := procTrackPopupMenu.Call(menu, rightButton|bottomAlign|noNotify|returnCmd, uintptr(x), uintptr(y), 0, hwnd, 0)
	procPostMessage.Call(hwnd, wmNull, 0, 0) // Windows needs this for the menu to open a second time
	return cmd
}

// stopFingertip asks first: a phone could tap this too, and then can't come back.
// It turns always ready off as well, or Fingertip would be back within a minute.
func stopFingertip(hwnd uintptr) bool {
	always := task().Get(ownPath()).On()
	text := "Stop Fingertip?\n\nPhones can't connect until you open it again from the Start menu."
	if always {
		text = "Stop Fingertip and turn “Always ready” off?\n\nPhones can't connect until you open it again from the Start menu."
	}
	if messageBox(hwnd, text, mbYesNo|mbWarning|mbDefaultNo) != idYes {
		return false
	}
	if always {
		if err := task().Off(ownPath()); err != nil {
			log.Printf("could not turn always ready off: %v", err)
			messageBox(hwnd, "Windows didn't turn “Always ready” off, so Fingertip will be back within a minute.", mbWarning)
		}
	}
	return true
}

func utf16z(s string) *uint16 {
	p, _ := windows.UTF16PtrFromString(s)
	return p
}
