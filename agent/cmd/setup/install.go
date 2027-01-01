package main

// Installing, updating and uninstalling. What touches Windows itself goes through
// the system struct, so tests and -test-root can run all of this in a folder.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"fingertip/internal/payload"
)

const (
	appExe       = "fingertip.exe"
	launcherExe  = "fingertip-hidden.exe"
	uninstallExe = "uninstall.exe"
)

type system struct {
	stop       func(dir string) error // ends the copies that run from dir
	shortcut   func(link, target, args, icon, about string) error
	register   func(dir string, bytes int64) error // the entry in Windows Settings
	unregister func() error
	autostart  func(launcher, exe string, on bool) error
	forget     func(exe string) error // removes autostart
	start      func(launcher, exe string) error
	leave      func(path string) error // moves the running uninstaller out of the way
}

type setup struct {
	dir   string // where Fingertip goes
	link  string // the Start menu entry
	data  string // paired phones, certificate and log
	sys   system
	sleep func(time.Duration)
}

func (s *setup) app() string      { return filepath.Join(s.dir, appExe) }
func (s *setup) launcher() string { return filepath.Join(s.dir, launcherExe) }

func (s *setup) installed() bool {
	_, err := os.Stat(s.app())
	return err == nil
}

// install puts the new files next to the old ones first, and swaps them only when
// all are there and whole. So a full disk or a damaged download leaves the version
// that was there, running. Paired phones are elsewhere and aren't touched.
func (s *setup) install(box []byte, always bool) (err error) {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	s.sweep()
	var names []string
	defer func() {
		if err != nil {
			for _, n := range names {
				os.Remove(filepath.Join(s.dir, n+".new"))
			}
		}
	}()
	err = payload.Unpack(box, func(f payload.File) error {
		names = append(names, f.Name)
		return os.WriteFile(filepath.Join(s.dir, f.Name+".new"), f.Data, 0o755)
	})
	if err != nil {
		return err
	}
	if err := s.sys.stop(s.dir); err != nil {
		return fmt.Errorf("the running Fingertip didn't stop: %w", err)
	}
	if err := s.swap(names); err != nil {
		return err
	}
	// The every-minute check may have started the old version again in between.
	if err := s.sys.stop(s.dir); err != nil {
		return fmt.Errorf("the old version is still running: %w", err)
	}
	if err := s.sys.shortcut(s.link, s.launcher(), `"`+s.app()+`" -background -window`, s.app(), "Use this PC from your phone"); err != nil {
		return fmt.Errorf("Start menu: %w", err)
	}
	if err := s.sys.register(s.dir, payload.Size(box)); err != nil {
		return fmt.Errorf("Windows Settings entry: %w", err)
	}
	if err := s.sys.autostart(s.launcher(), s.app(), always); err != nil {
		return fmt.Errorf("Fingertip is installed, but “Always ready” didn't work: %w", err)
	}
	s.sweep()
	return nil
}

// swap renames every old file away and the new one into place, or puts all back.
// Windows lets a running program be renamed, so a copy that didn't quite stop
// yet is no problem.
func (s *setup) swap(names []string) error {
	var done []string
	for _, n := range names {
		path := filepath.Join(s.dir, n)
		err := s.retry(func() error {
			os.Remove(path + ".old") // if it can't go, the rename below replaces it or fails
			if err := os.Rename(path, path+".old"); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		})
		if err == nil {
			done = append(done, n)
			err = s.retry(func() error { return os.Rename(path+".new", path) })
		}
		if err != nil {
			for _, d := range done {
				old := filepath.Join(s.dir, d)
				if _, e := os.Stat(old + ".old"); e == nil {
					os.Remove(old)
					os.Rename(old+".old", old)
				} else {
					os.Remove(old)
				}
			}
			return err
		}
	}
	return nil
}

// retry waits out a virus scanner that holds a new file for a moment.
func (s *setup) retry(f func() error) (err error) {
	for range 10 {
		if err = f(); err == nil {
			return nil
		}
		s.sleep(300 * time.Millisecond)
	}
	return err
}

// sweep deletes what an earlier setup left. Files still in use stay until next time.
func (s *setup) sweep() {
	for _, pattern := range []string{"*.old", "*.new"} {
		files, _ := filepath.Glob(filepath.Join(s.dir, pattern))
		for _, f := range files {
			os.Remove(f)
		}
	}
}

// ours is everything setup may have put in the folder. Uninstalling deletes these
// and nothing else, in case someone keeps files of their own there.
var ours = []string{appExe, launcherExe, "ffmpeg.exe", "FFmpeg-license.txt", "Licenses.txt"}

func (s *setup) uninstall(forgetPhones bool) error {
	// First what would start it again, then the program.
	var problems []string
	note := func(what string, err error) {
		if err != nil {
			problems = append(problems, what+": "+err.Error())
		}
	}
	note("always ready", s.sys.forget(s.app()))
	if err := s.sys.stop(s.dir); err != nil {
		return fmt.Errorf("the running Fingertip didn't stop: %w", err)
	}
	if err := os.Remove(s.link); !errors.Is(err, fs.ErrNotExist) {
		note("Start menu", err)
	}
	s.sweep()
	for _, n := range ours {
		path := filepath.Join(s.dir, n)
		err := s.retry(func() error {
			if err := os.Remove(path); !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		})
		note(n, err)
	}
	if forgetPhones {
		for _, n := range []string{"devices.json", "authority.json", "config.json", "agent.log", "agent.log.old"} {
			if err := os.Remove(filepath.Join(s.data, n)); !errors.Is(err, fs.ErrNotExist) {
				note(n, err)
			}
		}
		os.Remove(s.data) // only if nothing else is in there
	}
	if len(problems) > 0 { // it stays in Windows Settings, so it can be tried again
		return errors.New(strings.Join(problems, "\n"))
	}
	note(uninstallExe, s.sys.leave(filepath.Join(s.dir, uninstallExe)))
	os.Remove(s.dir)
	note("Windows Settings entry", s.sys.unregister())
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}
