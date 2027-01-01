package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/color"
	"image/png"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

// fakeDesk stands in for the PC's mouse and keyboard in every test, so that none
// of them can move or click anything real.
type fakeDesk struct {
	mu     sync.Mutex
	x, y   int32
	clip   rect // empty: the whole desktop
	shape  windows.Handle
	hidden bool
	broken bool
	clicks [][3]int32 // x, y, button flags
	onMove func(x, y int32)
}

var desk = &fakeDesk{}

func init() {
	if dir, ok := strings.CutPrefix(os.Getenv("FAKE_FFMPEG"), "note "); ok { // as FFmpeg: write down the options
		name := filepath.Join(dir, fmt.Sprint(time.Now().UnixNano()))
		os.WriteFile(name, []byte(strings.Join(os.Args, " ")), 0o600)
		os.Rename(name, name+".txt")
		time.Sleep(time.Minute)
		os.Exit(1)
	}
	sendMouse = desk.mouse
	sendKeys = func([]keyInput) bool { return true }
	cursorPos = func() (int32, int32, bool) {
		desk.mu.Lock()
		defer desk.mu.Unlock()
		return desk.x, desk.y, true
	}
	mousePointer = func() (int32, int32, windows.Handle, bool, bool) {
		desk.mu.Lock()
		defer desk.mu.Unlock()
		h := desk.shape
		if h == 0 {
			h = arrowCursor()
		}
		return desk.x, desk.y, h, !desk.hidden, !desk.broken
	}
	clipRect = func() (rect, bool) {
		desk.mu.Lock()
		defer desk.mu.Unlock()
		return desk.bounds(), true
	}
}

func (d *fakeDesk) bounds() rect {
	if d.clip.ok() {
		return d.clip
	}
	x, y := metric(smXVirtualScreen), metric(smYVirtualScreen)
	return rect{x, y, x + metric(smCXVirtualScreen), y + metric(smCYVirtualScreen)}
}

func (d *fakeDesk) put(x, y int32) { // as if by the PC's own mouse
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.bounds()
	d.x, d.y = clamp32(x, b.left, b.right-1), clamp32(y, b.top, b.bottom-1)
	if d.onMove != nil {
		d.onMove(d.x, d.y)
	}
}

func (d *fakeDesk) mouse(in ...mouseInput) {
	for _, m := range in {
		switch {
		case m.flags&mAbsolute != 0:
			d.put(metric(smXVirtualScreen)+int32(int64(m.dx)*int64(metric(smCXVirtualScreen))>>16),
				metric(smYVirtualScreen)+int32(int64(m.dy)*int64(metric(smCYVirtualScreen))>>16))
		case m.flags&mMove != 0:
			x, y, _ := cursorPos()
			d.put(x+m.dx, y+m.dy)
		case m.flags&(mWheel|mHWheel) == 0:
			d.mu.Lock()
			d.clicks = append(d.clicks, [3]int32{d.x, d.y, int32(m.flags)})
			d.mu.Unlock()
		}
	}
}

func (d *fakeDesk) reset(t testing.TB) {
	clean := func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.x, d.y, d.clip, d.shape, d.hidden, d.broken, d.clicks, d.onMove = 500, 500, rect{}, 0, false, false, nil, nil
	}
	clean()
	t.Cleanup(clean)
}

func TestDrawShape(t *testing.T) {
	const w = 4
	px := func(s string) (b []byte) { // . nothing, # white, b blue, a half see-through red
		for _, c := range s {
			b = append(b, map[rune][]byte{'.': {0, 0, 0, 0}, '#': {255, 255, 255, 0}, 'b': {255, 0, 0, 0}, 'a': {0, 0, 255, 128}}[c]...)
		}
		return
	}
	white, black, none := color.NRGBA{255, 255, 255, 255}, color.NRGBA{A: 255}, color.NRGBA{}
	at := func(s cursorShape, x, y int) color.NRGBA { return s.img.NRGBAAt(x+1, y+1) }
	s, ok := drawShape(px("########"), px(".a......"), w, 1, 0) // with its own transparency
	if !ok || at(s, 1, 0) != (color.NRGBA{255, 0, 0, 128}) || at(s, 0, 0).A != 0 || s.hotX != 2 || s.hotY != 1 {
		t.Errorf("colour: %v %+v", ok, s)
	}
	s, _ = drawShape(px(".##..###"), px("b..b...."), w, 0, 0) // the mask says what shows
	if blue := (color.NRGBA{0, 0, 255, 255}); at(s, 0, 0) != blue || at(s, 1, 0) != none || at(s, 3, 0) != blue || at(s, 0, 1) != black {
		t.Errorf("masked colour: %+v", s.img.Pix)
	}
	s, _ = drawShape(px("..##"+"####"+"####"+".#.#"+"...."+"...."), nil, w, 3, 2) // black, white, see-through, inverted
	if at(s, 0, 0) != black || at(s, 1, 0) != white || at(s, 3, 0) != black || at(s, 2, 0) != white || at(s, 3, -1) != white || at(s, 0, 2) != none {
		t.Errorf("black and white: %+v", s.img.Pix)
	}
	if s.img.Rect.Dx() != w+2 || s.img.Rect.Dy() != 5 {
		t.Errorf("size %v", s.img.Rect)
	}
	if _, ok := drawShape(px("...."), nil, w, 0, 0); ok {
		t.Error("half a pointer was taken")
	}
}

// Windows' real pointers, and one far too large for a message.
func TestShapeMessage(t *testing.T) {
	big := make([]byte, 4*512*512)
	for i := range big {
		big[i] = byte(i * i >> 7)
	}
	huge, _ := drawShape(big, big, 512, 100, 300)
	shapes := []cursorShape{huge}
	for _, id := range systemCursors {
		if s, ok := readShape(systemCursor(id)); ok {
			shapes = append(shapes, s)
		} else {
			t.Errorf("can't read pointer %d", id)
		}
	}
	for i, s := range shapes {
		var m struct {
			ID, HX, HY int
			K          float64
			PNG        []byte
		}
		b := s.message(7)
		if err := json.Unmarshal(b, &m); err != nil || m.ID != 7 || len(b) > 60000 {
			t.Fatalf("shape %d: %v, %d bytes", i, err, len(b))
		}
		img, err := png.Decode(bytes.NewReader(m.PNG))
		if err != nil {
			t.Fatal(err)
		}
		size := func(v int) float64 { return float64(v) * m.K / s.scale }
		if d := size(img.Bounds().Dx()) - float64(s.img.Rect.Dx()); d > 0 || d < -8 {
			t.Errorf("shape %d changed size by %v", i, d)
		}
		if d := size(m.HX) - float64(s.hotX); d > 0 || d < -8 {
			t.Errorf("shape %d points %v further", i, d)
		}
	}
}

func TestShapeBook(t *testing.T) {
	var b shapeBook
	now := time.Now()
	content := map[windows.Handle]byte{}
	reads := 0
	read := func(h windows.Handle) (cursorShape, bool) {
		reads++
		if h == arrowCursor() {
			return drawShape(make([]byte, 4), []byte{1, 1, 1, 255}, 1, 0, 0)
		}
		v, ok := content[h]
		if !ok {
			return cursorShape{}, false
		}
		return drawShape(make([]byte, 4), []byte{v, v, 9, 255}, 1, 0, 0)
	}
	look := func(h windows.Handle, wait time.Duration, wantID int, wantPicture bool) {
		t.Helper()
		now = now.Add(wait)
		if id, p := b.number(h, now, read); id != wantID || (p != nil) != wantPicture {
			t.Errorf("shape %d: number %d, picture %v; want %d, %v", h, id, p != nil, wantID, wantPicture)
		}
	}
	content[1e6], content[2e6] = 10, 20
	look(1e6, 0, 1, true)
	look(2e6, cursorTick, 2, true)
	look(1e6, cursorTick, 1, false) // sent before
	n := reads
	for range 10 {
		look(1e6, cursorTick, 1, false)
	}
	if reads != n {
		t.Error("read again for no reason")
	}
	content[1e6] = 30 // Windows gave the handle to another picture
	look(1e6, time.Second, 3, true)
	look(3e6, cursorTick, 0, false) // gone already
	look(3e6, time.Second, 4, true) // still not there: the arrow
	for i := range keepShapes {     // the phone forgets the oldest
		content[windows.Handle(4e6+i)] = byte(100 + i)
		look(windows.Handle(4e6+i), cursorTick, 5+i, true)
	}
	look(2e6, cursorTick, 5+keepShapes, true)
}

// The phone hears about its own moves twice a second, about any other at once.
func TestCursorFeed(t *testing.T) {
	var f cursorFeed
	now, sent := time.Now(), 0
	at := cursorAt{Shape: 1, W: 2560, H: 1440}
	run := func(ticks int, change func(), surprise bool) int {
		n := sent
		for range ticks {
			now = now.Add(cursorTick)
			change()
			if m := f.next(at, surprise, now); m != nil {
				if sent++; m.I != sent || m.X != at.X {
					t.Fatalf("sent %+v", *m)
				}
			}
		}
		return sent - n
	}
	still := func() {}
	if n := run(1, still, false); n != 1 {
		t.Error("the first one is missing")
	}
	if n := run(300, still, false); n != 5 {
		t.Errorf("%d repeats, want 5", n)
	}
	if n := run(300, still, false); n != 0 {
		t.Errorf("%d while nothing happens", n)
	}
	if n := run(300, func() { at.N++; at.X++ }, false); n < 15 || n > 20 { // 10 s of the phone moving it
		t.Errorf("%d messages in 10 s of the phone's own moves", n)
	}
	if n := run(30, still, false); n != 1 || f.told.N != at.N {
		t.Errorf("%d messages when they end, want 1", n)
	}
	if n := run(30, func() { at.X++ }, true); n != 30 {
		t.Errorf("%d of 30 surprises sent", n)
	}
	at.Shape = 0
	if n := run(1, still, false); n != 1 {
		t.Error("hiding it wasn't sent")
	}
}

func TestPointerLook(t *testing.T) {
	desk.reset(t)
	p := &pointerState{move: moveRelative, place: moveAbsolute}
	look := func(what string, wantSurprise bool) cursorAt {
		t.Helper()
		at, _, surprise, busy, ok := p.look()
		if !ok || busy || surprise != wantSurprise {
			t.Errorf("%s: surprise %v, want %v (%v %v)", what, surprise, wantSurprise, busy, ok)
		}
		return at
	}
	look("first", true)
	look("still", false)
	p.update(ctlMsg{N: 1, X: 10, Y: -20})
	p.update(ctlMsg{N: 3, X: 30, Y: -30})
	if at := look("moved by the phone", false); at.X != 530 || at.Y != 470 || at.N != 3 {
		t.Errorf("at %+v", at)
	}
	desk.put(700, 700)
	look("moved at the PC", true)
	p.update(ctlMsg{N: 4, X: 30, Y: -30, A: &[3]float64{0.25, 0.5, 1}})
	look("placed", false)
	p.update(ctlMsg{N: 5, X: -99999, Y: -30})
	if at := look("against the edge", false); at.X != at.Bounds[0] {
		t.Errorf("at %+v", at)
	}
	desk.mu.Lock()
	desk.clip = rect{100, 100, 300, 300}
	desk.mu.Unlock()
	desk.put(200, 200)
	if at := look("locked in by an app", true); at.Bounds != [4]int32{100, 100, 300, 300} {
		t.Errorf("bounds %v", at.Bounds)
	}
	p.update(ctlMsg{N: 6, X: 0, Y: -30})
	if at := look("against the lock", false); at.X != 299 {
		t.Errorf("at %+v", at)
	}
	p.update(ctlMsg{N: 6, X: 0, Y: -30})
	look("a repeat", false)
	p.update(ctlMsg{N: 6, X: 0, Y: -30, Ask: true})
	look("the phone asks", true)
	look("once", false)
	p.act(func() {
		if _, _, _, busy, _ := p.look(); !busy {
			t.Error("a look in the middle of a click")
		}
	})
}

// A click must land where the phone showed the pointer, whichever message comes
// first and whatever happened at the PC meanwhile.
func TestClickWhereSeen(t *testing.T) {
	m := capturedMonitor()
	place := func(x, y int32, count float64) *[3]float64 {
		return &[3]float64{float64(x) / float64(m.right-1), float64(y) / float64(m.bottom-1), count}
	}
	seen := ctlMsg{T: "p", N: 3, X: 40, Y: 0, A: place(540, 500, 1)} // on ctl, just before the press
	after := ctlMsg{T: "p", N: 4, C: 1, X: 90, Y: 0}
	for name, first := range map[string][]ctlMsg{
		"in order":           {{T: "p", N: 1, X: 10}, {T: "p", N: 2, X: 40}},
		"all moves lost":     nil,
		"a later move early": {after},
		"a late one":         {{T: "p", N: 2, X: 40}, {T: "p", N: 1, X: 10}},
	} {
		desk.reset(t)
		s := &session{in: &inputState{}, ptr: &pointerState{move: moveRelative, place: moveAbsolute, scroll: wheel}}
		send := func(c ctlMsg) {
			b, _ := json.Marshal(c)
			s.handleCtl(nil, b)
		}
		for _, c := range first {
			send(c)
		}
		desk.put(1200, 900) // somebody bumps the mouse; the phone doesn't know yet
		send(seen)
		send(ctlMsg{T: "btn", B: "l", D: true})
		send(after)
		send(ctlMsg{T: "btn", B: "l"})
		want := [][3]int32{{540, 500, mLeftDown}, {590, 500, mLeftUp}}
		if len(desk.clicks) != 2 || desk.clicks[0] != want[0] || desk.clicks[1] != want[1] {
			t.Errorf("%s: clicked at %v, want %v", name, desk.clicks, want)
		}
	}
}

// connectPhone offers a connection the way a phone does. started lists the options
// of the FFmpegs it caused.
func connectPhone(t *testing.T, header map[string]string) (s *session, got chan string, started func() []string) {
	dir := t.TempDir()
	t.Setenv("FAKE_FFMPEG", "note "+dir)
	kind := "x264"
	old := chosenEncoder.Swap(&kind)
	var ips []string
	for _, ip := range lanIPs() {
		ips = append(ips, ip.ip.String())
	}
	sort.Strings(ips)
	rtc := &rtcAPI{api: loopbackAPI(t, false), addrs: strings.Join(ips, " ")}
	pc, _, got := phoneWithCtl(t)
	b, _ := json.Marshal(pc.LocalDescription())
	r := httptest.NewRequest("POST", "/offer", bytes.NewReader(b))
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	handleOffer(w, r, rtc, os.Args[0])
	t.Cleanup(func() { closeCurrent("test over"); chosenEncoder.Store(old) })
	var ans webrtc.SessionDescription
	if err := json.Unmarshal(w.Body.Bytes(), &ans); err != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if err := pc.SetRemoteDescription(ans); err != nil {
		t.Fatal(err)
	}
	curMu.Lock()
	defer curMu.Unlock()
	return cur, got, func() (args []string) {
		names, _ := filepath.Glob(filepath.Join(dir, "*.txt")) // in the order they started
		for _, n := range names {
			b, _ := os.ReadFile(n)
			args = append(args, string(b))
		}
		return
	}
}

// Whoever can't draw the pointer keeps it in the video.
func TestWhoDrawsThePointer(t *testing.T) {
	heard := func(got chan string, prefix string, d time.Duration) string {
		for end := time.After(d); ; {
			select {
			case m := <-got:
				if strings.HasPrefix(m, prefix) {
					return m
				}
			case <-end:
				return ""
			}
		}
	}
	// This plain phone has no "ptr" channel, so everything comes over "ctl".
	t.Run("new page", func(t *testing.T) {
		desk.reset(t)
		s, got, started := connectPhone(t, map[string]string{"X-Cursor": "on"})
		if m := heard(got, `{"hx"`, 5*time.Second); !strings.Contains(m, `"t":"shape"`) {
			t.Fatalf("no picture: %q", m)
		}
		var at cursorAt
		if json.Unmarshal([]byte(heard(got, `{"t":"at"`, time.Second)), &at); at.X != 500 || at.Y != 500 || at.Shape != 1 {
			t.Errorf("at %+v", at)
		}
		waitFor(t, "FFmpeg", func() bool { return len(started()) == 1 })
		if a := started()[0]; !strings.Contains(a, "draw_mouse=0") {
			t.Errorf("pointer in the video: %s", a)
		}
		// Windows stops telling: the video shows it again.
		desk.mu.Lock()
		desk.broken = true
		desk.mu.Unlock()
		s.mu.Lock()
		s.live, s.next = s.next, nil // as if it had delivered a picture
		s.mu.Unlock()
		waitFor(t, "a new FFmpeg", func() bool { return len(started()) == 2 })
		if a := started()[1]; !strings.Contains(a, "draw_mouse=1") {
			t.Errorf("no pointer at all: %s", a)
		}
		s.mu.Lock()
		s.live, s.next = s.next, nil
		s.mu.Unlock()
		if heard(got, `{"t":"nocur"`, time.Second) == "" {
			t.Error("the phone still draws its own")
		}
	})
	for name, header := range map[string]map[string]string{"old page": nil, "unreadable": {"X-Cursor": "on"}} {
		t.Run(name, func(t *testing.T) {
			desk.reset(t)
			desk.broken = name == "unreadable"
			_, got, started := connectPhone(t, header)
			waitFor(t, "FFmpeg", func() bool { return len(started()) == 1 })
			if a := started()[0]; !strings.Contains(a, "draw_mouse=1") {
				t.Errorf("no pointer in the video: %s", a)
			}
			if m := heard(got, `{"t":"at"`, 500*time.Millisecond); m != "" {
				t.Errorf("sent %s", m)
			}
		})
	}
}

// The phone's side, in Node because there is no browser in these tests.
func TestPhonePointer(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("needs Node")
	}
	out, err := exec.Command(node, "cursor_test.js").CombinedOutput()
	if err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

// Losing sight of the pointer while an encoder is on its way must not leave the
// phone without one: that encoder was started without the pointer.
func TestPointerInVideoWaitsForSwitch(t *testing.T) {
	s := &session{live: &encoder{}, next: &encoder{}, phoneDraws: true, screenOff: true} // screenOff: starts no FFmpeg
	s.pointerInVideo()
	if s.mouseInVideo {
		t.Fatal("asked for the pointer during a switch, which would be forgotten")
	}
	s.next = nil
	s.pointerInVideo()
	if !s.mouseInVideo {
		t.Fatal("the pointer isn't put in the video after the switch")
	}
}
