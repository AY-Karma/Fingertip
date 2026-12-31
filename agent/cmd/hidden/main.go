// hidden starts the program in its arguments with no window at all and waits
// for it. Autostart uses it to run fingertip.exe:
//
//	fingertip-hidden.exe <path to fingertip.exe> -background ...
//
// It must be built with -ldflags "-H windowsgui", or it gets a console itself.
// "conhost --headless" isn't enough: that gives the program a hidden window,
// which can turn up in Alt+Tab. This is a separate program, so fingertip.exe
// still shows its QR code in a terminal and keeps its firewall permission.
package main

import (
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func main() {
	if len(os.Args) < 2 {
		os.Exit(2)
	}
	// The program ends with this one, so stopping the scheduled task stops both.
	// Children join the job by themselves.
	if job, err := windows.CreateJobObject(nil, nil); err == nil {
		info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
		windows.AssignProcessToJobObject(job, windows.CurrentProcess())
	}
	cmd := exec.Command(os.Args[1], os.Args[2:]...)
	// A console without a window. FFmpeg inherits it, so it opens none either.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	if err := cmd.Run(); err != nil {
		os.Exit(1)
	}
}
