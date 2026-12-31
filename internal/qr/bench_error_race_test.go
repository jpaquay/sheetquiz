package qr

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestJoinURLAndSanitizeErrorPathsRace(t *testing.T) {
	t.Run("nil request and invalid publicBaseURL fallback to localhost", func(t *testing.T) {
		got := JoinURL(nil, "ftp://invalid.example.com", "  ab2c3d ")
		if got != "http://localhost/?room=AB2C3D" {
			t.Fatalf("JoinURL(nil, bad, ...) = %q, want http://localhost/?room=AB2C3D", got)
		}
		// Special characters in room code are query-escaped.
		gotEsc := JoinURL(nil, "", "a b&c=1")
		if gotEsc != "http://localhost/?room=A+B%26C%3D1" {
			t.Fatalf("JoinURL escaping = %q, want http://localhost/?room=A+B%%26C%%3D1", gotEsc)
		}
	})

	t.Run("trusted proxy proto fallback and header edge cases", func(t *testing.T) {
		cases := []struct {
			name   string
			proto  string
			host   string
			prefix string
			tlsOn  bool
			remote string
			want   string
		}{
			{
				name:   "invalid proto falls back to TLS https",
				proto:  "javascript",
				host:   "quiz.example.com",
				prefix: "/app",
				tlsOn:  true,
				remote: "127.0.0.1:8080",
				want:   "https://quiz.example.com/app/?room=ABC234",
			},
			{
				name:   "comma proto uses first entry case-insensitively",
				proto:  "HTTPS, http",
				host:   "quiz.example.com, internal.local",
				prefix: "/sub/, /other",
				tlsOn:  false,
				remote: "127.0.0.1:8080",
				want:   "https://quiz.example.com/sub/?room=ABC234",
			},
			{
				name:   "malicious first prefix entry rejects entire header",
				proto:  "http",
				host:   "quiz.example.com",
				prefix: "/../admin, /safe",
				tlsOn:  false,
				remote: "127.0.0.1:8080",
				want:   "http://quiz.example.com/?room=ABC234",
			},
			{
				name:   "untrusted proxy with TLS ignores all forwarded headers",
				proto:  "http",
				host:   "evil.example.com",
				prefix: "/evil",
				tlsOn:  true,
				remote: "198.51.100.42:54321",
				want:   "https://real.example.com/?room=ABC234",
			},
			{
				name:   "invalid forwarded host falls back to request host",
				proto:  "https",
				host:   "user@evil.example.com",
				prefix: "///",
				tlsOn:  false,
				remote: "127.0.0.1:8080",
				want:   "https://real.example.com/?room=ABC234",
			},
			{
				name:   "ipv6 forwarded host accepted",
				proto:  "https",
				host:   "[::1]:8443",
				prefix: "/quiz",
				tlsOn:  false,
				remote: "127.0.0.1:8080",
				want:   "https://[::1]:8443/quiz/?room=ABC234",
			},
			{
				name:   "empty remote addr trusts forwarded headers",
				proto:  "https",
				host:   "edge.example.com",
				prefix: "/v1",
				tlsOn:  false,
				remote: "",
				want:   "https://edge.example.com/v1/?room=ABC234",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, "http://real.example.com/api/rooms/ABC234/qr", nil)
				req.Host = "real.example.com"
				req.RemoteAddr = tc.remote
				if tc.tlsOn {
					req.TLS = &tls.ConnectionState{}
				}
				if tc.proto != "" {
					req.Header.Set("X-Forwarded-Proto", tc.proto)
				}
				if tc.host != "" {
					req.Header.Set("X-Forwarded-Host", tc.host)
				}
				if tc.prefix != "" {
					req.Header.Set("X-Forwarded-Prefix", tc.prefix)
				}
				if got := JoinURL(req, "", "abc234"); got != tc.want {
					t.Fatalf("JoinURL() = %q, want %q", got, tc.want)
				}
			})
		}
	})

	t.Run("sanitizeHost prefix and publicBaseURL error inputs", func(t *testing.T) {
		badHosts := []string{
			"",
			"   ",
			", quiz.example.com",
			"user@quiz.example.com",
			"quiz.example.com/path",
			"quiz.example.com?a=1",
			"quiz.example.com#frag",
			"quiz.example.com\\path",
			"quiz\x7f.example.com",
			"quiz\texample.com",
			strings.Repeat("a", 254),
		}
		for _, h := range badHosts {
			if got := sanitizeHost(h); got != "" {
				t.Fatalf("sanitizeHost(%q) = %q, want empty", h, got)
			}
		}

		badPrefixes := []string{
			"///",
			"   ",
			", /valid",
			"/bad\x7f",
			"/bad\tpath",
			"/bad path",
			"/bad\\path",
			"/bad%2e%2e",
			"/bad%2F",
			"/bad%5c",
			"/bad%00",
			"/bad%0A",
			"/bad%0d",
			"/bad%25",
		}
		for _, p := range badPrefixes {
			if got := sanitizePrefix(p); got != "" {
				t.Fatalf("sanitizePrefix(%q) = %q, want empty", p, got)
			}
		}

		badBases := []string{
			"http://quiz.example.com/a\\b",
			"http://quiz.example.com/a\x7fb",
			"https://quiz.example.com:abc",
			"https://quiz.example.com/bad%0db",
			"https://quiz.example.com/bad%25",
			"https://quiz.example.com/bad%2fb",
			"https://quiz.example.com/bad%00b",
			"https://quiz.example.com/bad%0ab",
			"https://quiz.example.com/bad%5cb",
			"http://user@quiz.example.com",
			"javascript:alert(1)",
		}
		for _, b := range badBases {
			if got := sanitizePublicBaseURL(b); got != "" {
				t.Fatalf("sanitizePublicBaseURL(%q) = %q, want empty", b, got)
			}
		}

		if got := sanitizePublicBaseURL("http://localhost:8080/app/"); got != "http://localhost:8080/app" {
			t.Fatalf("sanitizePublicBaseURL valid http = %q", got)
		}
	})

	t.Run("concurrent pure helpers race safety", func(t *testing.T) {
		var wg sync.WaitGroup
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := 0; i < 64; i++ {
					code := fmt.Sprintf("R%02d%02d", id, i)
					req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/qr", nil)
					req.RemoteAddr = "127.0.0.1:9000"
					req.Header.Set("X-Forwarded-Proto", "https")
					req.Header.Set("X-Forwarded-Host", "play.example.com")
					req.Header.Set("X-Forwarded-Prefix", "/g")
					u := JoinURL(req, "", code)
					tag := computeETag(u)
					if !ifNoneMatchMatches(`"miss", W/`+tag, tag) {
						t.Errorf("expected ETag match for %s", u)
						return
					}
					if ifNoneMatchMatches(`"miss", "other"`, tag) {
						t.Errorf("unexpected ETag match for %s", u)
						return
					}
				}
			}(g)
		}
		wg.Wait()
	})
}

func TestHandlerInvalidUTF8PayloadAndCacheBoundariesRace(t *testing.T) {
	t.Run("cache byte-budget overwrite accounting and default fallbacks", func(t *testing.T) {
		c := newPNGLRUCacheWithByteLimit(-5, -10)
		if c.maxSize != maxQRCacheEntries || c.maxBytes != maxQRCacheBytes {
			t.Fatalf("fallback limits = (%d, %d), want (%d, %d)", c.maxSize, c.maxBytes, maxQRCacheEntries, maxQRCacheBytes)
		}

		bc := newPNGLRUCacheWithByteLimit(4, 10)
		bc.put("a", []byte("1234"))
		bc.put("b", []byte("1234"))
		// Overwriting "b" with 8 bytes must evict LRU "a" so curBytes stays <= 10.
		bc.put("b", []byte("12345678"))
		if _, ok := bc.get("a"); ok {
			t.Fatal("expected key a to be evicted after b grew beyond byte budget")
		}
		if v, ok := bc.get("b"); !ok || len(v) != 8 {
			t.Fatalf("expected key b with len 8, got (%d, %v)", len(v), ok)
		}
		// Shrinking "b" decrements curBytes accurately.
		bc.put("b", []byte("12"))
		bc.mu.Lock()
		if bc.curBytes != 2 || len(bc.entries) != 1 || bc.order.Len() != 1 {
			bc.mu.Unlock()
			t.Fatalf("invariant broken: curBytes=%d entries=%d order=%d", bc.curBytes, len(bc.entries), bc.order.Len())
		}
		bc.mu.Unlock()

		// Overwriting with an empty or oversized slice is ignored without corrupting existing state.
		bc.put("b", nil)
		bc.put("b", make([]byte, 11))
		if v, ok := bc.get("b"); !ok || string(v) != "12" {
			t.Fatalf("ignored put mutated key b: got (%q, %v)", v, ok)
		}
	})

	t.Run("handler rejects invalid UTF-8 payload exact boundary and closed hub rooms", func(t *testing.T) {
		hub := game.NewHub(10*time.Minute, time.Hour)
		defer hub.Close()
		room, err := hub.CreateRoom(sheets.DemoQuiz())
		if err != nil {
			t.Fatalf("CreateRoom: %v", err)
		}
		h := Handler(hub, "")

		// Invalid UTF-8 sequence in X-Forwarded-Prefix triggers 400 via !utf8.ValidString(joinURL).
		badUTF8Req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
		badUTF8Req.RemoteAddr = "127.0.0.1:8080"
		badUTF8Req.Host = "quiz.example.com"
		badUTF8Req.Header.Set("X-Forwarded-Prefix", "/\xff")
		badUTF8Req.SetPathValue("code", room.Code)
		if utf8.ValidString(JoinURL(badUTF8Req, "", room.Code)) {
			t.Fatal("test setup error: expected invalid UTF-8 JoinURL")
		}
		badUTF8Rec := httptest.NewRecorder()
		h.ServeHTTP(badUTF8Rec, badUTF8Req)
		if badUTF8Rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid UTF-8 JoinURL status = %d, want 400", badUTF8Rec.Code)
		}

		// Exact maxQRPayloadBytes boundary succeeds; +1 fails with 400.
		// sanitizeHost caps host length at 253, so use path within publicBaseURL to hit 512.
		basePrefix := "https://"
		suffix := "/?room=" + room.Code
		hostPart := "a.example.com"
		pathLen := maxQRPayloadBytes - len(basePrefix+hostPart) - len(suffix)
		exactBase := basePrefix + hostPart + "/" + strings.Repeat("p", pathLen-1)
		if gotLen := len(JoinURL(nil, exactBase, room.Code)); gotLen != maxQRPayloadBytes {
			t.Fatalf("exact boundary setup len = %d, want %d", gotLen, maxQRPayloadBytes)
		}
		hExact := Handler(hub, exactBase)
		exactReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
		exactReq.SetPathValue("code", room.Code)
		exactRec := httptest.NewRecorder()
		hExact.ServeHTTP(exactRec, exactReq)
		if exactRec.Code != http.StatusOK {
			t.Fatalf("exact maxQRPayloadBytes status = %d, want 200 (body=%q)", exactRec.Code, exactRec.Body.String())
		}

		overBase := exactBase + "x"
		if gotLen := len(JoinURL(nil, overBase, room.Code)); gotLen != maxQRPayloadBytes+1 {
			t.Fatalf("over boundary setup len = %d, want %d", gotLen, maxQRPayloadBytes+1)
		}
		hOver := Handler(hub, overBase)
		overReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
		overReq.SetPathValue("code", room.Code)
		overRec := httptest.NewRecorder()
		hOver.ServeHTTP(overRec, overReq)
		if overRec.Code != http.StatusBadRequest {
			t.Fatalf("maxQRPayloadBytes+1 status = %d, want 400", overRec.Code)
		}

		// Max-length unknown room code returns 404.
		maxCodeReq := httptest.NewRequest(http.MethodGet, "/api/rooms/x/qr", nil)
		maxCodeReq.SetPathValue("code", strings.Repeat("Z", maxQRRoomCodeLen))
		maxCodeRec := httptest.NewRecorder()
		h.ServeHTTP(maxCodeRec, maxCodeReq)
		if maxCodeRec.Code != http.StatusNotFound {
			t.Fatalf("unknown max-len code status = %d, want 404", maxCodeRec.Code)
		}
	})

	t.Run("concurrent error paths alongside hub Close race", func(t *testing.T) {
		hub := game.NewHub(10*time.Minute, time.Hour)
		room, err := hub.CreateRoom(sheets.DemoQuiz())
		if err != nil {
			hub.Close()
			t.Fatalf("CreateRoom: %v", err)
		}
		h := Handler(hub, "")
		etag := computeETag("https://quiz.example.com/?room=" + room.Code)

		var wg sync.WaitGroup
		errCh := make(chan error, 10)
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := 0; i < 20; i++ {
					var req *http.Request
					var allowCodes map[int]bool
					switch i % 4 {
					case 0:
						req = httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
						req.RemoteAddr = "127.0.0.1:8080"
						req.Host = "quiz.example.com"
						req.Header.Set("X-Forwarded-Proto", "https")
						req.SetPathValue("code", room.Code)
						allowCodes = map[int]bool{http.StatusOK: true, http.StatusNotFound: true}
					case 1:
						req = httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
						req.RemoteAddr = "127.0.0.1:8080"
						req.Host = "quiz.example.com"
						req.Header.Set("X-Forwarded-Proto", "https")
						req.Header.Set("If-None-Match", etag)
						req.SetPathValue("code", room.Code)
						allowCodes = map[int]bool{http.StatusNotModified: true, http.StatusNotFound: true}
					case 2:
						req = httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
						req.RemoteAddr = "127.0.0.1:8080"
						req.Host = "quiz.example.com"
						req.Header.Set("X-Forwarded-Prefix", "/\xff")
						req.SetPathValue("code", room.Code)
						allowCodes = map[int]bool{http.StatusBadRequest: true, http.StatusNotFound: true}
					default:
						req = httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/missing/qr", nil)
						req.SetPathValue("code", "NOPE"+strconv.Itoa(id))
						allowCodes = map[int]bool{http.StatusNotFound: true}
					}
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, req)
					if !allowCodes[rec.Code] {
						errCh <- fmt.Errorf("g=%d i=%d unexpected status=%d", id, i, rec.Code)
						return
					}
				}
			}(g)
		}
		hub.Close()
		wg.Wait()
		close(errCh)
		for e := range errCh {
			t.Fatal(e)
		}
	})
}

func BenchmarkJoinURL(b *testing.B) {
	reqTrusted := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/ABC234/qr", nil)
	reqTrusted.RemoteAddr = "127.0.0.1:8080"
	reqTrusted.Host = "internal:8080"
	reqTrusted.Header.Set("X-Forwarded-Proto", "https")
	reqTrusted.Header.Set("X-Forwarded-Host", "quiz.example.com")
	reqTrusted.Header.Set("X-Forwarded-Prefix", "/sheetquiz")

	reqUntrusted := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/ABC234/qr", nil)
	reqUntrusted.RemoteAddr = "198.51.100.10:44321"
	reqUntrusted.Host = "quiz.example.com"
	reqUntrusted.TLS = &tls.ConnectionState{}
	reqUntrusted.Header.Set("X-Forwarded-Host", "evil.example.com")

	b.Run("public_base_url", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = JoinURL(reqTrusted, "https://quiz.example.com/play", "abc234")
		}
	})
	b.Run("trusted_proxy_headers", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = JoinURL(reqTrusted, "", "abc234")
		}
	})
	b.Run("untrusted_remote_addr", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = JoinURL(reqUntrusted, "", "abc234")
		}
	})
}

func BenchmarkComputeETag(b *testing.B) {
	const joinURL = "https://quiz.example.com/sheetquiz/?room=ABC234"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = computeETag(joinURL)
	}
}

func BenchmarkIfNoneMatchMatches(b *testing.B) {
	etag := computeETag("https://quiz.example.com/?room=ABC234")
	weakList := `"a1", "b2", "c3", W/` + etag + `, "d4"`
	missMax := strings.Repeat(`"x",`, maxIfNoneMatchTags-1) + `"last"`

	b.Run("exact", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if !ifNoneMatchMatches(etag, etag) {
				b.Fatal("expected match")
			}
		}
	})
	b.Run("weak_list", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if !ifNoneMatchMatches(weakList, etag) {
				b.Fatal("expected match")
			}
		}
	})
	b.Run("miss_max_tags", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if ifNoneMatchMatches(missMax, etag) {
				b.Fatal("expected miss")
			}
		}
	})
}

func BenchmarkSanitizeHeaders(b *testing.B) {
	b.Run("host", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = sanitizeHost("quiz.example.com:443, proxy.internal")
		}
	})
	b.Run("prefix", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = sanitizePrefix("/app/sheetquiz/")
		}
	})
	b.Run("public_base_url", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = sanitizePublicBaseURL("https://quiz.example.com/sheetquiz/")
		}
	})
}

func BenchmarkPNGLRUCache(b *testing.B) {
	payload := make([]byte, 512)
	keys := make([]string, 300)
	for i := range keys {
		keys[i] = fmt.Sprintf("https://quiz.example.com/?room=R%04d", i)
	}

	b.Run("hit", func(b *testing.B) {
		c := newPNGLRUCache(maxQRCacheEntries)
		c.put(keys[0], payload)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, ok := c.get(keys[0]); !ok {
				b.Fatal("expected hit")
			}
		}
	})

	b.Run("put_evict", func(b *testing.B) {
		c := newPNGLRUCache(maxQRCacheEntries)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			c.put(keys[i%len(keys)], payload)
		}
	})
}

func BenchmarkHandlerQRConditional304(b *testing.B) {
	hub := game.NewHub(10*time.Minute, time.Hour)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		b.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "https://quiz.example.com")
	seedReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
	seedReq.SetPathValue("code", room.Code)
	seedRec := httptest.NewRecorder()
	h.ServeHTTP(seedRec, seedReq)
	if seedRec.Code != http.StatusOK {
		b.Fatalf("seed status = %d", seedRec.Code)
	}
	etag := seedRec.Header().Get("ETag")

	req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
	req.SetPathValue("code", room.Code)
	req.Header.Set("If-None-Match", etag)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotModified {
			b.Fatalf("status = %d, want 304", rec.Code)
		}
	}
}
