package main

import (
	"errors"
	"log"
	"runtime"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Text clipboard access through user32. Only plain text (CF_UNICODETEXT) is synced.

var (
	kernel32                    = windows.NewLazySystemDLL("kernel32.dll")
	procOpenClipboard           = user32.NewProc("OpenClipboard")
	procCloseClipboard          = user32.NewProc("CloseClipboard")
	procEmptyClipboard          = user32.NewProc("EmptyClipboard")
	procGetClipboardData        = user32.NewProc("GetClipboardData")
	procSetClipboardData        = user32.NewProc("SetClipboardData")
	procIsClipboardFormatAvail  = user32.NewProc("IsClipboardFormatAvailable")
	procGetClipboardSequenceNum = user32.NewProc("GetClipboardSequenceNumber")
	procGlobalAlloc             = kernel32.NewProc("GlobalAlloc")
	procGlobalFree              = kernel32.NewProc("GlobalFree")
	procGlobalLock              = kernel32.NewProc("GlobalLock")
	procGlobalUnlock            = kernel32.NewProc("GlobalUnlock")
	procGlobalSize              = kernel32.NewProc("GlobalSize")
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
	maxClipChars  = 200_000 // larger clipboards are not synced
)

// clipSeq changes every time anything is put on the clipboard. Reading it is
// a cheap call with no locking, so polling it costs nothing measurable.
func clipSeq() uint32 {
	r, _, _ := procGetClipboardSequenceNum.Call()
	return uint32(r)
}

// lockedMem turns the address GlobalLock returned into a pointer. It is Windows'
// memory, which Go never moves, so this is safe; the detour tells go vet so.
func lockedMem(p uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&p))
}

// openClipboard retries briefly: another app may hold the clipboard for a moment.
func openClipboard() bool {
	for i := 0; i < 10; i++ {
		if r, _, _ := procOpenClipboard.Call(0); r != 0 {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// readClipboardText returns the clipboard's text, or "" if there is none to sync.
// ok=false means another app holds the clipboard, so it's worth trying again.
func readClipboardText() (string, bool) {
	runtime.LockOSThread() // the clipboard is opened and closed per thread
	defer runtime.UnlockOSThread()
	if r, _, _ := procIsClipboardFormatAvail.Call(cfUnicodeText); r == 0 {
		return "", true
	}
	if !openClipboard() {
		return "", false
	}
	defer procCloseClipboard.Call()
	h, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return "", true
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return "", true
	}
	defer procGlobalUnlock.Call(h)
	size, _, _ := procGlobalSize.Call(h)
	n := min(int(size/2), maxClipChars+1) // the memory may be larger than the text in it
	u := unsafe.Slice((*uint16)(lockedMem(p)), n)
	for i, c := range u {
		if c == 0 {
			return string(utf16.Decode(u[:i])), true
		}
	}
	if n > maxClipChars {
		log.Printf("clipboard too large to send to the phone (over %d characters)", maxClipChars)
		return "", true
	}
	return string(utf16.Decode(u)), true
}

// writeClipboardText replaces the clipboard with s.
func writeClipboardText(s string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	u := utf16.Encode([]rune(windowsLines(s)))
	u = append(u, 0)
	h, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(len(u)*2))
	if h == 0 {
		return errors.New("GlobalAlloc failed")
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		procGlobalFree.Call(h)
		return errors.New("GlobalLock failed")
	}
	copy(unsafe.Slice((*uint16)(lockedMem(p)), len(u)), u)
	procGlobalUnlock.Call(h)
	if !openClipboard() {
		procGlobalFree.Call(h)
		return errors.New("clipboard busy")
	}
	defer procCloseClipboard.Call()
	procEmptyClipboard.Call()
	if r, _, _ := procSetClipboardData.Call(cfUnicodeText, h); r == 0 {
		procGlobalFree.Call(h) // ownership passes to Windows only on success
		return errors.New("SetClipboardData failed")
	}
	return nil
}
