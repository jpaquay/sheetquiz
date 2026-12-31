package qr

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

var pngSignature = []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}

func TestQREdgesR2SanitizeBoundaries(t *testing.T) {
	t.Run("sanitizeHost length comma and control boundaries", func(t *testing.T) {
		// Exact 253-byte hostname succeeds; 254-byte hostname is rejected.
		label63 := strings.Repeat("a", 63)
		host253 := label63 + "." + label63 + "." + label63 + "." + strings.Repeat("b", 61)
		if len(host253) != 253 {
			t.Fatalf("setup len(host253) = %d, want 253", len(host253))
		}
		host254 := host253 + "c"

		cases := []struct {
			name string
			raw  string
			want string
		}{
			{"exact_253", host253, host253},
			{"over_254", host254, ""},
			{"leading_comma_empty_first", ",quiz.example.test", ""},
			{"comma_picks_first_trimmed", "  quiz.example.test:8443 , fallback.local ", "quiz.example.test:8443"},
			{"ctrl_nul", "quiz.example.test\x00", ""},
			{"ctrl_us", "quiz\x1f.example.test", ""},
			{"ctrl_del", "quiz\x7f.example.test", ""},
			{"query_chars", "quiz.example.test?a=1", ""},
			{"fragment_chars", "quiz.example.test#x", ""},
			{"userinfo", "user@quiz.example.test", ""},
			{"backslash", `quiz.example.test\evil`, ""},
			{"whitespace_only", "   \t  ", ""},
			{"ipv4_mapped_port", "[::ffff:127.0.0.1]:8443", "[::ffff:127.0.0.1]:8443"},
		}
		for _, tc := range cases {
			if got := sanitizeHost(tc.raw); got != tc.want {
				t.Errorf("%s: sanitizeHost(%q) = %q, want %q", tc.name, tc.raw, got, tc.want)
			}
		}
	})

	t.Run("sanitizePrefix length trimming and encoding boundaries", func(t *testing.T) {
		exact128 := "/" + strings.Repeat("p", 127)
		if len(exact128) != 128 {
			t.Fatalf("setup len(exact128) = %d, want 128", len(exact128))
		}

		cases := []struct {
			name string
			raw  string
			want string
		}{
			{"exact_128", exact128, exact128},
			{"exact_128_trailing_slash_trimmed", exact128 + "///", exact128},
			{"over_129", exact128 + "q", ""},
			{"root_only", "/", ""},
			{"multi_trailing_slash", "/app/quiz///", "/app/quiz"},
			{"comma_empty_first", ",/app", ""},
			{"comma_picks_first", " /v2/quiz/ , /v1 ", "/v2/quiz"},
			{"trailing_dot_segment", "/app/.", ""},
			{"trailing_dotdot_segment", "/app/..", ""},
			{"mid_dot_segment", "/app/./play", ""},
			{"encoded_dot_mixed", "/app/%2E%2e/admin", ""},
			{"encoded_slash_lower", "/app/%2fadmin", ""},
			{"encoded_backslash_upper", "/app/%5Cadmin", ""},
			{"encoded_nul", "/app/%00x", ""},
			{"encoded_lf", "/app/%0ax", ""},
			{"encoded_cr", "/app/%0Dx", ""},
			{"encoded_percent", "/app/%252f", ""},
			{"ctrl_us", "/app/\x1fx", ""},
			{"ctrl_del", "/app/\x7fx", ""},
			{"semicolon", "/app;v=1", ""},
			{"valid_safe_chars", "/app_1/quiz-2/~play", "/app_1/quiz-2/~play"},
		}
		for _, tc := range cases {
			if got := sanitizePrefix(tc.raw); got != tc.want {
				t.Errorf("%s: sanitizePrefix(%q) = %q, want %q", tc.name, tc.raw, got, tc.want)
			}
		}
	})

	t.Run("sanitizePublicBaseURL exact length and rejection matrix", func(t *testing.T) {
		head := "https://quiz.example.test/"
		exact512 := head + strings.Repeat("k", maxPublicBaseURLLen-len(head))
		if len(exact512) != maxPublicBaseURLLen {
			t.Fatalf("setup len(exact512) = %d, want %d", len(exact512), maxPublicBaseURLLen)
		}

		cases := []struct {
			name string
			raw  string
			want string
		}{
			{"exact_512", exact512, exact512},
			{"exact_512_with_trailing_slashes", "  " + exact512 + "///  ", exact512},
			{"over_513", exact512 + "z", ""},
			{"http_scheme_ok", "http://quiz.example.test:8080/play/", "http://quiz.example.test:8080/play"},
			{"ws_scheme_reject", "ws://quiz.example.test", ""},
			{"javascript_scheme_reject", "javascript:alert(1)", ""},
			{"scheme_relative_reject", "//quiz.example.test", ""},
			{"userinfo_reject", "https://user:pass@quiz.example.test", ""},
			{"query_reject", "https://quiz.example.test?next=/admin", ""},
			{"fragment_reject", "https://quiz.example.test#frag", ""},
			{"path_backslash_reject", `https://quiz.example.test/a\b`, ""},
			{"path_dotdot_reject", "https://quiz.example.test/a/../b", ""},
			{"path_encoded_dot_reject", "https://quiz.example.test/a/%2e%2e/b", ""},
			{"path_encoded_slash_reject", "https://quiz.example.test/a/%2fb", ""},
			{"path_encoded_backslash_reject", "https://quiz.example.test/a/%5cb", ""},
			{"path_encoded_nul_reject", "https://quiz.example.test/a/%00", ""},
			{"path_encoded_lf_reject", "https://quiz.example.test/a/%0a", ""},
			{"path_encoded_cr_reject", "https://quiz.example.test/a/%0d", ""},
			{"path_encoded_percent_reject", "https://quiz.example.test/a/%252e", ""},
			{"ctrl_in_host_reject", "https://quiz\x07.example.test", ""},
			{"ctrl_in_path_reject", "https://quiz.example.test/a\x7fb", ""},
		}
		for _, tc := range cases {
			if got := sanitizePublicBaseURL(tc.raw); got != tc.want {
				t.Errorf("%s: sanitizePublicBaseURL(%q) = %q, want %q", tc.name, tc.raw, got, tc.want)
			}
		}
	})
}

func TestQREdgesR2IfNoneMatchBoundaries(t *testing.T) {
	etag := computeETag("https://quiz.example.test/?room=ABCD")

	// Empty header or empty etag must never match.
	if ifNoneMatchMatches("", etag) {
		t.Fatal("empty header must not match")
	}
	if ifNoneMatchMatches("*", "") {
		t.Fatal("wildcard must not match empty etag")
	}
	if ifNoneMatchMatches("   *   ", etag) != true {
		t.Fatal("trimmed wildcard must match valid etag")
	}
	if ifNoneMatchMatches("*, "+etag, etag) != true {
		t.Fatal("list containing exact etag after literal * must match")
	}
	if ifNoneMatchMatches("*, \"other\"", etag) {
		t.Fatal("literal * inside comma list must not act as standalone wildcard")
	}

	// Weak prefix edge cases.
	if !ifNoneMatchMatches("  W/"+etag+"  ", etag) {
		t.Fatal("trimmed weak etag must match")
	}
	if ifNoneMatchMatches("W/W/"+etag, etag) {
		t.Fatal("double weak prefix must not match")
	}
	unquoted := strings.Trim(etag, `"`)
	if ifNoneMatchMatches(unquoted, etag) {
		t.Fatal("unquoted etag must not match quoted etag")
	}

	// Exact maxIfNoneMatchLen (4096) matches; +1 fails closed.
	prefix := `"` + strings.Repeat("x", maxIfNoneMatchLen-len(etag)-3) + `",`
	atLimit := prefix + etag
	if len(atLimit) != maxIfNoneMatchLen {
		t.Fatalf("setup len(atLimit) = %d, want %d", len(atLimit), maxIfNoneMatchLen)
	}
	if !ifNoneMatchMatches(atLimit, etag) {
		t.Fatal("expected match at exact maxIfNoneMatchLen")
	}
	overLimit := prefix + " " + etag
	if len(overLimit) != maxIfNoneMatchLen+1 {
		t.Fatalf("setup len(overLimit) = %d, want %d", len(overLimit), maxIfNoneMatchLen+1)
	}
	if ifNoneMatchMatches(overLimit, etag) {
		t.Fatal("expected reject at maxIfNoneMatchLen+1")
	}

	// Exact maxIfNoneMatchTags (32): 32nd tag matches; 33rd tag is ignored.
	tags31 := strings.Repeat(`"t",`, maxIfNoneMatchTags-1) + etag
	if !ifNoneMatchMatches(tags31, etag) {
		t.Fatal("expected 32nd tag to match")
	}
	tags33 := strings.Repeat(`"t",`, maxIfNoneMatchTags) + etag
	if ifNoneMatchMatches(tags33, etag) {
		t.Fatal("expected 33rd tag to be ignored past maxIfNoneMatchTags")
	}
}

func TestQREdgesR2HandlerHeadersHEADAndRoomBounds(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Hour)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	h := Handler(hub, "")
	wantVary := "Host, X-Forwarded-Host, X-Forwarded-Proto, X-Forwarded-Prefix"

	// 1. GET with lowercase/padded room code and IPv4-mapped trusted proxy address.
	reqGET := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/x/qr", nil)
	reqGET.RemoteAddr = "[::ffff:127.0.0.1]:8080"
	reqGET.Host = "internal:8080"
	reqGET.Header.Set("X-Forwarded-Proto", "https")
	reqGET.Header.Set("X-Forwarded-Host", "quiz.example.test")
	reqGET.Header.Set("X-Forwarded-Prefix", "/play/")
	reqGET.SetPathValue("code", "  "+strings.ToLower(room.Code)+"  ")

	recGET := httptest.NewRecorder()
	h.ServeHTTP(recGET, reqGET)
	if recGET.Code != http.StatusOK {
		t.Fatalf("GET status = %d, want 200", recGET.Code)
	}
	wantETag := computeETag("https://quiz.example.test/play/?room=" + room.Code)
	if got := recGET.Header().Get("ETag"); got != wantETag {
		t.Fatalf("ETag = %q, want %q", got, wantETag)
	}
	if got := recGET.Header().Get("Cache-Control"); got != "public, max-age=3600" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if got := recGET.Header().Get("Vary"); got != wantVary {
		t.Fatalf("Vary = %q, want %q", got, wantVary)
	}
	if got := recGET.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", got)
	}
	if got := recGET.Header().Get("Content-Type"); got != "image/png" {
		t.Fatalf("Content-Type = %q", got)
	}
	body := recGET.Body.Bytes()
	if !bytes.HasPrefix(body, pngSignature) {
		t.Fatalf("response body does not start with PNG signature")
	}
	if gotLen, err := strconv.Atoi(recGET.Header().Get("Content-Length")); err != nil || gotLen != len(body) {
		t.Fatalf("Content-Length = %q, body len = %d", recGET.Header().Get("Content-Length"), len(body))
	}

	// 2. Conditional 304 preserves caching headers and empty body.
	req304 := reqGET.Clone(reqGET.Context())
	req304.Header.Set("If-None-Match", "W/"+wantETag)
	req304.SetPathValue("code", room.Code)
	rec304 := httptest.NewRecorder()
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("conditional GET status = %d, want 304", rec304.Code)
	}
	if rec304.Body.Len() != 0 {
		t.Fatalf("304 body length = %d, want 0", rec304.Body.Len())
	}
	if rec304.Header().Get("ETag") != wantETag || rec304.Header().Get("Vary") != wantVary {
		t.Fatalf("304 missing expected ETag/Vary headers")
	}

	// 3. HEAD returns 200 with image/png and empty body.
	reqHEAD := reqGET.Clone(reqGET.Context())
	reqHEAD.Method = http.MethodHead
	reqHEAD.SetPathValue("code", room.Code)
	recHEAD := httptest.NewRecorder()
	h.ServeHTTP(recHEAD, reqHEAD)
	if recHEAD.Code != http.StatusOK {
		t.Fatalf("HEAD status = %d, want 200", recHEAD.Code)
	}
	if recHEAD.Header().Get("Content-Type") != "image/png" || recHEAD.Body.Len() != 0 {
		t.Fatalf("HEAD unexpected Content-Type=%q len=%d", recHEAD.Header().Get("Content-Type"), recHEAD.Body.Len())
	}

	// 4. Untrusted IPv6 ignores forwarded headers and falls back to HTTP/TLS detection.
	reqUntrusted := httptest.NewRequest(http.MethodGet, "https://direct.example.test/api/rooms/x/qr", nil)
	reqUntrusted.RemoteAddr = "[2001:db8::1]:44321"
	reqUntrusted.Host = "direct.example.test"
	reqUntrusted.TLS = &tls.ConnectionState{}
	reqUntrusted.Header.Set("X-Forwarded-Proto", "http")
	reqUntrusted.Header.Set("X-Forwarded-Host", "evil.example.test")
	reqUntrusted.Header.Set("X-Forwarded-Prefix", "/spoof")
	if got := JoinURL(reqUntrusted, "", room.Code); got != "https://direct.example.test/?room="+room.Code {
		t.Fatalf("untrusted IPv6 JoinURL = %q", got)
	}

	// 5. Room code edge bounds: empty, whitespace, exact maxQRRoomCodeLen, and maxQRRoomCodeLen+1.
	for _, tc := range []struct {
		name string
		code string
	}{
		{"empty", ""},
		{"whitespace", "   \t  "},
		{"exact_32_missing", strings.Repeat("Z", maxQRRoomCodeLen)},
		{"over_33", strings.Repeat("A", maxQRRoomCodeLen+1)},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/bad/qr", nil)
		req.SetPathValue("code", tc.code)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", tc.name, rec.Code)
		}
	}
}

func TestQREdgesR2PNGLRUCacheConcurrencyAndInvariantRace(t *testing.T) {
	t.Run("LRU recency promotion on get", func(t *testing.T) {
		c := newPNGLRUCacheWithByteLimit(2, 100)
		c.put("k1", []byte("one"))
		c.put("k2", []byte("two"))
		// Accessing k1 promotes it ahead of k2 so k3 must evict k2.
		if v, ok := c.get("k1"); !ok || string(v) != "one" {
			t.Fatalf("get(k1) = (%q, %v)", v, ok)
		}
		c.put("k3", []byte("three"))
		if _, ok := c.get("k2"); ok {
			t.Fatal("expected k2 to be evicted as LRU")
		}
		if _, ok := c.get("k1"); !ok {
			t.Fatal("expected k1 to remain after promotion")
		}
		if _, ok := c.get("k3"); !ok {
			t.Fatal("expected k3 to remain")
		}
	})

	t.Run("concurrent cache mutations preserve exact byte invariants", func(t *testing.T) {
		const (
			maxSize    = 8
			maxBytes   = 64
			goroutines = 16
			iters      = 200
		)
		c := newPNGLRUCacheWithByteLimit(maxSize, maxBytes)
		var wg sync.WaitGroup
		wg.Add(goroutines)
		for g := 0; g < goroutines; g++ {
			go func(id int) {
				defer wg.Done()
				for i := 0; i < iters; i++ {
					key := "k" + strconv.Itoa((id*7+i)%14)
					switch i % 5 {
					case 0:
						n := ((id + i) % 16) + 1
						c.put(key, bytes.Repeat([]byte{byte('a' + (i % 26))}, n))
					case 1:
						c.get(key)
					case 2:
						// Oversized entry must be ignored.
						c.put(key, make([]byte, maxBytes+1))
					case 3:
						// Empty entry must be ignored.
						c.put(key, nil)
					case 4:
						// Shrink overwrite.
						c.put(key, []byte("x"))
					}
				}
			}(g)
		}
		wg.Wait()

		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.entries) > c.maxSize {
			t.Fatalf("entries len %d > maxSize %d", len(c.entries), c.maxSize)
		}
		if len(c.entries) != c.order.Len() {
			t.Fatalf("entries len %d != order len %d", len(c.entries), c.order.Len())
		}
		sum := 0
		for e := c.order.Front(); e != nil; e = e.Next() {
			entry := e.Value.(*qrCacheEntry)
			sum += len(entry.png)
			if c.entries[entry.key] != e {
				t.Fatalf("map element mismatch for key %q", entry.key)
			}
		}
		if sum != c.curBytes || c.curBytes > c.maxBytes {
			t.Fatalf("byte invariant broken: sum=%d curBytes=%d maxBytes=%d", sum, c.curBytes, c.maxBytes)
		}
	})

	t.Run("concurrent Handler mixes GET HEAD 304 and invalid codes", func(t *testing.T) {
		hub := game.NewHub(10*time.Minute, time.Hour)
		defer hub.Close()
		room, err := hub.CreateRoom(sheets.DemoQuiz())
		if err != nil {
			t.Fatalf("CreateRoom: %v", err)
		}
		h := Handler(hub, "https://quiz.example.test/r2")
		etag := computeETag("https://quiz.example.test/r2/?room=" + room.Code)

		const goroutines = 12
		const iters = 40
		errCh := make(chan error, goroutines)
		var wg sync.WaitGroup
		wg.Add(goroutines)
		for g := 0; g < goroutines; g++ {
			go func(id int) {
				defer wg.Done()
				for i := 0; i < iters; i++ {
					var req *http.Request
					wantCode := http.StatusOK
					switch (id + i) % 4 {
					case 0:
						req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
						req.SetPathValue("code", room.Code)
					case 1:
						req = httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
						req.SetPathValue("code", room.Code)
					case 2:
						req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
						req.Header.Set("If-None-Match", "W/"+etag)
						req.SetPathValue("code", room.Code)
						wantCode = http.StatusNotModified
					default:
						req = httptest.NewRequest(http.MethodGet, "/api/rooms/bad/qr", nil)
						req.SetPathValue("code", strings.Repeat("X", maxQRRoomCodeLen+1))
						wantCode = http.StatusNotFound
					}
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, req)
					if rec.Code != wantCode {
						errCh <- fmt.Errorf("g=%d i=%d got=%d want=%d", id, i, rec.Code, wantCode)
						return
					}
				}
			}(g)
		}
		wg.Wait()
		close(errCh)
		for e := range errCh {
			t.Fatal(e)
		}
	})
}

func BenchmarkQREdgesR2SanitizePublicBaseURL(b *testing.B) {
	valid := "https://quiz.example.test:8443/sheetquiz/play/"
	rejectEncoded := "https://quiz.example.test/sheetquiz/%2e%2e/admin"
	rejectOversized := "https://quiz.example.test/" + strings.Repeat("a", maxPublicBaseURLLen)

	b.Run("valid_with_path", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if sanitizePublicBaseURL(valid) == "" {
				b.Fatal("expected valid URL")
			}
		}
	})
	b.Run("reject_encoded_traversal", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if sanitizePublicBaseURL(rejectEncoded) != "" {
				b.Fatal("expected rejection")
			}
		}
	})
	b.Run("reject_oversized", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if sanitizePublicBaseURL(rejectOversized) != "" {
				b.Fatal("expected rejection")
			}
		}
	})
}

func BenchmarkQREdgesR2IfNoneMatchLimit(b *testing.B) {
	etag := computeETag("https://quiz.example.test/?room=ABCD")
	match32nd := strings.Repeat(`"t",`, maxIfNoneMatchTags-1) + etag
	miss33rd := strings.Repeat(`"t",`, maxIfNoneMatchTags) + etag
	oversized := `"` + strings.Repeat("x", maxIfNoneMatchLen) + `",` + etag

	b.Run("match_32nd_tag", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if !ifNoneMatchMatches(match32nd, etag) {
				b.Fatal("expected match")
			}
		}
	})
	b.Run("miss_33rd_tag", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if ifNoneMatchMatches(miss33rd, etag) {
				b.Fatal("expected miss")
			}
		}
	})
	b.Run("reject_oversized", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if ifNoneMatchMatches(oversized, etag) {
				b.Fatal("expected rejection")
			}
		}
	})
}

func BenchmarkQREdgesR2JoinURLMatrix(b *testing.B) {
	reqMapped := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/ABCD/qr", nil)
	reqMapped.RemoteAddr = "[::ffff:127.0.0.1]:8080"
	reqMapped.Host = "internal:8080"
	reqMapped.Header.Set("X-Forwarded-Proto", "https")
	reqMapped.Header.Set("X-Forwarded-Host", "quiz.example.test")
	reqMapped.Header.Set("X-Forwarded-Prefix", "/play/")

	reqUntrustedV6 := httptest.NewRequest(http.MethodGet, "https://direct.example.test/api/rooms/ABCD/qr", nil)
	reqUntrustedV6.RemoteAddr = "[2001:db8::1]:44321"
	reqUntrustedV6.Host = "direct.example.test"
	reqUntrustedV6.TLS = &tls.ConnectionState{}
	reqUntrustedV6.Header.Set("X-Forwarded-Host", "evil.example.test")

	b.Run("public_base_trailing_slash", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = JoinURL(reqMapped, "https://quiz.example.test/play///", "abcd")
		}
	})
	b.Run("ipv4_mapped_trusted", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = JoinURL(reqMapped, "", "abcd")
		}
	})
	b.Run("untrusted_ipv6", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = JoinURL(reqUntrustedV6, "", "abcd")
		}
	})
}

func BenchmarkQREdgesR2PNGLRUCacheMixed(b *testing.B) {
	payload := bytes.Repeat([]byte{0x42}, 512)

	b.Run("hit_only", func(b *testing.B) {
		c := newPNGLRUCacheWithByteLimit(64, 64*1024)
		c.put("hot", payload)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, ok := c.get("hot"); !ok {
				b.Fatal("expected hit")
			}
		}
	})
	b.Run("overwrite_evict", func(b *testing.B) {
		c := newPNGLRUCacheWithByteLimit(16, 16*512)
		keys := make([]string, 32)
		for i := range keys {
			keys[i] = "k" + strconv.Itoa(i)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			c.put(keys[i&31], payload)
		}
	})
	b.Run("parallel_hit", func(b *testing.B) {
		c := newPNGLRUCacheWithByteLimit(64, 64*1024)
		c.put("hot", payload)
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if _, ok := c.get("hot"); !ok {
					b.Fatal("expected hit")
				}
			}
		})
	})
}

func BenchmarkQREdgesR2HandlerHEADAnd304(b *testing.B) {
	hub := game.NewHub(10*time.Minute, time.Hour)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		b.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "https://quiz.example.test/r2")
	etag := computeETag("https://quiz.example.test/r2/?room=" + room.Code)

	b.Run("head_request", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			req := httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
			req.SetPathValue("code", room.Code)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("HEAD status = %d", rec.Code)
			}
		}
	})
	b.Run("weak_etag_304", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
			req.Header.Set("If-None-Match", "W/"+etag)
			req.SetPathValue("code", room.Code)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotModified {
				b.Fatalf("304 status = %d", rec.Code)
			}
		}
	})
}
