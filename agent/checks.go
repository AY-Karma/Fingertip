package main

// The connection check: what is wrong, in plain words, with one thing to do
// about each. This file only decides. facts_windows.go looks things up, without
// changing anything.

import (
	"fmt"
	"strings"
	"time"

	"fingertip/internal/firewall"
)

// facts is what the check knows about this PC. Every "unknown" is the zero value
// and raises no alarm: a wrong warning is worse than none.
type facts struct {
	Network     bool             // the PC has an address on a local network
	NetworkName string           // what Windows calls it, usually the Wi-Fi's name
	Kind        firewall.Profile // "" when unknown
	Firewall    firewall.Verdict
	TakenPort   int    // a port Fingertip needs that something else has; 0: none
	TakenBy     string // that program, "" when unknown
	NoFFmpeg    bool
	NoEncoder   bool
	LockedOut   time.Time // a phone tried while the PC was locked
	Stranger    time.Time // a device from another network tried
	VPN         string    // the VPN that the PC's internet traffic goes through

	Connected bool      // a phone is, right now
	Paired    int       // phones that may connect
	Reached   time.Time // a phone opened a page
	Waiting   time.Duration
}

type action int

const (
	actNone     action = iota
	actFirewall        // ask Windows for permission
	actRetry           // look again now
	actOpen            // open the settings page in arg
	actGotIt           // hide it
)

type problem struct {
	ID     string
	Title  string
	Text   string
	Button string
	Do     action
	Arg    string
	Tip    bool // may be nothing; doesn't make the status a warning
}

// findProblems lists what stands in the way, the most basic first.
func findProblems(f facts) (out []problem) {
	add := func(p problem) { out = append(out, p) }
	name := func(fallback string) string {
		if f.NetworkName == "" {
			return fallback
		}
		return "“" + f.NetworkName + "”"
	}
	if !f.Network {
		add(problem{ID: "network", Title: "This PC isn't on a network",
			Text:   "Connect it to the same Wi-Fi as your phone, or to your router with a cable.",
			Button: "Open Wi-Fi settings", Do: actOpen, Arg: "ms-settings:network-wifi"})
	}
	if f.TakenPort != 0 {
		by := "Another program"
		if f.TakenBy != "" {
			by = f.TakenBy
		}
		add(problem{ID: "port", Title: "Another program is in the way",
			Text:   fmt.Sprintf("%s uses port %d, which Fingertip needs. Close that program, then try again.", by, f.TakenPort),
			Button: "Try again", Do: actRetry})
	}
	if f.NoFFmpeg {
		add(problem{ID: "ffmpeg", Title: "A part of Fingertip is missing",
			Text:   "ffmpeg.exe isn't there. An antivirus program may have removed it. Install Fingertip again, then try again.",
			Button: "Try again", Do: actRetry})
	} else if f.NoEncoder {
		add(problem{ID: "encoder", Title: "The screen can't be turned into video",
			Text:   "That's usually an old graphics driver. Look for a driver under Optional updates, and restart the PC after it.",
			Button: "Open Windows Update", Do: actOpen, Arg: "ms-settings:windowsupdate-optionalupdates"})
	}
	if f.Connected { // whatever it is, it isn't stopping this phone
		return out
	}
	if f.Network {
		public := ""
		if f.Kind == firewall.Public {
			public = " Windows treats this network as Public, so only do this at home."
		}
		allow := problem{ID: "firewall", Button: "Allow phones…", Do: actFirewall}
		switch f.Firewall {
		case firewall.Closed:
			allow.Title = "Windows Firewall keeps phones out"
			allow.Text = "If Windows is asking about Fingertip right now, choose Allow. Otherwise use this button." + public
			add(allow)
		case firewall.Blocked:
			allow.Title = "Windows Firewall blocks Fingertip"
			allow.Text = "A rule keeps phones out. That happens when Windows asked about Fingertip and the answer was Cancel." + public
			add(allow)
		case firewall.BlockAll:
			add(problem{ID: "firewall", Title: "Windows Firewall blocks everything",
				Text:   "“Block all incoming connections” is on for this network. Turn that off to use Fingertip.",
				Button: "Open Windows Security", Do: actOpen, Arg: "windowsdefender://network"})
		}
	}
	if !f.LockedOut.IsZero() {
		add(problem{ID: "locked", Title: "Your phone tried while this PC was locked",
			Text: "Fingertip can't show the lock screen. Unlock the PC first, then connect.", Button: "Got it", Do: actGotIt, Tip: true})
	}
	if !f.Stranger.IsZero() {
		add(problem{ID: "stranger", Title: "A device on another network tried to connect",
			Text:   "If that was your phone, put it on " + name("the same Wi-Fi as this PC") + ". A guest network or a VPN on the phone doesn't work.",
			Button: "Got it", Do: actGotIt, Tip: true})
	}
	if f.VPN != "" {
		add(problem{ID: "vpn", Title: "A VPN is on",
			Text:   f.VPN + " may keep your phone out. If it can't connect, turn the VPN off, or allow local network access in it.",
			Button: "Open VPN settings", Do: actOpen, Arg: "ms-settings:network-vpn", Tip: true})
	}
	// Nothing on the PC can see a phone on another network. But if everything else
	// is fine and nobody came for a while, that is the likeliest reason.
	if len(out) == 0 && f.Reached.IsZero() && f.Paired == 0 && f.Waiting > 90*time.Second {
		add(problem{ID: "nobody", Title: "Does the page not open on your phone?",
			Text:   "Your phone must be on " + name("the same Wi-Fi as this PC") + ", not on mobile data or a guest network. This PC's own network:",
			Button: "Open Wi-Fi settings", Do: actOpen, Arg: "ms-settings:network-wifi", Tip: true})
	}
	return out
}

// headline is the status at the top of the window.
type headline struct {
	Title, Text string
	Mood        mood
}

type mood int

const (
	calm mood = iota // ready, nobody connected
	good             // a phone is connected
	bad              // something needs doing
)

func makeHeadline(f facts, problems []problem, starting bool, phone string) headline {
	real := 0
	for _, p := range problems {
		if !p.Tip {
			real++
		}
	}
	switch {
	case f.Connected:
		return headline{phone + " is connected", "It sees this screen and can use the mouse and keyboard.", good}
	case real == 1:
		return headline{"One thing to fix", "Then your phone can connect.", bad}
	case real > 1:
		return headline{fmt.Sprintf("%d things to fix", real), "This one first. Then your phone can connect.", bad}
	case starting:
		return headline{"Starting…", "This takes a few seconds.", calm}
	case !f.Reached.IsZero() && f.Paired == 0:
		return headline{"Phone found", "Follow the steps on your phone.", calm}
	case f.Paired > 0:
		return headline{"Ready", "Tap the Fingertip icon on your phone.", calm}
	}
	return headline{"Ready for your phone", "Scan the code to begin.", calm}
}

// firewallNeeds is all that phones have to reach.
func firewallNeeds() []firewall.Need {
	return []firewall.Need{{Protocol: 6, Port: *flagHTTP}, {Protocol: 6, Port: *flagHTTPS}, {Protocol: 17, Port: *flagUDP}}
}

// firewallQuestion says exactly what the button will allow, before Windows asks.
func firewallQuestion(app string, kind firewall.Profile, removeBlock bool) string {
	var b strings.Builder
	b.WriteString("Windows will ask for permission to change its firewall. This is all that changes:\n\n")
	fmt.Fprintf(&b, "•  Only this program may be reached:\n    %s\n", app)
	fmt.Fprintf(&b, "•  Only on ports %d and %d (TCP) and %d (UDP)\n", *flagHTTP, *flagHTTPS, *flagUDP)
	b.WriteString("•  Only by devices on the same network as this PC\n")
	fmt.Fprintf(&b, "•  Only on networks Windows calls %s\n", kind)
	if removeBlock {
		b.WriteString("•  Older firewall rules for this program are removed, because one of them blocks it\n")
	}
	if kind == firewall.Public {
		b.WriteString("\nCafés and hotels are Public networks too. Stop Fingertip before you use this PC there.\n")
	}
	b.WriteString("\nThe question will name Windows Command Processor. “Show more details” there shows the same.\n\nContinue?")
	return b.String()
}
