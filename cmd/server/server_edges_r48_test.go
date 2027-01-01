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
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
)

func TestNilIAPHandlersSafetyR48(t *testing.T) {
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	signer, err := auth.NewSigner("r48-test-session-secret-0123456789")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	authMe := handleAuthMe(nil, nil, pickerConfig{}, "https://quiz.example.com")
	createRoom := handleCreateRoom(hub, signer, nil, nil, pickerConfig{}, "https://quiz.example.com")

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()

			req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/auth/me", nil)
			rec := httptest.NewRecorder()
			authMe.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("handleAuthMe(nil iap) status = %d, want %d", rec.Code, http.StatusOK)
			}

			body := strings.NewReader(`{"demo":true}`)
			creq := httptest.NewRequest(http.MethodPost, "https://quiz.example.com/api/rooms", body)
			creq.Header.Set("Content-Type", "application/json")
			crec := httptest.NewRecorder()
			createRoom.ServeHTTP(crec, creq)
			if crec.Code != http.StatusCreated {
				t.Errorf("handleCreateRoom(nil iap) status = %d, want %d (body=%s)", crec.Code, http.StatusCreated, crec.Body.String())
			}
		}()
	}
	wg.Wait()
}

func TestCacheStatusWriterErrorAndDuplicateHeaderR48(t *testing.T) {
	rec := httptest.NewRecorder()
	cw := &cacheStatusWriter{ResponseWriter: rec, publicVal: "public, max-age=3600"}
	cw.WriteHeader(http.StatusNotFound)
	cw.WriteHeader(http.StatusOK) // duplicate call must not overwrite Cache-Control
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control on 404 = %q, want no-store", got)
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
	}

	rec2 := httptest.NewRecorder()
	cw2 := &cacheStatusWriter{ResponseWriter: rec2, publicVal: "public, max-age=3600"}
	cw2.Header().Set("Cache-Control", "private, max-age=60")
	cw2.WriteHeader(http.StatusOK)
	if got := rec2.Header().Get("Cache-Control"); got != "private, max-age=60" {
		t.Fatalf("pre-set Cache-Control overwritten: got %q, want private, max-age=60", got)
	}
}

func TestGzipMiddlewareHealthBypassAndSniffR48(t *testing.T) {
	payload := strings.Repeat("hello world ", 20)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sniff" {
			// Intentionally omit Content-Type so gzipResponseWriter.decide sniffs it.
			_, _ = w.Write([]byte("<!doctype html><html><body>" + payload + "</body></html>"))
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok"))
	})
	handler := gzipMiddleware(inner)

	for _, p := range []string{"/healthz", "/api/healthz", "/readyz"} {
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com"+p, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("%s unexpectedly compressed: Content-Encoding=%q", p, got)
		}
		if rec.Body.String() != "ok" {
			t.Fatalf("%s body = %q, want ok", p, rec.Body.String())
		}
	}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/sniff", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
				t.Errorf("/sniff Content-Encoding = %q, want gzip", got)
				return
			}
			gr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
			if err != nil {
				t.Errorf("gzip.NewReader: %v", err)
				return
			}
			decoded, err := io.ReadAll(gr)
			_ = gr.Close()
			if err != nil || !strings.Contains(string(decoded), payload) {
				t.Errorf("/sniff decoded mismatch: err=%v len=%d", err, len(decoded))
			}
		}()
	}
	wg.Wait()

	// Verify duplicate decide and WriteHeader calls are safe no-ops.
	rec := httptest.NewRecorder()
	gw := &gzipResponseWriter{ResponseWriter: rec}
	gw.Header().Set("Content-Type", "text/plain")
	gw.WriteHeader(http.StatusCreated)
	gw.WriteHeader(http.StatusInternalServerError)
	gw.decide(http.StatusOK, []byte("ignored"))
	gw.close()
	if rec.Code != http.StatusCreated {
		t.Fatalf("duplicate WriteHeader changed status: got %d, want %d", rec.Code, http.StatusCreated)
	}
}

func TestClientIPBareHostnameFallbackR48(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/", nil)
	req.RemoteAddr = "edge.example"
	if got := clientIP(req); got != "edge.example" {
		t.Fatalf("clientIP(bare hostname) = %q, want edge.example", got)
	}
}
