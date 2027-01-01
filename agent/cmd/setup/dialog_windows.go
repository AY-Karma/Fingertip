package main

import (
	"encoding/binary"
	"errors"
	"runtime"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows' own task dialogs: they look right at any size, and work with the
// keyboard and screen readers. They need the manifest that cmd/pack adds.

var procTaskDialog = windows.NewLazySystemDLL("comctl32.dll").NewProc("TaskDialogIndirect")

type dialog struct {
	title, text string
	button      string // the main one; "" for a dialog with only Close
	check       string // a checkbox
	checked     bool
	foot        string
	warn        bool
	work        func() // shows a moving bar and closes when this is done
}

var (
	working  func()
	finished atomic.Bool
	onDialog = windows.NewCallback(func(hwnd, msg, wp, lp, _ uintptr) uintptr {
		const created, clicked = 0, 2
		const clickButton, setMarquee, enableButton = 0x400 + 102, 0x400 + 107, 0x400 + 111
		if working == nil {
			return 0
		}
		switch msg {
		case created:
			procSendMessage.Call(hwnd, setMarquee, 1, 0)
			procSendMessage.Call(hwnd, enableButton, idClose, 0)
			work := working
			go func() {
				work()
				finished.Store(true)
				procSendMessage.Call(hwnd, enableButton, idClose, 1)
				procSendMessage.Call(hwnd, clickButton, idClose, 0)
			}()
		case clicked:
			if !finished.Load() {
				return 1 // stay open
			}
		}
		return 0
	})
)

const idGo, idClose = 100, 8

// show returns whether the main button was clicked, and the checkbox.
func (d dialog) show() (ok, checked bool, err error) {
	if err := procTaskDialog.Find(); err != nil {
		return false, false, errors.New("this setup program isn't complete; build it with package.ps1")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var keep []*uint16
	text := func(s string) uint64 {
		if s == "" {
			return 0
		}
		p, _ := windows.UTF16PtrFromString(s)
		keep = append(keep, p)
		return uint64(uintptr(unsafe.Pointer(p)))
	}
	const (
		cancellable, verificationChecked, marquee, sizeToContent = 0x8, 0x100, 0x400, 0x1000000
		commonCancel, commonClose                                = 0x8, 0x20
		warningIcon                                              = 0xFFFF
	)
	flags, common := uint32(sizeToContent|cancellable), uint32(commonClose)
	if d.checked {
		flags |= verificationChecked
	}
	if d.work != nil {
		flags = sizeToContent | marquee
	}
	// TASKDIALOGCONFIG has no gaps between its fields, unlike a Go struct.
	le := binary.LittleEndian
	button := make([]byte, 12)
	buttons, count := uint64(0), uint32(0)
	if d.button != "" {
		common = commonCancel
		le.PutUint32(button, idGo)
		le.PutUint64(button[4:], text(d.button))
		buttons, count = uint64(uintptr(unsafe.Pointer(&button[0]))), 1
	}
	icon, self := uint64(1), windows.Handle(0) // Fingertip's own, from cmd/pack
	windows.GetModuleHandleEx(0, nil, &self)
	if d.warn {
		icon, self = warningIcon, 0
	}
	c := make([]byte, 0, 160)
	u32 := func(v uint32) { c = le.AppendUint32(c, v) }
	u64 := func(v uint64) { c = le.AppendUint64(c, v) }
	u32(160)
	u64(0) // parent
	u64(uint64(self))
	u32(flags)
	u32(common)
	u64(text("Fingertip"))
	u64(icon)
	u64(text(d.title))
	u64(text(d.text))
	u32(count)
	u64(buttons)
	u32(0) // default button: the first
	u32(0) // radio buttons
	u64(0)
	u32(0)
	u64(text(d.check))
	u64(0) // expandable text
	u64(0)
	u64(0)
	u64(0) // foot icon
	u64(text(d.foot))
	u64(uint64(onDialog))
	u64(0)
	u32(0) // width
	working = d.work
	finished.Store(false)
	var pressed, ticked int32
	r, _, _ := procTaskDialog.Call(uintptr(unsafe.Pointer(&c[0])), uintptr(unsafe.Pointer(&pressed)), 0, uintptr(unsafe.Pointer(&ticked)))
	runtime.KeepAlive(keep)
	runtime.KeepAlive(button)
	if int32(r) < 0 {
		return false, false, errors.New("Windows didn't show the dialog")
	}
	return pressed == idGo, ticked != 0, nil
}
