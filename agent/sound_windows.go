package main

// What the PC plays, straight from Windows ("loopback" capture), and the mute
// switch of one output device. See sound.go.
//
// Windows has two kinds. The one of an output device gives what reaches the
// speakers: nothing, while the PC is muted. The one of the programs takes their
// sound before the volume and the mute switch, so the phone can play while the PC
// is silent. That one needs Windows 10 2004.

import (
	"errors"
	"fmt"
	"log"
	"os"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	iidAudioClient   = windows.GUID{Data1: 0x1CB9AD4C, Data2: 0xDBFA, Data3: 0x4C32, Data4: [8]byte{0xB1, 0x78, 0xC2, 0xF5, 0x68, 0xA7, 0x03, 0xB2}}
	iidCaptureClient = windows.GUID{Data1: 0xC8ADBD64, Data2: 0xE71E, Data3: 0x48A0, Data4: [8]byte{0xA4, 0xDE, 0x18, 0x5C, 0x39, 0x5C, 0xD3, 0x17}}
)

// Method positions in the COM interfaces' tables.
const (
	enumGetDevice     = 5
	deviceGetID       = 5
	audioInitialize   = 3
	audioStart        = 10
	audioStop         = 11
	audioSetEvent     = 13
	audioGetService   = 14
	captureGetBuffer  = 3
	captureRelease    = 4
	captureNextPacket = 5

	streamLoopback    = 0x00020000
	streamEvent       = 0x00040000
	streamConvert     = 0x80000000 // Windows turns the device's own format into ours
	streamGoodConvert = 0x08000000
	bufferSilent      = 2
)

// waveFormat is WAVEFORMATEX: 48 kHz, stereo, 16 bit.
type waveFormat struct {
	tag, channels        uint16
	rate, bytesPerSecond uint32
	align, bits, extra   uint16
}

// withCOM runs do on a thread that COM is set up on.
func withCOM(do func(enum *comObject) error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err == nil || err == syscall.Errno(windows.S_FALSE) {
		defer windows.CoUninitialize()
	}
	var enum *comObject
	r, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidDeviceEnumerator)), uintptr(unsafe.Pointer(&enum)))
	if err := hresult(r); err != nil {
		return fmt.Errorf("audio devices: %w", err)
	}
	defer enum.release()
	return do(enum)
}

func defaultOutput(enum *comObject) (dev *comObject, id string, err error) {
	if err := enum.call(enumGetDefaultDevice, 0, 0, uintptr(unsafe.Pointer(&dev))); err != nil { // playback, console
		return nil, "", fmt.Errorf("no sound output: %w", err)
	}
	var p *uint16
	if err := dev.call(deviceGetID, uintptr(unsafe.Pointer(&p))); err != nil {
		dev.release()
		return nil, "", err
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(p))
	return dev, windows.UTF16PtrToString(p), nil
}

// muteOutput mutes or unmutes one output device. changed is false if it was that
// way already.
func muteOutput(id string, mute bool) (changed bool, err error) {
	name, err := windows.UTF16PtrFromString(id)
	if err != nil {
		return false, err
	}
	err = withCOM(func(enum *comObject) error {
		var dev, vol *comObject
		if err := enum.call(enumGetDevice, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&dev))); err != nil {
			return err
		}
		defer dev.release()
		if err := dev.call(deviceActivate, uintptr(unsafe.Pointer(&iidEndpointVolume)), clsctxAll, 0, uintptr(unsafe.Pointer(&vol))); err != nil {
			return err
		}
		defer vol.release()
		var is int32
		if err := vol.call(volGetMute, uintptr(unsafe.Pointer(&is))); err != nil || (is != 0) == mute {
			return err
		}
		changed = true
		b := uintptr(0)
		if mute {
			b = 1
		}
		return vol.call(volSetMute, b, 0)
	})
	return changed, err
}

var errOutputChanged = errors.New("the PC plays through another device now")

// captureSound hands over what the PC plays until stop closes or the output
// device changes. Windows wakes it only when there is something, so a silent PC
// costs nothing. got may be called with nil: nothing has played for a moment.
// opened is called once, with the id of the device that can be muted without
// muting what is captured, or "".
func captureSound(stop <-chan struct{}, opened func(id string), got func(pcm []byte)) error {
	return withCOM(func(enum *comObject) error {
		dev, id, err := defaultOutput(enum)
		if err != nil {
			return err
		}
		defer dev.release()
		var capture *comObject
		client, err := programsSound()
		mutable := id
		if err != nil {
			log.Printf("sound: the PC can't be silent while the phone plays: %v", err)
			mutable = ""
			if err := dev.call(deviceActivate, uintptr(unsafe.Pointer(&iidAudioClient)), clsctxAll, 0, uintptr(unsafe.Pointer(&client))); err != nil {
				return fmt.Errorf("sound output: %w", err)
			}
		}
		defer client.release()
		f := waveFormat{tag: 1, channels: 2, rate: soundRate, bytesPerSecond: soundRate * soundAlign, align: soundAlign, bits: 16}
		const buffer = 2_000_000 // 0.2 s, in 100 ns
		if err := client.call(audioInitialize, 0, streamLoopback|streamEvent|streamConvert|streamGoodConvert, buffer, 0, uintptr(unsafe.Pointer(&f)), 0); err != nil {
			return fmt.Errorf("can't listen to the sound output: %w", err)
		}
		event, err := windows.CreateEvent(nil, 0, 0, nil)
		if err != nil {
			return err
		}
		defer windows.CloseHandle(event)
		if err := client.call(audioSetEvent, uintptr(event)); err != nil {
			return err
		}
		if err := client.call(audioGetService, uintptr(unsafe.Pointer(&iidCaptureClient)), uintptr(unsafe.Pointer(&capture))); err != nil {
			return err
		}
		defer capture.release()
		if err := client.call(audioStart); err != nil {
			return err
		}
		defer client.call(audioStop)
		opened(mutable)

		checked, playing := time.Now(), false
		var zeros []byte
		var n, flags uint32
		var data unsafe.Pointer
		for {
			wait := uint32(500)
			if playing {
				wait = 50
			}
			woke, _ := windows.WaitForSingleObject(event, wait)
			select {
			case <-stop:
				return nil
			default:
			}
			for {
				if err := capture.call(captureNextPacket, uintptr(unsafe.Pointer(&n))); err != nil {
					return errOutputChanged // unplugged, or its format was changed
				}
				if n == 0 {
					break
				}
				if err := capture.call(captureGetBuffer, uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&flags)), 0, 0); err != nil {
					return errOutputChanged
				}
				size := int(n) * soundAlign
				if flags&bufferSilent != 0 {
					if len(zeros) < size {
						zeros = make([]byte, size)
					}
					got(zeros[:size])
				} else {
					got(unsafe.Slice((*byte)(data), size))
				}
				playing = true
				if err := capture.call(captureRelease, uintptr(n)); err != nil {
					return errOutputChanged
				}
			}
			if playing && woke == uint32(windows.WAIT_TIMEOUT) {
				playing = false
				got(nil)
			}
			if time.Since(checked) > 2*time.Second { // headphones plugged in, for example
				checked = time.Now()
				d, now, err := defaultOutput(enum)
				if err != nil {
					return errOutputChanged
				}
				d.release()
				if now != id {
					return errOutputChanged
				}
			}
		}
	})
}

var (
	procActivateAudio = windows.NewLazySystemDLL("mmdevapi.dll").NewProc("ActivateAudioInterfaceAsync")

	iidUnknown   = windows.GUID{Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidActivated = windows.GUID{Data1: 0x41D949AB, Data2: 0x9862, Data3: 0x444A, Data4: [8]byte{0x80, 0xF6, 0xC2, 0x61, 0x33, 0x4D, 0xA5, 0xEB}}
	iidAgile     = windows.GUID{Data1: 0x94EA2B94, Data2: 0xE9CC, Data3: 0x49E0, Data4: [8]byte{0xC0, 0xFF, 0xEE, 0x64, 0xCA, 0x8F, 0x5B, 0x90}}
)

// activated is the COM object that Windows tells when the capture is there. There
// is one for good, so that a late call never finds it gone.
var activated struct {
	obj struct{ vtbl *[4]uintptr }
	mu  sync.Mutex // one at a time
	on  windows.Handle
}

var makeActivated = sync.OnceValue(func() error {
	const noInterface = 0x80004002
	one := syscall.NewCallback(func(uintptr) uintptr { return 1 })
	activated.obj.vtbl = &[4]uintptr{
		syscall.NewCallback(func(this uintptr, iid *windows.GUID, out *uintptr) uintptr {
			if *iid != iidUnknown && *iid != iidActivated && *iid != iidAgile {
				*out = 0
				return noInterface
			}
			*out = this
			return 0
		}), one, one,
		syscall.NewCallback(func(_, _ uintptr) uintptr {
			windows.SetEvent(activated.on)
			return 0
		}),
	}
	var err error
	activated.on, err = windows.CreateEvent(nil, 0, 0, nil)
	return err
})

// programsSound opens the capture of all programs except Fingertip.
func programsSound() (client *comObject, err error) {
	if err := procActivateAudio.Find(); err != nil {
		return nil, err
	}
	activated.mu.Lock()
	defer activated.mu.Unlock()
	if err := makeActivated(); err != nil {
		return nil, err
	}
	windows.ResetEvent(activated.on)
	params := struct{ kind, process, exclude uint32 }{1, uint32(os.Getpid()), 1}
	blob := struct { // PROPVARIANT
		kind uint64
		size uint64
		data unsafe.Pointer
	}{65, uint64(unsafe.Sizeof(params)), unsafe.Pointer(&params)}
	name, _ := windows.UTF16PtrFromString(`VAD\Process_Loopback`)
	var op *comObject
	r, _, _ := procActivateAudio.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&iidAudioClient)), uintptr(unsafe.Pointer(&blob)),
		uintptr(unsafe.Pointer(&activated.obj)), uintptr(unsafe.Pointer(&op)))
	if err := hresult(r); err != nil {
		return nil, err
	}
	defer op.release()
	if w, _ := windows.WaitForSingleObject(activated.on, 3000); w != windows.WAIT_OBJECT_0 {
		return nil, errors.New("Windows doesn't answer")
	}
	var result uint32
	const getResult = 3
	if err := op.call(getResult, uintptr(unsafe.Pointer(&result)), uintptr(unsafe.Pointer(&client))); err != nil {
		return nil, err
	}
	return client, hresult(uintptr(result))
}
