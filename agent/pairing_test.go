package main

import (
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func pairCall(p http.Handler, method, id string) (int, map[string]string) {
	r := httptest.NewRequest(method, "/pair", nil)
	if id != "" {
		r.Header.Set("X-Pair-Id", id)
	}
	r.Header.Set("User-Agent", "Mozilla/5.0 (iPhone; <evil>)")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	var m map[string]string
	json.Unmarshal(w.Body.Bytes(), &m)
	return w.Code, m
}

func waitState(t *testing.T, p *pairing, id string) map[string]string {
	for range 200 {
		if _, m := pairCall(p, "GET", id); m["state"] != "waiting" {
			return m
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("still waiting")
	return nil
}

func TestPairing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	answer, asked := make(chan bool), make(chan string, 9)
	ask := func(name, addr, code string) bool { asked <- name + " " + code; return <-answer }
	p, err := loadPairing(path, false, ask)
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := pairCall(p, "POST", ""); c != 403 {
		t.Errorf("without the header: %d, want 403", c)
	}
	_, q := pairCall(p, "POST", "new")
	if got := <-asked; got != "iPhone "+q["code"] {
		t.Errorf("the PC was asked about %q, the phone shows %q", got, q["code"])
	}
	if c, _ := pairCall(p, "POST", "new"); c != 409 {
		t.Errorf("second request while asking: %d, want 409", c)
	}
	if _, m := pairCall(p, "GET", q["id"]); m["state"] != "waiting" || m["key"] != "" {
		t.Errorf("before the answer: %v", m)
	}
	answer <- true
	if _, m := pairCall(p, "GET", "guess"); m["key"] != "" {
		t.Error("a wrong id got a key")
	}
	key := waitState(t, p, q["id"])["key"]
	if len(key) != 64 || !knows(p, key) || knows(p, "") || knows(p, key[1:]) {
		t.Errorf("key %q not accepted, or something else is", key)
	}
	if _, m := pairCall(p, "GET", q["id"]); m["key"] != "" {
		t.Error("the key was handed out twice")
	}
	if b, _ := os.ReadFile(path); strings.Contains(string(b), key) {
		t.Error("the key itself is on disk")
	}
	if p2, err := loadPairing(path, false, ask); err != nil || !knows(p2, key) {
		t.Errorf("not paired after a restart (%v)", err)
	}

	_, q = pairCall(p, "POST", "new")
	answer <- false
	if m := waitState(t, p, q["id"]); m["state"] != "refused" || m["key"] != "" {
		t.Errorf("refused: %v", m)
	}
	if c, _ := pairCall(p, "POST", "new"); c != 429 {
		t.Errorf("right after a refusal: %d, want 429", c)
	}
	if p3, err := loadPairing(path, true, ask); err != nil || knows(p3, key) {
		t.Errorf("still paired after -new-token (%v)", err)
	}
}

func knows(p *pairing, key string) bool { ok, _ := p.check(key); return ok }

func TestPairingRunsOut(t *testing.T) {
	ago := func(d time.Duration) time.Time { return time.Now().Add(-d) }
	p := &pairing{path: filepath.Join(t.TempDir(), "devices.json"), devices: []device{
		{"iPhone", hashKey("old"), ago(pairedFor), ""},
		{"iPhone", hashKey("fresh"), ago(pairedFor - time.Minute), ""},
	}}
	if ok, expired := p.check("old"); ok || !expired {
		t.Errorf("after 14 days: ok %v, expired %v", ok, expired)
	}
	if ok, expired := p.check("fresh"); !ok || expired {
		t.Errorf("just before 14 days: ok %v, expired %v", ok, expired)
	}
	if ok, expired := p.check("stranger"); ok || expired {
		t.Errorf("unknown key: ok %v, expired %v", ok, expired)
	}
	p.req = &pairReq{id: "a", state: "allowed", done: time.Now()}
	_, m := pairCall(p, "GET", "a")
	if len(p.devices) != 2 || !knows(p, "fresh") || !knows(p, m["key"]) {
		t.Errorf("pairing again should replace only the expired phone: %v", p.devices)
	}
}

func TestAllowedKeyExpires(t *testing.T) {
	p := &pairing{req: &pairReq{id: "a", state: "allowed", done: time.Now().Add(-2 * collectWithin)}}
	if _, m := pairCall(p, "GET", "a"); m["key"] != "" || len(p.devices) != 0 {
		t.Errorf("a key was handed out late: %v", m)
	}
}

func TestAuthority(t *testing.T) {
	dir := t.TempDir()
	a, err := loadAuthority(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := loadAuthority(dir)
	if err != nil || !b.cert.Equal(a.cert) || !b.key.Equal(a.key) {
		t.Fatalf("a restart changed the authority (%v)", err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(a.cert)
	leaf, err := b.certificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"localhost", "127.0.0.1", b.host + ".local"}
	for _, ip := range lanIPs() {
		names = append(names, ip.ip.String())
	}
	for _, n := range names {
		if _, err := leaf.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: n}); err != nil {
			t.Errorf("%s: %v", n, err)
		}
	}
	// The authority must not count for addresses outside a home network.
	bad, err := a.sign([]net.IP{net.IPv4(8, 8, 8, 8)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bad.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "8.8.8.8"}); err == nil {
		t.Error("a certificate for 8.8.8.8 was accepted")
	}
}

func TestPlainHTTPHoldsNothing(t *testing.T) {
	h := setupHandler(fstest.MapFS{"setup.html": {Data: []byte("port {{PORT}}")}}, []byte("cert"), 8443)
	for path, want := range map[string]int{"/": 200, "/?k=old": 200, "/fingertip.crt": 200, "/offer": 410, "/bye": 410, "/pair": 404, "/app.js": 404} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want {
			t.Errorf("%s: %d, want %d", path, w.Code, want)
		}
		if path == "/" && w.Body.String() != "port 8443" {
			t.Errorf("page: %q", w.Body)
		}
	}
}
