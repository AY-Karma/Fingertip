package main

// The icon next to the clock (Windows keeps new ones in its "hidden icons"
// menu) for the copy that runs without a window: it shows that Fingertip is
// there and whether a phone is connected, and it can stop it.

import (
	"log"
	"os/exec"
	"runtime"
	"syscall"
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
	trayStop                     = 1 // menu command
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
	return "Ready, no phone connected"
}

// runTray shows the icon and handles it until the program ends. quit is called
// when Fingertip should stop.
func runTray(quit func()) {
	runtime.LockOSThread() // a window belongs to its thread
	png, _ := webFS.ReadFile("web/favicon-32.png")
	const smCXSmIcon, iconVersion = 49, 0x00030000
	side := uintptr(metric(smCXSmIcon))
	icon, _, err := procCreateIcon.Call(uintptr(unsafe.Pointer(&png[0])), uintptr(len(png)), 1, iconVersion, side, side, 0)
	if icon == 0 {
		log.Printf("no tray icon: %v", err)
		return
	}
	taskbarCreated, _, _ := procRegisterWindowMessage.Call(uintptr(unsafe.Pointer(utf16z("TaskbarCreated"))))

	nid := notifyIconData{id: 1, flags: 1 | 2 | 4, callbackMessage: wmTray, icon: icon} // message, icon, tip
	nid.size = uint32(unsafe.Sizeof(nid))
	notify := func(what uintptr) bool {
		r, _, _ := procShellNotifyIcon.Call(what, uintptr(unsafe.Pointer(&nid)))
		return r != 0
	}
	shown, status := false, ""
	// refresh also adds the icon: at sign-in the taskbar may not be there yet.
	refresh := func() {
		now := trayStatus()
		if shown && now == status {
			return
		}
		status = now
		nid.tip = [128]uint16{}
		copy(nid.tip[:127], windows.StringToUTF16("Fingertip: "+status))
		if shown {
			shown = notify(nimModify)
		} else {
			shown = notify(nimAdd)
		}
	}

	proc := func(hwnd, msg, wp, lp uintptr) uintptr {
		switch {
		case msg == wmTimer:
			refresh()
			return 0
		case msg == wmTray && (lp == wmLButtonUp || lp == wmRButtonUp):
			if trayMenu(hwnd) == trayStop && confirmStop(hwnd) {
				if err := disableAutostart(); err != nil {
					log.Printf("could not turn autostart off (%v); Fingertip will come back within a minute", err)
				}
				notify(nimDelete)
				quit()
			}
			return 0
		case msg == wmClose: // run.ps1 is replacing this copy
			notify(nimDelete)
			quit()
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
	class := utf16z("FingertipTray")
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
	procAppendMenu.Call(menu, 0, trayStop, uintptr(unsafe.Pointer(utf16z("Stop Fingertip..."))))
	x, y, _ := cursorPos()
	procSetForegroundWindow.Call(hwnd) // or it stays open when you click elsewhere
	const rightButton, bottomAlign, noNotify, returnCmd = 0x2, 0x20, 0x80, 0x100
	cmd, _, _ := procTrackPopupMenu.Call(menu, rightButton|bottomAlign|noNotify|returnCmd, uintptr(x), uintptr(y), 0, hwnd, 0)
	procPostMessage.Call(hwnd, wmNull, 0, 0) // Windows needs this for the menu to open a second time
	return cmd
}

// confirmStop asks first: a phone could tap this too, and then can't come back.
func confirmStop(hwnd uintptr) bool {
	const yesNo, question, defaultNo, foreground, topmost, idYes = 0x4, 0x20, 0x100, 0x10000, 0x40000, 6
	r, _, _ := procMessageBox.Call(hwnd, uintptr(unsafe.Pointer(utf16z(
		"Stop Fingertip and turn autostart off?\n\nPhones can't connect until you turn it on again at this PC, with:\nfingertip autostart on"))),
		uintptr(unsafe.Pointer(utf16z("Fingertip"))), yesNo|question|defaultNo|foreground|topmost)
	return r == idYes
}

// disableAutostart stops the every-minute check from starting Fingertip again.
// "fingertip autostart on" makes the task anew.
func disableAutostart() error {
	cmd := exec.Command("schtasks.exe", "/Change", "/TN", "Fingertip", "/DISABLE")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Run()
}

func utf16z(s string) *uint16 {
	p, _ := windows.UTF16PtrFromString(s)
	return p
}
