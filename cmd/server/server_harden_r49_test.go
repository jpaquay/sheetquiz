package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/jpaquay/sheetquiz/internal/auth"
)

type r49RecordingWriter struct {
	header   http.Header
	statuses []int
	buf      bytes.Buffer
}

func newR49RecordingWriter() *r49RecordingWriter {
	return &r49RecordingWriter{header: make(http.Header)}
}

func (w *r49RecordingWriter) Header() http.Header         { return w.header }
func (w *r49RecordingWriter) WriteHeader(code int)        { w.statuses = append(w.statuses, code) }
func (w *r49RecordingWriter) Write(p []byte) (int, error) { return w.buf.Write(p) }

func TestCacheStatusWriterInterim1xxAndErrorsR49(t *testing.T) {
	t.Run("interim 1xx does not lock cache header before 404", func(t *testing.T) {
		rec := newR49RecordingWriter()
		cw := &cacheStatusWriter{ResponseWriter: rec, publicVal: "public, max-age=3600"}

		cw.WriteHeader(http.StatusEarlyHints)
		if cw.applied {
			t.Fatal("expected 103 Early Hints not to lock cacheStatusWriter.applied")
		}
		if got := rec.Header().Get("Cache-Control"); got != "" {
			t.Fatalf("expected no Cache-Control on interim 103, got %q", got)
		}

		cw.WriteHeader(http.StatusNotFound)
		if !cw.applied {
			t.Fatal("expected 404 to lock cacheStatusWriter.applied")
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("expected Cache-Control=no-store on 404, got %q", got)
		}
		if len(rec.statuses) != 2 || rec.statuses[0] != http.StatusEarlyHints || rec.statuses[1] != http.StatusNotFound {
			t.Fatalf("unexpected statuses: %v", rec.statuses)
		}
	})

	t.Run("interim 100 followed by 200 applies public cache header", func(t *testing.T) {
		rec := newR49RecordingWriter()
		cw := &cacheStatusWriter{ResponseWriter: rec, publicVal: "public, max-age=60"}

		cw.WriteHeader(http.StatusContinue)
		cw.WriteHeader(http.StatusOK)
		if got := rec.Header().Get("Cache-Control"); got != "public, max-age=60" {
			t.Fatalf("expected public cache header after 100->200, got %q", got)
		}
	})

	t.Run("101 switching protocols finalizes writer", func(t *testing.T) {
		rec := newR49RecordingWriter()
		cw := &cacheStatusWriter{ResponseWriter: rec, publicVal: "public, max-age=60"}

		cw.WriteHeader(http.StatusSwitchingProtocols)
		if !cw.applied {
			t.Fatal("expected 101 Switching Protocols to lock cacheStatusWriter.applied")
		}
		if got := rec.Header().Get("Cache-Control"); got != "public, max-age=60" {
			t.Fatalf("expected public cache header on 101, got %q", got)
		}
	})

	t.Run("concurrent writers under race", func(t *testing.T) {
		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				rec := newR49RecordingWriter()
				cw := &cacheStatusWriter{ResponseWriter: rec, publicVal: "public, max-age=60"}
				cw.WriteHeader(http.StatusEarlyHints)
				if idx%2 == 0 {
					cw.WriteHeader(http.StatusOK)
					if rec.Header().Get("Cache-Control") != "public, max-age=60" {
						t.Errorf("idx %d: expected public Cache-Control, got %q", idx, rec.Header().Get("Cache-Control"))
					}
				} else {
					cw.WriteHeader(http.StatusInternalServerError)
					if rec.Header().Get("Cache-Control") != "no-store" {
						t.Errorf("idx %d: expected no-store Cache-Control, got %q", idx, rec.Header().Get("Cache-Control"))
					}
				}
			}(i)
		}
		wg.Wait()
	})
}

func TestGzipResponseWriterInterim1xxAndDecideR49(t *testing.T) {
	payload := strings.Repeat("sheetquiz gzip interim test payload\n", 16)

	t.Run("interim 103 does not prevent final 200 gzip compression", func(t *testing.T) {
		rec := newR49RecordingWriter()
		gw := &gzipResponseWriter{ResponseWriter: rec}
		gw.Header().Set("Content-Type", "text/plain; charset=utf-8")

		gw.WriteHeader(http.StatusEarlyHints)
		if gw.wroteHeader || gw.decided {
			t.Fatal("expected 103 Early Hints not to finalize gzipResponseWriter")
		}
		gw.WriteHeader(http.StatusOK)
		// Duplicate final WriteHeader is ignored safely.
		gw.WriteHeader(http.StatusCreated)
		if _, err := gw.Write([]byte(payload)); err != nil {
			t.Fatalf("write payload: %v", err)
		}
		gw.close()

		if len(rec.statuses) != 2 || rec.statuses[0] != http.StatusEarlyHints || rec.statuses[1] != http.StatusOK {
			t.Fatalf("unexpected statuses: %v", rec.statuses)
		}
		if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
			t.Fatalf("expected Content-Encoding=gzip, got %q", got)
		}
		zr, err := gzip.NewReader(&rec.buf)
		if err != nil {
			t.Fatalf("gzip.NewReader: %v", err)
		}
		defer zr.Close()
		out, err := io.ReadAll(zr)
		if err != nil {
			t.Fatalf("read gzip body: %v", err)
		}
		if string(out) != payload {
			t.Fatalf("decompressed payload mismatch")
		}
	})

	t.Run("decide idempotency and non-compressible statuses", func(t *testing.T) {
		for _, status := range []int{http.StatusSwitchingProtocols, http.StatusNoContent, http.StatusNotModified, http.StatusFound} {
			rec := newR49RecordingWriter()
			gw := &gzipResponseWriter{ResponseWriter: rec}
			gw.Header().Set("Content-Type", "application/json")
			gw.decide(status, nil)
			gw.decide(http.StatusOK, []byte(`{"ok":true}`))
			if gw.compress {
				t.Fatalf("status %d must not enable gzip compression", status)
			}
		}

		rec := newR49RecordingWriter()
		gw := &gzipResponseWriter{ResponseWriter: rec}
		gw.decide(http.StatusOK, []byte("plain text sniffed payload"))
		if !gw.compress {
			t.Fatal("expected sniffed text/plain to enable gzip compression")
		}
		gw.close()
	})

	t.Run("concurrent gzipMiddleware requests under race", func(t *testing.T) {
		h := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusEarlyHints)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok","data":"` + strings.Repeat("a", 128) + `"}`))
		}))

		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
				req.Header.Set("Accept-Encoding", "gzip")
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Header().Get("Content-Encoding") != "gzip" {
					t.Errorf("expected gzip encoding, got %q", rec.Header().Get("Content-Encoding"))
				}
			}()
		}
		wg.Wait()
	})
}

func TestPrivateSheetAuthMessageR49(t *testing.T) {
	tests := []struct {
		name            string
		pickerEnabled   bool
		oauthConfigured bool
		wantSubstr      string
		wantEmpty       bool
	}{
		{name: "both enabled", pickerEnabled: true, oauthConfigured: true, wantSubstr: "Browse Google Drive"},
		{name: "picker only", pickerEnabled: true, oauthConfigured: false, wantSubstr: "one-file access"},
		{name: "oauth only", pickerEnabled: false, oauthConfigured: true, wantSubstr: "Connect Google Sheets"},
		{name: "neither enabled", pickerEnabled: false, oauthConfigured: false, wantEmpty: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := privateSheetAuthMessage(tc.pickerEnabled, tc.oauthConfigured)
			if tc.wantEmpty {
				if got != "" {
					t.Fatalf("expected empty message, got %q", got)
				}
				return
			}
			if !strings.Contains(got, tc.wantSubstr) {
				t.Fatalf("expected message containing %q, got %q", tc.wantSubstr, got)
			}
		})
	}
}

func TestHostProxyNilTLSConfigAndStripHeadersR49(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-sheetquiz-") {
				t.Errorf("upstream received forbidden header %q", k)
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parse upstream URL: %v", err)
	}
	baseTr := &http.Transport{TLSClientConfig: nil}
	proxy := newHostProxyHandlerWithTransport(target, auth.NewIAPVerifier(auth.IAPConfig{Required: false}), nil, baseTr)

	req := httptest.NewRequest(http.MethodGet, "/host/", nil)
	req.Header.Set("X-Sheetquiz-Spoof", "evil")
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from proxy, got %d", rec.Code)
	}
}
