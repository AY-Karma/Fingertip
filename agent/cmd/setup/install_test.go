package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"fingertip/internal/payload"
)

func TestMain(m *testing.M) {
	if os.Getenv("FINGERTIP_TEST_SLEEP") != "" {
		time.Sleep(30 * time.Second)
		return
	}
	os.Exit(m.Run())
}

// fakeSetup installs into a temporary folder. Nothing outside it is touched, and
// calls says what would have happened to Windows.
func fakeSetup(t *testing.T) (*setup, *[]string) {
	root, calls := t.TempDir(), new([]string)
	note := func(s string) error { *calls = append(*calls, s); return nil }
	s := &setup{dir: filepath.Join(root, "Zoë & co", "Fingertip"), link: filepath.Join(root, "Fingertip.lnk"), data: filepath.Join(root, "data"), sleep: func(time.Duration) {}}
	s.sys = system{
		stop: func(dir string) error { return note("stop") },
		shortcut: func(link, target, args, icon, about string) error {
			os.WriteFile(link, []byte(target+" "+args), 0o644)
			return note("shortcut")
		},
		register:   func(string, int64) error { return note("register") },
		unregister: func() error { return note("unregister") },
		autostart: func(_, _ string, on bool) error {
			return note(map[bool]string{true: "always on", false: "always off"}[on])
		},
		forget: func(string) error { return note("forget") },
		start:  func(string, string) error { return note("start") },
		leave:  func(path string) error { os.Remove(path); return nil },
	}
	os.MkdirAll(s.data, 0o755)
	os.WriteFile(filepath.Join(s.data, "devices.json"), []byte("phones"), 0o600)
	return s, calls
}

func boxOf(t *testing.T, version string) []byte {
	t.Helper()
	var files []payload.File
	for _, n := range []string{appExe, launcherExe, "ffmpeg.exe", "FFmpeg-license.txt", "Licenses.txt", uninstallExe} {
		files = append(files, payload.File{Name: n, Data: []byte(n + " " + version)})
	}
	b, err := payload.Pack(files, "")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (s *setup) files() (out []string) {
	es, _ := os.ReadDir(s.dir)
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInstallUpdateUninstall(t *testing.T) {
	s, calls := fakeSetup(t)
	if err := s.install(boxOf(t, "1"), true); err != nil {
		t.Fatal(err)
	}
	if want := []string{"stop", "stop", "shortcut", "register", "always on"}; !slices.Equal(*calls, want) {
		t.Errorf("%q", *calls)
	}
	if len(s.files()) != 6 || !strings.HasSuffix(read(t, s.link), `fingertip.exe" -background -window`) {
		t.Errorf("%q, link %q", s.files(), read(t, s.link))
	}

	// An update over a program that runs: this test, copied, stands in for it.
	self, _ := os.Executable()
	b, _ := os.ReadFile(self)
	os.WriteFile(s.app(), b, 0o755)
	busy := exec.Command(s.app())
	busy.Env = append(os.Environ(), "FINGERTIP_TEST_SLEEP=1")
	if err := busy.Start(); err != nil {
		t.Fatal(err)
	}
	if n := len(copies(within(s.dir))); n != 1 {
		t.Errorf("%d copies found running", n)
	}
	if err := s.install(boxOf(t, "2"), false); err != nil {
		t.Fatal(err)
	}
	if err := stopCopies(s.dir); err != nil { // the real one: it has no window, so it's ended
		t.Error(err)
	}
	busy.Wait()
	if got := read(t, s.app()); got != appExe+" 2" {
		t.Errorf("after the update: %q", got)
	}
	if read(t, filepath.Join(s.data, "devices.json")) != "phones" || !slices.Contains(*calls, "always off") {
		t.Errorf("the update lost something: %q", *calls)
	}
	s.sweep()
	if len(s.files()) != 6 {
		t.Errorf("left behind: %q", s.files())
	}

	*calls = nil
	os.WriteFile(filepath.Join(s.dir, "my notes.txt"), []byte("mine"), 0o644)
	if err := s.uninstall(false); err != nil {
		t.Fatal(err)
	}
	if want := []string{"forget", "stop", "unregister"}; !slices.Equal(*calls, want) {
		t.Errorf("%q", *calls)
	}
	if got := s.files(); !slices.Equal(got, []string{"my notes.txt"}) {
		t.Errorf("left: %q", got)
	}
	if _, err := os.Stat(s.link); err == nil {
		t.Error("the Start menu entry is still there")
	}
	if read(t, filepath.Join(s.data, "devices.json")) != "phones" {
		t.Error("phones were forgotten without asking")
	}
	if err := s.uninstall(true); err != nil { // a second time is fine, now with the phones
		t.Fatal(err)
	}
	if _, err := os.Stat(s.data); err == nil {
		t.Error("the phones are still there")
	}
}

// Whatever goes wrong, the version that was there must still be whole.
func TestFailedUpdateKeepsTheOldVersion(t *testing.T) {
	check := func(name string, s *setup, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s: no error", name)
		}
		for _, n := range []string{appExe, launcherExe, "ffmpeg.exe", uninstallExe} {
			if got := read(t, filepath.Join(s.dir, n)); got != n+" 1" {
				t.Errorf("%s: %s is %q", name, n, got)
			}
		}
		if len(s.files()) != 6 {
			t.Errorf("%s: left behind %q", name, s.files())
		}
	}
	start := func() *setup {
		s, _ := fakeSetup(t)
		if err := s.install(boxOf(t, "1"), true); err != nil {
			t.Fatal(err)
		}
		return s
	}

	s := start()
	bad := boxOf(t, "2")
	bad[len(bad)-3] ^= 0xff // in the last file
	check("damaged download", s, s.install(bad, true))

	s = start()
	s.sys.stop = func(string) error { return errors.New("no") }
	check("it won't stop", s, s.install(boxOf(t, "2"), true))

	s = start()
	var names []string
	for _, n := range []string{appExe, launcherExe, "ffmpeg.exe"} { // the last one is missing
		names = append(names, n)
		if n != "ffmpeg.exe" {
			os.WriteFile(filepath.Join(s.dir, n+".new"), []byte("2"), 0o644)
		}
	}
	err := s.swap(names)
	s.sweep()
	check("stopped halfway", s, err)
}

func TestUninstallStopsBeforeItDeletes(t *testing.T) {
	s, calls := fakeSetup(t)
	if err := s.install(boxOf(t, "1"), true); err != nil {
		t.Fatal(err)
	}
	*calls = nil
	s.sys.stop = func(string) error { return errors.New("no") }
	if s.uninstall(true) == nil || len(s.files()) != 6 || slices.Contains(*calls, "unregister") {
		t.Errorf("%q %q", s.files(), *calls)
	}
}

func TestShortcut(t *testing.T) {
	link := filepath.Join(t.TempDir(), "Zoë.lnk")
	if err := makeShortcut(link, `C:\Windows\System32\notepad.exe`, `"C:\a b\x.exe" -background -window`, `C:\Windows\System32\notepad.exe`, "about"); err != nil {
		t.Fatal(err)
	}
	if b := strings.ReplaceAll(read(t, link), "\x00", ""); !strings.Contains(b, `x.exe" -background -window`) {
		t.Error("the options aren't in the shortcut")
	}
}

func TestOnlyItsOwnFolder(t *testing.T) {
	in := within(`C:\Users\me\Programs\Fingertip`)
	for path, want := range map[string]bool{
		`c:\users\me\programs\fingertip\fingertip.exe`:   true,
		`C:\Users\me\Programs\Fingertip2\fingertip.exe`:  false,
		`C:\Users\me\Code\Fingertip\agent\fingertip.exe`: false,
	} {
		if in(path) != want {
			t.Errorf("%s: %v", path, !want)
		}
	}
}
