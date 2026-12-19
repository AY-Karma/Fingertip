package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestStaticHandler(t *testing.T) {
	js := strings.Repeat("const a = 1; // text\n", 200)
	fsys := fstest.MapFS{
		"index.html":           {Data: []byte(strings.Repeat("<p>home</p>", 50))},
		"clock.html":           {Data: []byte(strings.Repeat("<p>clock</p>", 50))},
		"app.js":               {Data: []byte(js)},
		"icon.svg":             {Data: []byte("<svg/>")}, // too small for gzip to help
		"icon.png":             {Data: bytes.Repeat([]byte{7}, 500)},
		"manifest.webmanifest": {Data: []byte(strings.Repeat(`{"name":"x"}`, 50))},
	}
	h := staticHandler(fsys, "b1")
	get := func(method, path, enc, etag string) *http.Response {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Accept-Encoding", enc)
		if etag != "" {
			r.Header.Set("If-None-Match", etag)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Result()
	}
	read := func(r io.Reader) string { b, _ := io.ReadAll(r); return string(b) }

	for path, want := range map[string]struct{ ctype, enc string }{
		"/":                     {"text/html; charset=utf-8", "gzip"},
		"/?k=abc":               {"text/html; charset=utf-8", "gzip"},
		"/clock":                {"text/html; charset=utf-8", "gzip"},
		"/app.js":               {"text/javascript; charset=utf-8", "gzip"},
		"/manifest.webmanifest": {"application/manifest+json", "gzip"},
		"/icon.svg":             {"image/svg+xml", ""},
		"/icon.png":             {"image/png", ""},
	} {
		r := get("GET", path, "gzip, deflate", "")
		h := r.Header
		if r.StatusCode != 200 || h.Get("Content-Type") != want.ctype || h.Get("Content-Encoding") != want.enc || h.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %d %v", path, r.StatusCode, h)
		}
		again := get("GET", path, "gzip, deflate", h.Get("ETag"))
		if body := read(again.Body); again.StatusCode != 304 || body != "" {
			t.Errorf("%s again: %d with %d bytes, want an empty 304", path, again.StatusCode, len(body))
		}
	}

	gz := get("GET", "/app.js", "br, gzip;q=1.0", "")
	zr, err := gzip.NewReader(gz.Body)
	if err != nil || read(zr) != js {
		t.Errorf("gzip body doesn't unpack to the file (%v)", err)
	}
	for _, enc := range []string{"", "br", "gzip;q=0", "gzip; q=0.0"} {
		plain := get("GET", "/app.js", enc, gz.Header.Get("ETag")) // the gzip ETag must not match the plain file
		if plain.StatusCode != 200 || plain.Header.Get("Content-Encoding") != "" || read(plain.Body) != js {
			t.Errorf("Accept-Encoding %q: want the plain file, got %d %v", enc, plain.StatusCode, plain.Header)
		}
	}
	if r := get("HEAD", "/app.js", "gzip", ""); r.StatusCode != 200 || read(r.Body) != "" {
		t.Errorf("HEAD: %d", r.StatusCode)
	}
	if r := get("GET", "/nope", "gzip", ""); r.StatusCode != 404 {
		t.Errorf("missing file: %d, want 404", r.StatusCode)
	}

	// An update changes only the changed file's ETag.
	css := get("GET", "/icon.svg", "gzip", "").Header.Get("ETag")
	fsys["app.js"] = &fstest.MapFile{Data: []byte(js + "//")}
	h = staticHandler(fsys, "b2")
	if get("GET", "/app.js", "gzip", "").Header.Get("ETag") == gz.Header.Get("ETag") || get("GET", "/icon.svg", "gzip", "").Header.Get("ETag") != css {
		t.Error("ETags don't follow the file contents")
	}
}
