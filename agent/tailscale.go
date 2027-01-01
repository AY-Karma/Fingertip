package main

// Away from home, through the user's own Tailscale network. Off by default.
//
// "tailscale serve" gives this PC an address like https://my-pc.tail1234.ts.net
// with a real certificate, for devices in the user's Tailscale network only. It
// passes each request on to a port that listens on this PC alone. Fingertip never
// asks for Funnel, which would open the page to the internet, and refuses requests
// that came in through it.
//
// Serve runs as a child process, without --bg, so the address exists only while
// Fingertip runs. Left behind, it would send phones, and the keys they hold, to
// whatever program takes the port next.
//
// Only the page and the connection setup go through Serve. The video goes straight
// to the PC's Tailscale address, on the normal media port (see awayTCP).

import (
	"bytes"
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/ice/v4"
)

// tsRange4 is shared: some mobile and home providers use it too. An address in it
// counts only after Tailscale itself has said that it's this PC's.
var (
	tsRange4 = netip.MustParsePrefix("100.64.0.0/10")
	tsRange6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48") // Tailscale's own
)

func isTailscaleIP(ip netip.Addr) bool { return tsRange4.Contains(ip) || tsRange6.Contains(ip) }

// awayStatus is what a settings window needs to know.
type awayStatus struct {
	On    bool   `json:"on"`
	State string `json:"state"` // off, starting, ready, missing, notRunning, signedOut, notApproved, stopped, noDNS, noHTTPS, portTaken, public or failed
	Text  string `json:"text"`  // the same for people, with what to do about it
	URL   string `json:"url"`   // only when ready
	Link  string `json:"link"`  // how the last phone that came this way was reached: home, direct, relay or "" (unknown)
}

var awayTexts = map[string]string{
	"off":         "Off. Phones connect on your home network only.",
	"starting":    "Asking Tailscale…",
	"ready":       "On. Phones signed in to your Tailscale network can reach this PC from anywhere.",
	"missing":     "Tailscale isn't installed on this PC. Get it from tailscale.com, sign in, and put it on your phone too.",
	"notRunning":  "Tailscale isn't running on this PC. Open Tailscale from the Start menu.",
	"signedOut":   "Tailscale is signed out on this PC. Click its icon by the clock and sign in.",
	"notApproved": "Your Tailscale network has to approve this PC first. Do that in Tailscale's admin console, on the Machines page.",
	"stopped":     "Tailscale is disconnected on this PC. Click its icon by the clock and connect.",
	"noDNS":       "Turn on MagicDNS in Tailscale's admin console, on the DNS page. This PC has no name in your Tailscale network without it.",
	"noHTTPS":     "Turn on HTTPS Certificates in Tailscale's admin console, on the DNS page. It puts this PC's name in a public list of certificates, so rename the PC in Tailscale first if the name is private.",
	"portTaken":   "Tailscale already serves something else at this PC's address. Turn that off, or pick another port, for example: fingertip -away 10443",
	"public":      "Tailscale Funnel has opened this PC's address to the internet, so Fingertip closed its side. Turn Funnel off with: tailscale funnel --https=443 off",
	"failed":      "Tailscale couldn't share Fingertip. The log says why. If your Tailscale is older than version 1.52, update it.",
}

type tailnet struct {
	path   string // remembers the choice
	server func(http.Handler) *http.Server
	// run is one tailscale command. serve is one that keeps running until stop.
	run   func(ctx context.Context, args ...string) ([]byte, error)
	serve func(args ...string) (stop func(), done <-chan struct{}, err error)

	poke chan struct{} // look at Tailscale again now
	busy sync.Mutex    // one look at a time; guards the next four
	stop func()        // ends serve; nil when it isn't running
	done <-chan struct{}
	at   int // the port serve was started for
	ln   net.Listener

	refused, crowded rareLog
	mu               sync.Mutex
	want             awayChoice
	st               awayStatus
	looked           time.Time
	host             string // the only name a request may be for, with the port unless it's 443
	secret           string // see trusted
	ips              []netip.Addr
	open             map[netip.Addr]int // requests per device
}

type awayChoice struct {
	On   bool `json:"on"`
	Port int  `json:"port"`
}

// away is off until startAway runs. Everything here copes with that.
var away = &tailnet{}

// startAway reads the choice, or sets it if there's a new one from the command
// line: on, off or a port number.
func startAway(dir, choice string, server func(http.Handler) *http.Server, h http.Handler) error {
	t := &tailnet{path: filepath.Join(dir, "away.json"), server: server, run: runTailscale, serve: serveTailscale}
	if err := t.load(choice); err != nil {
		return err
	}
	away = t
	return t.start(h)
}

func (t *tailnet) load(choice string) error {
	t.want.Port = 443
	b, err := os.ReadFile(t.path)
	if err == nil {
		err = json.Unmarshal(b, &t.want)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("%s can't be read (%v): away from home is off", t.path, err)
		t.want = awayChoice{Port: 443}
	}
	switch choice {
	case "":
		return nil
	case "on":
		return t.set(true)
	case "off":
		return t.set(false)
	}
	port, err := strconv.Atoi(choice)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("bad -away %q (use on, off or a port number)", choice)
	}
	t.want.Port = port
	return t.set(true)
}

func (t *tailnet) start(h http.Handler) error {
	ln, err := net.Listen("tcp4", "127.0.0.1:0") // no other device can reach this
	if err != nil {
		return err
	}
	t.ln, t.secret, t.poke = ln, randomHex(32), make(chan struct{}, 1)
	go t.server(t.trusted(h)).Serve(ln)
	go func() {
		for {
			t.look()
			wait := time.Minute
			if st := t.current(); st.State == "off" {
				wait = 24 * time.Hour // until set pokes
			} else if st.State != "ready" {
				wait = 15 * time.Second
			}
			t.busy.Lock()
			done := t.done
			t.busy.Unlock()
			select {
			case <-t.poke:
			case <-done: // nil, so never, when serve isn't running
				time.Sleep(time.Second)
			case <-time.After(wait):
			}
		}
	}()
	return nil
}

// set turns it on or off and remembers that.
func (t *tailnet) set(on bool) error {
	t.mu.Lock()
	t.want.On = on
	b, _ := json.Marshal(t.want)
	t.mu.Unlock()
	t.again()
	return writeWhole(t.path, b)
}

func (t *tailnet) again() {
	select {
	case t.poke <- struct{}{}: // nil, so never, before start
	default:
	}
}

// status is cheap enough to ask every second. It answers with what was last seen
// and has Tailscale asked again if that is a while ago.
func (t *tailnet) status() awayStatus {
	t.mu.Lock()
	old := t.want.On && time.Since(t.looked) > 5*time.Second
	t.mu.Unlock()
	if old {
		t.again()
	}
	return t.current()
}

func (t *tailnet) current() awayStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.st
	st.On = t.want.On
	if !st.On {
		st = awayStatus{State: "off"}
	} else if st.State == "" || st.State == "off" {
		st.State = "starting"
	}
	st.Text = awayTexts[st.State]
	return st
}

// tsStatus is the part of "tailscale status --json" that matters here.
type tsStatus struct {
	BackendState   string
	CertDomains    []string
	CurrentTailnet *struct{ MagicDNSEnabled bool }
	Self           *tsPeer
	Peer           map[string]*tsPeer
}

type tsPeer struct {
	DNSName, CurAddr, Relay string
	TailscaleIPs            []netip.Addr
}

// tsServe is the part of "tailscale serve status --json" that matters here.
type tsServe struct {
	TCP map[string]json.RawMessage
	Web map[string]struct {
		Handlers map[string]struct{ Proxy string }
	}
	AllowFunnel map[string]bool
	Foreground  map[string]*tsServe
}

// uses tells whether anything is served at port, and whether that includes target.
func (c *tsServe) uses(port, target string) (taken, ours, public bool) {
	if c == nil {
		return
	}
	_, taken = c.TCP[port]
	for hp, w := range c.Web {
		if strings.HasSuffix(hp, ":"+port) {
			taken = true
			ours = ours || w.Handlers["/"].Proxy == target
		}
	}
	for hp, on := range c.AllowFunnel {
		public = public || on && strings.HasSuffix(hp, ":"+port)
	}
	for _, f := range c.Foreground {
		a, b, p := f.uses(port, target)
		taken, ours, public = taken || a, ours || b, public || p
	}
	return
}

// look asks Tailscale how things are, and starts or ends serve to match.
func (t *tailnet) look() {
	t.busy.Lock()
	defer t.busy.Unlock()
	t.mu.Lock()
	want := t.want
	t.mu.Unlock()
	if !want.On {
		t.endServe()
		t.saw("off", nil, 0)
		return
	}
	state, st := t.ask()
	if state != "" {
		t.endServe()
		t.saw(state, nil, 0)
		return
	}
	port := strconv.Itoa(want.Port)
	target := fmt.Sprintf("http://%s/%s", t.ln.Addr(), t.secret)
	taken, ours, public := t.served(port, target)
	if t.stop != nil && (ended(t.done) || t.at != want.Port || !ours) { // someone reset Serve, or it stopped by itself
		t.endServe()
		taken, ours, public = t.served(port, target)
	}
	// The one that just ended, here or in a copy of Fingertip that this one takes
	// over from, needs a moment to disappear.
	for i := 0; i < 10 && taken && !public && t.stop == nil; i++ {
		time.Sleep(300 * time.Millisecond)
		taken, ours, public = t.served(port, target)
	}
	switch {
	case public:
		t.endServe()
		state = "public"
	case ours && t.stop != nil:
		state = "ready"
	case taken:
		state = "portTaken"
	default:
		stop, done, err := t.serve("serve", "--yes", "--https="+port, target)
		if err != nil {
			log.Printf("tailscale serve: %v", err)
			t.saw("failed", nil, 0)
			return
		}
		t.stop, t.done, t.at = stop, done, want.Port
		state = "failed"
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end) && !ended(done); time.Sleep(200 * time.Millisecond) {
			if _, ours, public = t.served(port, target); ours && !public {
				state = "ready"
				break
			}
		}
		if state != "ready" {
			t.endServe()
		}
	}
	t.saw(state, st, want.Port)
}

func ended(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

func (t *tailnet) endServe() {
	if t.stop != nil {
		t.stop()
		t.stop, t.done = nil, nil
	}
}

func (t *tailnet) command(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return t.run(ctx, args...)
}

// ask returns what is in the way, or "" and how this PC is known to Tailscale.
func (t *tailnet) ask() (string, *tsStatus) {
	b, err := t.command("status", "--json", "--peers=false")
	if errors.Is(err, exec.ErrNotFound) {
		return "missing", nil
	}
	var st tsStatus
	if json.Unmarshal(b, &st) != nil || st.BackendState == "" {
		return "notRunning", nil
	}
	switch st.BackendState {
	case "Running":
	case "NeedsLogin":
		return "signedOut", nil
	case "NeedsMachineAuth":
		return "notApproved", nil
	case "Stopped":
		return "stopped", nil
	default: // it's on its way
		return "starting", nil
	}
	if st.Self == nil || st.Self.DNSName == "" || st.CurrentTailnet == nil || !st.CurrentTailnet.MagicDNSEnabled {
		return "noDNS", nil
	}
	if len(st.CertDomains) == 0 { // serve would wait for somebody to click a link it prints
		return "noHTTPS", nil
	}
	return "", &st
}

func (t *tailnet) served(port, target string) (taken, ours, public bool) {
	b, err := t.command("serve", "status", "--json")
	var c tsServe
	if err != nil || json.Unmarshal(b, &c) != nil {
		return
	}
	return c.uses(port, target)
}

// saw takes over what look found. Requests are let in only while it's ready.
func (t *tailnet) saw(state string, st *tsStatus, port int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	was := t.st
	t.looked = time.Now()
	t.st = awayStatus{State: state, Link: was.Link}
	t.host, t.ips = "", nil
	if state == "ready" {
		t.host = strings.ToLower(strings.TrimSuffix(st.Self.DNSName, "."))
		if port != 443 {
			t.host += ":" + strconv.Itoa(port)
		}
		t.st.URL = "https://" + t.host
		for _, ip := range st.Self.TailscaleIPs {
			if isTailscaleIP(ip) {
				t.ips = append(t.ips, ip)
			}
		}
	}
	if state != was.State && (state != "off" || was.State != "") {
		log.Print(strings.TrimSpace("away from home: " + awayTexts[state] + " " + t.st.URL))
	}
}

// owns tells whether ip is this PC's own Tailscale address, while this is on.
func (t *tailnet) owns(ip netip.Addr) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.want.On && slices.Contains(t.ips, ip.Unmap())
}

// ---------- requests from Serve ----------

type awayPeer struct {
	ip   netip.Addr
	user string // who is signed in to Tailscale there, as Tailscale says; may be empty
}

type awayKey struct{}

// fromAway returns who sent r, if it came through Tailscale.
func fromAway(r *http.Request) (awayPeer, bool) {
	p, ok := r.Context().Value(awayKey{}).(awayPeer)
	return p, ok
}

// maxRequests is per device, like maxConns. All devices share Serve's connections
// to Fingertip, so here it's requests that are counted.
const maxRequests = maxConns

// trusted lets in only what Tailscale passes on, and then believes what it says
// about who is asking. Anything on this PC can connect to the port and write the
// same headers: another Windows user, a web page, some other proxy. What they
// don't have is the secret, which Serve puts in front of the path because it's in
// the address it was given. Phones never see it.
//
// Someone who gets around this gains a false name in the question at the PC and
// a connection limit of their own. Pairing needs a Yes there all the same.
func (t *tailnet) trusted(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		t.mu.Lock()
		host, ok := t.host, t.want.On && t.host != ""
		t.mu.Unlock()
		if !ok || subtle.ConstantTimeCompare([]byte(first), []byte(t.secret)) != 1 {
			http.NotFound(w, r)
			return
		}
		from := r.Header.Values("X-Forwarded-For") // Serve replaces what the device sent
		var p awayPeer
		if len(from) == 1 {
			p.ip, _ = netip.ParseAddr(from[0])
			p.ip = p.ip.Unmap()
		}
		// A request from the internet, through Funnel, has a public address and says so.
		if !isTailscaleIP(p.ip) || r.Header.Get("Tailscale-Funnel-Request") != "" || !strings.EqualFold(r.Host, host) {
			t.refused.note("refused a request that isn't from your Tailscale network", strings.Join(from, " "))
			http.Error(w, "not from your Tailscale network", http.StatusForbidden)
			return
		}
		p.user = plainUser(r.Header.Get("Tailscale-User-Login"))
		if !t.enter(p.ip) {
			t.crowded.note("too many requests from one device", p.ip.String())
			http.Error(w, "too many requests", http.StatusTooManyRequests)
			return
		}
		defer t.exit(p.ip)
		r = r.Clone(context.WithValue(r.Context(), awayKey{}, p))
		r.URL.Path, r.URL.RawPath = "/"+rest, ""
		r.RemoteAddr = net.JoinHostPort(p.ip.String(), "0")
		h.ServeHTTP(w, r)
	})
}

func (t *tailnet) enter(ip netip.Addr) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.open[ip] >= maxRequests {
		return false
	}
	if t.open == nil {
		t.open = map[netip.Addr]int{}
	}
	t.open[ip]++
	return true
}

func (t *tailnet) exit(ip netip.Addr) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.open[ip]--; t.open[ip] == 0 {
		delete(t.open, ip)
	}
}

// plainUser is a sign-in name fit for the question at the PC: one short word.
func plainUser(s string) string {
	s = strings.Map(func(c rune) rune {
		if c < 128 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("@._+-", c)) {
			return c
		}
		return -1
	}, s)
	return s[:min(len(s), 60)]
}

// whereFrom words where a request comes from, for the question at the PC.
func whereFrom(r *http.Request) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	p, ok := fromAway(r)
	if !ok {
		return host
	}
	if p.user == "" {
		return host + ", over Tailscale"
	}
	return host + ", over Tailscale, signed in as " + p.user
}

// setupLink adds the address to the setup page, so that a phone with Tailscale can
// skip the certificate steps. The name isn't secret: the certificate made it public.
func setupLink(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if st := away.current(); r.URL.Path == "/away" && st.URL != "" {
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, map[string]string{"url": st.URL})
			return
		}
		h.ServeHTTP(w, r)
	})
}

// ---------- the way to the phone ----------

// awayKbps is the most a phone away from home starts at. The PC's own link says
// nothing about a mobile connection or a hotel's Wi-Fi. It climbs from there.
const awayKbps = 4000

// awayRung is the step such a connection starts on at most.
func awayRung(ladder []encCfg, link string) int {
	if link == "home" {
		return 0
	}
	for i, c := range ladder {
		if c.kbps <= awayKbps {
			return i
		}
	}
	return len(ladder) - 1
}

// linkOf tells how the phone that sent r is reached, and how fast the PC's own
// link to it is if it's in the same home: "home", "direct" (straight over the
// internet), "relay" (through Tailscale's servers, slower) or "" if unknown.
func linkOf(r *http.Request) (link string, mbps float64) {
	p, ok := fromAway(r)
	if !ok {
		a, _ := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
		if a == nil {
			return "home", 0
		}
		return "home", linkMbps(a.IP)
	}
	link, addr := away.route(r.Context(), p.ip)
	if link == "home" {
		if c, err := net.Dial("udp", addr); err == nil { // sends nothing, just picks the way
			mbps = linkMbps(c.LocalAddr().(*net.UDPAddr).IP)
			c.Close()
		}
	}
	return link, mbps
}

// route asks Tailscale how it reaches a device. An iPhone at home with Tailscale
// on uses the same address as away, so "home" is found from where its packets go.
func (t *tailnet) route(ctx context.Context, ip netip.Addr) (link, addr string) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	b, err := t.run(ctx, "status", "--json")
	var st tsStatus
	if err != nil || json.Unmarshal(b, &st) != nil {
		return "", ""
	}
	for _, p := range st.Peer {
		if p == nil || !slices.Contains(p.TailscaleIPs, ip) {
			continue
		}
		ap, err := netip.ParseAddrPort(p.CurAddr)
		switch {
		case err == nil && isLocal(ap.Addr(), localPrefixes()):
			link, addr = "home", p.CurAddr
		case err == nil:
			link = "direct"
		case p.Relay != "":
			link = "relay"
		}
	}
	t.mu.Lock()
	t.st.Link = link
	t.mu.Unlock()
	return link, addr
}

// ---------- media addresses ----------

// offered tells whether the media socket may use ip. Everything stays as it was
// except for Tailscale's range: only this PC's own address there, and only while
// this is on.
func offered(ip net.IP) bool {
	a, ok := netip.AddrFromSlice(ip)
	a = a.Unmap()
	return ok && (!isTailscaleIP(a) || away.owns(a))
}

// mediaIPs lists the addresses the media socket should be on now. addrs is
// net.InterfaceAddrs, which also shows whether the adapter is there at all.
func mediaIPs(lan []lanIP, addrs []net.Addr) []string {
	var out []string
	for _, ip := range lan {
		out = append(out, ip.ip.String())
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
			if ip, _ := netip.AddrFromSlice(n.IP.To4()); tsRange4.Contains(ip) && away.owns(ip) {
				out = append(out, ip.String())
			}
		}
	}
	slices.Sort(out)
	return out
}

// awayTCP is a second way in for the video, at the PC's own Tailscale address.
//
// Safari sends WebRTC's UDP packets only from the phone's Wi-Fi or mobile address,
// which leads past Tailscale, so on an iPhone they don't arrive. (It would use the
// Tailscale address too after the user allows the microphone, which a remote
// control has no business asking for.) TCP it leaves to iOS to route. Browsers
// prefer UDP and use this only when that doesn't get through: over TCP one lost
// packet holds up the ones behind it.
func awayTCP(port int) ice.TCPMux {
	addrs, _ := net.InterfaceAddrs()
	for _, s := range mediaIPs(nil, addrs) { // no home addresses: at most Tailscale's
		ln, err := net.Listen("tcp4", net.JoinHostPort(s, strconv.Itoa(port)))
		if err != nil {
			log.Printf("away from home: video over TCP isn't possible, iPhones may not connect: %v", err)
			return nil
		}
		return newAwayTCP(ln)
	}
	return nil
}

// A slow connection may have this much waiting. Beyond it packets are dropped, which
// the phone reports as loss, and the quality goes down. Waiting would only add delay.
const awayQueue = 128 << 10

func newAwayTCP(ln net.Listener) ice.TCPMux {
	return ice.NewTCPMuxDefault(ice.TCPMuxParams{
		Listener: &awayListener{localListener{Listener: ln}}, ReadBufferSize: 64, WriteBufferSize: awayQueue,
		FirstStunBindTimeout: 5 * time.Second, AliveDurationForConnFromStun: 10 * time.Second,
	})
}

// awayListener takes connections from the Tailscale network only. What is said over
// them still has to know the names from an offer, which needs a paired phone.
type awayListener struct{ localListener }

func (l *awayListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if ap, err := netip.ParseAddrPort(c.RemoteAddr().String()); err == nil && isTailscaleIP(ap.Addr()) {
			if cc := l.count(c, ap.Addr()); cc != nil {
				if t, ok := c.(*net.TCPConn); ok {
					t.SetWriteBuffer(awayQueue)
				}
				return cc, nil
			}
		}
		c.Close()
		l.refused.note("refused a video connection", c.RemoteAddr().String())
	}
}

type closeBoth [2]io.Closer

func (b closeBoth) Close() error { return errors.Join(b[0].Close(), b[1].Close()) }

// ---------- the tailscale program ----------

// findTailscale looks where its installer puts it, then in PATH.
func findTailscale() (string, error) {
	p := filepath.Join(cmp.Or(os.Getenv("ProgramFiles"), `C:\Program Files`), "Tailscale", "tailscale.exe")
	if _, err := os.Stat(p); err == nil {
		return p, nil
	}
	p, err := exec.LookPath("tailscale")
	if err != nil {
		return "", exec.ErrNotFound
	}
	return p, nil
}

func runTailscale(ctx context.Context, args ...string) ([]byte, error) {
	p, err := findTailscale()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, p, args...)
	hideWindow(cmd)
	return cmd.Output()
}

func serveTailscale(args ...string) (func(), <-chan struct{}, error) {
	p, err := findTailscale()
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.Command(p, args...)
	hideWindow(cmd)
	var said bytes.Buffer
	cmd.Stderr = &said
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	attachToJob(cmd.Process) // it goes when Fingertip goes, even in a crash
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		err := cmd.Wait()
		select {
		case <-stopped:
		default:
			log.Printf("tailscale serve ended (%v): %s", err, bytes.TrimSpace(said.Bytes()))
		}
		close(done)
	}()
	return sync.OnceFunc(func() { close(stopped); cmd.Process.Kill(); <-done }), done, nil
}
