package qr

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestQRHardenR257IfNoneMatchStrictWeakPrefixAndListRules(t *testing.T) {
	etag := computeETag("https://quiz.example.test/?room=R257")
	if len(etag) != 34 || etag[0] != '"' || etag[len(etag)-1] != '"' {
		t.Fatalf("unexpected ETag format: %q (len=%d)", etag, len(etag))
	}
	other := computeETag("https://quiz.example.test/?room=R258")
	if etag == other {
		t.Fatal("distinct URLs produced identical ETags")
	}

	unquoted := strings.Trim(etag, `"`)
	cases := []struct {
		header string
		want   bool
	}{
		{etag, true},
		{"W/" + etag, true},
		{`"miss" ,  W/` + etag + `  `, true},
		{"*", true},
		{"w/" + etag, false},   // RFC 9110 weak indicator is case-sensitive "W/"
		{"W/W/" + etag, false}, // double weak prefix must not match
		{unquoted, false},      // unquoted digest must not match
		{etag + ", *", true},   // first list member matches etag directly
		{`"miss", *`, false},   // standalone wildcard required; "*" inside list must not match
		{"W/*", false},         // weak wildcard is invalid
		{strings.Repeat(" ", 4), false},
	}
	for _, tc := range cases {
		if got := ifNoneMatchMatches(tc.header, etag); got != tc.want {
			t.Errorf("ifNoneMatchMatches(%q) = %v, want %v", tc.header, got, tc.want)
		}
	}
}

func TestQRHardenR257SanitizeHostBaseURLAndExactPayloadBounds(t *testing.T) {
	hostCases := []struct {
		in   string
		want string
	}{
		{"quiz.example.test.", "quiz.example.test."},
		{"2001:db8::1", ""},
		{":443", ""},
		{", quiz.example.test", ""},
		{"quiz.example.test\x7f", ""},
		{"quiz.example.test:80, evil.example.test", "quiz.example.test:80"},
	}
	for _, tc := range hostCases {
		if got := sanitizeHost(tc.in); got != tc.want {
			t.Errorf("sanitizeHost(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	if got := sanitizePrefix("/a/.hidden"); got != "/a/.hidden" {
		t.Fatalf("sanitizePrefix(/a/.hidden) = %q, want /a/.hidden", got)
	}
	if got := sanitizePrefix("/a/./hidden"); got != "" {
		t.Fatalf("sanitizePrefix(/a/./hidden) = %q, want empty", got)
	}
	// Invalid UTF-8 prefix with trailing slash: trailing slash trimmed, invalid bytes preserved for Handler 400.
	badUTF8WithSlash := "/p/" + string([]byte{0xff}) + "/"
	if got := sanitizePrefix(badUTF8WithSlash); got != "/p/"+string([]byte{0xff}) {
		t.Fatalf("sanitizePrefix(badUTF8WithSlash) = %q", got)
	}

	for _, bad := range []string{
		"https://quiz.example.test/app%2E%2E",
		"https://quiz.example.test/app%2Fadmin",
		"https://quiz.example.test/app%5Cadmin",
		"https://quiz.example.test/app%0Aheader",
		"https://quiz.example.test/app%0Dheader",
		"https://quiz.example.test/app%252e",
	} {
		if got := sanitizePublicBaseURL(bad); got != "" {
			t.Errorf("sanitizePublicBaseURL(%q) = %q, want empty", bad, got)
		}
	}

	// JoinURL with invalid first X-Forwarded-Proto token falls back to http on plain peer.
	req := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/ab12/qr", nil)
	req.RemoteAddr = "127.0.0.1:9000"
	req.Host = "internal:8080"
	req.Header.Add("X-Forwarded-Proto", "ftp, https")
	req.Header.Add("X-Forwarded-Proto", "https")
	if got := JoinURL(req, "", "ab12"); got != "http://internal:8080/?room=AB12" {
		t.Fatalf("invalid first X-Forwarded-Proto = %q, want http://internal:8080/?room=AB12", got)
	}

	// Empty RemoteAddr (synthetic test request) is treated as trusted proxy.
	synReq := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/ab12/qr", nil)
	synReq.RemoteAddr = ""
	synReq.Header.Set("X-Forwarded-Proto", "https")
	synReq.Header.Set("X-Forwarded-Host", "edge.example.test")
	synReq.Header.Set("X-Forwarded-Prefix", "/quiz")
	if got := JoinURL(synReq, "", "ab12"); got != "https://edge.example.test/quiz/?room=AB12" {
		t.Fatalf("empty RemoteAddr JoinURL = %q", got)
	}

	// Exact maxQRPayloadBytes (512) boundary in Handler.
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	suffixLen := len("/?room=") + len(room.Code)
	prefix := "https://quiz.example.test/"
	baseExact := prefix + strings.Repeat("a", maxQRPayloadBytes-len(prefix)-suffixLen)
	baseOver := baseExact + "a"
	if len(baseExact) > maxPublicBaseURLLen || len(baseOver) > maxPublicBaseURLLen {
		t.Fatalf("test bases exceed maxPublicBaseURLLen: %d, %d", len(baseExact), len(baseOver))
	}

	exactReq := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/"+room.Code+"/qr", nil)
	exactReq.SetPathValue("code", room.Code)
	exactRec := httptest.NewRecorder()
	Handler(hub, baseExact)(exactRec, exactReq)
	if exactRec.Code != http.StatusOK || exactRec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("exact %d-byte joinURL status=%d ct=%q, want 200 image/png", maxQRPayloadBytes, exactRec.Code, exactRec.Header().Get("Content-Type"))
	}

	overReq := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/"+room.Code+"/qr", nil)
	overReq.SetPathValue("code", room.Code)
	overRec := httptest.NewRecorder()
	Handler(hub, baseOver)(overRec, overReq)
	if overRec.Code != http.StatusBadRequest {
		t.Fatalf("over-limit %d-byte joinURL status=%d, want 400", maxQRPayloadBytes+1, overRec.Code)
	}

	// Oversized or empty put for an existing cache key must preserve the existing entry.
	cache := newPNGLRUCacheWithByteLimit(4, 8)
	cache.put("keep", []byte("1234"))
	cache.put("keep", make([]byte, 9))
	cache.put("keep", nil)
	got, ok := cache.get("keep")
	if !ok || string(got) != "1234" || cache.curBytes != 4 {
		t.Fatalf("invalid overwrite corrupted cache: ok=%v got=%q curBytes=%d", ok, string(got), cache.curBytes)
	}
}

func TestQRHardenR257ConcurrentCacheOverwriteAndProxyHeaderRace(t *testing.T) {
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "")
	cache := newPNGLRUCacheWithByteLimit(6, 64)

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				r := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/"+room.Code+"/qr", nil)
				r.SetPathValue("code", room.Code)
				if i%2 == 0 {
					r.RemoteAddr = ""
					r.Header.Set("X-Forwarded-Proto", "ftp, https")
					r.Header.Set("X-Forwarded-Host", "edge.example.test")
					r.Header.Set("X-Forwarded-Prefix", "/a/.hidden")
				} else {
					r.RemoteAddr = "127.0.0.1:4321"
					r.Host = "quiz.example.test."
				}
				if i%3 == 0 {
					r.Header.Set("If-None-Match", `w/"nope", "miss", *`)
				}
				h(httptest.NewRecorder(), r)

				key := "k" + string(rune('0'+(id+i)%4))
				switch i % 3 {
				case 0:
					cache.put(key, make([]byte, 16))
				case 1:
					cache.put(key, make([]byte, 128)) // oversized
				default:
					cache.put(key, nil) // empty
				}
				_, _ = cache.get(key)
			}
		}(g)
	}
	wg.Wait()
}
