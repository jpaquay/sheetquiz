package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

func TestStaticAssetHelpersNilGuardsR53(t *testing.T) {
	if hashes := computeAssetHashes(nil); len(hashes) != 0 {
		t.Fatalf("computeAssetHashes(nil) = %v, want empty map", hashes)
	}

	storeNilFS := buildStaticAssetStore([]byte("<html>ok</html>"), nil)
	if storeNilFS == nil || storeNilFS.index == nil || len(storeNilFS.files) != 0 {
		t.Fatalf("unexpected store from nil fs: %+v", storeNilFS)
	}

	rec := httptest.NewRecorder()
	serveStaticEntry(rec, httptest.NewRequest(http.MethodGet, "/", nil), "missing.js", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("serveStaticEntry(nil) status = %d, want 404", rec.Code)
	}

	var nilStore *staticAssetStore
	rec = httptest.NewRecorder()
	nilStore.handleIndex().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("nilStore.handleIndex status = %d, want 404", rec.Code)
	}

	rec = httptest.NewRecorder()
	(&staticAssetStore{}).handleIndex().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("emptyStore.handleIndex status = %d, want 404", rec.Code)
	}

	rec = httptest.NewRecorder()
	nilStore.handleFS(nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("nilStore.handleFS(nil) status = %d, want 404", rec.Code)
	}

	rec = httptest.NewRecorder()
	storeNilFS.handleFS(nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "<html>ok</html>" {
		t.Fatalf("storeNilFS.handleFS(nil)(/) = (%d, %q), want (200, <html>ok</html>)", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	storeNilFS.handleFS(nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/missing.js", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("storeNilFS.handleFS(nil)(/missing.js) status = %d, want 404", rec.Code)
	}
}

func TestServeStaticEntryRangeGzipAndFallbackR53(t *testing.T) {
	largeBody := strings.Repeat("sheetquiz-static-payload-", 80)
	fsys := fstest.MapFS{
		"index.html": {Data: []byte("<html>raw-index</html>")},
		"app.js":     {Data: []byte(largeBody)},
		"small.txt":  {Data: []byte("tiny")},
	}
	store := buildStaticAssetStore([]byte("<html>rendered-index</html>"), fsys)
	fsHandler := store.handleFS(fsys)

	// Range request returns 206 Partial Content.
	req := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	req.Header.Set("Range", "bytes=0-8")
	rec := httptest.NewRecorder()
	fsHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "sheetquiz" {
		t.Fatalf("Range /app.js = (%d, %q), want (206, sheetquiz)", rec.Code, rec.Body.String())
	}

	// Accept-Encoding: gzip serves compressed body when entry.gz exists.
	req = httptest.NewRequest(http.MethodGet, "/app.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec = httptest.NewRecorder()
	fsHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip /app.js = (%d, ce=%q), want (200, gzip)", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	gzr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	decoded, err := io.ReadAll(gzr)
	_ = gzr.Close()
	if err != nil || string(decoded) != largeBody {
		t.Fatalf("decoded gzip body mismatch: err=%v len=%d", err, len(decoded))
	}

	// HEAD returns headers with empty body.
	req = httptest.NewRequest(http.MethodHead, "/small.txt", nil)
	rec = httptest.NewRecorder()
	fsHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get("Content-Length") != "4" {
		t.Fatalf("HEAD /small.txt = (%d, bodyLen=%d, cl=%q)", rec.Code, rec.Body.Len(), rec.Header().Get("Content-Length"))
	}

	// If-None-Match returns 304.
	etag := rec.Header().Get("ETag")
	req = httptest.NewRequest(http.MethodGet, "/small.txt", nil)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	fsHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match /small.txt status = %d, want 304", rec.Code)
	}

	// Fallback serves index.html absent from store.files and 404 for unknown path.
	rec = httptest.NewRecorder()
	fsHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/does-not-exist.css", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing fallback status = %d, want 404", rec.Code)
	}

	// rewriteAssetURLs leaves unknown or empty-hash entries untouched.
	html := `<script src="./unknown.js"></script><link href="./empty.css">`
	got := rewriteAssetURLs(html, map[string]string{"empty.css": ""})
	if got != html {
		t.Fatalf("rewriteAssetURLs = %q, want %q", got, html)
	}
}

func TestStaticAssetStoreConcurrentRaceR53(t *testing.T) {
	payload := strings.Repeat("race-asset-", 120)
	fsys := fstest.MapFS{
		"bundle.js": {Data: []byte(payload)},
	}
	store := buildStaticAssetStore([]byte("<html>race-index</html>"), fsys)
	indexHandler := store.handleIndex()
	fsHandler := store.handleFS(fsys)
	etag := store.files["bundle.js"].etag

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				rec := httptest.NewRecorder()
				switch (id + i) % 5 {
				case 0:
					indexHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
					if rec.Code != http.StatusOK {
						t.Errorf("index status = %d", rec.Code)
					}
				case 1:
					req := httptest.NewRequest(http.MethodGet, "/bundle.js", nil)
					req.Header.Set("Accept-Encoding", "gzip")
					fsHandler.ServeHTTP(rec, req)
					if rec.Code != http.StatusOK {
						t.Errorf("gzip bundle status = %d", rec.Code)
					}
				case 2:
					req := httptest.NewRequest(http.MethodGet, "/bundle.js", nil)
					req.Header.Set("Range", "bytes=0-10")
					fsHandler.ServeHTTP(rec, req)
					if rec.Code != http.StatusPartialContent {
						t.Errorf("range bundle status = %d", rec.Code)
					}
				case 3:
					req := httptest.NewRequest(http.MethodGet, "/bundle.js", nil)
					req.Header.Set("If-None-Match", etag)
					fsHandler.ServeHTTP(rec, req)
					if rec.Code != http.StatusNotModified {
						t.Errorf("304 bundle status = %d", rec.Code)
					}
				case 4:
					fsHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope.js", nil))
					if rec.Code != http.StatusNotFound {
						t.Errorf("404 bundle status = %d", rec.Code)
					}
				}
			}
		}(g)
	}
	wg.Wait()
}
