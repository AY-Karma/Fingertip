package main

import (
	"encoding/binary"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"fingertip/internal/firewall"
)

func ids(ps []problem) (out []string) {
	for _, p := range ps {
		out = append(out, p.ID)
	}
	return out
}

func TestFindProblems(t *testing.T) {
	fine := facts{Network: true, NetworkName: "Home", Kind: firewall.Private}
	for name, c := range map[string]struct {
		change func(*facts)
		want   string
	}{
		"all fine":               {func(f *facts) {}, ""},
		"no network":             {func(f *facts) { *f = facts{} }, "network"},
		"public and closed":      {func(f *facts) { f.Kind, f.Firewall = firewall.Public, firewall.Closed }, "firewall"},
		"a Block rule":           {func(f *facts) { f.Firewall = firewall.Blocked }, "firewall"},
		"everything blocked":     {func(f *facts) { f.Firewall = firewall.BlockAll }, "firewall"},
		"port in use":            {func(f *facts) { f.TakenPort = 8443 }, "port"},
		"no encoder":             {func(f *facts) { f.NoEncoder = true }, "encoder"},
		"no FFmpeg":              {func(f *facts) { f.NoFFmpeg, f.NoEncoder = true, true }, "ffmpeg"},
		"locked":                 {func(f *facts) { f.LockedOut = time.Now() }, "locked"},
		"VPN":                    {func(f *facts) { f.VPN = "Work" }, "vpn"},
		"other network":          {func(f *facts) { f.Stranger = time.Now() }, "stranger"},
		"nobody came yet":        {func(f *facts) { f.Waiting = time.Minute }, ""},
		"nobody came":            {func(f *facts) { f.Waiting = 2 * time.Minute }, "nobody"},
		"nobody came, firewall":  {func(f *facts) { f.Waiting, f.Firewall = time.Hour, firewall.Closed }, "firewall"},
		"nobody new, one paired": {func(f *facts) { f.Waiting, f.Paired = time.Hour, 1 }, ""},
		"somebody came":          {func(f *facts) { f.Waiting, f.Reached = time.Hour, time.Now() }, ""},
		"connected anyway":       {func(f *facts) { f.Connected, f.VPN, f.Firewall = true, "Work", firewall.Closed }, ""},
		"several, basic first":   {func(f *facts) { f.VPN, f.Firewall, f.TakenPort = "Work", firewall.Closed, 8443 }, "port firewall vpn"},
	} {
		f := fine
		c.change(&f)
		got := findProblems(f)
		if s := strings.Join(ids(got), " "); s != c.want {
			t.Errorf("%s: %q, want %q", name, s, c.want)
		}
		for _, p := range got { // plain words and one thing to do
			if p.Title == "" || p.Text == "" || p.Button == "" || p.Do == actNone || (p.Do == actOpen) != (p.Arg != "") {
				t.Errorf("%s: incomplete %+v", name, p)
			}
		}
	}
	public := findProblems(facts{Network: true, Kind: firewall.Public, Firewall: firewall.Closed})[0]
	if !strings.Contains(public.Text, "Public") {
		t.Errorf("no word about the network being Public: %q", public.Text)
	}
}

func TestHeadline(t *testing.T) {
	warn, tip := problem{ID: "port"}, problem{ID: "vpn", Tip: true}
	for want, got := range map[string]headline{
		"iPhone is connected":  makeHeadline(facts{Connected: true}, []problem{warn}, false, "iPhone"),
		"One thing to fix":     makeHeadline(facts{}, []problem{warn, tip}, true, ""),
		"2 things to fix":      makeHeadline(facts{}, []problem{warn, warn}, false, ""),
		"Starting…":            makeHeadline(facts{}, nil, true, ""),
		"Phone found":          makeHeadline(facts{Reached: time.Now()}, []problem{tip}, false, ""),
		"Ready":                makeHeadline(facts{Paired: 1}, nil, false, ""),
		"Ready for your phone": makeHeadline(facts{}, nil, false, ""),
	} {
		if got.Title != want {
			t.Errorf("%q, want %q", got.Title, want)
		}
	}
}

func TestFirewallQuestionSaysItAll(t *testing.T) {
	q := firewallQuestion(`C:\x\fingertip.exe`, firewall.Public, true)
	for _, part := range []string{`C:\x\fingertip.exe`, "8080", "8443", "8189", "same network", "Public", "removed", "Cafés"} {
		if !strings.Contains(q, part) {
			t.Errorf("it doesn't mention %q:\n%s", part, q)
		}
	}
	if q := firewallQuestion("x", firewall.Private, false); strings.Contains(q, "removed") || strings.Contains(q, "Public") {
		t.Error(q)
	}
}

func TestVPNName(t *testing.T) {
	for want, a := range map[string]adapter{
		"NordLynx": {name: "NordLynx", desc: "NordLynx Tunnel", kind: 53},
		"Work":     {name: "Work", desc: "WAN Miniport (IKEv2)", kind: 23},
		"tun":      {name: "tun", desc: "WireGuard Tunnel", kind: 53},
	} {
		if got := vpnName(a); got != want {
			t.Errorf("%+v: %q", a, got)
		}
	}
	for _, a := range []adapter{{name: "Wi-Fi", desc: "Intel Wi-Fi 6", kind: 71}, {name: "Tailscale", desc: "Tailscale Tunnel", kind: 53}, {name: "vEthernet (WSL)", desc: "Hyper-V", kind: 6}} {
		if got := vpnName(a); got != "" {
			t.Errorf("%s counts as a VPN", got)
		}
	}
}

func TestPortOwner(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	if pid := portOwner(6, ln.Addr().(*net.TCPAddr).Port); pid != processID {
		t.Errorf("TCP: %d, this is %d", pid, processID)
	}
	if pid := portOwner(17, udp.LocalAddr().(*net.UDPAddr).Port); pid != processID {
		t.Errorf("UDP: %d, this is %d", pid, processID)
	}
	if p := processPath(processID); !strings.EqualFold(p, ownPath()) {
		t.Errorf("%q, want %q", p, ownPath())
	}
	// Tables that are cut short or claim too much must not crash it.
	row := make([]byte, 4+24)
	binary.LittleEndian.PutUint32(row, 1000)
	row[4+8], row[4+9] = 0x1f, 0x90
	row[4+20] = 7
	if pid := findOwner(row, 6, false, 8080); pid != 7 {
		t.Errorf("pid %d", pid)
	}
	for n := range row {
		findOwner(row[:n], 6, false, 1)
	}
}

func TestVisitors(t *testing.T) {
	s := seen{last: map[netip.Addr]time.Time{}, hiddenAt: map[string]time.Time{}}
	home := []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")}
	check := func(stranger, reached bool) {
		t.Helper()
		var f facts
		s.fill(&f, home)
		if f.Stranger.IsZero() == stranger || f.Reached.IsZero() == reached {
			t.Errorf("%+v", f)
		}
	}
	s.came(netip.MustParseAddr("127.0.0.1"))
	s.openedPage("127.0.0.1:5000")
	s.came(netip.MustParseAddr("192.168.1.20"))
	check(false, false)
	s.openedPage("192.168.1.20:5000")
	check(false, true)
	s.came(netip.MustParseAddr("10.8.0.3"))
	check(true, true)
	s.gotIt("stranger")
	check(false, true)
	for i := range 300 {
		s.came(netip.AddrFrom4([4]byte{10, 9, byte(i >> 8), byte(i)}))
	}
	if len(s.last) > 100 {
		t.Errorf("%d addresses kept", len(s.last))
	}
}

func TestUnpair(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	now := time.Now()
	p := &pairing{path: path, devices: []device{{Name: "iPhone", Hash: "a", Added: now}, {Name: "iPad", Hash: "old", Added: now.Add(-pairedFor)}, {Name: "Android phone", Hash: "b", Added: now}}}
	names := func(q *pairing) (out []string) {
		for _, d := range q.phones() {
			out = append(out, d.Name)
		}
		return out
	}
	if got := names(p); !slices.Equal(got, []string{"Android phone", "iPhone"}) {
		t.Errorf("%q", got)
	}
	if err := p.unpair("a"); err != nil {
		t.Fatal(err)
	}
	saved, err := loadPairing(path, false, nil)
	if err != nil || !slices.Equal(names(saved), []string{"Android phone"}) || !slices.Equal(names(p), []string{"Android phone"}) {
		t.Errorf("%q, saved %q (%v)", names(p), names(saved), err)
	}
	// If it can't be saved, the list must not pretend.
	os.Remove(path)
	os.Mkdir(path, 0o700)
	if err := p.unpair("b"); err == nil || len(p.phones()) != 1 {
		t.Errorf("%v, %q", err, names(p))
	}
	if errors.Is(err, os.ErrNotExist) {
		t.Error(err)
	}
}

func TestWhichPhoneIsConnected(t *testing.T) {
	defer func() { curMu.Lock(); cur = nil; curMu.Unlock(); lastOffer.session, lastOffer.hash = 0, "" }()
	answer := func(id string) http.Header { return http.Header{"X-Session": {id}} }
	curMu.Lock()
	cur = &session{id: 7}
	curMu.Unlock()
	if connectedPhone() != "" {
		t.Error("a name for a session nobody asked for")
	}
	noteOffer(answer("7"), "key")
	noteOffer(http.Header{}, "failed") // an offer that got no answer
	noteOffer(answer("6"), "late")
	if connectedPhone() != hashKey("key") {
		t.Error("the wrong phone")
	}
}

// Another program on port 8080 mustn't stop Fingertip; one on 8443 does. All on
// loopback: listening on every address makes Windows Firewall add a rule.
func TestListenElsewhere(t *testing.T) {
	oldHTTP, oldHTTPS, oldSpare := *flagHTTP, *flagHTTPS, sparePorts
	*flagListen = "127.0.0.1"
	defer func() { *flagHTTP, *flagHTTPS, *flagListen, sparePorts = oldHTTP, oldHTTPS, "", oldSpare }()
	port := func(l net.Listener) int { return l.Addr().(*net.TCPAddr).Port }
	var ls []net.Listener
	for range 4 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		ls = append(ls, l)
	}
	ls[2].Close()
	ls[3].Close()
	*flagHTTP, *flagHTTPS, sparePorts = port(ls[0]), port(ls[3]), []int{port(ls[1]), port(ls[2])}
	if _, _, err := listen(false); err == nil {
		t.Error("it took a port that was taken")
	}
	a, b, err := listen(true)
	if err != nil {
		t.Fatal(err)
	}
	if port(a) != port(ls[2]) || *flagHTTP != port(ls[2]) {
		t.Errorf("on %d, the code says %d, want %d", port(a), *flagHTTP, port(ls[2]))
	}
	a.Close()
	b.Close()
	*flagHTTPS = port(ls[0])
	if _, _, err := listen(true); err == nil {
		t.Error("it moved the port that phones remember")
	}
	if l, err := net.Listen("tcp", listenAddr(*flagHTTP)); err != nil {
		t.Errorf("a failed try kept a port: %v", err)
	} else {
		l.Close()
	}
}

// The real answers of this PC. It only checks that asking works.
func TestGatherFacts(t *testing.T) {
	start := time.Now()
	f := gatherFacts()
	t.Logf("%s: network %v (kind %q, named %v), firewall %d, VPN %v, port %d by %q, locked %v", time.Since(start),
		f.Network, f.Kind, f.NetworkName != "", f.Firewall, f.VPN != "", f.TakenPort, f.TakenBy, screenLocked())
	if f.Network && f.Kind == "" {
		t.Error("Windows didn't say what kind of network this is")
	}
}

func BenchmarkGatherFacts(b *testing.B) {
	for range b.N {
		gatherFacts()
	}
}
