package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"fingertip/internal/autostart"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const uninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\Fingertip`

// realSetup installs for this user only, so no administrator is needed.
func realSetup() (*setup, error) {
	local, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		return nil, err
	}
	menu, err := windows.KnownFolderPath(windows.FOLDERID_Programs, 0)
	if err != nil {
		return nil, err
	}
	task := autostart.Task{Name: "Fingertip"}
	return &setup{
		dir:   filepath.Join(local, "Programs", "Fingertip"),
		link:  filepath.Join(menu, "Fingertip.lnk"),
		data:  filepath.Join(os.Getenv("APPDATA"), "Fingertip"),
		sleep: time.Sleep,
		sys: system{
			stop:     stopCopies,
			shortcut: makeShortcut,
			register: func(dir string, bytes int64) error {
				k, _, err := registry.CreateKey(registry.CURRENT_USER, uninstallKey, registry.SET_VALUE)
				if err != nil {
					return err
				}
				defer k.Close()
				for name, v := range uninstallEntry(dir, bytes) {
					switch v := v.(type) {
					case string:
						err = k.SetStringValue(name, v)
					case uint32:
						err = k.SetDWordValue(name, v)
					}
					if err != nil {
						return err
					}
				}
				return nil
			},
			unregister: func() error {
				if err := registry.DeleteKey(registry.CURRENT_USER, uninstallKey); !errors.Is(err, fs.ErrNotExist) {
					return err
				}
				return nil
			},
			autostart: func(launcher, exe string, on bool) error {
				if on {
					return task.On(launcher, exe)
				}
				return task.Off(exe)
			},
			forget: task.Remove,
			start: func(launcher, exe string) error {
				return exec.Command(launcher, exe, "-background", "-window").Start()
			},
			leave: leave,
		},
	}, nil
}

// testSetup does everything in one folder. What would go to the registry and the
// task scheduler is written to files there, and nothing is started.
func testSetup(root string) *setup {
	os.MkdirAll(filepath.Join(root, "Start Menu"), 0o755)
	write := func(name, text string) error { return os.WriteFile(filepath.Join(root, name), []byte(text), 0o644) }
	return &setup{
		dir:   filepath.Join(root, "Programs", "Fingertip"),
		link:  filepath.Join(root, "Start Menu", "Fingertip.lnk"),
		data:  filepath.Join(root, "Roaming", "Fingertip"),
		sleep: time.Sleep,
		sys: system{
			stop:     stopCopies, // only ever stops what runs from dir
			shortcut: makeShortcut,
			register: func(dir string, bytes int64) error {
				return write("registry.txt", fmt.Sprintf("%s\n%v\n", uninstallKey, uninstallEntry(dir, bytes)))
			},
			unregister: func() error { return os.Remove(filepath.Join(root, "registry.txt")) },
			autostart: func(launcher, exe string, on bool) error {
				if !on {
					return write("task.txt", "off")
				}
				return write("task.txt", autostart.XML("S-1-test", launcher, exe, time.Now()))
			},
			forget: func(string) error { return os.Remove(filepath.Join(root, "task.txt")) },
			start:  func(launcher, exe string) error { return write("started.txt", launcher+" "+exe) },
			leave:  leave,
		},
	}
}

// uninstallEntry is what Windows Settings shows under Installed apps.
func uninstallEntry(dir string, bytes int64) map[string]any {
	un := `"` + filepath.Join(dir, uninstallExe) + `"`
	return map[string]any{
		"DisplayName":          "Fingertip",
		"DisplayVersion":       version,
		"Publisher":            "Fingertip",
		"DisplayIcon":          filepath.Join(dir, appExe),
		"InstallLocation":      dir,
		"UninstallString":      un,
		"QuietUninstallString": un + " -quiet",
		"EstimatedSize":        uint32(bytes / 1024),
		"NoModify":             uint32(1),
		"NoRepair":             uint32(1),
	}
}

type running struct {
	pid  uint32
	path string
}

// copies lists the Fingertip programs that run now, for which want is true.
func copies(want func(path string) bool) (out []running) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err := windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if !strings.HasPrefix(strings.ToLower(windows.UTF16ToString(e.ExeFile[:])), "fingertip") || e.ProcessID == windows.GetCurrentProcessId() {
			continue
		}
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, e.ProcessID)
		if err != nil {
			continue // another user's
		}
		buf := make([]uint16, windows.MAX_LONG_PATH)
		n := uint32(len(buf))
		if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) == nil {
			if p := windows.UTF16ToString(buf[:n]); want(p) {
				out = append(out, running{e.ProcessID, p})
			}
		}
		windows.CloseHandle(h)
	}
	return out
}

func within(dir string) func(string) bool {
	low := strings.ToLower(filepath.Clean(dir)) + `\`
	return func(path string) bool { return strings.HasPrefix(strings.ToLower(path), low) }
}

// otherCopy is a Fingertip that runs from somewhere else, such as the zip.
func (s *setup) otherCopy() string {
	in := within(s.dir)
	for _, r := range copies(func(p string) bool { return !in(p) && strings.EqualFold(filepath.Base(p), appExe) }) {
		return filepath.Dir(r.path)
	}
	return ""
}

var (
	user32          = windows.NewLazySystemDLL("user32.dll")
	procPostMessage = user32.NewProc("PostMessageW")
	procSendMessage = user32.NewProc("SendMessageW")
	procMessageBox  = user32.NewProc("MessageBoxW")
	procSetDPI      = user32.NewProc("SetProcessDpiAwarenessContext")
	ole32           = windows.NewLazySystemDLL("ole32.dll")
	procCoCreate    = ole32.NewProc("CoCreateInstance")
)

var (
	closePids  map[uint32]bool
	closeThose = windows.NewCallback(func(hwnd, _ uintptr) uintptr {
		var pid uint32
		windows.GetWindowThreadProcessId(windows.HWND(hwnd), &pid)
		if closePids[pid] {
			var class [64]uint16
			n, _ := windows.GetClassName(windows.HWND(hwnd), &class[0], int32(len(class)))
			if strings.HasPrefix(windows.UTF16ToString(class[:n]), "FingertipTray") {
				const wmClose = 0x10
				procPostMessage.Call(hwnd, wmClose, 0, 0)
			}
		}
		return 1
	})
)

// stopCopies asks the copies in dir to stop, so that they let go of keys the
// phone holds and take their icon away, and ends those that don't.
func stopCopies(dir string) error {
	closePids = map[uint32]bool{}
	for _, r := range copies(within(dir)) {
		closePids[r.pid] = true
	}
	if len(closePids) == 0 {
		return nil
	}
	windows.EnumWindows(closeThose, nil)
	for wait := range 80 {
		left := copies(within(dir))
		if len(left) == 0 {
			return nil
		}
		if wait >= 30 { // 3 seconds
			for _, r := range left {
				if h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, r.pid); err == nil {
					windows.TerminateProcess(h, 1)
					windows.CloseHandle(h)
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("restart the PC and try again")
}

// makeShortcut writes a .lnk file, by way of the Windows shell.
func makeShortcut(link, target, args, icon, about string) error {
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	runtime.LockOSThread() // COM is set up per thread
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err == nil || err == syscall.Errno(windows.S_FALSE) {
		defer windows.CoUninitialize()
	}
	clsid := windows.GUID{Data1: 0x00021401, Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}      // ShellLink
	iidLink := windows.GUID{Data1: 0x000214F9, Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}    // IShellLinkW
	iidPersist := windows.GUID{Data1: 0x0000010B, Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}} // IPersistFile
	const (                                                                                     // positions in the interfaces' tables
		queryInterface, release                                 = 0, 2
		setDescription, setWorkDir, setArgs, setIcon, setTarget = 7, 9, 11, 17, 20
		persistSave                                             = 6
		inProcess                                               = 1
	)
	type object struct{ vtbl *[24]uintptr }
	call := func(o *object, method int, args ...uintptr) error {
		r, _, _ := syscall.SyscallN(o.vtbl[method], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
		if int32(r) < 0 {
			return fmt.Errorf("HRESULT 0x%08x", uint32(r))
		}
		return nil
	}
	var sl, file *object
	if r, _, _ := procCoCreate.Call(uintptr(unsafe.Pointer(&clsid)), 0, inProcess, uintptr(unsafe.Pointer(&iidLink)), uintptr(unsafe.Pointer(&sl))); int32(r) < 0 {
		return fmt.Errorf("HRESULT 0x%08x", uint32(r))
	}
	defer call(sl, release)
	for _, set := range []struct {
		method int
		text   string
		more   []uintptr
	}{{setTarget, target, nil}, {setArgs, args, nil}, {setWorkDir, filepath.Dir(target), nil}, {setDescription, about, nil}, {setIcon, icon, []uintptr{0}}} {
		p, err := windows.UTF16PtrFromString(set.text)
		if err != nil {
			return err
		}
		if err := call(sl, set.method, append([]uintptr{uintptr(unsafe.Pointer(p))}, set.more...)...); err != nil {
			return err
		}
		runtime.KeepAlive(p)
	}
	if err := call(sl, queryInterface, uintptr(unsafe.Pointer(&iidPersist)), uintptr(unsafe.Pointer(&file))); err != nil {
		return err
	}
	defer call(file, release)
	p, err := windows.UTF16PtrFromString(link)
	if err != nil {
		return err
	}
	err = call(file, persistSave, uintptr(unsafe.Pointer(p)), 1)
	runtime.KeepAlive(p)
	return err
}

// leave moves the uninstaller to the temporary folder, because a program can't
// delete itself while it runs. Windows cleans that folder up in time.
func leave(path string) error {
	err := os.Rename(path, filepath.Join(os.TempDir(), fmt.Sprintf("fingertip-uninstall-%d.exe", os.Getpid())))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
