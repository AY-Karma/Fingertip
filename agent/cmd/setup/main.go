// setup is the one file people download. It holds Fingertip and FFmpeg, and
// installs them for the current user, without an administrator. Built without
// those files inside, it is the uninstaller.
//
// It is this small program, rather than one made with an installer toolkit,
// because the build then needs nothing but Go, and Windows itself unpacks the
// files (see internal/payload).
package main

import (
	"flag"
	"fmt"
	"os"
	"unsafe"

	"fingertip/internal/autostart"
	"fingertip/internal/firewall"

	"golang.org/x/sys/windows"
)

var version = "dev" // set by package.ps1

var (
	flagQuiet  = flag.Bool("quiet", false, "no questions")
	flagAlways = flag.Bool("always-ready", true, "with -quiet: start Fingertip when you sign in")
	flagPhones = flag.Bool("forget-phones", false, "with -quiet, when uninstalling: also delete paired phones and the certificate")
	flagTest   = flag.String("test-root", "", "install into this folder instead, without touching anything else on the PC")
)

func main() {
	flag.Parse()
	perMonitorV2 := ^uintptr(3)
	procSetDPI.Call(perMonitorV2)
	s, err := realSetup()
	if *flagTest != "" {
		s, err = testSetup(*flagTest), nil
	}
	if err == nil {
		if len(box) == 0 {
			err = remove(s)
		} else {
			err = add(s)
		}
	}
	if err != nil {
		fail(err)
	}
}

func given(name string) (yes bool) {
	flag.Visit(func(f *flag.Flag) { yes = yes || f.Name == name })
	return yes
}

func fail(err error) {
	if *flagQuiet {
		fmt.Fprintln(os.Stderr, err)
	} else if _, _, e := (dialog{title: "That didn't work", text: err.Error(), warn: true}).show(); e != nil {
		t, _ := windows.UTF16PtrFromString(err.Error())
		title, _ := windows.UTF16PtrFromString("Fingertip")
		procMessageBox.Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(title)), 0x30)
	}
	os.Exit(1)
}

// busy runs f behind a dialog with a moving bar.
func busy(title string, f func() error) (err error) {
	if *flagQuiet {
		return f()
	}
	if _, _, e := (dialog{title: title, work: func() { err = f() }}).show(); e != nil {
		return e
	}
	return err
}

func add(s *setup) error {
	always := *flagAlways
	if s.installed() && *flagTest == "" && !given("always-ready") { // an update keeps what the switch says
		always = autostart.Task{Name: "Fingertip"}.Get(s.app()).On()
	}
	other := ""
	if *flagTest == "" {
		other = s.otherCopy()
	}
	if !*flagQuiet {
		d := dialog{title: "Install Fingertip", button: "Install", check: "Always ready: start Fingertip when I sign in", checked: always,
			text: "Use this PC from your phone, over your own Wi-Fi.\n\nNext, a window with a code for your phone opens. No phone can connect until you allow it at this PC.",
			foot: "Only for you, no administrator needed. You can change “Always ready” later in Fingertip."}
		if s.installed() {
			d.title, d.button = "Update Fingertip", "Update"
			d.text = "Your paired phones and settings stay."
		}
		if other != "" {
			d.text += "\n\nAnother copy of Fingertip is running from " + other + ". Setup stops it, so that this one can take over."
		}
		ok, checked, err := d.show()
		if err != nil || !ok {
			return err
		}
		always = checked
	}
	err := busy("Installing Fingertip…", func() error {
		if other != "" {
			if err := stopCopies(other); err != nil {
				return fmt.Errorf("the copy in %s didn't stop: %w", other, err)
			}
		}
		return s.install(box, always)
	})
	if err != nil {
		return err
	}
	return s.sys.start(s.launcher(), s.app())
}

func remove(s *setup) error {
	forget := *flagPhones
	rules := false
	if *flagTest == "" {
		if st, err := firewall.Read(); err == nil {
			rules = st.Mentions(s.app())
		}
	}
	if !*flagQuiet {
		d := dialog{title: "Uninstall Fingertip?", button: "Uninstall", check: "Also forget paired phones and this PC's certificate",
			text: "Phones can't connect to this PC any more. “Always ready” is removed too."}
		if rules {
			d.text += "\n\nAt the end, Windows asks for permission to remove Fingertip's firewall rules."
		}
		ok, checked, err := d.show()
		if err != nil || !ok {
			return err
		}
		forget = checked
	}
	if err := busy("Removing Fingertip…", func() error { return s.uninstall(forget) }); err != nil {
		return err
	}
	if rules && !*flagQuiet { // without the program they allow nothing, so No is fine too
		if cmd, err := firewall.RemoveCommand(firewall.Netsh(), s.app()); err == nil {
			firewall.RunAsAdmin(cmd)
		}
	}
	if !*flagQuiet {
		dialog{title: "Fingertip is gone", text: "On your phone, delete the icon. On an iPhone, also remove the certificate: Settings → General → VPN & Device Management."}.show()
	}
	return nil
}
