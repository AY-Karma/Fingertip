package main

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"fingertip/internal/firewall"

	"golang.org/x/sys/windows"
)

// TestWindowPictures shows the window for a moment in several states and saves
// pictures of it: FINGERTIP_PICTURES=<folder> go test -run WindowPictures
// Nothing in it is clicked, and it starts no server.
func TestWindowPictures(t *testing.T) {
	dir := os.Getenv("FINGERTIP_PICTURES")
	if dir == "" {
		t.Skip("set FINGERTIP_PICTURES to a folder")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	initDPI()
	base := facts{Network: true, NetworkName: "Home", Kind: firewall.Private}
	model := func(f facts, phone string, phones ...uiPhone) uiModel {
		p := findProblems(f)
		f.Paired = max(f.Paired, len(phones))
		return uiModel{Head: makeHeadline(f, p, false, phone), URL: "http://192.168.1.15:8080", Network: f.NetworkName, Problems: p, Always: true, Phones: phones}
	}
	closed, busy, vpn, on := base, base, base, base
	closed.Kind, closed.Firewall = firewall.Public, firewall.Closed
	busy.TakenPort, busy.TakenBy, busy.NoEncoder = 8443, "node.exe", true
	vpn.VPN, vpn.Stranger = "NordLynx", time.Now()
	on.Connected = true
	none := facts{}
	offline := model(none, "")
	offline.URL, offline.Always = "", false
	awayOn := model(on, "iPhone", uiPhone{"iPhone", "Connected now", "a"})
	awayOn.Away = awayStatus{On: true, State: "ready", Text: awayTexts["ready"], URL: "https://my-pc.tail1234.ts.net"}
	old := uiPhone{"Android phone", "Paired 28 Dec, asks again on 11 Jan", "b"}
	for name, m := range map[string]uiModel{
		"1-ready":     model(base, ""),
		"2-connected": model(on, "iPhone", uiPhone{"iPhone", "Connected now", "a"}, old),
		"3-firewall":  model(closed, ""),
		"4-two":       model(busy, "", old),
		"5-tips":      model(vpn, "", old),
		"6-offline":   offline,
		"7-away":      awayOn,
	} {
		w := newWindow(func() {})
		if w == nil {
			t.Fatal("no window")
		}
		w.apply(m)
		w.center()
		procShowWindow.Call(w.hwnd, windows.SW_SHOWNOACTIVATE)
		pump(400 * time.Millisecond)
		save(t, w.hwnd, filepath.Join(dir, name+".png"))
		procDestroyWindow.Call(w.hwnd)
		pump(50 * time.Millisecond)
	}
}

func pump(d time.Duration) {
	peek, dispatch := user32.NewProc("PeekMessageW"), procDispatchMessage
	var m [64]byte
	for end := time.Now().Add(d); time.Now().Before(end); {
		if r, _, _ := peek.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1); r != 0 {
			dispatch.Call(uintptr(unsafe.Pointer(&m)))
		} else {
			time.Sleep(5 * time.Millisecond)
		}
	}
}

func save(t *testing.T, hwnd uintptr, path string) {
	var r rect
	procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	wd, h := r.right-r.left, r.bottom-r.top
	screen, _, _ := procGetDC.Call(0)
	defer procReleaseDC.Call(0, screen)
	dc, _, _ := procCreateCompatDC.Call(screen)
	defer procDeleteDC.Call(dc)
	info := struct { // BITMAPINFOHEADER
		size          uint32
		w, h          int32
		planes, bits  uint16
		rest          [6]uint32
		paletteUnused uint32
	}{size: 40, w: wd, h: -h, planes: 1, bits: 32}
	var bits unsafe.Pointer
	bmp, _, _ := gdi32.NewProc("CreateDIBSection").Call(screen, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 {
		t.Fatal("no bitmap")
	}
	defer procDeleteObject.Call(bmp)
	procSelectObject.Call(dc, bmp)
	const fullContent = 2
	user32.NewProc("PrintWindow").Call(hwnd, dc, fullContent)
	src := unsafe.Slice((*byte)(bits), wd*h*4)
	img := image.NewRGBA(image.Rect(0, 0, int(wd), int(h)))
	for i := 0; i < len(src); i += 4 {
		img.Set(i/4%int(wd), i/4/int(wd), color.RGBA{src[i+2], src[i+1], src[i], 255})
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	png.Encode(f, img)
}
