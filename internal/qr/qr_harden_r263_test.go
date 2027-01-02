package qr

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestQRHardenR263HostPortAndSchemeCanonicalization(t *testing.T) {
	t.Parallel()

	hostCases := []struct {
		in   string
		want string
	}{
		{"QUIZ.EXAMPLE.TEST", "quiz.example.test"},
		{"QUIZ.EXAMPLE.TEST:8443", "quiz.example.test:8443"},
		{"Quiz.Example.Test:443", "quiz.example.test:443"},
		{"quiz.example.test:1", "quiz.example.test:1"},
		{"quiz.example.test:65535", "quiz.example.test:65535"},
		{"[2001:DB8::1]:8443", "[2001:db8::1]:8443"},
		{"[2001:DB8::1]", "[2001:db8::1]"},
		{"[::1]:8080", "[::1]:8080"},
		// Rejected malformed hosts/ports
		{"quiz.example.test:0", ""},
		{"quiz.example.test:000443", ""},
		{"quiz.example.test:+443", ""},
		{"quiz.example.test:-1", ""},
		{"quiz.example.test:443.", ""},
		{"quiz.example.test:443:80", ""},
		{"quiz.example.test:abc", ""},
		{"[2001:db8::1]:", ""},
		{"[2001:db8::1]:0", ""},
		{"[2001:db8::1]:65536", ""},
		{"[2001:db8::1", ""},
		{"[not-an-ip]:443", ""},
		{"[fe80::1%25eth0]:443", ""},
		{"user:pass@quiz.example.test", ""},
		{"quiz\u0085.example.test", ""},
		{"\ufeffquiz.example.test", ""},
		{"quiz.example.test:443, evil.example.test", "quiz.example.test:443"},
		{"  bad/host, quiz.example.test", ""},
	}
	for _, tc := range hostCases {
		if got := sanitizeHost(tc.in); got != tc.want {
			t.Errorf("sanitizeHost(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// sanitizePublicBaseURL canonicalizes scheme and host to lowercase while preserving path case.
	baseCases := []struct {
		in   string
		want string
	}{
		{"HTTPS://QUIZ.EXAMPLE.TEST:8443/App/", "https://quiz.example.test:8443/App"},
		{"HTTP://QUIZ.EXAMPLE.TEST:8080/", "http://quiz.example.test:8080"},
		{"https://[2001:DB8::1]:8443/Quiz/", "https://[2001:db8::1]:8443/Quiz"},
		{"https://quiz.example.test:443///", "https://quiz.example.test:443"},
		// Comma-separated authority inside publicBaseURL must fail closed (not truncate).
		{"https://quiz.example.test,evil.example.test/app", ""},
		{"https://QUIZ.EXAMPLE.TEST:0443/app", ""},
		{"https://quiz.example.test:+443/app", ""},
		{"https://quiz.example.test:65536/app", ""},
		{"https://quiz.example.test:443/app#", ""},
		{"https://quiz.example.test/app?x=1", ""},
	}
	for _, tc := range baseCases {
		if got := sanitizePublicBaseURL(tc.in); got != tc.want {
			t.Errorf("sanitizePublicBaseURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestQRHardenR263SharedETagAcrossCaseVariantsAndTLSDowngradeImmunity(t *testing.T) {
	t.Parallel()

	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	// Equivalent mixed-case publicBaseURLs yield identical JoinURL and ETag.
	uLower := JoinURL(nil, "https://quiz.example.test:8443/App/", room.Code)
	uUpper := JoinURL(nil, "HTTPS://QUIZ.EXAMPLE.TEST:8443/App", room.Code)
	if uLower != uUpper {
		t.Fatalf("canonical JoinURL mismatch: %q vs %q", uLower, uUpper)
	}
	if computeETag(uLower) != computeETag(uUpper) {
		t.Fatalf("canonical ETag mismatch for %q vs %q", uLower, uUpper)
	}

	// Mixed-case X-Forwarded-Host and Host yield identical ETag and 304 cache hit via Handler.
	h := Handler(hub, "")
	req1 := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/"+room.Code+"/qr", nil)
	req1.RemoteAddr = "127.0.0.1:1234"
	req1.Header.Set("X-Forwarded-Proto", "HTTPS")
	req1.Header.Set("X-Forwarded-Host", "QUIZ.EXAMPLE.TEST:8443")
	req1.SetPathValue("code", room.Code)
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first GET status = %d, want 200", rec1.Code)
	}
	etag1 := rec1.Header().Get("ETag")

	req2 := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/"+room.Code+"/qr", nil)
	req2.RemoteAddr = "127.0.0.1:1234"
	req2.Header.Set("X-Forwarded-Proto", "https")
	req2.Header.Set("X-Forwarded-Host", "quiz.example.test:8443")
	req2.Header.Set("If-None-Match", etag1)
	req2.SetPathValue("code", room.Code)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotModified || rec2.Header().Get("ETag") != etag1 {
		t.Fatalf("second GET status=%d etag=%q, want 304 %q", rec2.Code, rec2.Header().Get("ETag"), etag1)
	}

	// TLS request must ignore X-Forwarded-Proto: http downgrade attempt.
	tlsReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/rooms/"+room.Code+"/qr", nil)
	tlsReq.TLS = &tls.ConnectionState{}
	tlsReq.RemoteAddr = "127.0.0.1:443"
	tlsReq.Host = "QUIZ.EXAMPLE.TEST"
	tlsReq.Header.Set("X-Forwarded-Proto", "http")
	if got := JoinURL(tlsReq, "", room.Code); got != "https://quiz.example.test/?room="+room.Code {
		t.Fatalf("TLS downgrade attempt JoinURL = %q, want https://quiz.example.test/?room=%s", got, room.Code)
	}

	// Bad first X-Forwarded-Host falls back to sanitized r.Host rather than later list element.
	fallbackReq := httptest.NewRequest(http.MethodGet, "http://app.example.test/api/rooms/"+room.Code+"/qr", nil)
	fallbackReq.RemoteAddr = "127.0.0.1:8080"
	fallbackReq.Host = "APP.EXAMPLE.TEST:8080"
	fallbackReq.Header.Add("X-Forwarded-Host", "bad/host, other.example.test")
	fallbackReq.Header.Add("X-Forwarded-Host", "later.example.test")
	if got := JoinURL(fallbackReq, "", room.Code); got != "http://app.example.test:8080/?room="+room.Code {
		t.Fatalf("bad first X-Forwarded-Host JoinURL = %q", got)
	}

	// Oversized If-None-Match tag count (> maxIfNoneMatchTags) ignores trailing matching tag.
	manyTags := strings.Repeat(`"miss",`, maxIfNoneMatchTags) + etag1
	if ifNoneMatchMatches(manyTags, etag1) {
		t.Fatal("expected match beyond maxIfNoneMatchTags to be ignored")
	}
}

func TestQRHardenR263ConcurrentCanonicalizationRace(t *testing.T) {
	t.Parallel()

	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "")

	hosts := []string{
		"QUIZ.EXAMPLE.TEST:8443",
		"quiz.example.test:8443",
		"[2001:DB8::1]:8443",
		"[2001:db8::1]:8443",
		"bad host, evil.example.test",
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 15 {
				host := hosts[(id+i)%len(hosts)]
				req := httptest.NewRequest(http.MethodGet, "http://fallback.example.test/api/rooms/"+room.Code+"/qr", nil)
				req.RemoteAddr = "127.0.0.1:443"
				req.Host = "FALLBACK.EXAMPLE.TEST"
				req.Header.Set("X-Forwarded-Proto", "HTTPS")
				req.Header.Set("X-Forwarded-Host", host)
				req.SetPathValue("code", room.Code)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("unexpected status %d for host %q", rec.Code, host)
				}
				_ = sanitizePublicBaseURL("HTTPS://" + host + "/Base/")
			}
		}(g)
	}
	wg.Wait()
}
