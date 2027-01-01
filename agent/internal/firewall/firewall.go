// Package firewall tells whether Windows Firewall lets phones reach a program,
// and writes the command that would allow it. It only reads: the rules are in
// the registry, where every user may look. Nothing here changes them.
package firewall

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type Profile string // the kind of network, as Windows Firewall names it

const (
	Public  Profile = "Public"
	Private Profile = "Private"
	Domain  Profile = "Domain"
)

// Settings is what Windows Firewall does on one kind of network.
type Settings struct {
	Off      bool // another firewall may be in charge then
	BlockAll bool // "Block all incoming connections"
	AllowAll bool // lets in what no rule mentions; nearly never set
}

type Need struct {
	Protocol int // 6 is TCP, 17 is UDP
	Port     int
}

type Verdict int

const (
	Open     Verdict = iota
	Closed           // nothing allows it
	Blocked          // a rule blocks this program, which beats every rule that allows it
	BlockAll         // everything is blocked, whatever the rules say
)

type State struct {
	Profiles map[Profile]Settings
	Rules    []string // as in the registry: "v2.33|Action=Allow|Active=TRUE|Dir=In|..."
}

// rule holds the parts of a rule that matter here.
type rule struct {
	block    bool
	protocol int // 0: any
	profiles []string
	ports    []string // none: any
	remotes  []string // none: any
	app      string   // lower case; "": any program
}

// parse returns false for rules that say nothing about this program: outgoing,
// switched off, or only for a service, a Store app, some users or some adapter.
func parse(s string, expand func(string) string) (r rule, ok bool) {
	in, active, action := false, false, ""
	for _, part := range strings.Split(s, "|") {
		k, v, found := strings.Cut(part, "=")
		if !found {
			continue
		}
		switch k {
		case "Action":
			action = v
		case "Active":
			active = strings.EqualFold(v, "TRUE")
		case "Dir":
			in = strings.EqualFold(v, "In")
		case "Protocol":
			r.protocol, _ = strconv.Atoi(v)
			if r.protocol == 0 {
				return r, false
			}
		case "Profile":
			r.profiles = append(r.profiles, v)
		case "LPort", "LPort2_10", "LPort2_20", "LPort2_24", "LPort2_29":
			r.ports = append(r.ports, v)
		case "RA4", "RA6", "RA42", "RA62":
			r.remotes = append(r.remotes, v)
		case "App":
			r.app = strings.ToLower(expand(v))
		case "Svc", "AppPkgId", "PFN", "LUAuth", "LUOwn", "LA4", "LA6", "IF", "RPort", "RPort2_10", "Security", "RMauth", "RUAuth":
			return r, false
		}
	}
	r.block = strings.EqualFold(action, "Block")
	return r, in && active && (r.block || strings.EqualFold(action, "Allow"))
}

func (r rule) covers(app string, p Profile, n Need) bool {
	if r.app != "" && r.app != strings.ToLower(app) {
		return false
	}
	if r.protocol != 0 && r.protocol != n.Protocol {
		return false
	}
	if len(r.profiles) > 0 && !slices.Contains(r.profiles, string(p)) {
		return false
	}
	return len(r.ports) == 0 || slices.ContainsFunc(r.ports, func(s string) bool {
		from, to, isRange := strings.Cut(s, "-")
		a, err := strconv.Atoi(from)
		if err != nil {
			return false // a name, such as RPC
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(to); err != nil {
				return false
			}
		}
		return a <= n.Port && n.Port <= b
	})
}

// wide is true when a rule counts for the whole local network. A Block rule for
// one other address shouldn't raise an alarm.
func (r rule) wide() bool {
	return len(r.remotes) == 0 || slices.ContainsFunc(r.remotes, func(s string) bool { return strings.EqualFold(s, "LocalSubnet") })
}

// tailscaleOnly is true for a rule like the one AwayCommand adds, which does
// nothing for phones at home.
func (r rule) tailscaleOnly() bool {
	return len(r.remotes) > 0 && !slices.ContainsFunc(r.remotes, func(s string) bool { return !strings.HasPrefix(s, "100.64.") })
}

// Check answers for a program and everything it needs, on one kind of network.
func (s State) Check(app string, p Profile, needs []Need, expand func(string) string) Verdict {
	set := s.Profiles[p]
	if set.Off {
		return Open
	}
	if set.BlockAll {
		return BlockAll
	}
	var rules []rule
	for _, text := range s.Rules {
		if r, ok := parse(text, expand); ok {
			rules = append(rules, r)
		}
	}
	out := Open
	for _, n := range needs {
		allowed := set.AllowAll
		for _, r := range rules {
			if !r.covers(app, p, n) {
				continue
			}
			if r.block && r.wide() {
				return Blocked
			}
			allowed = allowed || !r.block && !r.tailscaleOnly()
		}
		if !allowed {
			out = Closed
		}
	}
	return out
}

// Mentions tells whether any rule names this program, so that uninstalling
// asks for permission only when there is something to remove.
func (s State) Mentions(app string) bool {
	return slices.ContainsFunc(s.Rules, func(t string) bool {
		return strings.Contains(strings.ToLower(t), "|app="+strings.ToLower(app)+"|")
	})
}

// RuleName isn't just "Fingertip": Windows names its own rules after the program.
const RuleName = "Fingertip phone access"

// AllowCommand is what the button in the window asks Windows to run, with cmd.exe
// as administrator. It runs only programs that are part of Windows, so nothing of
// Fingertip's gets administrator rights, and "Show more details" in the question
// shows this very text. removeBlock also takes away the rules Windows has for
// this program: a Block rule beats any rule that allows.
func AllowCommand(netsh, app string, p Profile, needs []Need, removeBlock bool) (string, error) {
	if err := safePath(app); err != nil {
		return "", err
	}
	old := fmt.Sprintf(`name="%s"`, RuleName)
	if removeBlock {
		old = "name=all"
	}
	cmd := fmt.Sprintf(`"%s" advfirewall firewall delete rule %s dir=in program="%s"`, netsh, old, app)
	sep := " & " // deleting fails when there is nothing to delete
	for _, proto := range []struct {
		id   int
		name string
	}{{6, "TCP"}, {17, "UDP"}} {
		var ports []string
		for _, n := range needs {
			if n.Protocol == proto.id {
				ports = append(ports, strconv.Itoa(n.Port))
			}
		}
		if len(ports) == 0 {
			continue
		}
		cmd += sep + fmt.Sprintf(`"%s" advfirewall firewall add rule name="%s" dir=in action=allow program="%s" protocol=%s localport=%s remoteip=localsubnet profile=%s`,
			netsh, RuleName, app, proto.name, strings.Join(ports, ","), strings.ToLower(string(p)))
		sep = " && "
	}
	return `/d /s /c "` + cmd + `"`, nil
}

// AwayRuleName is for the video to phones in the user's own Tailscale network.
const AwayRuleName = "Fingertip away from home"

// HasAway tells whether AwayCommand has been run for this program.
func (s State) HasAway(app string) bool {
	return slices.ContainsFunc(s.Rules, func(t string) bool {
		return strings.Contains(t, "|Name="+AwayRuleName+"|") && strings.Contains(strings.ToLower(t), "|app="+strings.ToLower(app)+"|")
	})
}

// AwayCommand allows the video port for Tailscale's addresses, on any kind of
// network. Some providers use the same addresses, but Fingertip's video listens on
// Tailscale's address only (offered in tailscale.go), so they reach nothing.
func AwayCommand(netsh, app string, port int) (string, error) {
	if err := safePath(app); err != nil {
		return "", err
	}
	cmd := fmt.Sprintf(`"%s" advfirewall firewall delete rule name="%s" dir=in program="%s"`, netsh, AwayRuleName, app)
	sep := " & "
	for _, proto := range []string{"UDP", "TCP"} {
		cmd += sep + fmt.Sprintf(`"%s" advfirewall firewall add rule name="%s" dir=in action=allow program="%s" protocol=%s localport=%d remoteip=100.64.0.0/10 profile=any`,
			netsh, AwayRuleName, app, proto, port)
		sep = " && "
	}
	return `/d /s /c "` + cmd + `"`, nil
}

// RemoveCommand takes away every rule for this program, for uninstalling.
func RemoveCommand(netsh, app string) (string, error) {
	if err := safePath(app); err != nil {
		return "", err
	}
	return fmt.Sprintf(`/d /s /c ""%s" advfirewall firewall delete rule name=all dir=in program="%s""`, netsh, app), nil
}

// safePath refuses what cmd.exe would read as something else, even in quotes.
func safePath(app string) error {
	if app == "" || strings.ContainsAny(app, "\"%\r\n") {
		return fmt.Errorf("the folder name %q can't be used in a firewall rule", app)
	}
	return nil
}
