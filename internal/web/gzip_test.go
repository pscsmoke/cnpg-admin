package web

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

func TestSPAGzip(t *testing.T) {
	js := bytes.Repeat([]byte("console.log('cnpg');"), 200)
	h := spa(fstest.MapFS{
		"index.html":     {Data: []byte(`<html><meta name="csp-nonce" content="__CSP_NONCE__">app</html>`)},
		"assets/app.js":  {Data: js},
		"assets/a.woff2": {Data: []byte("font")},
	})
	get := func(path, enc string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if enc != "" {
			r.Header.Set("Accept-Encoding", enc)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	w := get("/assets/app.js", "gzip, deflate, br")
	if w.Code != 200 || w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("app.js: status %d encoding %q", w.Code, w.Header().Get("Content-Encoding"))
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/javascript; charset=utf-8" {
		t.Errorf("app.js content type %q", ct)
	}
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(zr)
	if !bytes.Equal(got, js) {
		t.Error("app.js does not decompress to the file")
	}

	if w := get("/assets/app.js", ""); w.Header().Get("Content-Encoding") != "" || !bytes.Equal(w.Body.Bytes(), js) {
		t.Error("app.js without Accept-Encoding should be plain")
	}
	if w := get("/assets/app.js", "gzip;q=0"); w.Header().Get("Content-Encoding") != "" {
		t.Error("gzip;q=0 should be plain")
	}
	if w := get("/assets/a.woff2", "gzip"); w.Header().Get("Content-Encoding") != "" {
		t.Error("fonts are already compressed and should be served as is")
	}
	// App routes fall back to index.html, with a fresh CSP nonce each time.
	page := func(path string) (string, string) {
		w := get(path, "gzip")
		if w.Code != 200 || w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("%s: status %d encoding %q", path, w.Code, w.Header().Get("Content-Encoding"))
		}
		return w.Body.String(), w.Header().Get("Content-Security-Policy")
	}
	b1, c1 := page("/cluster/x")
	b2, c2 := page("/")
	if strings.Contains(b1, noncePlaceholder) || !strings.HasPrefix(b1, `<html><meta name="csp-nonce" content="`) {
		t.Fatalf("page body %q", b1)
	}
	n1 := strings.TrimSuffix(strings.TrimPrefix(b1, `<html><meta name="csp-nonce" content="`), `">app</html>`)
	n2 := strings.TrimSuffix(strings.TrimPrefix(b2, `<html><meta name="csp-nonce" content="`), `">app</html>`)
	if n1 == "" || n1 == n2 {
		t.Errorf("nonces %q and %q should be set and differ", n1, n2)
	}
	if !strings.Contains(c1, "style-src 'self' 'nonce-"+n1+"';") || !strings.Contains(c2, "'nonce-"+n2+"'") {
		t.Errorf("CSP %q does not carry the page nonce %q", c1, n1)
	}
	if strings.Contains(c1, "unsafe-inline") {
		t.Error("CSP must not allow unsafe-inline")
	}
}
