package main

// Files between the phone and the PC.
//
// Phone -> PC: the phone uploads, and the file lands in Downloads.
// PC -> phone: the phone is offered what was copied on the PC (Ctrl+C on files in
// Explorer) and the newest files in Downloads, and nothing else. It never names a
// path. It gets a random id for each file on offer, which works for an hour.
//
// They go over HTTPS, next to the live picture. While a phone is connected, pacer
// keeps them slow enough to leave the picture and the pointer their share of the
// Wi-Fi.

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	offerFor    = time.Hour
	maxOffers   = 500
	maxCopied   = 50
	maxRecent   = 10
	fileStall   = 30 * time.Second // without any progress a transfer ends
	partialFile = ".fingertip-part"
)

type fileOffer struct {
	path  string
	until time.Time
}

type fileShare struct {
	dir    func() (string, error) // Downloads
	copied func() []string        // files on the clipboard
	allow  func(key string) bool
	pace   *pacer

	mu     sync.Mutex
	offers map[string]fileOffer
}

// fileInfo is one file the phone can get.
type fileInfo struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Copied bool   `json:"copied"` // else it is from Downloads
}

func (f *fileShare) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if id := strings.TrimPrefix(r.URL.Path, "/files/"); id != r.URL.Path {
		f.download(w, r, id)
		return
	}
	// The key is in a header, which no other website can make a browser send.
	if !f.allow(r.Header.Get("X-Pair-Key")) {
		http.Error(w, "not paired", http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, f.list())
	case http.MethodPost:
		f.upload(w, r)
	default:
		http.Error(w, "GET or POST only", http.StatusMethodNotAllowed)
	}
}

func (f *fileShare) list() []fileInfo {
	out := []fileInfo{}
	seen := map[string]bool{}
	add := func(path string, copied bool) {
		st, err := os.Stat(path)
		if err != nil || !st.Mode().IsRegular() || seen[strings.ToLower(path)] {
			return
		}
		seen[strings.ToLower(path)] = true
		out = append(out, fileInfo{f.offer(path), filepath.Base(path), st.Size(), copied})
	}
	copied := f.copied()
	for _, p := range copied[:min(len(copied), maxCopied)] {
		add(p, true)
	}
	dir, err := f.dir()
	if err != nil {
		log.Printf("files: no Downloads folder: %v", err)
		return out
	}
	entries, _ := os.ReadDir(dir)
	type recent struct {
		name string
		at   time.Time
	}
	var rs []recent
	for _, e := range entries {
		if unfinished(e.Name()) {
			continue
		}
		if st, err := e.Info(); err == nil && st.Mode().IsRegular() {
			rs = append(rs, recent{e.Name(), st.ModTime()})
		}
	}
	slices.SortFunc(rs, func(a, b recent) int { return b.at.Compare(a.at) })
	for _, r := range rs[:min(len(rs), maxRecent)] {
		add(filepath.Join(dir, r.name), false)
	}
	return out
}

// unfinished says whether a file in Downloads is Windows' own or still arriving.
func unfinished(name string) bool {
	name = strings.ToLower(name)
	return name == "desktop.ini" || strings.HasPrefix(name, ".") || slices.Contains([]string{partialFile, ".crdownload", ".part", ".tmp", ".partial"}, filepath.Ext(name))
}

func (f *fileShare) offer(path string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	for id, o := range f.offers {
		if now.After(o.until) {
			delete(f.offers, id)
		} else if o.path == path { // the list is asked for again and again
			f.offers[id] = fileOffer{path, now.Add(offerFor)}
			return id
		}
	}
	if f.offers == nil || len(f.offers) >= maxOffers {
		f.offers = map[string]fileOffer{}
	}
	id := randomHex(32)
	f.offers[id] = fileOffer{path, now.Add(offerFor)}
	return id
}

func (f *fileShare) download(w http.ResponseWriter, r *http.Request, id string) {
	f.mu.Lock()
	o, ok := f.offers[id]
	f.mu.Unlock()
	if !ok || time.Now().After(o.until) || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		http.Error(w, "this file isn't on offer any more; open Files again", http.StatusNotFound)
		return
	}
	in, err := os.Open(o.path)
	if err != nil {
		http.Error(w, "the PC can't open this file", http.StatusNotFound)
		return
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil || !st.Mode().IsRegular() {
		http.Error(w, "the PC can't open this file", http.StatusNotFound)
		return
	}
	name := filepath.Base(o.path)
	h := w.Header()
	h.Set("Content-Type", cmp.Or(mime.TypeByExtension(filepath.Ext(name)), "application/octet-stream"))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox") // never run as a page of Fingertip's
	h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+strings.ReplaceAll(url.PathEscape(name), "'", "%27"))
	h.Set("Cache-Control", "no-store")
	http.ServeContent(&pacedWriter{w, http.NewResponseController(w), f.pace}, r, "", st.ModTime(), in)
}

// pacedWriter has no ReadFrom, so every byte passes the pacer.
type pacedWriter struct {
	http.ResponseWriter
	ctl  *http.ResponseController
	pace *pacer
}

func (p *pacedWriter) Write(b []byte) (n int, err error) {
	for len(b) > 0 && err == nil {
		part := b[:min(len(b), paceChunk)]
		p.pace.wait(len(part))
		p.ctl.SetWriteDeadline(time.Now().Add(fileStall))
		var m int
		m, err = p.ResponseWriter.Write(part)
		n += m
		b = b[len(part):]
	}
	return n, err
}

func (f *fileShare) upload(w http.ResponseWriter, r *http.Request) {
	dir, err := f.dir()
	if err != nil {
		log.Printf("files: no Downloads folder: %v", err)
		http.Error(w, "the PC has no Downloads folder", http.StatusInternalServerError)
		return
	}
	name := safeName(r.URL.Query().Get("name"))
	if free := freeSpace(dir); r.ContentLength > 0 && free > 0 && uint64(r.ContentLength) > free {
		http.Error(w, "the PC's disk is too full for this file", http.StatusInsufficientStorage)
		return
	}
	tmp, err := os.CreateTemp(dir, "*"+partialFile)
	if err != nil {
		log.Printf("files: %v", err)
		http.Error(w, "the PC can't save files in Downloads", http.StatusInternalServerError)
		return
	}
	done := false
	defer func() {
		tmp.Close()
		if !done {
			os.Remove(tmp.Name())
		}
	}()
	size, err := f.receive(w, r, tmp)
	if err == nil && r.ContentLength >= 0 && size != r.ContentLength {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		err = tmp.Close()
	}
	if err != nil {
		log.Printf("files: a file from the phone didn't arrive: %v", err)
		http.Error(w, "the file didn't arrive completely", http.StatusBadRequest)
		return
	}
	final, err := moveFree(tmp.Name(), dir, name)
	if err != nil {
		log.Printf("files: %v", err)
		http.Error(w, "the PC can't save this file", http.StatusInternalServerError)
		return
	}
	done = true
	log.Printf("files: got one from the phone (%.1f MB)", float64(size)/1e6)
	writeJSON(w, map[string]string{"name": filepath.Base(final)})
}

// removePartials deletes what uploads left behind when Fingertip was killed.
func removePartials(downloads func() (string, error)) {
	dir, err := downloads()
	if err != nil {
		return
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		digits := strings.TrimSuffix(e.Name(), partialFile)
		if digits == e.Name() || strings.Trim(digits, "0123456789") != "" {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() && time.Since(st.ModTime()) > 2*fileStall { // else another copy may be busy with it
			os.Remove(path)
		}
	}
}

// receive reads no faster than the pacer allows. The phone then can't send faster
// either.
func (f *fileShare) receive(w http.ResponseWriter, r *http.Request, to io.Writer) (size int64, err error) {
	ctl := http.NewResponseController(w)
	buf := make([]byte, paceChunk)
	for {
		ctl.SetReadDeadline(time.Now().Add(fileStall)) // the server's own limit is for short requests
		n, err := r.Body.Read(buf)
		if n > 0 {
			if _, err := to.Write(buf[:n]); err != nil {
				return size, err
			}
			size += int64(n)
			f.pace.wait(n)
		}
		if errors.Is(err, io.EOF) {
			return size, nil
		}
		if err != nil {
			return size, err
		}
	}
}

// moveFree gives a finished file its name, or "name (2)" and so on. It never
// replaces a file: making a hard link fails if the name is taken, where a rename
// would overwrite. Disks without those are checked first instead.
func moveFree(from, dir, name string) (string, error) {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 1; i < 10000; i++ {
		to := filepath.Join(dir, name)
		if i > 1 {
			to = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", base, i, ext))
		}
		if _, err := os.Lstat(to); err == nil {
			continue
		}
		err := os.Link(from, to)
		if err == nil {
			os.Remove(from)
			return to, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return to, os.Rename(from, to)
		}
	}
	return "", errors.New("no free name")
}

// safeName makes a phone's file name one that Windows takes, in the folder it is
// meant for: no folders, no device names, nothing that hides the real ending.
func safeName(name string) string {
	name = strings.ToValidUTF8(name, "_")
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	name = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"|?*`, r) || unicode.IsControl(r) {
			return '_'
		}
		if unicode.Is(unicode.Cf, r) { // invisible, such as the one that turns text around
			return -1
		}
		return r
	}, name)
	name = strings.Trim(name, " .")
	ext := filepath.Ext(name)
	if len(ext) > 20 {
		ext = ""
	}
	base := strings.TrimSuffix(name, ext)
	for len(base) > 150 { // Windows' limit is on the whole path
		_, n := utf8.DecodeLastRuneInString(base)
		base = base[:len(base)-n]
	}
	if base == "" {
		base = "File from phone"
	}
	dev, _, _ := strings.Cut(strings.ToUpper(base), ".")
	dev = strings.TrimSpace(dev)
	if slices.Contains([]string{"CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$"}, dev) ||
		(utf8.RuneCountInString(dev) == 4 && (strings.HasPrefix(dev, "COM") || strings.HasPrefix(dev, "LPT"))) {
		base = "_" + base
	}
	return base + ext
}

// ---------- pacing ----------

const (
	paceChunk = 16 << 10
	paceStart = 400e3 // bytes per second; on good Wi-Fi it's several times that within seconds
	paceLeast = 120e3
	paceMost  = 4e6   // next to a live picture
	paceQueue = 30.0  // ms that packets wait, twice in a row
	slowPing  = 120.0 // ms above the shortest ping
)

// pacer shares one speed limit between all transfers. It goes down at once when
// packets start to wait on the Wi-Fi, before the picture has to, and up again
// slowly. With no phone connected there is no limit.
type pacer struct {
	mu      sync.Mutex
	live    bool
	rate    float64
	next    time.Time // when the next piece may go
	raised  time.Time
	lowered time.Time
	waited  int     // times in a row that packets had to wait
	ping    float64 // the shortest of this connection, ms
	passed  []piece // in the last linkWindow, and booked ones
}

type piece struct {
	at time.Time
	n  int
}

func (p *pacer) setLive(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.live = on; on {
		p.rate, p.next, p.ping = paceStart, time.Time{}, 0
	}
}

// heard takes how long packets wait on the way now, in ms.
func (p *pacer) heard(queue float64, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if queue <= paceQueue {
		p.waited = 0
	} else if p.waited++; p.waited > 1 { // one alone is the Wi-Fi's usual unrest
		p.lowerLocked(now)
	}
}

// pinged takes the longest ping of the last second. A still picture sends nothing
// that heard could learn from.
func (p *pacer) pinged(ms float64, now time.Time) {
	if ms <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ping == 0 || ms < p.ping {
		p.ping = ms
	}
	if ms > p.ping+slowPing {
		p.lowerLocked(now)
	}
}

func (p *pacer) lowerLocked(now time.Time) {
	if now.Sub(p.lowered) < 150*time.Millisecond { // give the last step time to work
		return
	}
	p.lowered, p.raised = now, now
	p.rate = max(paceLeast, p.rate*0.6)
}

// due returns how long a piece of n bytes has to wait.
func (p *pacer) due(n int, now time.Time) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.live {
		return 0
	}
	if now.Sub(p.lowered) > 500*time.Millisecond && now.Sub(p.raised) > 100*time.Millisecond {
		p.raised = now
		p.rate = min(paceMost, p.rate*1.04)
	}
	if p.next.Before(now) {
		p.next = now
	}
	wait := p.next.Sub(now)
	p.passed = append(p.recentLocked(now), piece{p.next, n})
	p.next = p.next.Add(time.Duration(float64(n) / p.rate * 1e9))
	return wait
}

func (p *pacer) recentLocked(now time.Time) []piece {
	i := 0
	for i < len(p.passed) && now.Sub(p.passed[i].at) > linkWindow*time.Microsecond {
		i++
	}
	p.passed = slices.Delete(p.passed, 0, i)
	return p.passed
}

// whole adds the files' share to the link's speed. The meter knows only the
// picture's packets. Between those of a file the link would look too slow, and the
// brake would take frames away for no reason.
func (p *pacer) whole(v linkView, now time.Time) linkView {
	if v.cap == 0 || v.sent == 0 {
		return v
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	bytes := 0
	for _, x := range p.recentLocked(now) {
		if !x.at.After(now) {
			bytes += x.n
		}
	}
	v.cap *= 1 + float64(bytes)*8000/linkWindow/v.sent
	return v
}

func (p *pacer) wait(n int) { time.Sleep(p.due(n, time.Now())) }

var filePace pacer
