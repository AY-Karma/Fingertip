package main

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pion/webrtc/v4"
)

func TestSecurityHeaders(t *testing.T) {
	web, _ := fs.Sub(webFS, "web")
	h := staticHandler(web, webBuild)
	for path, page := range map[string]bool{"/?k=abc": true, "/clock": true, "/app.js": false, "/manifest.webmanifest": false, "/apple-touch-icon.png": false} {
		etag := ""
		for _, want := range []int{200, 304} {
			r := httptest.NewRequest("GET", path, nil)
			r.Header.Set("If-None-Match", etag)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			got := w.Header()
			etag = got.Get("ETag")
			csp := got.Get("Content-Security-Policy")
			if w.Code != want || got.Get("X-Content-Type-Options") != "nosniff" || got.Get("Referrer-Policy") != "no-referrer" ||
				(csp != "") != page || (got.Get("X-Frame-Options") == "DENY") != page {
				t.Errorf("%s: %d, want %d: %v", path, w.Code, want, got)
			}
			if path == "/clock" && strings.Count(csp, "'sha256-") != 2 {
				t.Errorf("the clock's own script and style aren't allowed: %s", csp)
			}
		}
	}
	// Git on Windows can check pages out with CRLF; browsers compare with LF.
	if a, b := pagePolicy([]byte("<script>\r\na\r\n</script>")), pagePolicy([]byte("<script>\na\n</script>")); a != b || !strings.Contains(a, "sha256") {
		t.Errorf("line ends change the policy:\n%s\n%s", a, b)
	}
	// Code that the policy would block without anybody noticing until it's needed.
	b, _ := fs.ReadFile(web, "index.html")
	for _, bad := range []string{" style=", " onclick=", " onload=", "javascript:", "//cdn"} {
		if bytes.Contains(b, []byte(bad)) {
			t.Errorf("index.html has %q, which the page's policy blocks", bad)
		}
	}
}

func TestConnectionLimit(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := &localListener{Listener: ln}
	srv := &http.Server{Handler: http.NotFoundHandler()}
	go srv.Serve(l)
	defer srv.Close()
	count := func() int {
		l.mu.Lock()
		defer l.mu.Unlock()
		n := 0
		for _, c := range l.open {
			n += c
		}
		return n
	}
	var conns []net.Conn
	for range maxConns + 10 {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
	}
	waitFor(t, "connections to be counted", func() bool { return count() == maxConns })
	for _, c := range conns {
		c.Close()
	}
	waitFor(t, "connections to be forgotten", func() bool { return count() == 0 })
	r, err := http.Get("http://" + ln.Addr().String())
	if err != nil {
		t.Fatalf("shut out for good: %v", err)
	}
	r.Body.Close()
}

func TestLogStaysSmall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.log")
	l, err := openFileLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { l.f.Close() }()
	line := bytes.Repeat([]byte("x"), 1<<16)
	for range 60 {
		if _, err := l.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{path, path + ".old"} {
		if st, err := os.Stat(p); err != nil || st.Size() > maxLog+2<<16 || st.Size() == 0 {
			t.Errorf("%s: %v %v", p, st, err)
		}
	}
}

func FuzzPumpFLV(f *testing.F) {
	rnd := rand.New(rand.NewSource(3))
	good := bytes.Join([][]byte{flvHead(), flvFrame(true, 300, rnd), flvFrame(false, 100, rnd)}, nil)
	f.Add(good)
	f.Add(good[:len(good)-50])
	f.Add([]byte("FLV\x01\x01\x00\x00\x00\x09\x00\x00\x00\x00\x09\xff\xff\xff\x00\x00\x00\x00\x00\x00\x00\x17"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if pumpFLV(bytes.NewReader(b), func(au []byte) {
			if len(au) == 0 {
				t.Error("empty frame")
			}
		}) == nil {
			t.Error("ended without an error")
		}
	})
}

func FuzzAVCC(f *testing.F) {
	f.Add([]byte{0, 0, 0, 2, 0x65, 1, 0xff, 0xff, 0xff, 0xff, 1})
	f.Add([]byte{0, 0, 0, 1, 9, 0, 0, 0, 1, 0x67})
	f.Fuzz(func(t *testing.T, b []byte) {
		n := len(b)
		avcConfigToAnnexB(bytes.Clone(b))
		if au, _ := avccToAnnexB(b); len(au) > n {
			t.Errorf("%d bytes became %d", n, len(au))
		}
	})
}

// Whatever a phone sends, the agent must not crash.
func FuzzCtl(f *testing.F) {
	if runtime.GOOS == "windows" {
		f.Skip("it would click and type on this PC")
	}
	for _, m := range []string{`{"t":"ping","t0":1e308}`, `{"t":"p","n":-1,"c":-5,"x":1e300,"y":-1e300}`, `{"t":"p","n":1,"c":9e18}`, `{"t":"abs","x":-1e9}`,
		`{"t":"btn","b":"","d":true}`, `{"t":"key","vk":65535,"d":true}`, `{"t":"combo","mods":[],"s":""}`, `{"t":"clip","id":1,"i":0,"n":-1}`,
		`{"t":"clip","id":1,"i":0,"n":1,"s":"\ud800","paste":true}`, `{"t":"q","q":{"pk":-1,"ls":-300,"rtt":-1,"kbps":1e308}}`,
		`{"t":"screen","d":false}`, `{"t":"screen","d":true}`, `{"t":"kf"}`, `{"t":"release"}`, `{"t":5}`, `[]`, `null`, `{`} {
		f.Add([]byte(m))
	}
	noFFmpeg := func(string, []string, bool, io.Writer) (*exec.Cmd, io.Writer, io.ReadCloser, error) {
		return nil, nil, nil, errors.New("not here")
	}
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		f.Fatal(err)
	}
	pc.Close()
	f.Fuzz(func(t *testing.T, b []byte) {
		s := &session{pc: pc, start: noFFmpeg, in: &inputState{}, ptr: &pointerState{move: moveRelative, place: moveAbsolute, scroll: wheel}, ladder: buildLadder("x264"), live: &encoder{}}
		s.wantCfg = s.ladder[0]
		for range 3 { // the second and third time find what the first left behind
			s.handleCtl(&webrtc.DataChannel{}, b)
			if s.rc.idx < 0 || s.rc.idx >= len(s.ladder) {
				t.Fatalf("quality step %d", s.rc.idx)
			}
		}
		s.close("done")
	})
}
