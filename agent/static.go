package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"log"
	"net/http"
	"path"
	"strings"
	"time"
)

// Content types are fixed here because Windows can override Go's own list
// through the registry.
var webTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".svg":         "image/svg+xml",
	".webmanifest": "application/manifest+json",
	".png":         "image/png", // already compressed
}

type staticFile struct {
	ctype, etag string
	raw, gz     []byte // gz is nil when compressing doesn't help
}

// staticHandler serves the phone app from memory. Text files are compressed
// once, here. The phone checks each file's ETag on every open, so an unchanged
// file costs an empty 304. The ETag is the file's own hash rather than build,
// so an update re-sends only the files that changed.
func staticHandler(fsys fs.FS, build string) http.Handler {
	files := map[string]staticFile{}
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		f := staticFile{ctype: webTypes[path.Ext(p)], etag: hex.EncodeToString(sum[:8]), raw: b}
		if f.ctype == "" {
			f.ctype = "application/octet-stream"
		} else if f.ctype != "image/png" {
			f.gz = gzipped(b)
		}
		files["/"+p] = f
		return nil
	})
	if err != nil {
		log.Fatalf("phone app files (build %s): %v", build, err)
	}
	files["/"] = files["/index.html"]
	files["/clock"] = files["/clock.html"]

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, ok := files[r.URL.Path]
		if !ok || f.raw == nil {
			http.NotFound(w, r)
			return
		}
		h, body, etag := w.Header(), f.raw, f.etag
		h.Set("Cache-Control", "no-cache") // keep a copy, but ask before using it
		h.Set("Content-Type", f.ctype)
		if f.gz != nil {
			h.Set("Vary", "Accept-Encoding")
			if acceptsGzip(r) {
				h.Set("Content-Encoding", "gzip")
				body, etag = f.gz, etag+"-gz" // different bytes need a different strong ETag
			}
		}
		h.Set("ETag", `"`+etag+`"`)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body)) // answers If-None-Match and HEAD
	})
}

// gzipped returns b compressed, or nil if that isn't smaller.
func gzipped(b []byte) []byte {
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	zw.Write(b)
	zw.Close()
	if buf.Len() >= len(b) {
		return nil
	}
	return buf.Bytes()
}

func acceptsGzip(r *http.Request) bool {
	for _, e := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, q, _ := strings.Cut(strings.ReplaceAll(e, " ", ""), ";")
		if strings.EqualFold(name, "gzip") {
			return strings.Trim(strings.TrimPrefix(q, "q="), "0.") != "" || q == "" // q=0 means "not gzip"
		}
	}
	return false
}
