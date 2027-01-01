package firewall

import (
	"strings"
	"testing"
)

const app = `C:\Users\Me\AppData\Local\Programs\Fingertip\fingertip.exe`

var needs = []Need{{6, 8080}, {6, 8443}, {17, 8189}}

func same(s string) string { return s }

func on() map[Profile]Settings { return map[Profile]Settings{Public: {}, Private: {}, Domain: {}} }

func TestCheck(t *testing.T) {
	lower := strings.ToLower(app)
	tcp := "v2.33|Action=Allow|Active=TRUE|Dir=In|Protocol=6|Profile=Public|App=" + lower + "|Name=fingertip|"
	udp := strings.Replace(tcp, "Protocol=6", "Protocol=17", 1)
	block := strings.Replace(tcp, "Allow", "Block", 1)
	for name, c := range map[string]struct {
		rules []string
		on    Profile
		want  Verdict
	}{
		"no rules":              {nil, Public, Closed},
		"allowed":               {[]string{tcp, udp}, Public, Open},
		"only TCP":              {[]string{tcp}, Public, Closed},
		"other kind of network": {[]string{tcp, udp}, Private, Closed},
		"no kind means all":     {[]string{strings.Replace(tcp, "Profile=Public|", "", 1), strings.Replace(udp, "Profile=Public|", "", 1)}, Private, Open},
		"two kinds":             {[]string{strings.Replace(tcp, "Profile=Public|", "Profile=Private|Profile=Public|", 1), udp}, Public, Open},
		"block beats allow":     {[]string{tcp, udp, block}, Public, Blocked},
		"block switched off":    {[]string{tcp, udp, strings.Replace(block, "TRUE", "FALSE", 1)}, Public, Open},
		"block outgoing only":   {[]string{tcp, udp, strings.Replace(block, "Dir=In", "Dir=Out", 1)}, Public, Open},
		"block elsewhere":       {[]string{tcp, udp, block}, Private, Closed},
		"block another program": {[]string{tcp, udp, strings.Replace(block, "fingertip.exe", "other.exe", 1)}, Public, Open},
		"block one address":     {[]string{tcp, udp, strings.Replace(block, "Dir=In|", "Dir=In|RA4=10.1.2.3|", 1)}, Public, Open},
		"block a Store app":     {[]string{tcp, udp, "v2.33|Action=Block|Active=TRUE|Dir=In|AppPkgId=S-1-15-2|"}, Public, Open},
		"allow a service":       {[]string{"v2.33|Action=Allow|Active=TRUE|Dir=In|Svc=x|"}, Public, Closed},
		"our own rules": {[]string{
			"v2.33|Action=Allow|Active=TRUE|Dir=In|Protocol=6|Profile=Public|LPort=8080|LPort=8443|RA4=LocalSubnet|RA6=LocalSubnet|App=" + app + "|Name=x|",
			"v2.33|Action=Allow|Active=TRUE|Dir=In|Protocol=17|Profile=Public|LPort=8189|RA4=LocalSubnet|RA6=LocalSubnet|App=" + app + "|Name=x|"}, Public, Open},
		"other ports": {[]string{
			"v2.33|Action=Allow|Active=TRUE|Dir=In|Protocol=6|LPort=8081|LPort=8443|App=" + app + "|", udp}, Public, Closed},
		"a range of ports": {[]string{
			"v2.33|Action=Allow|Active=TRUE|Dir=In|Protocol=6|LPort2_10=8000-9000|App=" + app + "|", udp}, Public, Open},
		"any program, any protocol": {[]string{"v2.33|Action=Allow|Active=TRUE|Dir=In|"}, Public, Open},
		"damaged":                   {[]string{"", "|||", "v2.33|Action=|Dir=In|Active=TRUE|Protocol=x|"}, Public, Closed},
	} {
		if got := (State{on(), c.rules}).Check(app, c.on, needs, same); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
	for set, want := range map[Settings]Verdict{{Off: true}: Open, {BlockAll: true}: BlockAll, {AllowAll: true}: Open} {
		if got := (State{map[Profile]Settings{Public: set}, nil}).Check(app, Public, needs, same); got != want {
			t.Errorf("%+v: %d, want %d", set, got, want)
		}
	}
}

func TestAllowCommand(t *testing.T) {
	const ns = `C:\Windows\system32\netsh.exe`
	got, err := AllowCommand(ns, app, Public, needs, false)
	want := `/d /s /c ""` + ns + `" advfirewall firewall delete rule name="Fingertip phone access" dir=in program="` + app + `"` +
		` & "` + ns + `" advfirewall firewall add rule name="Fingertip phone access" dir=in action=allow program="` + app + `" protocol=TCP localport=8080,8443 remoteip=localsubnet profile=public` +
		` && "` + ns + `" advfirewall firewall add rule name="Fingertip phone access" dir=in action=allow program="` + app + `" protocol=UDP localport=8189 remoteip=localsubnet profile=public"`
	if err != nil || got != want {
		t.Errorf("%v\n got %s\nwant %s", err, got, want)
	}
	got, _ = AllowCommand(ns, app, Private, needs, true)
	if !strings.Contains(got, "delete rule name=all dir=in program=") || strings.Contains(got, "public") {
		t.Error(got)
	}
	// Nothing but this program may ever be opened or deleted.
	if n := strings.Count(got, `program="`+app+`"`); n != 3 {
		t.Errorf("%d of 3 commands name the program", n)
	}
	for _, bad := range []string{"", `C:\a" & calc & ".exe`, `C:\%x%\a.exe`, "C:\\a\nb.exe"} {
		if _, err := AllowCommand(ns, bad, Public, needs, false); err == nil {
			t.Errorf("%q was accepted", bad)
		}
		if _, err := RemoveCommand(ns, bad); err == nil {
			t.Errorf("%q was accepted for removing", bad)
		}
	}
}

func TestReadThisPC(t *testing.T) { // reads only
	s, err := Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Rules) < 10 || len(s.Profiles) != 3 {
		t.Errorf("%d rules, %v", len(s.Rules), s.Profiles)
	}
}

func BenchmarkRead(b *testing.B) {
	for range b.N {
		s, _ := Read()
		s.Check(app, Public, needs, Expand)
	}
}

func TestAwayRule(t *testing.T) {
	app := `C:\Apps\Fingertip\fingertip.exe`
	cmd, err := AwayCommand(`C:\Windows\System32\netsh.exe`, app, 8189)
	if err != nil || strings.Count(cmd, "remoteip=100.64.0.0/10") != 2 || strings.Count(cmd, `program="`+app+`"`) != 3 || strings.Contains(cmd, "name=all") {
		t.Errorf("%v %s", err, cmd)
	}
	if _, err := AwayCommand("netsh", `C:\a"b\x.exe`, 8189); err == nil {
		t.Error("took a path that can't be quoted")
	}
	// Such a rule doesn't let phones at home in.
	rule := "v2.33|Action=Allow|Active=TRUE|Dir=In|Protocol=17|LPort=8189|RA4=100.64.0.0/255.192.0.0|App=" + app + "|Name=" + AwayRuleName + "|"
	s := State{Rules: []string{rule}}
	if !s.HasAway(app) || s.HasAway(`C:\other.exe`) {
		t.Error("the rule isn't recognised")
	}
	same := func(v string) string { return v }
	if v := s.Check(app, Private, []Need{{17, 8189}}, same); v != Closed {
		t.Errorf("home network: %v, want closed", v)
	}
}
