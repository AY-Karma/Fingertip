package main

import (
	"bytes"
	"encoding/json"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/pion/rtcp"
	"golang.org/x/sys/windows"
)

func share(t *testing.T, copied ...string) (*httptest.Server, string) {
	dir := t.TempDir()
	f := &fileShare{dir: func() (string, error) { return dir, nil }, copied: func() []string { return copied },
		allow: func(k string) bool { return k == "key" }, pace: &pacer{}}
	srv := httptest.NewUnstartedServer(f)
	srv.EnableHTTP2 = true // what phones use
	srv.Config.ReadTimeout = 300 * time.Millisecond
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, dir
}

func ask(t *testing.T, srv *httptest.Server, method, path, key string, body io.Reader) (int, string, http.Header) {
	r, err := http.NewRequest(method, srv.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("X-Pair-Key", key)
	a, err := srv.Client().Do(r)
	if err != nil {
		return 0, err.Error(), nil
	}
	defer a.Body.Close()
	b, _ := io.ReadAll(a.Body)
	return a.StatusCode, string(b), a.Header
}

func TestRemovePartials(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-time.Hour)
	for name, stays := range map[string]bool{"12" + partialFile: false, "34" + partialFile: true, "mine" + partialFile: true, "a.txt": true} {
		path := filepath.Join(dir, name)
		os.WriteFile(path, nil, 0o600)
		if name[0] != '3' { // that one is still being written
			os.Chtimes(path, old, old)
		}
		removePartials(func() (string, error) { return dir, nil })
		if _, err := os.Stat(path); (err == nil) != stays {
			t.Errorf("%s: stays %v, want %v", name, err == nil, stays)
		}
	}
}

func TestUpload(t *testing.T) {
	srv, dir := share(t)
	if code, _, _ := ask(t, srv, "POST", "/files?name=a.txt", "wrong", strings.NewReader("x")); code != 401 {
		t.Errorf("without a key: %d", code)
	}
	for i, want := range []string{"Größe.txt", "Größe (2).txt", "Größe (3).txt"} {
		body := strings.Repeat("x", i+1)
		code, got, _ := ask(t, srv, "POST", "/files?name="+url.QueryEscape("../../Größe.txt"), "key", strings.NewReader(body))
		b, err := os.ReadFile(filepath.Join(dir, want))
		if code != 200 || !strings.Contains(got, want) || err != nil || string(b) != body {
			t.Errorf("upload %d: %d %q, %v", i, code, got, err)
		}
	}
	// Slower than the server's limit for a whole request, but it keeps moving.
	slow, w := io.Pipe()
	go func() {
		for range 8 {
			w.Write(make([]byte, 1000))
			time.Sleep(80 * time.Millisecond)
		}
		w.Close()
	}()
	if code, got, _ := ask(t, srv, "POST", "/files?name=slow.bin", "key", slow); code != 200 {
		t.Errorf("slow upload: %d %s", code, got)
	}
	// One that breaks off leaves nothing behind.
	broken, w2 := io.Pipe()
	go func() { w2.Write(make([]byte, 1000)); w2.CloseWithError(io.ErrClosedPipe) }()
	ask(t, srv, "POST", "/files?name=broken.bin", "key", broken)
	waitFor(t, "the leftover to go", func() bool {
		left, _ := filepath.Glob(filepath.Join(dir, "*"+partialFile))
		return len(left) == 0
	})
	if _, err := os.Stat(filepath.Join(dir, "broken.bin")); err == nil {
		t.Error("half a file was kept")
	}
}

func TestDownload(t *testing.T) {
	other := t.TempDir()
	secret := filepath.Join(other, "not offered.txt")
	report := filepath.Join(other, "Bericht 100% & 'neu'.pdf")
	want := make([]byte, 3<<20+7)
	rand.New(rand.NewSource(1)).Read(want)
	os.WriteFile(secret, nil, 0o600)
	os.WriteFile(report, want, 0o600)
	srv, dir := share(t, report, other, filepath.Join(other, "gone.txt"))
	os.WriteFile(filepath.Join(dir, "new.png"), []byte("png"), 0o600)
	os.WriteFile(filepath.Join(dir, "half.iso.crdownload"), nil, 0o600)
	os.WriteFile(filepath.Join(dir, "desktop.ini"), nil, 0o600)

	if code, _, _ := ask(t, srv, "GET", "/files", "", nil); code != 401 {
		t.Errorf("list without a key: %d", code)
	}
	_, body, _ := ask(t, srv, "GET", "/files", "key", nil)
	var list []fileInfo
	json.Unmarshal([]byte(body), &list)
	if len(list) != 2 || list[0].Name != filepath.Base(report) || !list[0].Copied || list[0].Size != int64(len(want)) || list[1].Name != "new.png" || list[1].Copied {
		t.Fatalf("list: %s", body)
	}
	if strings.Contains(body, t.Name()) {
		t.Error("the list gives away where files are")
	}
	code, got, h := ask(t, srv, "GET", "/files/"+list[0].ID, "", nil)
	if code != 200 || !bytes.Equal([]byte(got), want) || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") || h.Get("Content-Security-Policy") != "sandbox" {
		t.Errorf("download: %d, %d bytes, %v", code, len(got), h)
	}
	for _, id := range []string{"", "x", "../files", strings.Repeat("0", 64), url.PathEscape(secret)} {
		if code, _, _ := ask(t, srv, "GET", "/files/"+id, "key", nil); code == 200 {
			t.Errorf("%q is served", id)
		}
	}
}

func TestSafeName(t *testing.T) {
	for in, want := range map[string]string{
		"IMG_5634.HEIC":                    "IMG_5634.HEIC",
		"Ünïcode 文件 😀.pdf":                 "Ünïcode 文件 😀.pdf",
		`C:\Windows\evil.exe`:              "evil.exe",
		"../../x.txt":                      "x.txt",
		"a:b.txt":                          "a_b.txt", // else a hidden stream of the file "a"
		"con.txt":                          "_con.txt",
		"COM1":                             "_COM1",
		"lpt9.tar.gz":                      "_lpt9.tar.gz",
		"report.pdf. . ":                   "report.pdf",
		"photo\u202egpj.exe":               "photogpj.exe", // looks like photoexe.jpg otherwise
		"":                                 "File from phone",
		"..":                               "File from phone",
		"?\n.txt":                          "__.txt",
		"compass.txt":                      "compass.txt",
		strings.Repeat("ü", 300) + ".jpeg": strings.Repeat("ü", 75) + ".jpeg",
	} {
		if got := safeName(in); got != want {
			t.Errorf("safeName(%q) = %q, want %q", in, got, want)
		}
	}
}

// What Explorer puts on the clipboard, without touching the real one.
func TestDropNames(t *testing.T) {
	want := []string{`C:\a b.txt`, `D:\文件.pdf`}
	data := make([]uint16, 10) // DROPFILES: the names start at byte 20, and are UTF-16
	data[0], data[8] = 20, 1
	for _, p := range want {
		u, _ := windows.UTF16FromString(p)
		data = append(data, u...)
	}
	data = append(data, 0)
	h, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(len(data)*2))
	defer procGlobalFree.Call(h)
	p, _, _ := procGlobalLock.Call(h)
	copy(unsafe.Slice((*uint16)(lockedMem(p)), len(data)), data)
	procGlobalUnlock.Call(h)
	if got := dropNames(h); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q", got)
	}
}

// A big file next to the picture on a 20 Mbit/s link: packets may wait for a
// moment, not all the time, and the file still gets a good part of the link.
// A file next to the picture on unsteady Wi-Fi, with the real meter, brake and
// pacer: the picture keeps its frames. The Wi-Fi is one queue that stands still
// now and then, as it does when others use the air.
func TestFileLeavesPictureAlone(t *testing.T) {
	for _, c := range []struct{ link, video float64 }{{4000, 2400}, {20000, 10000}, {20000, 14000}, {40000, 20000}} { // kbit/s
		var fps, file float64
		const seeds, secs = 4, 40
		for seed := range int64(seeds) {
			f, b := fileNextToPicture(seed+1, c.link, c.video, secs)
			fps += f / seeds
			file += b / seeds
		}
		t.Logf("link %2.0f, picture %4.1f Mbit/s: %.0f fps, file %.1f of %.1f Mbit/s", c.link/1000, c.video/1000, fps, file, (c.link-c.video)/1000)
		if fps < 54 || file < (c.link-c.video)/1000/4 {
			t.Error("bad share")
		}
	}
}

func fileNextToPicture(seed int64, link, video float64, secs int) (fps, mbit float64) {
	rnd := rand.New(rand.NewSource(seed))
	m, b, p := &linkMeter{}, brake{}, &pacer{}
	p.setLive(true)
	at := func(us int64) time.Time { return clockStart.Add(time.Duration(us) * time.Microsecond) }
	var free, away int64 // when the link is free, and when it next stands still
	put := func(now int64, n int) int64 {
		free = max(free, now) + int64(float64(n)*8000/link)
		return free
	}
	away = 200_000
	frame, piece, report := int64(1000), int64(1000), int64(60_000)
	var arrive []int64
	acked, frames, bytes := 0, 0, 0
	booked := false
	for now := int64(1000); now < int64(secs)*1e6; now += 1000 {
		if now >= away {
			back := now + int64(rnd.ExpFloat64()*17_000)
			free, away = max(free, back), back+int64(rnd.ExpFloat64()*120_000)
		}
		if now >= frame {
			for left := int(video * 1000 / 8 / 60 * (0.6 + 0.8*rnd.Float64())); left > 0; left -= 1200 {
				n := min(left, 1200)
				m.out[int(m.next)%len(m.out)] = sentPacket{at: now, num: m.next, size: uint16(n)}
				m.next++
				arrive = append(arrive, put(now, n))
			}
			frames++
			frame += int64(1e6 / 60 / brakeRates[b.level])
		}
		for now >= piece {
			if booked {
				put(now, paceChunk*103/100) // with TCP's own bytes
				bytes += paceChunk
			}
			booked = true
			piece = now + p.due(paceChunk, at(now)).Microseconds()
		}
		if now < report {
			continue
		}
		report += 60_000 + int64(rnd.Intn(40_000))
		cc := &rtcp.TransportLayerCC{BaseSequenceNumber: uint16(acked)}
		last := int64(0)
		for ; acked < len(arrive) && arrive[acked] <= now; acked++ {
			if last == 0 {
				cc.ReferenceTime = uint32(arrive[acked] / 64000)
				last = int64(cc.ReferenceTime) * 64000
			}
			cc.RecvDeltas = append(cc.RecvDeltas, &rtcp.RecvDelta{Type: rtcp.TypeTCCPacketReceivedLargeDelta, Delta: arrive[acked] - last})
			last = arrive[acked]
		}
		n := uint16(len(cc.RecvDeltas))
		cc.PacketStatusCount = n
		cc.PacketChunks = []rtcp.PacketStatusChunk{&rtcp.RunLengthChunk{PacketStatusSymbol: rtcp.TypeTCCPacketReceivedLargeDelta, RunLength: n}}
		if v, ok := m.answer(cc, at(now)); ok {
			p.heard(v.queue, at(now))
			b.update(p.whole(v, at(now)), video, at(now))
		}
	}
	return float64(frames) / float64(secs), float64(bytes) * 8 / 1e6 / float64(secs)
}

func TestPacerLeavesRoom(t *testing.T) {
	var p pacer
	if p.due(1<<20, time.Now()) != 0 {
		t.Error("limited without a phone")
	}
	p.setLive(true)
	const link, video = 20e6 / 8, 6e6 / 8 // bytes per second
	now := time.Now()
	start, next := now, now
	queue, sent, late, ticks := 0.0, 0.0, 0, 0
	for ; now.Sub(start) < 30*time.Second; now = now.Add(time.Millisecond) {
		queue = max(0, queue+video/1000-link/1000)
		for !next.After(now) {
			next = now.Add(p.due(paceChunk, now))
			queue += paceChunk
			sent += paceChunk
			if next == now {
				continue
			}
		}
		wait := queue / link * 1000
		if ticks++; ticks%70 == 0 { // how often phones answer
			p.heard(wait, now)
		}
		if wait > 60 {
			late++
		}
	}
	t.Logf("file %.1f Mbit/s of the 14 free, packets waited over 60 ms for %.1f%% of the time", sent*8/30/1e6, float64(late)/300)
	if sent*8/30 < 7e6 || late > 300 {
		t.Error("bad share")
	}
}
