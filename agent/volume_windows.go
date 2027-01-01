package main

// The PC's master volume, for the phone's volume slider. It talks to the same
// Windows control (Core Audio) as the slider in the taskbar.

import (
	"fmt"
	"math"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ole32                = windows.NewLazySystemDLL("ole32.dll")
	procCoCreateInstance = ole32.NewProc("CoCreateInstance")

	clsidDeviceEnumerator = windows.GUID{Data1: 0xBCDE0395, Data2: 0xE52F, Data3: 0x467C, Data4: [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidDeviceEnumerator   = windows.GUID{Data1: 0xA95664D2, Data2: 0x9614, Data3: 0x4F35, Data4: [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidEndpointVolume     = windows.GUID{Data1: 0x5CDF2C82, Data2: 0x841E, Data3: 0x4546, Data4: [8]byte{0x97, 0x22, 0x0C, 0xF7, 0x40, 0x78, 0x22, 0x9A}}
)

// Method positions in the COM interfaces' tables.
const (
	comRelease           = 2
	enumGetDefaultDevice = 4
	deviceActivate       = 3
	volSetScalar         = 7
	volGetScalar         = 9
	volSetMute           = 14
	volGetMute           = 15

	clsctxAll = 0x17
)

type comObject struct{ vtbl *[16]uintptr }

// call's pragma keeps what args point to in place while Windows writes there: Go
// may move a stack.
//
//go:uintptrescapes
func (o *comObject) call(method int, args ...uintptr) error {
	r, _, _ := syscall.SyscallN(o.vtbl[method], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return hresult(r)
}

func (o *comObject) release() { syscall.SyscallN(o.vtbl[comRelease], uintptr(unsafe.Pointer(o))) }

func hresult(r uintptr) error {
	if int32(r) < 0 {
		return fmt.Errorf("HRESULT 0x%08x", uint32(r))
	}
	return nil
}

// changeVolume sets the volume (0..1) and mute where given, and returns both
// as they are afterwards. It looks up the default output each time, so it
// follows a switch to headphones.
func changeVolume(set *float64, mute *bool) (level float64, muted bool, err error) {
	runtime.LockOSThread() // COM is set up per thread
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err == nil || err == syscall.Errno(windows.S_FALSE) {
		defer windows.CoUninitialize()
	}

	var enum, dev, vol *comObject
	r, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidDeviceEnumerator)), uintptr(unsafe.Pointer(&enum)))
	if err := hresult(r); err != nil {
		return 0, false, fmt.Errorf("audio devices: %w", err)
	}
	defer enum.release()
	if err := enum.call(enumGetDefaultDevice, 0, 0, uintptr(unsafe.Pointer(&dev))); err != nil { // playback, console
		return 0, false, fmt.Errorf("no sound output: %w", err)
	}
	defer dev.release()
	if err := dev.call(deviceActivate, uintptr(unsafe.Pointer(&iidEndpointVolume)), clsctxAll, 0, uintptr(unsafe.Pointer(&vol))); err != nil {
		return 0, false, fmt.Errorf("volume control: %w", err)
	}
	defer vol.release()

	if set != nil {
		v := float32(math.Min(1, math.Max(0, *set)))
		if err := vol.call(volSetScalar, uintptr(math.Float32bits(v)), 0); err != nil {
			return 0, false, fmt.Errorf("set volume: %w", err)
		}
	}
	if mute != nil {
		b := uintptr(0)
		if *mute {
			b = 1
		}
		if err := vol.call(volSetMute, b, 0); err != nil {
			return 0, false, fmt.Errorf("set mute: %w", err)
		}
	}
	var l float32
	var m int32
	if err := vol.call(volGetScalar, uintptr(unsafe.Pointer(&l))); err != nil {
		return 0, false, fmt.Errorf("read volume: %w", err)
	}
	if err := vol.call(volGetMute, uintptr(unsafe.Pointer(&m))); err != nil {
		return 0, false, fmt.Errorf("read mute: %w", err)
	}
	return float64(l), m != 0, nil
}
