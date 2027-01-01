package autostart

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const exe = `C:\Users\Zoë & co\Programs\Fingertip\fingertip.exe`
const launcher = `C:\Users\Zoë & co\Programs\Fingertip\fingertip-hidden.exe`

// fake keeps the tests away from the real task scheduler.
func fake(t *testing.T) (dir string, calls *[]string) {
	dir, calls = t.TempDir(), new([]string)
	oldRun, oldDir := schtasks, tasksDir
	t.Cleanup(func() { schtasks, tasksDir = oldRun, oldDir })
	tasksDir = func() string { return dir }
	schtasks = func(args ...string) error {
		*calls = append(*calls, strings.Join(args, " "))
		if args[0] == "/Create" { // as Windows does: the XML becomes the task's file
			b, err := os.ReadFile(args[4])
			if err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dir, args[2]), b, 0o600)
		}
		return nil
	}
	return dir, calls
}

func TestXML(t *testing.T) {
	text := XML("S-1-5-21-1", launcher, exe, time.Now())
	if err := xml.Unmarshal([]byte(strings.SplitN(text, "?>", 2)[1]), new(struct{})); err != nil {
		t.Fatal(err)
	}
	s := parse(encode(text), exe)
	if !s.On() || s.Command != `"`+launcher+`" "`+exe+`" -background` {
		t.Errorf("%+v", s)
	}
	if s := parse(encode(text), `C:\elsewhere\fingertip.exe`); s.Ours || s.On() {
		t.Errorf("another copy's task counts as ours: %+v", s)
	}
}

// Turning it off and on again must keep the options run.ps1 put in the task.
func TestSwitch(t *testing.T) {
	dir, calls := fake(t)
	hidden := filepath.Join(dir, "hidden.exe")
	os.WriteFile(hidden, nil, 0o600)
	task := Task{"FingertipTest"}
	if s := task.Get(exe); s.Exists || s.On() {
		t.Fatalf("%+v", s)
	}
	if err := task.On(hidden, exe); err != nil || !task.Get(exe).On() {
		t.Fatalf("%v %+v", err, task.Get(exe))
	}
	file := filepath.Join(dir, "FingertipTest")
	b, _ := os.ReadFile(file)
	os.WriteFile(file, encode(strings.Replace(strings.Replace(decode(b), "-background", "-background -bitrate 8M", 1), "<Enabled>true</Enabled>\n    <Exec", "<Enabled>false</Enabled>\n    <Exec", 1)), 0o600)
	if s := task.Get(exe); s.On() || !strings.Contains(s.Command, "8M") {
		t.Fatalf("%+v", s)
	}
	*calls = nil
	if err := task.On(hidden, exe); err != nil || len(*calls) != 1 || (*calls)[0] != "/Change /TN FingertipTest /ENABLE" {
		t.Errorf("%v %q", err, *calls)
	}
}

func TestOthersTaskIsLeftAlone(t *testing.T) {
	dir, calls := fake(t)
	os.WriteFile(filepath.Join(dir, "FingertipTest"), encode(XML("S-1", launcher, `C:\dev\fingertip.exe`, time.Now())), 0o600)
	task := Task{"FingertipTest"}
	if err := task.Off(exe); err != nil {
		t.Error(err)
	}
	if err := task.Remove(exe); err != nil {
		t.Error(err)
	}
	if len(*calls) > 0 {
		t.Errorf("it ran %q", *calls)
	}
}

func TestDamagedFile(t *testing.T) {
	for _, b := range [][]byte{nil, {0xFF}, {0xFF, 0xFE, 0x3C}, []byte("<Task><Settings>")} {
		if s := parse(b, exe); s.On() {
			t.Errorf("%q counts as on", b)
		}
	}
}
