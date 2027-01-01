// Package autostart is the "always ready" switch: a scheduled task of this user
// that starts Fingertip without a window after signing in, and again if it ever
// stops. It is the same task that run.ps1 makes with "fingertip autostart on".
package autostart

import (
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// Task can be changed for test runs.
type Task struct{ Name string }

type State struct {
	Exists  bool
	Enabled bool
	Ours    bool // it starts this very copy
	Command string
}

func (s State) On() bool { return s.Exists && s.Enabled && s.Ours }

var schtasks = func(args ...string) error {
	dir, _ := windows.GetSystemDirectory()
	cmd := exec.Command(filepath.Join(dir, "schtasks.exe"), args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

var tasksDir = func() string {
	dir, _ := windows.GetSystemDirectory()
	return filepath.Join(dir, "Tasks")
}

// Get reads the task's own file, which the user who made it may. It costs nothing
// and, unlike the output of schtasks, it can't garble a name with accents.
func (t Task) Get(exe string) State {
	b, err := os.ReadFile(filepath.Join(tasksDir(), t.Name))
	if err != nil {
		return State{Exists: !errors.Is(err, fs.ErrNotExist)}
	}
	return parse(b, exe)
}

func parse(b []byte, exe string) State {
	s := State{Exists: true}
	var task struct {
		Settings struct {
			Enabled *bool
		}
		Actions struct {
			Exec struct{ Command, Arguments string }
		}
	}
	text := decode(b)
	if _, rest, ok := strings.Cut(text, "?>"); ok { // it says UTF-16, which this isn't any more
		text = rest
	}
	if xml.Unmarshal([]byte(text), &task) != nil {
		return s
	}
	s.Enabled = task.Settings.Enabled == nil || *task.Settings.Enabled
	s.Command = task.Actions.Exec.Command + " " + task.Actions.Exec.Arguments
	s.Ours = strings.Contains(strings.ToLower(s.Command), `"`+strings.ToLower(exe)+`"`)
	return s
}

func decode(b []byte) string {
	if len(b) < 2 || b[0] != 0xFF || b[1] != 0xFE {
		return string(b)
	}
	u := make([]uint16, 0, len(b)/2)
	for i := 2; i+1 < len(b); i += 2 {
		u = append(u, binary.LittleEndian.Uint16(b[i:]))
	}
	return string(utf16.Decode(u))
}

func encode(s string) []byte {
	b := []byte{0xFF, 0xFE}
	for _, c := range utf16.Encode([]rune(s)) {
		b = binary.LittleEndian.AppendUint16(b, c)
	}
	return b
}

// XML describes the task. It checks every minute, so Fingertip starts within a
// minute of signing in and comes back if it stops; a check does nothing while it
// runs. A task that starts "at sign-in" would need an administrator.
// Priority 4 is normal: the default, 7, would run the screen capture below every
// other program.
func XML(user, launcher, exe string, now time.Time) string {
	esc := func(s string) string {
		var b strings.Builder
		xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	return `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>Keeps Fingertip ready so a paired phone can connect at any time.</Description>
  </RegistrationInfo>
  <Triggers>
    <TimeTrigger>
      <Repetition>
        <Interval>PT1M</Interval>
        <StopAtDurationEnd>false</StopAtDurationEnd>
      </Repetition>
      <StartBoundary>` + now.Format("2006-01-02") + `T00:00:00</StartBoundary>
      <Enabled>true</Enabled>
    </TimeTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>` + esc(user) + `</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <StartWhenAvailable>true</StartWhenAvailable>
    <Enabled>true</Enabled>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>4</Priority>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>` + esc(`"`+launcher+`"`) + `</Command>
      <Arguments>` + esc(`"`+exe+`" -background`) + `</Arguments>
    </Exec>
  </Actions>
</Task>
`
}

// On turns it on. A task that already starts this copy is only switched on again,
// so options someone added to it stay.
func (t Task) On(launcher, exe string) error {
	if s := t.Get(exe); s.Ours {
		if s.Enabled {
			return nil
		}
		return schtasks("/Change", "/TN", t.Name, "/ENABLE")
	}
	if _, err := os.Stat(launcher); err != nil {
		return err
	}
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	f, err := os.CreateTemp("", "fingertip-task-*.xml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(encode(XML(u.User.Sid.String(), launcher, exe, time.Now())))
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return schtasks("/Create", "/TN", t.Name, "/XML", f.Name(), "/F")
}

// Off keeps the task, so that turning it on again keeps its options. It leaves
// another copy's task alone.
func (t Task) Off(exe string) error {
	if !t.Get(exe).On() {
		return nil
	}
	return schtasks("/Change", "/TN", t.Name, "/DISABLE")
}

// Remove deletes the task, if it is this copy's.
func (t Task) Remove(exe string) error {
	if !t.Get(exe).Ours {
		return nil
	}
	return schtasks("/Delete", "/TN", t.Name, "/F")
}

// Run starts Fingertip through the task, so that the task knows it is running.
func (t Task) Run() error { return schtasks("/Run", "/TN", t.Name) }
