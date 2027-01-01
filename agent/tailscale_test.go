package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// fakeTailscale stands in for the tailscale command and the service behind it.
type fakeTailscale struct {
	mu         sync.Mutex
	status     string
	err        error
	serveJSON  string // what someone else serves; empty: nothing
	target     string // what Fingertip serves now
	port       string
	starts     int
	wontServe  bool
	stopServe  func()
	everServed [][]string
}

const running = `{"BackendState":"Running","CertDomains":["my-pc.tail1.ts.net"],"CurrentTailnet":{"MagicDNSEnabled":true},
	"Self":{"DNSName":"My-PC.tail1.ts.net.","TailscaleIPs":["100.101.1.1","fd7a:115c:a1e0::1"]},
	"Peer":{"a":{"TailscaleIPs":["100.101.1.2"],"CurAddr":"","Relay":"fra"},
	        "b":{"TailscaleIPs":["100.101.1.3"],"CurAddr":"203.0.113.9:41641","Relay":"fra"},
	        "c":{"TailscaleIPs":["100.101.1.4"],"CurAddr":"127.0.0.1:41641"},
	        "d":{"TailscaleIPs":["100.101.1.5"],"CurAddr":""}}}`

func (f *fakeTailscale) run(_ context.Context, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if args[0] == "status" {
		return []byte(f.status), f.err
	}
	if f.target != "" {
		return fmt.Appendf(nil, `{"Foreground":{"x":{"TCP":{"%s":{"HTTPS":true}},"Web":{"my-pc.tail1.ts.net:%s":{"Handlers":{"/":{"Proxy":"%s"}}}}}}}`, f.port, f.port, f.target), nil
	}
	if f.serveJSON != "" {
		return []byte(f.serveJSON), nil
	}
	return []byte("{}"), nil
}

func (f *fakeTailscale) serve(args ...string) (func(), <-chan struct{}, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	f.everServed = append(f.everServed, args)
	done := make(chan struct{})
	if f.wontServe {
		close(done)
		return func() {}, done, nil
	}
	f.target, f.port = args[len(args)-1], strings.TrimPrefix(args[2], "--https=")
	f.stopServe = sync.OnceFunc(func() {
		f.mu.Lock()
		f.target = ""
		f.mu.Unlock()
		close(done)
	})
	return f.stopServe, done, nil
}

func (f *fakeTailscale) set(do func()) { f.mu.Lock(); defer f.mu.Unlock(); do() }

// fakeAway makes a tailnet over f and puts it in place of the real one. The
// caller looks at Tailscale itself, instead of the loop in start.
func fakeAway(t *testing.T, f *fakeTailscale, h http.Handler) *tailnet {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := &tailnet{path: filepath.Join(t.TempDir(), "away.json"), run: f.run, serve: f.serve, ln: ln, secret: randomHex(32), want: awayChoice{true, 443}}
	srv := &http.Server{Handler: a.trusted(h)}
	go srv.Serve(ln)
	old := away
	away = a
	t.Cleanup(func() { away = old; srv.Close() })
	return a
}

func TestAwayStates(t *testing.T) {
	for want, st := range map[string]string{
		"missing":     "",
		"notRunning":  "failed to connect to local tailscaled",
		"signedOut":   `{"BackendState":"NeedsLogin"}`,
		"notApproved": `{"BackendState":"NeedsMachineAuth"}`,
		"stopped":     `{"BackendState":"Stopped"}`,
		"starting":    `{"BackendState":"Starting"}`,
		"noDNS":       strings.Replace(running, `"MagicDNSEnabled":true`, `"MagicDNSEnabled":false`, 1),
		"noHTTPS":     strings.Replace(running, `"CertDomains":["my-pc.tail1.ts.net"],`, "", 1),
		"ready":       running,
	} {
		f := &fakeTailscale{status: st}
		if want == "missing" {
			f.err = exec.ErrNotFound
		} else if want == "notRunning" {
			f.err = errors.New("exit status 1")
		}
		a := fakeAway(t, f, http.NotFoundHandler())
		if got := a.current().State; got != "starting" {
			t.Errorf("before the first look: %s", got)
		}
		a.look()
		got := a.current()
		if got.State != want || got.Text == "" || !got.On || (got.URL != "") != (want == "ready") {
			t.Errorf("%s: %+v", want, got)
		}
		if (f.starts > 0) != (want == "ready") {
			t.Errorf("%s: serve started %d times", want, f.starts)
		}
	}
	for state := range awayTexts {
		if awayTexts[state] == "" {
			t.Errorf("no text for %s", state)
		}
	}
}

func TestAwayServe(t *testing.T) {
	f := &fakeTailscale{status: running}
	a := fakeAway(t, f, http.NotFoundHandler())
	own := netip.MustParseAddr("100.101.1.1")
	a.look()
	a.look()
	if f.starts != 1 || a.current().URL != "https://my-pc.tail1.ts.net" || !a.owns(own) {
		t.Fatalf("started %d times, %+v", f.starts, a.current())
	}
	if args := f.everServed[0]; args[0] != "serve" || slices.Contains(args, "--bg") || !strings.HasPrefix(args[len(args)-1], "http://127.0.0.1:") {
		t.Errorf("must be private, in the foreground and to this PC only: %v", args)
	}

	// Somebody ran "tailscale serve reset", or Tailscale restarted.
	f.set(func() { f.target = "" })
	a.look()
	if f.starts != 2 || a.current().State != "ready" {
		t.Errorf("after a reset: started %d times, %+v", f.starts, a.current())
	}
	// Signed out, and back.
	f.set(func() { f.status = `{"BackendState":"NeedsLogin"}` })
	a.look()
	if a.current().State != "signedOut" || f.target != "" || a.owns(own) {
		t.Errorf("signed out: %+v, still serving %q", a.current(), f.target)
	}
	f.set(func() { f.status = running })
	a.look()
	if a.current().State != "ready" {
		t.Errorf("signed in again: %+v", a.current())
	}
	// Another port, then off; both are remembered.
	a.want.Port = 10443
	a.look()
	if a.current().URL != "https://my-pc.tail1.ts.net:10443" || f.port != "10443" {
		t.Errorf("other port: %+v, serving at %s", a.current(), f.port)
	}
	a.set(false)
	a.look()
	if a.current().State != "off" || a.current().URL != "" || f.target != "" || a.owns(own) {
		t.Errorf("off: %+v, still serving %q", a.current(), f.target)
	}
	b := &tailnet{path: a.path}
	if err := b.load(""); err != nil || b.want != (awayChoice{false, 10443}) {
		t.Errorf("remembered %+v (%v)", b.want, err)
	}
	if err := b.load("on"); err != nil || b.want != (awayChoice{true, 10443}) {
		t.Errorf("-away on: %+v (%v)", b.want, err)
	}
	for _, bad := range []string{"yes", "0", "70000"} {
		if b.load(bad) == nil {
			t.Errorf("-away %s was accepted", bad)
		}
	}
}

// What the user serves already stays, and Funnel is never used.
func TestAwayLeavesOthersAlone(t *testing.T) {
	const web = `{"TCP":{"443":{"HTTPS":true}},"Web":{"my-pc.tail1.ts.net:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:3000"}}}}`
	for want, serving := range map[string]string{"portTaken": web + "}", "public": web + `,"AllowFunnel":{"my-pc.tail1.ts.net:443":true}}`} {
		f := &fakeTailscale{status: running, serveJSON: serving}
		a := fakeAway(t, f, http.NotFoundHandler())
		a.look()
		if a.current().State != want || f.starts != 0 {
			t.Errorf("%s: %+v, started %d times", want, a.current(), f.starts)
		}
	}
	f := &fakeTailscale{status: running, wontServe: true}
	a := fakeAway(t, f, http.NotFoundHandler())
	a.look()
	if a.current().State != "failed" {
		t.Errorf("serve that ends at once: %+v", a.current())
	}
}

func TestAwayIsOffByDefault(t *testing.T) {
	var z tailnet
	if st := z.status(); st.On || st.State != "off" || st.URL != "" {
		t.Errorf("%+v", st)
	}
	a := &tailnet{path: filepath.Join(t.TempDir(), "none.json")}
	if err := a.load(""); err != nil || a.want.On || a.want.Port != 443 {
		t.Errorf("%+v %v", a.want, err)
	}
	asked := false
	a.run = func(context.Context, ...string) ([]byte, error) { asked = true; return nil, exec.ErrNotFound }
	if a.look(); asked {
		t.Error("tailscale was run although this is off")
	}
}

// awayCall is a request as Serve makes it; change alters it.
func awayCall(t *testing.T, a *tailnet, path string, change func(*http.Request)) (int, string) {
	r, _ := http.NewRequest("GET", "http://"+a.ln.Addr().String()+"/"+a.secret+path, nil)
	r.Host = "my-pc.tail1.ts.net"
	r.Header.Set("X-Forwarded-For", "100.101.1.2")
	r.Header.Set("Tailscale-User-Login", "ay@example.com")
	if change != nil {
		change(r)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestOnlyServeIsTrusted(t *testing.T) {
	a := fakeAway(t, &fakeTailscale{status: running}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.URL.Path, " ", whereFrom(r))
	}))
	if code, _ := awayCall(t, a, "/", nil); code != 404 {
		t.Errorf("before it's ready: %d", code)
	}
	a.look()
	if code, got := awayCall(t, a, "/pair", nil); code != 200 || got != "/pair 100.101.1.2, over Tailscale, signed in as ay@example.com" {
		t.Errorf("%d %q", code, got)
	}
	if _, got := awayCall(t, a, "/", func(r *http.Request) {
		r.Header.Set("Tailscale-User-Login", "Click Yes! \u202e"+strings.Repeat("y", 99))
	}); len(got) > 110 || strings.ContainsAny(got, "\n!\u202e") {
		t.Errorf("a name can write in the question: %q", got)
	}
	for what, c := range map[string]struct {
		code   int
		change func(*http.Request)
	}{
		"no secret":            {404, func(r *http.Request) { r.URL.Path = "/pair" }},
		"wrong secret":         {404, func(r *http.Request) { r.URL.Path = "/" + randomHex(32) + "/pair" }},
		"no sender":            {403, func(r *http.Request) { r.Header.Del("X-Forwarded-For") }},
		"two senders":          {403, func(r *http.Request) { r.Header.Add("X-Forwarded-For", "100.101.1.3") }},
		"a list of senders":    {403, func(r *http.Request) { r.Header.Set("X-Forwarded-For", "1.2.3.4, 100.101.1.3") }},
		"a home address":       {403, func(r *http.Request) { r.Header.Set("X-Forwarded-For", "192.168.1.4") }},
		"the internet":         {403, func(r *http.Request) { r.Header.Set("X-Forwarded-For", "203.0.113.4") }},
		"Funnel":               {403, func(r *http.Request) { r.Header.Set("Tailscale-Funnel-Request", "?1") }},
		"another name":         {403, func(r *http.Request) { r.Host = "evil.example" }},
		"another port":         {403, func(r *http.Request) { r.Host = "my-pc.tail1.ts.net:8443" }},
		"the loopback address": {403, func(r *http.Request) { r.Host = a.ln.Addr().String() }},
	} {
		if code, body := awayCall(t, a, "/pair", c.change); code != c.code || strings.Contains(body, a.secret) {
			t.Errorf("%s: %d %q, want %d", what, code, body, c.code)
		}
	}
	a.set(false)
	if code, _ := awayCall(t, a, "/pair", nil); code != 404 {
		t.Errorf("still answering after it was turned off: %d", code)
	}

	// On the normal port the same headers mean nothing.
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "127.0.0.1:5"
	r.Header.Set("X-Forwarded-For", "100.101.1.2")
	r.Header.Set("Tailscale-User-Login", "ay@example.com")
	if got := whereFrom(r); got != "127.0.0.1" {
		t.Errorf("forged headers were believed: %q", got)
	}
}

// Serve sends every device's requests from this PC, but one device can't use up
// the others' share.
func TestAwayLimitIsPerDevice(t *testing.T) {
	hold := make(chan struct{})
	a := fakeAway(t, &fakeTailscale{status: running}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			<-hold
		}
	}))
	a.look()
	var wg sync.WaitGroup
	for range maxRequests {
		wg.Go(func() { awayCall(t, a, "/slow", nil) })
	}
	busy := func(n int) func() bool {
		return func() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.open[netip.MustParseAddr("100.101.1.2")] == n }
	}
	waitFor(t, "slow requests", busy(maxRequests))
	if code, _ := awayCall(t, a, "/", nil); code != 429 {
		t.Errorf("one more from the same device: %d, want 429", code)
	}
	if code, _ := awayCall(t, a, "/", func(r *http.Request) { r.Header.Set("X-Forwarded-For", "100.101.1.3") }); code != 200 {
		t.Errorf("another device: %d, want 200", code)
	}
	close(hold)
	wg.Wait()
	waitFor(t, "requests to be forgotten", busy(0))
	if len(a.open) != 0 {
		t.Errorf("left behind: %v", a.open)
	}
}

func TestRoute(t *testing.T) {
	a := fakeAway(t, &fakeTailscale{status: running}, http.NotFoundHandler())
	for ip, want := range map[string]string{"100.101.1.2": "relay", "100.101.1.3": "direct", "100.101.1.4": "home", "100.101.1.5": "", "100.101.9.9": ""} {
		if got, _ := a.route(context.Background(), netip.MustParseAddr(ip)); got != want || a.current().On && a.st.Link != got && ip != "100.101.9.9" {
			t.Errorf("%s: %q, want %q", ip, got, want)
		}
	}
	ladder := []encCfg{{20000, 60}, {14000, 60}, {5000, 60}, {3600, 60}, {1600, 30}}
	for link, want := range map[string]int{"home": 0, "direct": 3, "relay": 3, "": 3} {
		if got := awayRung(ladder, link); got != want {
			t.Errorf("%q starts at step %d, want %d", link, got, want)
		}
	}
	if got := awayRung(ladder[:1], "relay"); got != 0 { // -adaptive=false has one step
		t.Errorf("step %d of 1", got)
	}
}

// Tailscale's range counts only for the address Tailscale says is this PC's, only
// while this is on and only while the adapter is there.
func TestMediaAddresses(t *testing.T) {
	cidr := func(s string) net.Addr {
		ip, n, _ := net.ParseCIDR(s)
		return &net.IPNet{IP: ip, Mask: n.Mask}
	}
	lan := []lanIP{{net.ParseIP("192.168.1.15").To4(), "Wi-Fi"}}
	home, provider, ts := cidr("192.168.1.15/24"), cidr("100.70.0.9/10"), cidr("100.101.1.1/32")
	all := []net.Addr{home, provider, ts, cidr("fd7a:115c:a1e0::1/128")}
	a := fakeAway(t, &fakeTailscale{status: running}, http.NotFoundHandler())
	check := func(when string, addrs []net.Addr, want ...string) {
		t.Helper()
		if got := mediaIPs(lan, addrs); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", when, got, want)
		}
	}
	own := net.ParseIP("100.101.1.1")
	check("not looked yet", all, "192.168.1.15")
	a.look()
	check("on", all, "100.101.1.1", "192.168.1.15")
	check("adapter gone", all[:2], "192.168.1.15")
	check("adapter back", all, "100.101.1.1", "192.168.1.15")
	if !offered(own) || offered(net.ParseIP("100.70.0.9")) || !offered(net.ParseIP("192.168.1.15")) {
		t.Error("the media socket would use the wrong addresses")
	}
	a.set(false)
	check("off", all, "192.168.1.15")
	if offered(own) {
		t.Error("offered although it's off")
	}
}

func TestSetupLink(t *testing.T) {
	a := fakeAway(t, &fakeTailscale{status: running}, http.NotFoundHandler())
	h := setupLink(http.NotFoundHandler())
	get := func() (int, string) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/away", nil))
		var m map[string]string
		json.Unmarshal(w.Body.Bytes(), &m)
		return w.Code, m["url"]
	}
	if c, u := get(); c != 404 || u != "" {
		t.Errorf("not ready: %d %q", c, u)
	}
	a.look()
	if c, u := get(); c != 200 || u != "https://my-pc.tail1.ts.net" {
		t.Errorf("ready: %d %q", c, u)
	}
	if _, err := url.Parse(a.current().URL); err != nil {
		t.Error(err)
	}
}

func TestTailscaleNetworkIsNotLocal(t *testing.T) {
	for _, p := range localPrefixes() {
		if tsRange6.Overlaps(p) || tsRange4.Overlaps(p) {
			t.Errorf("%s counts as the home network", p)
		}
	}
	nets := []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")}
	for _, ip := range []string{"100.101.1.2", "fd7a:115c:a1e0::2"} {
		if isLocal(netip.MustParseAddr(ip), nets) {
			t.Errorf("%s may connect directly", ip)
		}
	}
}

func TestRenewal(t *testing.T) {
	names := make(chan string, 9)
	path := filepath.Join(t.TempDir(), "devices.json")
	p := &pairing{path: path, ask: func(name, _, _ string) bool { names <- name; return true }, devices: []device{
		{"iPhone", hashKey("old"), time.Now().Add(-10 * 24 * time.Hour), ""},
		{"iPhone", hashKey("other"), time.Now(), ""},
		{"iPhone", hashKey("over"), time.Now().Add(-pairedFor), ""},
	}}
	if d := p.daysLeft("old"); d != "4.00" {
		t.Errorf("%s days left, want 4.00", d)
	}
	ask := func(key string) (name, got string) {
		r := httptest.NewRequest("POST", "/pair", nil)
		r.Header.Set("X-Pair-Id", "new")
		r.Header.Set("X-Pair-Key", key)
		r.Header.Set("User-Agent", "iPhone")
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		var m map[string]string
		json.Unmarshal(w.Body.Bytes(), &m)
		return <-names, waitState(t, p, m["id"])["key"]
	}
	name, key := ask("old")
	if !strings.Contains(name, "already paired") || key == "" {
		t.Errorf("asked %q, key %q", name, key)
	}
	// Until the phone has used its new key, for example because the answer got lost,
	// the old one works.
	if q, err := loadPairing(path, false, nil); err != nil || !knows(q, "old") {
		t.Errorf("the old key stopped too early (%v)", err)
	}
	if !knows(p, key) || knows(p, "old") || !knows(p, "other") {
		t.Error("using the new key should end the old one, and only that")
	}
	if q, err := loadPairing(path, false, nil); err != nil || knows(q, "old") || !knows(q, key) {
		t.Errorf("not remembered (%v)", err)
	}
	if d := p.daysLeft(key); d != "14.00" {
		t.Errorf("%s days after renewing, want 14.00", d)
	}
	for _, k := range []string{"stranger", "over", ""} {
		if name, _ := ask(k); name != "iPhone" {
			t.Errorf("key %q: asked as %q", k, name)
		}
	}
	// Without a Yes nothing changes.
	p.ask = func(name, _, _ string) bool { names <- name; return false }
	if _, got := ask(key); got != "" || !knows(p, key) || p.daysLeft(key) != "14.00" {
		t.Error("a No changed the pairing")
	}
}

// The video must also get through when only TCP does, as on an iPhone.
func TestVideoOverTCP(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mux := newAwayTCP(tailnetListener{ln})
	defer mux.Close()
	m, ir, err := mediaSetup()
	if err != nil {
		t.Fatal(err)
	}
	api := func(m *webrtc.MediaEngine, ir *interceptor.Registry, set func(*webrtc.SettingEngine)) *webrtc.PeerConnection {
		se := webrtc.SettingEngine{}
		se.SetIncludeLoopbackCandidate(true)
		se.SetIPFilter(net.IP.IsLoopback)
		se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeTCP4})
		set(&se)
		pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(ir), webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { pc.Close() })
		return pc
	}
	pc := api(m, ir, func(se *webrtc.SettingEngine) { se.SetICETCPMux(mux); se.DisableActiveTCP(true) })
	pm := &webrtc.MediaEngine{}
	pm.RegisterDefaultCodecs()
	phone := api(pm, &interceptor.Registry{}, func(*webrtc.SettingEngine) {})
	track, _ := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"}, "video", "fingertip")
	if _, err := pc.AddTrack(track); err != nil {
		t.Fatal(err)
	}
	got := make(chan int, 1)
	phone.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		p, _, err := tr.ReadRTP()
		if err == nil {
			got <- len(p.Payload)
		}
	})
	phone.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	exchange := func(from, to *webrtc.PeerConnection, d webrtc.SessionDescription, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		g := webrtc.GatheringCompletePromise(from)
		if err := from.SetLocalDescription(d); err != nil {
			t.Fatal(err)
		}
		<-g
		if err := to.SetRemoteDescription(*from.LocalDescription()); err != nil {
			t.Fatal(err)
		}
	}
	d, err := phone.CreateOffer(nil)
	exchange(phone, pc, d, err)
	d, err = pc.CreateAnswer(nil)
	exchange(pc, phone, d, err)
	waitFor(t, "a connection over TCP", func() bool { return phone.ConnectionState() == webrtc.PeerConnectionStateConnected })
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		track.WriteSample(media.Sample{Data: append([]byte{0, 0, 0, 1, 0x65}, make([]byte, 5000)...), Duration: time.Second / 60})
		if len(got) > 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("no video over TCP")
		}
	}
	if awayTCP(0) != nil {
		t.Error("listening for TCP although away from home is off")
	}
	// Only the Tailscale network may connect.
	in, out := &fakeConn{addr: "100.101.1.2:5"}, &fakeConn{addr: "192.168.1.4:5"}
	l := &awayListener{localListener{Listener: &fakeListener{conns: []*fakeConn{out, in}}}}
	if c, err := l.Accept(); err != nil || c.(*countedConn).Conn != net.Conn(in) || !out.closed {
		t.Errorf("%v %v, outsider closed: %v", c, err, out.closed)
	}
}

// tailnetListener makes this PC's own connections look like they come over Tailscale.
type tailnetListener struct{ net.Listener }

type tailnetConn struct{ net.Conn }

func (l tailnetListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	return tailnetConn{c}, err
}

func (c tailnetConn) RemoteAddr() net.Addr {
	if c.Conn == nil {
		return &net.TCPAddr{}
	}
	return &net.TCPAddr{IP: net.IPv4(100, 101, 1, 2), Port: c.Conn.RemoteAddr().(*net.TCPAddr).Port}
}
