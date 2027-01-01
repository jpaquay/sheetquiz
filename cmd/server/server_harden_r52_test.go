package main

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

type r52ErrReadFS struct {
	base    fstest.MapFS
	failKey string
}

func (f r52ErrReadFS) Open(name string) (fs.File, error) {
	if name == f.failKey {
		return nil, errors.New("simulated read error")
	}
	return f.base.Open(name)
}

func (f r52ErrReadFS) ReadDir(name string) ([]fs.DirEntry, error) {
	return f.base.ReadDir(name)
}

func TestStaticAssetHelpersNilAndErrorPathsR52(t *testing.T) {
	if hashes := computeAssetHashes(nil); hashes == nil || len(hashes) != 0 {
		t.Fatalf("computeAssetHashes(nil) = %#v, want empty non-nil map", hashes)
	}

	errFS := r52ErrReadFS{
		base: fstest.MapFS{
			"index.html": {Data: []byte("<html>ignored</html>")},
			"app.js":     {Data: []byte("console.log('r52');")},
			"broken.css": {Data: []byte("body{}")},
		},
		failKey: "broken.css",
	}
	hashes := computeAssetHashes(errFS)
	if len(hashes) != 1 || hashes["app.js"] == "" {
		t.Fatalf("computeAssetHashes(errFS) = %#v, want only app.js hash", hashes)
	}

	nilStore := buildStaticAssetStore([]byte("<html>r52</html>"), nil)
	if nilStore == nil || nilStore.index == nil || len(nilStore.files) != 0 {
		t.Fatalf("buildStaticAssetStore(index, nil) = %#v", nilStore)
	}

	store := buildStaticAssetStore([]byte("<html>r52</html>"), errFS)
	if _, ok := store.files["app.js"]; !ok {
		t.Fatalf("expected app.js in store.files, got %#v", store.files)
	}
	if _, ok := store.files["broken.css"]; ok {
		t.Fatalf("expected unreadable broken.css to be skipped, got %#v", store.files)
	}

	// serveStaticEntry with nil entry returns 404.
	rec := httptest.NewRecorder()
	serveStaticEntry(rec, httptest.NewRequest(http.MethodGet, "/missing", nil), "missing", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("serveStaticEntry(nil) status = %d, want 404", rec.Code)
	}

	// serveStaticEntry honors Range requests with 206 Partial Content.
	rangeReq := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	rangeReq.Header.Set("Range", "bytes=0-6")
	rec = httptest.NewRecorder()
	serveStaticEntry(rec, rangeReq, "app.js", store.files["app.js"])
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "console" {
		t.Fatalf("serveStaticEntry(Range) = (%d, %q), want (206, %q)", rec.Code, rec.Body.String(), "console")
	}

	// Nil receiver / nil fs handleFS returns 404 safely under concurrency.
	var nilRecv *staticAssetStore
	nilHandler := nilRecv.handleFS(nil)
	noFSHandler := store.handleFS(nil)
	fallbackHandler := store.handleFS(fstest.MapFS{})

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			w := httptest.NewRecorder()
			switch idx % 3 {
			case 0:
				nilHandler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
				if w.Code != http.StatusNotFound {
					t.Errorf("nilRecv.handleFS(nil) status = %d, want 404", w.Code)
				}
			case 1:
				noFSHandler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/does-not-exist", nil))
				if w.Code != http.StatusNotFound {
					t.Errorf("store.handleFS(nil) missing status = %d, want 404", w.Code)
				}
			default:
				fallbackHandler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/nope.txt", nil))
				if w.Code != http.StatusNotFound {
					t.Errorf("store.handleFS(empty) fallback status = %d, want 404", w.Code)
				}
			}
		}(i)
	}
	wg.Wait()

	// Ensure index still renders properly on "/" when assets FS is nil.
	rec = httptest.NewRecorder()
	noFSHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "r52") {
		t.Fatalf("store.handleFS(nil) / = (%d, %q), want 200 containing r52", rec.Code, rec.Body.String())
	}
}
