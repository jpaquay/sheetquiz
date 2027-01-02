package qr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestQRHardenR260SanitizeHostPublicBaseAndPrefixMatrix(t *testing.T) {
	t.Parallel()

	t.Run("sanitizeHost IPv6, port-only, control runes, and length cap", func(t *testing.T) {
		cases := []struct {
			in   string
			want string
		}{
			{"[2001:db8::1]:8443", "[2001:db8::1]:8443"},
			{":443", ""},
			{"[]:443", ""},
			{"quiz.example.test:080", ""},
			{"quiz.example.test:65536", ""},
			{"quiz.example.test:443, evil.example.test/x", "quiz.example.test:443"},
			{"quiz.example.test;bad", ""},
			{"quiz\u2028.example.test", ""},
			{"quiz\u2029.example.test", ""},
			{"quiz\u200b.example.test", ""},
			{"quiz.example.test" + string([]byte{0xff}), ""},
			{strings.Repeat("a", 253), strings.Repeat("a", 253)},
			{strings.Repeat("a", 254), ""},
		}
		for _, tc := range cases {
			if got := sanitizeHost(tc.in); got != tc.want {
				t.Fatalf("sanitizeHost(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}
	})

	t.Run("sanitizePublicBaseURL encoding and structural bounds", func(t *testing.T) {
		bad := []string{
			"ftp://quiz.example.test",
			"https://user:pass@quiz.example.test",
			"https://quiz.example.test/?",
			"https://quiz.example.test/#frag",
			"https://quiz.example.test/a%252eb",
			"https://quiz.example.test/a%2eb",
			"https://quiz.example.test/a%2fb",
			"https://quiz.example.test/a%5cb",
			"https://quiz.example.test/a%00b",
			"https://quiz.example.test/a%0ab",
			"https://quiz.example.test/a%0db",
			"https://quiz.example.test/a;b",
			"https://quiz.example.test/./app",
			"https://quiz.example.test/app/.",
			"https://quiz.example.test/" + strings.Repeat("a", maxPublicBaseURLLen),
		}
		for _, in := range bad {
			if got := sanitizePublicBaseURL(in); got != "" {
				t.Fatalf("sanitizePublicBaseURL(%q) = %q, want empty", in, got)
			}
		}
		exactPrefix := "https://quiz.example.test/"
		exact := exactPrefix + strings.Repeat("a", maxPublicBaseURLLen-len(exactPrefix))
		if got := sanitizePublicBaseURL(exact); got != exact {
			t.Fatalf("sanitizePublicBaseURL(exact len %d) rejected", maxPublicBaseURLLen)
		}
	})

	t.Run("sanitizePrefix bounds and invalid UTF-8 preservation", func(t *testing.T) {
		if got := sanitizePrefix("/" + strings.Repeat("p", 127)); len(got) != 128 {
			t.Fatalf("len(sanitizePrefix(128))=%d, want 128", len(got))
		}
		if got := sanitizePrefix("/" + strings.Repeat("p", 128)); got != "" {
			t.Fatalf("sanitizePrefix(129)=%q, want empty", got)
		}
		if got := sanitizePrefix("//evil.example.test"); got != "" {
			t.Fatalf("protocol-relative prefix accepted: %q", got)
		}
		badUTF8 := "/app/" + string([]byte{0xff})
		if got := sanitizePrefix(badUTF8); got != badUTF8 {
			t.Fatalf("expected invalid UTF-8 prefix preserved for Handler 400 check, got %q", got)
		}
	})
}

func TestQRHardenR260JoinURLAndHandlerETagSemantics(t *testing.T) {
	t.Parallel()

	if got := JoinURL(nil, "", " ab 1 "); got != "http://localhost/?room=AB+1" {
		t.Fatalf("nil req JoinURL=%q", got)
	}
	if got := JoinURL(nil, "https://pub.example.test/base/", "room1"); got != "https://pub.example.test/base/?room=ROOM1" {
		t.Fatalf("publicBaseURL JoinURL=%q", got)
	}

	reqUntrusted := httptest.NewRequest(http.MethodGet, "http://app.example.test/api/rooms/ABCD/qr", nil)
	reqUntrusted.Host = "app.example.test"
	reqUntrusted.RemoteAddr = "198.51.100.44:5555"
	reqUntrusted.Header.Set("X-Forwarded-Proto", "https")
	reqUntrusted.Header.Set("X-Forwarded-Host", "evil.example.test")
	reqUntrusted.Header.Set("X-Forwarded-Prefix", "/spoof")
	if got := JoinURL(reqUntrusted, "", "abcd"); got != "http://app.example.test/?room=ABCD" {
		t.Fatalf("untrusted JoinURL=%q", got)
	}

	// Comma-separated If-None-Match containing "*" is NOT a wildcard match.
	etag := computeETag("https://app.example.test/?room=ABCD")
	if ifNoneMatchMatches(`*, "other"`, etag) {
		t.Fatal("expected comma-list containing * not to match as wildcard")
	}
	if ifNoneMatchMatches(strings.Repeat(`"x",`, 1000)+etag, etag) {
		t.Fatal("expected oversized If-None-Match (>4096) to return false")
	}
	if !ifNoneMatchMatches(`"other", W/`+etag, etag) {
		t.Fatal("expected weak ETag match in list")
	}

	// Handler method, nil hub, HEAD 200 vs 304, and cancelled context checks.
	nilHandler := Handler(nil, "")
	rec503 := httptest.NewRecorder()
	req503 := httptest.NewRequest(http.MethodGet, "/api/rooms/ABCD/qr", nil)
	req503.SetPathValue("code", "ABCD")
	nilHandler.ServeHTTP(rec503, req503)
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil hub status=%d, want 503", rec503.Code)
	}

	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "https://qr.example.test")

	rec405 := httptest.NewRecorder()
	req405 := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.Code+"/qr", nil)
	req405.SetPathValue("code", room.Code)
	h.ServeHTTP(rec405, req405)
	if rec405.Code != http.StatusMethodNotAllowed || rec405.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST status=%d Allow=%q, want 405 GET, HEAD", rec405.Code, rec405.Header().Get("Allow"))
	}

	recHead := httptest.NewRecorder()
	reqHead := httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
	reqHead.SetPathValue("code", room.Code)
	h.ServeHTTP(recHead, reqHead)
	if recHead.Code != http.StatusOK || recHead.Body.Len() != 0 || recHead.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("HEAD status=%d bodyLen=%d ct=%q", recHead.Code, recHead.Body.Len(), recHead.Header().Get("Content-Type"))
	}
	roomETag := recHead.Header().Get("ETag")

	rec304 := httptest.NewRecorder()
	req304 := httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
	req304.SetPathValue("code", room.Code)
	req304.Header.Set("If-None-Match", "W/"+roomETag)
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("HEAD 304 status=%d, want 304", rec304.Code)
	}

	// Pre-cancelled context on cache miss exits without emitting PNG body.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	recCancel := httptest.NewRecorder()
	reqCancel := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil).WithContext(cancelCtx)
	reqCancel.SetPathValue("code", room.Code)
	h.ServeHTTP(recCancel, reqCancel)
	if recCancel.Body.Len() != 0 {
		t.Fatalf("expected empty body for cancelled cache miss, got %d bytes", recCancel.Body.Len())
	}

	// Invalid UTF-8 prefix fails closed with 400.
	hDynamic := Handler(hub, "")
	recBadUTF8 := httptest.NewRecorder()
	reqBadUTF8 := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	reqBadUTF8.RemoteAddr = "100.64.0.10:443"
	reqBadUTF8.Header.Set("X-Forwarded-Prefix", "/p/"+string([]byte{0xff}))
	reqBadUTF8.SetPathValue("code", room.Code)
	hDynamic.ServeHTTP(recBadUTF8, reqBadUTF8)
	if recBadUTF8.Code != http.StatusBadRequest {
		t.Fatalf("invalid UTF-8 prefix status=%d, want 400", recBadUTF8.Code)
	}
}

func TestQRHardenR260CacheEvictionAndConcurrentHandlerRace(t *testing.T) {
	t.Parallel()

	cache := newPNGLRUCacheWithByteLimit(4, 10)
	cache.put("empty", nil)
	cache.put("too-big", make([]byte, 11))
	cache.put("k1", []byte("1234"))
	cache.put("k2", []byte("5678"))
	if _, ok := cache.get("k1"); !ok {
		t.Fatal("expected k1 present and promoted")
	}
	// Adding 4 bytes pushes total to 12 > 10, evicting LRU ("k2").
	cache.put("k3", []byte("abcd"))
	if _, ok := cache.get("k2"); ok {
		t.Fatal("expected k2 evicted by byte limit")
	}
	// Overwriting k3 with larger slice evicts k1 and keeps curBytes exact.
	cache.put("k3", []byte("1234567"))
	if _, ok := cache.get("k1"); ok {
		t.Fatal("expected k1 evicted after k3 grew")
	}
	if cache.curBytes != 7 {
		t.Fatalf("curBytes=%d, want 7", cache.curBytes)
	}

	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	handler := Handler(hub, "")

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 12; i++ {
				key := "k-" + string(rune('a'+(id+i)%4))
				cache.put(key, []byte("123"))
				_, _ = cache.get(key)

				method := http.MethodGet
				if i%3 == 0 {
					method = http.MethodHead
				}
				req := httptest.NewRequest(method, "http://quiz.example.test/api/rooms/"+room.Code+"/qr", nil)
				req.Host = "quiz.example.test"
				req.RemoteAddr = "100.64.0.25:443"
				req.Header.Set("X-Forwarded-Proto", "https")
				req.SetPathValue("code", room.Code)
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
					t.Errorf("unexpected QR handler status=%d", rec.Code)
				}
			}
		}(g)
	}
	wg.Wait()
}
