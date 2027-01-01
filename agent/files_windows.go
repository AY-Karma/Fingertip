package main

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procDragQueryFile = shell32.NewProc("DragQueryFileW")

const cfHDrop = 15

func downloadsFolder() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_Downloads, 0)
}

func freeSpace(dir string) uint64 {
	var free uint64
	if p, err := windows.UTF16PtrFromString(dir); err == nil {
		windows.GetDiskFreeSpaceEx(p, &free, nil, nil)
	}
	return free
}

// hasCopiedFiles is cheap: it doesn't open the clipboard.
func hasCopiedFiles() bool {
	r, _, _ := procIsClipboardFormatAvail.Call(cfHDrop)
	return r != 0
}

// copiedFiles lists the files and folders that were copied in Explorer.
func copiedFiles() []string {
	if !hasCopiedFiles() {
		return nil
	}
	runtime.LockOSThread() // the clipboard is opened and closed per thread
	defer runtime.UnlockOSThread()
	if !openClipboard() {
		return nil
	}
	defer procCloseClipboard.Call()
	h, _, _ := procGetClipboardData.Call(cfHDrop)
	if h == 0 {
		return nil
	}
	return dropNames(h)
}

// dropNames reads the paths in a list of dropped or copied files.
func dropNames(h uintptr) []string {
	n, _, _ := procDragQueryFile.Call(h, 0xFFFFFFFF, 0, 0)
	var out []string
	for i := range min(n, 10*maxCopied) {
		size, _, _ := procDragQueryFile.Call(h, i, 0, 0)
		buf := make([]uint16, size+1)
		if r, _, _ := procDragQueryFile.Call(h, i, uintptr(unsafe.Pointer(&buf[0])), size+1); r != 0 {
			out = append(out, windows.UTF16ToString(buf))
		}
	}
	return out
}
