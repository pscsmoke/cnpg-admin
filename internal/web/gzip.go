package web

import (
	"bytes"
	"compress/gzip"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"
)

// gzipAssets serves the frontend's scripts and stylesheets gzip-compressed
// to browsers that accept it. The embedded files never change while the
// binary runs, so each is compressed once and kept.
type gzipAssets struct {
	files fs.FS
	cache sync.Map // path -> []byte
}

var compressible = map[string]bool{".js": true, ".css": true, ".html": true, ".svg": true, ".json": true}

// serve writes p compressed and reports true, or reports false when the
// request or file is not one to compress.
func (g *gzipAssets) serve(w http.ResponseWriter, r *http.Request, p string) bool {
	ext := path.Ext(p)
	if !compressible[ext] || r.Header.Get("Range") != "" || !acceptsGzip(r.Header.Get("Accept-Encoding")) {
		return false
	}
	body, ok := g.cache.Load(p)
	if !ok {
		raw, err := fs.ReadFile(g.files, p)
		if err != nil {
			return false
		}
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		_, _ = zw.Write(raw)
		_ = zw.Close()
		body, _ = g.cache.LoadOrStore(p, buf.Bytes())
	}
	h := w.Header()
	h.Set("Content-Type", mime.TypeByExtension(ext))
	h.Set("Content-Encoding", "gzip")
	h.Add("Vary", "Accept-Encoding")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body.([]byte))
	}
	return true
}

func acceptsGzip(v string) bool {
	for _, part := range strings.Split(v, ",") {
		name, q, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(name), "gzip") && strings.ReplaceAll(strings.TrimSpace(q), " ", "") != "q=0" {
			return true
		}
	}
	return false
}
