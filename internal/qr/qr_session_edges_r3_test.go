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
	"unicode/utf8"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

var qrR3PNGSig = []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}

func qrR3NewHub(t *testing.T) (*game.Hub, *game.Room) {
	t.Helper()
	hub := game.NewHub(10*time.Minute, time.Hour)
	t.Cleanup(hub.Close)
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	return hub, room
}

func TestQRSessionsR3TrustedProxyMatrixAndFallback(t *testing.T) {
	if got := JoinURL(nil, "", "ab"); got != "http://localhost/?room=AB" {
		t.Fatalf("JoinURL(nil) = %q, want http://localhost/?room=AB", got)
	}
	if got := JoinURL(nil, "https://public.example.test/quiz/", " ab/c?d "); got != "https://public.example.test/quiz/?room=AB%2FC%3FD" {
		t.Fatalf("JoinURL(nil, publicBaseURL) = %q", got)
	}

	cases := []struct {
		name          string
		remoteAddr    string
		host          string
		publicBaseURL string
		withTLS       bool
		xfProto       string
		xfHost        string
		xfPrefix      string
		roomCode      string
		want          string
	}{
		{
			name:       "empty_remote_addr_trusted",
			remoteAddr: "",
			host:       "internal:8080",
			xfProto:    "https",
			xfHost:     "edge.example.test",
			xfPrefix:   "/play/",
			roomCode:   "abcd12",
			want:       "https://edge.example.test/play/?room=ABCD12",
		},
		{
			name:       "loopback_v4_bare_ip_trusted",
			remoteAddr: "127.0.0.1",
			host:       "internal:8080",
			xfProto:    "https, http",
			xfHost:     "loop.example.test",
			roomCode:   "rm01",
			want:       "https://loop.example.test/?room=RM01",
		},
		{
			name:       "loopback_v6_with_port_trusted",
			remoteAddr: "[::1]:54321",
			host:       "internal:8080",
			xfProto:    "https",
			xfHost:     "v6.example.test",
			roomCode:   "rm02",
			want:       "https://v6.example.test/?room=RM02",
		},
		{
			name:       "private_10_trusted",
			remoteAddr: "10.1.2.3:8080",
			host:       "internal:8080",
			xfProto:    "https",
			xfHost:     "priv10.example.test",
			roomCode:   "rm03",
			want:       "https://priv10.example.test/?room=RM03",
		},
		{
			name:       "private_172_16_trusted",
			remoteAddr: "172.16.4.5:8080",
			host:       "internal:8080",
			xfProto:    "https",
			xfHost:     "priv172.example.test",
			roomCode:   "rm04",
			want:       "https://priv172.example.test/?room=RM04",
		},
		{
			name:       "private_192_168_trusted",
			remoteAddr: "192.168.10.20:8080",
			host:       "internal:8080",
			xfProto:    "https",
			xfHost:     "priv192.example.test",
			roomCode:   "rm05",
			want:       "https://priv192.example.test/?room=RM05",
		},
		{
			name:       "link_local_trusted",
			remoteAddr: "169.254.1.1:80",
			host:       "internal:8080",
			xfProto:    "https",
			xfHost:     "ll.example.test",
			roomCode:   "rm06",
			want:       "https://ll.example.test/?room=RM06",
		},
		{
			name:       "cgnat_lower_bound_trusted",
			remoteAddr: "100.64.0.1:8080",
			host:       "internal:8080",
			xfProto:    "https",
			xfHost:     "cglow.example.test",
			roomCode:   "rm07",
			want:       "https://cglow.example.test/?room=RM07",
		},
		{
			name:       "cgnat_upper_bound_trusted",
			remoteAddr: "100.127.255.254:8080",
			host:       "internal:8080",
			xfProto:    "https",
			xfHost:     "cghigh.example.test",
			roomCode:   "rm08",
			want:       "https://cghigh.example.test/?room=RM08",
		},
		{
			name:       "below_cgnat_untrusted",
			remoteAddr: "100.63.255.255:8080",
			host:       "direct.example.test",
			xfProto:    "https",
			xfHost:     "spoof.example.test",
			xfPrefix:   "/evil",
			roomCode:   "rm09",
			want:       "http://direct.example.test/?room=RM09",
		},
		{
			name:       "above_cgnat_untrusted",
			remoteAddr: "100.128.0.1:8080",
			host:       "direct.example.test",
			xfProto:    "https",
			xfHost:     "spoof.example.test",
			xfPrefix:   "/evil",
			roomCode:   "rm10",
			want:       "http://direct.example.test/?room=RM10",
		},
		{
			name:       "public_ip_untrusted_with_tls",
			remoteAddr: "203.0.113.9:443",
			host:       "direct.example.test",
			withTLS:    true,
			xfProto:    "http",
			xfHost:     "spoof.example.test",
			xfPrefix:   "/evil",
			roomCode:   "rm11",
			want:       "https://direct.example.test/?room=RM11",
		},
		{
			name:       "malformed_remote_addr_untrusted",
			remoteAddr: "not-an-ip:80",
			host:       "direct.example.test",
			xfProto:    "https",
			xfHost:     "spoof.example.test",
			roomCode:   "rm12",
			want:       "http://direct.example.test/?room=RM12",
		},
		{
			name:       "invalid_xfproto_falls_back_to_tls",
			remoteAddr: "127.0.0.1:9000",
			host:       "direct.example.test",
			withTLS:    true,
			xfProto:    "ftp, https",
			roomCode:   "rm13",
			want:       "https://direct.example.test/?room=RM13",
		},
		{
			name:       "invalid_xfproto_without_tls_falls_back_to_http",
			remoteAddr: "127.0.0.1:9000",
			host:       "direct.example.test",
			xfProto:    "ftp, https",
			roomCode:   "rm14",
			want:       "http://direct.example.test/?room=RM14",
		},
		{
			name:       "invalid_xfhost_falls_back_to_req_host",
			remoteAddr: "127.0.0.1:9000",
			host:       "fallback.example.test:8443",
			xfProto:    "  HTTP , https",
			xfHost:     "user@bad.example.test",
			roomCode:   "rm15",
			want:       "http://fallback.example.test:8443/?room=RM15",
		},
		{
			name:       "invalid_xfhost_and_req_host_falls_back_to_localhost",
			remoteAddr: "127.0.0.1:9000",
			host:       "bad host/path",
			xfHost:     "bad#host",
			roomCode:   "rm16",
			want:       "http://localhost/?room=RM16",
		},
		{
			name:          "public_base_url_overrides_trusted_proxy_and_tls",
			remoteAddr:    "127.0.0.1:9000",
			host:          "ignored.example.test",
			publicBaseURL: "https://canonical.example.test/app///",
			withTLS:       true,
			xfProto:       "http",
			xfHost:        "ignored2.example.test",
			xfPrefix:      "/ignored",
			roomCode:      " rm17 ",
			want:          "https://canonical.example.test/app/?room=RM17",
		},
		{
			name:          "invalid_public_base_url_falls_back_to_proxy_headers",
			remoteAddr:    "127.0.0.1:9000",
			host:          "internal:8080",
			publicBaseURL: "ftp://invalid.example.test/app",
			xfProto:       "https",
			xfHost:        "recovered.example.test",
			xfPrefix:      "/quiz",
			roomCode:      "rm18",
			want:          "https://recovered.example.test/quiz/?room=RM18",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/x/qr", nil)
			req.RemoteAddr = tc.remoteAddr
			req.Host = tc.host
			if tc.withTLS {
				req.TLS = &tls.ConnectionState{}
			}
			if tc.xfProto != "" {
				req.Header.Set("X-Forwarded-Proto", tc.xfProto)
			}
			if tc.xfHost != "" {
				req.Header.Set("X-Forwarded-Host", tc.xfHost)
			}
			if tc.xfPrefix != "" {
				req.Header.Set("X-Forwarded-Prefix", tc.xfPrefix)
			}
			if got := JoinURL(req, tc.publicBaseURL, tc.roomCode); got != tc.want {
				t.Fatalf("JoinURL() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestQRSessionsR3PayloadAndRoomSessionBoundaries(t *testing.T) {
	hub, room := qrR3NewHub(t)
	suffixLen := len("/?room=" + room.Code)

	t.Run("room_code_bounds_and_missing_headers", func(t *testing.T) {
		h := Handler(hub, "https://quiz.example.test")
		codes := []string{
			"",
			"   ",
			strings.Repeat("A", maxQRRoomCodeLen),
			strings.Repeat("A", maxQRRoomCodeLen+1),
			"NOPE99",
		}
		for _, code := range codes {
			req := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/api/rooms/x/qr", nil)
			req.SetPathValue("code", code)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("code len=%d status = %d, want 404", len(code), rec.Code)
			}
			if rec.Header().Get("ETag") != "" || rec.Header().Get("Cache-Control") != "" {
				t.Fatalf("404 response must not carry ETag/Cache-Control")
			}
		}
	})

	t.Run("exact_512_payload_ok_and_513_rejected", func(t *testing.T) {
		head := "https://quiz.example.test/"
		baseOKLen := maxQRPayloadBytes - suffixLen
		baseOK := head + strings.Repeat("p", baseOKLen-len(head))
		if len(baseOK)+suffixLen != maxQRPayloadBytes {
			t.Fatalf("setup payload len = %d, want %d", len(baseOK)+suffixLen, maxQRPayloadBytes)
		}

		hOK := Handler(hub, baseOK)
		reqOK := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/x/qr", nil)
		reqOK.SetPathValue("code", room.Code)
		recOK := httptest.NewRecorder()
		hOK.ServeHTTP(recOK, reqOK)
		if recOK.Code != http.StatusOK {
			t.Fatalf("exact 512 payload status = %d, want 200", recOK.Code)
		}
		body := recOK.Body.Bytes()
		if !bytes.HasPrefix(body, qrR3PNGSig) {
			t.Fatalf("expected PNG signature on 200 response")
		}
		if gotLen, err := strconv.Atoi(recOK.Header().Get("Content-Length")); err != nil || gotLen != len(body) {
			t.Fatalf("Content-Length = %q, body len = %d", recOK.Header().Get("Content-Length"), len(body))
		}
		wantETag := computeETag(baseOK + "/?room=" + room.Code)
		if recOK.Header().Get("ETag") != wantETag {
			t.Fatalf("ETag = %q, want %q", recOK.Header().Get("ETag"), wantETag)
		}

		baseOver := baseOK + "x"
		if len(baseOver)+suffixLen != maxQRPayloadBytes+1 {
			t.Fatalf("setup over payload len = %d, want %d", len(baseOver)+suffixLen, maxQRPayloadBytes+1)
		}
		hOver := Handler(hub, baseOver)
		reqOver := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/x/qr", nil)
		reqOver.SetPathValue("code", room.Code)
		recOver := httptest.NewRecorder()
		hOver.ServeHTTP(recOver, reqOver)
		if recOver.Code != http.StatusBadRequest {
			t.Fatalf("513 payload status = %d, want 400", recOver.Code)
		}
		if recOver.Header().Get("ETag") != "" || recOver.Header().Get("Cache-Control") != "" {
			t.Fatalf("400 response must not carry ETag/Cache-Control")
		}
	})

	t.Run("invalid_utf8_prefix_rejected", func(t *testing.T) {
		h := Handler(hub, "")
		req := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/x/qr", nil)
		req.RemoteAddr = "127.0.0.1:8080"
		req.Header.Set("X-Forwarded-Prefix", "/p\xff")
		req.SetPathValue("code", room.Code)
		if utf8.ValidString(JoinURL(req, "", room.Code)) {
			t.Fatalf("setup expected invalid UTF-8 JoinURL")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid UTF-8 status = %d, want 400", rec.Code)
		}
	})

	t.Run("if_none_match_head_and_exact_bounds", func(t *testing.T) {
		base := "https://quiz.example.test"
		h := Handler(hub, base)
		etag := computeETag(base + "/?room=" + room.Code)

		// 32nd tag matches -> 304 on HEAD.
		tags32 := make([]string, maxIfNoneMatchTags)
		for i := 0; i < maxIfNoneMatchTags-1; i++ {
			tags32[i] = fmt.Sprintf(`"miss-%02d"`, i)
		}
		tags32[maxIfNoneMatchTags-1] = "W/" + etag

		req304 := httptest.NewRequest(http.MethodHead, "http://internal:8080/api/rooms/x/qr", nil)
		req304.Header.Set("If-None-Match", strings.Join(tags32, ", "))
		req304.SetPathValue("code", room.Code)
		rec304 := httptest.NewRecorder()
		h.ServeHTTP(rec304, req304)
		if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
			t.Fatalf("HEAD 32nd tag = (%d, len=%d), want (304, len=0)", rec304.Code, rec304.Body.Len())
		}

		// 33rd tag ignored -> 200 on HEAD.
		tags33 := append([]string{`"miss-extra"`}, tags32...)
		req200 := httptest.NewRequest(http.MethodHead, "http://internal:8080/api/rooms/x/qr", nil)
		req200.Header.Set("If-None-Match", strings.Join(tags33, ", "))
		req200.SetPathValue("code", room.Code)
		rec200 := httptest.NewRecorder()
		h.ServeHTTP(rec200, req200)
		if rec200.Code != http.StatusOK || rec200.Body.Len() != 0 {
			t.Fatalf("HEAD 33rd tag = (%d, len=%d), want (200, len=0)", rec200.Code, rec200.Body.Len())
		}

		// Exact maxIfNoneMatchLen matches; +1 fails. (Leading/trailing spaces are trimmed before length check.)
		exactLenHeader := strings.Repeat("a", maxIfNoneMatchLen-len(etag)-1) + "," + etag
		if len(exactLenHeader) != maxIfNoneMatchLen {
			t.Fatalf("setup exactLenHeader len = %d, want %d", len(exactLenHeader), maxIfNoneMatchLen)
		}
		if !ifNoneMatchMatches(exactLenHeader, etag) {
			t.Fatalf("expected exact %d-byte If-None-Match header to match", maxIfNoneMatchLen)
		}
		if ifNoneMatchMatches("a"+exactLenHeader, etag) {
			t.Fatalf("expected %d-byte If-None-Match header to be rejected", maxIfNoneMatchLen+1)
		}
		// Comma-separated list with "*" is not the standalone wildcard "*".
		if ifNoneMatchMatches(`*, "other"`, etag) {
			t.Fatalf("expected non-standalone wildcard list not to match")
		}
	})
}

func TestQRSessionsR3LRUCacheExactByteEvictionAndOverwriteRace(t *testing.T) {
	t.Run("default_limits_and_overwrite_eviction_order", func(t *testing.T) {
		def := newPNGLRUCacheWithByteLimit(0, 0)
		if def.maxSize != maxQRCacheEntries || def.maxBytes != maxQRCacheBytes {
			t.Fatalf("default limits = (%d, %d), want (%d, %d)", def.maxSize, def.maxBytes, maxQRCacheEntries, maxQRCacheBytes)
		}

		c := newPNGLRUCacheWithByteLimit(4, 10)
		c.put("k1", []byte("1111")) // 4 bytes
		c.put("k2", []byte("2222")) // 8 bytes
		// Empty and oversized puts must not mutate cache or evict existing entries.
		c.put("empty", nil)
		c.put("empty2", []byte{})
		c.put("huge", make([]byte, 11))
		if len(c.entries) != 2 || c.curBytes != 8 {
			t.Fatalf("after rejected puts: len=%d curBytes=%d, want (2, 8)", len(c.entries), c.curBytes)
		}

		// Promote k1 so k2 is LRU, then grow k1 from 4 to 8 bytes -> k2 must be evicted.
		if _, ok := c.get("k1"); !ok {
			t.Fatalf("expected k1 hit")
		}
		c.put("k1", []byte("11111111"))
		if len(c.entries) != 1 || c.curBytes != 8 {
			t.Fatalf("after overwrite eviction: len=%d curBytes=%d, want (1, 8)", len(c.entries), c.curBytes)
		}
		if _, ok := c.get("k2"); ok {
			t.Fatalf("expected k2 to be evicted")
		}
		if got, ok := c.get("k1"); !ok || string(got) != "11111111" {
			t.Fatalf("k1 = (%q, %v), want (11111111, true)", got, ok)
		}
	})

	t.Run("concurrent_cache_and_handler_race", func(t *testing.T) {
		c := newPNGLRUCacheWithByteLimit(16, 128)
		const workers = 8
		const ops = 120
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func(id int) {
				defer wg.Done()
				for i := 0; i < ops; i++ {
					key := fmt.Sprintf("k-%d", (id*7+i)%24)
					switch i % 4 {
					case 0:
						c.put(key, bytes.Repeat([]byte{byte(i)}, (i%20)+1))
					case 1:
						c.put(key, nil)
					case 2:
						c.put(key, make([]byte, 129))
					default:
						_, _ = c.get(key)
					}
				}
			}(w)
		}
		wg.Wait()

		c.mu.Lock()
		sum := 0
		for elem := c.order.Front(); elem != nil; elem = elem.Next() {
			sum += len(elem.Value.(*qrCacheEntry).png)
		}
		if len(c.entries) != c.order.Len() || len(c.entries) > c.maxSize || c.curBytes > c.maxBytes || c.curBytes != sum {
			c.mu.Unlock()
			t.Fatalf("cache invariant violated: entries=%d list=%d maxSize=%d curBytes=%d sum=%d maxBytes=%d",
				len(c.entries), c.order.Len(), c.maxSize, c.curBytes, sum, c.maxBytes)
		}
		c.mu.Unlock()

		// Concurrent Handler hits/misses/304s across two active rooms.
		hub, room1 := qrR3NewHub(t)
		room2, err := hub.CreateRoom(sheets.DemoQuiz())
		if err != nil {
			t.Fatalf("CreateRoom(room2): %v", err)
		}
		h := Handler(hub, "https://quiz.example.test")
		codes := []string{room1.Code, room2.Code}
		etags := []string{
			computeETag("https://quiz.example.test/?room=" + room1.Code),
			computeETag("https://quiz.example.test/?room=" + room2.Code),
		}

		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func(id int) {
				defer wg.Done()
				for i := 0; i < 20; i++ {
					idx := (id + i) % 2
					req := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/x/qr", nil)
					req.SetPathValue("code", codes[idx])
					want := http.StatusOK
					switch i % 3 {
					case 1:
						req.Header.Set("If-None-Match", etags[idx])
						want = http.StatusNotModified
					case 2:
						req.Method = http.MethodHead
					}
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, req)
					if rec.Code != want {
						t.Errorf("worker %d iter %d status = %d, want %d", id, i, rec.Code, want)
					}
				}
			}(w)
		}
		wg.Wait()
	})
}

func BenchmarkQRSessionsR3JoinURLTrustedVsUntrusted(b *testing.B) {
	trusted := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/x/qr", nil)
	trusted.RemoteAddr = "100.64.0.10:8080"
	trusted.Header.Set("X-Forwarded-Proto", "https, http")
	trusted.Header.Set("X-Forwarded-Host", "quiz.example.test")
	trusted.Header.Set("X-Forwarded-Prefix", "/play/")

	untrusted := httptest.NewRequest(http.MethodGet, "https://direct.example.test/api/rooms/x/qr", nil)
	untrusted.RemoteAddr = "203.0.113.10:443"
	untrusted.TLS = &tls.ConnectionState{}
	untrusted.Header.Set("X-Forwarded-Host", "spoof.example.test")

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%2 == 0 {
			_ = JoinURL(trusted, "", "ab12cd")
		} else {
			_ = JoinURL(untrusted, "", "ef34gh")
		}
	}
}

func BenchmarkQRSessionsR3LRUCacheOverwriteAndEvict(b *testing.B) {
	c := newPNGLRUCacheWithByteLimit(64, 4096)
	small := bytes.Repeat([]byte{0x01}, 48)
	large := bytes.Repeat([]byte{0x02}, 96)
	keys := make([]string, 80)
	for i := range keys {
		keys[i] = fmt.Sprintf("https://quiz.example.test/?room=R%05d", i)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		k := keys[i%len(keys)]
		if i%2 == 0 {
			c.put(k, small)
		} else {
			c.put(k, large)
		}
		_, _ = c.get(k)
	}
}
