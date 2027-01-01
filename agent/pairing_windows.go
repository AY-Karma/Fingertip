package main

import (
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procMessageBoxTimeout = user32.NewProc("MessageBoxTimeoutW")

// askAtPC shows a question on the PC and waits up to 2 minutes for the answer.
// "No" is the default button, so an Enter meant for something else allows nothing.
func askAtPC(name, addr, code string) bool {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	text, _ := windows.UTF16PtrFromString(fmt.Sprintf(
		"A device wants to use this PC for the next 14 days.\n\nCode on the device:  %s\nDevice:  %s (%s)\n\n"+
			"It will see your screen and use your mouse, keyboard and clipboard. "+
			"Allow it only if it's yours and shows this same code.\n\nAllow it?", code, name, addr))
	title, _ := windows.UTF16PtrFromString("Fingertip")
	const yesNo, warning, defaultNo, foreground, topmost, idYes = 0x4, 0x30, 0x100, 0x10000, 0x40000, 6
	r, _, _ := procMessageBoxTimeout.Call(0, uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(title)),
		yesNo|warning|defaultNo|foreground|topmost, 0, 120_000)
	return r == idYes
}

// protect encrypts b so that only this Windows user can read it.
func protect(b []byte) ([]byte, error) { return dpapi(b, true) }

func unprotect(b []byte) ([]byte, error) { return dpapi(b, false) }

func dpapi(b []byte, encrypt bool) ([]byte, error) {
	if len(b) == 0 {
		return nil, windows.ERROR_INVALID_DATA
	}
	in := windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
	var out windows.DataBlob
	var err error
	if encrypt {
		err = windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}
