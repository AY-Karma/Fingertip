package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"slices"
	"time"

	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

// The phone draws the mouse pointer itself (web/cursor.js), so it moves with the
// finger instead of one video delay later. The video then has no pointer in it.
//
// The phone works out where its own moves take the pointer. The PC only speaks up
// when that is wrong: somebody uses the PC's own mouse, an app moved or locked
// the pointer, or it looks different now. Each message says which of the phone's
// moves are in it (n, as in pointer.go), so the phone can add the ones still on
// their way. Messages go over "ptr" and may get lost; a few repeats make up for it.
// Pictures of the pointer go over "ctl", each one once.

// cursorShape is what a pointer looks like.
type cursorShape struct {
	img        *image.NRGBA
	hotX, hotY int     // the pixel that points
	scale      float64 // PC pixels per pixel of img
}

// drawShape makes a picture out of what Windows keeps: an old-style mask, and a
// colour bitmap or, for black and white pointers, a second mask below the first.
// All of it is blue, green, red, alpha.
func drawShape(mask, colour []byte, w, hotX, hotY int) (s cursorShape, ok bool) {
	h := len(mask) / 4 / w
	if colour == nil {
		if h /= 2; h == 0 {
			return s, false
		}
	}
	alpha := false // older colour pointers have none and rely on the mask
	for i := 3; i < len(colour); i += 4 {
		alpha = alpha || colour[i] != 0
	}
	// One pixel of room all around, for the outline below.
	img := image.NewNRGBA(image.Rect(-1, -1, w+1, h+1))
	var inverted []image.Point
	for y := range h {
		for x := range w {
			i := 4 * (y*w + x)
			see := mask[i] != 0 // what's behind shows
			c := color.NRGBA{A: 255}
			if colour != nil {
				c = color.NRGBA{colour[i+2], colour[i+1], colour[i], 255}
			} else if v := mask[i+4*w*h]; v != 0 {
				c = color.NRGBA{255, 255, 255, 255}
			}
			switch {
			case alpha:
				c.A = colour[i+3]
				img.SetNRGBA(x, y, c)
			case !see:
				img.SetNRGBA(x, y, c)
			case c.R|c.G|c.B != 0:
				inverted = append(inverted, image.Pt(x, y))
			}
		}
	}
	// The plain text pointer inverts what's behind it, which can't be done over a
	// video. Black with a white edge also shows on everything.
	for _, p := range inverted {
		for dy := -1; dy <= 1; dy++ {
			for dx := -1; dx <= 1; dx++ {
				if img.NRGBAAt(p.X+dx, p.Y+dy).A == 0 {
					img.SetNRGBA(p.X+dx, p.Y+dy, color.NRGBA{255, 255, 255, 255})
				}
			}
		}
	}
	for _, p := range inverted {
		img.SetNRGBA(p.X, p.Y, color.NRGBA{A: 255})
	}
	img.Rect = img.Rect.Add(image.Pt(1, 1))
	return cursorShape{img, hotX + 1, hotY + 1, 1}, true
}

// message is the picture for the phone. Very large pointers go at half the
// detail, so that they fit in one message.
func (s cursorShape) message(id int) []byte {
	for {
		var b bytes.Buffer
		png.Encode(&b, s.img)
		w, h := s.img.Rect.Dx(), s.img.Rect.Dy()
		if (w > 130 || h > 130 || b.Len() > 40000) && w > 8 && h > 8 {
			half := image.NewNRGBA(image.Rect(0, 0, w/2, h/2))
			for y := range h / 2 {
				for x := range w / 2 {
					half.SetNRGBA(x, y, s.img.NRGBAAt(2*x, 2*y))
				}
			}
			s = cursorShape{half, s.hotX / 2, s.hotY / 2, s.scale * 2}
			continue
		}
		m, _ := json.Marshal(map[string]any{"t": "shape", "id": id, "hx": s.hotX, "hy": s.hotY, "k": s.scale, "png": b.Bytes()})
		return m
	}
}

// shapeBook gives each picture a number and remembers which ones the phone has.
type shapeBook struct {
	last  windows.Handle
	id    int // of last; 0: not known yet
	at    time.Time
	since time.Time // when last couldn't be read for the first time
	next  int
	known []knownShape
}

type knownShape struct {
	sum [32]byte
	id  int
}

// keepShapes is how many pictures the phone keeps; cursor.js drops the oldest too.
const keepShapes = 64

// number returns the shape's number, with a message if the phone needs its picture
// first. 0 means it can't be read.
func (b *shapeBook) number(h windows.Handle, now time.Time, read func(windows.Handle) (cursorShape, bool)) (id int, picture []byte) {
	// Windows can reuse a handle for another picture, so look again now and then.
	if h == b.last && b.id != 0 && now.Sub(b.at) < time.Second {
		return b.id, nil
	}
	s, ok := read(h)
	if !ok {
		if h != b.last || b.since.IsZero() {
			b.last, b.id, b.since = h, 0, now
		}
		if now.Sub(b.since) < 300*time.Millisecond { // the app may just be changing it
			return 0, nil
		}
		if s, ok = read(arrowCursor()); !ok {
			return 0, nil
		}
	} else {
		b.since = time.Time{}
	}
	b.last, b.at = h, now
	sum := sha256.Sum256(append([]byte(fmt.Sprint(s.img.Rect, s.hotX, s.hotY, s.scale)), s.img.Pix...))
	if i := slices.IndexFunc(b.known, func(k knownShape) bool { return k.sum == sum }); i >= 0 {
		b.id = b.known[i].id
		return b.id, nil
	}
	b.next++
	b.id = b.next
	if b.known = append(b.known, knownShape{sum, b.id}); len(b.known) > keepShapes {
		b.known = b.known[1:]
	}
	return b.id, s.message(b.id)
}

// cursorAt is where the pointer is, in pixels of the captured monitor.
type cursorAt struct {
	T      string   `json:"t"`
	I      int      `json:"i"` // counts messages: they can arrive out of order
	N      int      `json:"n"` // the phone's moves up to this one are in it
	X      int32    `json:"x"`
	Y      int32    `json:"y"`
	Shape  int      `json:"s"` // 0: hidden
	Bounds [4]int32 `json:"b"` // it can't leave these: left, top, right, bottom
	W      int32    `json:"w"` // the monitor
	H      int32    `json:"h"`
}

// cursorFeed decides when the phone needs to hear where the pointer is.
type cursorFeed struct {
	told    cursorAt
	toldAt  time.Time
	seen    int // N at the last look
	repeats int
}

const cursorTick = 33 * time.Millisecond

// next takes a look at the pointer and returns what to send, if anything.
// surprise means the phone's moves alone don't explain where it is.
func (f *cursorFeed) next(at cursorAt, surprise bool, now time.Time) *cursorAt {
	moving := at.N != f.seen
	f.seen = at.N
	t, since := f.told, now.Sub(f.toldAt)
	switch {
	case t.I == 0, surprise, at.Shape != t.Shape, at.Bounds != t.Bounds, at.W != t.W, at.H != t.H:
		f.repeats = 5
	case f.repeats > 0 && since >= 100*time.Millisecond<<(5-f.repeats): // after 0.1, 0.2, 0.4, 0.8 and 1.6 s
		f.repeats--
	case at.N != t.N && (since >= 500*time.Millisecond || (!moving && since >= 150*time.Millisecond)):
		// All as the phone expects. Just let it forget the moves it was keeping.
	default:
		return nil
	}
	at.T, at.I = "at", t.I+1
	f.told, f.toldAt = at, now
	return &f.told
}

// canReadPointer is checked before the pointer is left out of the video.
func canReadPointer() bool {
	_, _, _, _, ok := mousePointer()
	if ok {
		_, ok = readShape(arrowCursor())
	}
	return ok
}

// cursorLoop tells the phone about the mouse pointer while connected.
func (s *session) cursorLoop() {
	var feed cursorFeed
	var book shapeBook
	var blind time.Time // since when the pointer can't be read
	lx, ly := -1.0, -1.0
	told := false // that the pointer is in the video after all
	t := time.NewTicker(cursorTick)
	defer t.Stop()
	for range t.C {
		s.mu.Lock()
		closed, off, dc, ptr := s.closed, s.screenOff, s.dc, s.ptrDc
		inVideo := s.live != nil && s.live.mouse
		draws := s.phoneDraws && !inVideo
		s.mu.Unlock()
		if closed {
			return
		}
		if off || dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
			feed.told.Shape, lx = -1, -1 // send it at once when it's wanted again
			continue
		}
		if !draws {
			if s.phoneDraws && !told {
				told = true
				dc.SendText(`{"t":"nocur"}`)
			}
			// The phone can't draw it, but follows it with a zoomed-in view.
			if !s.follow.Load() {
				lx = -1
			} else if x, y, ok := cursorNorm(); ok && (x != lx || y != ly) {
				lx, ly = x, y
				dc.SendText(fmt.Sprintf(`{"t":"cur","x":%.5f,"y":%.5f}`, x, y))
			}
			continue
		}
		at, shape, surprise, busy, ok := s.ptr.look()
		if busy {
			continue
		}
		now := time.Now()
		if !ok {
			if blind.IsZero() {
				blind = now
			}
			if now.Sub(blind) > time.Second {
				s.pointerInVideo()
			}
			continue
		}
		blind = time.Time{}
		if shape != 0 {
			id, picture := book.number(shape, now, readShape)
			if picture != nil {
				dc.SendText(string(picture))
			}
			if at.Shape = id; id == 0 {
				at.Shape = max(0, feed.told.Shape) // for the moment, what it was
			}
		}
		if m := feed.next(at, surprise, now); m != nil {
			b, _ := json.Marshal(m)
			if ptr == nil || ptr.ReadyState() != webrtc.DataChannelStateOpen {
				ptr = dc
			}
			ptr.SendText(string(b))
		}
	}
}

// pointerInVideo goes back to a pointer in the video, when Windows won't say
// where it is.
func (s *session) pointerInVideo() {
	s.mu.Lock()
	defer s.mu.Unlock()
	// An encoder on its way was started without the pointer. Let it finish first; the
	// loop calls again until the running one has it, also if a start failed.
	if s.closed || s.next != nil || (s.mouseInVideo && time.Since(s.lastSwitch) < time.Second) {
		return
	}
	if !s.mouseInVideo {
		log.Printf("[s%d] can't read the mouse pointer; showing it in the video instead", s.id)
	}
	s.mouseInVideo = true
	s.startLocked("pointer in the video")
}
