package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestServerHardenR260HostTrailingSlashAndOriginMatching(t *testing.T) {
	t.Parallel()

	t.Run("host trailing slash redirects use bounded relative paths", func(t *testing.T) {
		cases := []struct {
			target string
			want   string
		}{
			{"/host/", "../host"},
			{"/host/?room=ABCD&lang=en", "../host?room=ABCD&lang=en"},
			{"/host/a/b", "../../host"},
			{"/host//evil.example.test/path", "../../../host"},
		}
		for _, tc := range cases {
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			rec := httptest.NewRecorder()
			handleHostTrailingSlashRedirect(rec, req)
			if rec.Code != http.StatusMovedPermanently {
				t.Fatalf("target %q: status=%d, want 301", tc.target, rec.Code)
			}
			got := rec.Header().Get("Location")
			if got != tc.want {
				t.Fatalf("target %q: Location=%q, want %q", tc.target, got, tc.want)
			}
		}
	})

	t.Run("allowedOriginPatterns deduplicates and rejects wildcards", func(t *testing.T) {
		got := allowedOriginPatterns(
			"https://QUIZ.example.test/app",
			"https://quiz.example.test:443",
			"*, *.example.test, sub.*.example.test, https://admin.example.test/path, Host2.Example.Test:8443, host2.example.test:8443",
		)
		want := []string{"quiz.example.test", "quiz.example.test:443", "admin.example.test", "host2.example.test:8443"}
		if len(got) != len(want) {
			t.Fatalf("allowedOriginPatterns len=%d (%v), want %d (%v)", len(got), got, len(want), want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("allowedOriginPatterns[%d]=%q, want %q", i, got[i], want[i])
			}
		}
	})

	t.Run("isTrustedOriginHost and isAllowedWSOrigin edge cases", func(t *testing.T) {
		reqIPv6 := httptest.NewRequest(http.MethodPost, "http://[::1]:8080/api/rooms", nil)
		reqIPv6.Host = "[::1]:8080"
		reqIPv6.RemoteAddr = "[::1]:54321"
		if !isTrustedOriginHost(reqIPv6, "HTTP://[::1]:8080", nil) {
			t.Fatal("expected uppercase HTTP IPv6 loopback origin to match r.Host")
		}

		// Trailing comma in X-Forwarded-Host must not be trusted.
		reqComma := httptest.NewRequest(http.MethodPost, "http://internal.example.test/api/rooms", nil)
		reqComma.RemoteAddr = "100.64.0.12:443"
		reqComma.Header.Set("X-Forwarded-Host", "fwd.example.test,")
		if isTrustedOriginHost(reqComma, "http://fwd.example.test", nil) {
			t.Fatal("expected X-Forwarded-Host containing comma to be rejected")
		}

		// Single X-Forwarded-Host from trusted CGNAT peer is accepted; from untrusted peer ignored.
		reqTrusted := httptest.NewRequest(http.MethodPost, "http://internal.example.test/api/rooms", nil)
		reqTrusted.RemoteAddr = "100.64.0.12:443"
		reqTrusted.Header.Set("X-Forwarded-Host", "fwd.example.test")
		if !isTrustedOriginHost(reqTrusted, "http://fwd.example.test", nil) {
			t.Fatal("expected single X-Forwarded-Host from trusted CGNAT hop to be accepted")
		}
		reqUntrusted := reqTrusted.Clone(reqTrusted.Context())
		reqUntrusted.RemoteAddr = "203.0.113.9:443"
		if isTrustedOriginHost(reqUntrusted, "http://fwd.example.test", nil) {
			t.Fatal("expected X-Forwarded-Host from untrusted peer to be ignored")
		}

		// HTTPS downgrade check uses first hop of X-Forwarded-Proto from trusted peer.
		reqDowngrade := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/ws", nil)
		reqDowngrade.Host = "quiz.example.test"
		reqDowngrade.RemoteAddr = "100.64.0.20:443"
		reqDowngrade.Header.Set("X-Forwarded-Proto", "https, http")
		reqDowngrade.Header.Set("Origin", "http://quiz.example.test")
		if isAllowedWSOrigin(reqDowngrade, []string{"quiz.example.test"}) {
			t.Fatal("expected http origin downgrade on trusted https proxy request to be blocked")
		}

		// Duplicate Origin headers and invalid path.Match pattern fail safely.
		reqDup := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/ws", nil)
		reqDup.Host = "quiz.example.test"
		reqDup.Header.Add("Origin", "http://quiz.example.test")
		reqDup.Header.Add("Origin", "http://quiz.example.test")
		if isAllowedWSOrigin(reqDup, []string{"quiz.example.test"}) {
			t.Fatal("expected duplicate Origin headers to be rejected")
		}

		reqBadPat := httptest.NewRequest(http.MethodGet, "http://other.example.test/ws", nil)
		reqBadPat.Host = "other.example.test"
		reqBadPat.Header.Set("Origin", "http://sub.example.test")
		if isAllowedWSOrigin(reqBadPat, []string{"[unclosed", "*"}) {
			t.Fatal("expected malformed path.Match pattern and wildcard to fail closed")
		}
		if !isAllowedWSOrigin(reqBadPat, []string{"[unclosed", "sub.example.test"}) {
			t.Fatal("expected valid origin pattern after invalid pattern to still match")
		}

		// Malformed origins with userinfo, path, query, or fragment fail closed.
		for _, bad := range []string{
			"https://user@quiz.example.test",
			"https://quiz.example.test/path",
			"https://quiz.example.test?a=1",
			"https://quiz.example.test#frag",
			"ftp://quiz.example.test",
			"null",
		} {
			req := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/ws", nil)
			req.Host = "quiz.example.test"
			req.Header.Set("Origin", bad)
			if isAllowedWSOrigin(req, []string{"quiz.example.test"}) {
				t.Fatalf("expected malformed Origin %q to be rejected", bad)
			}
		}
	})
}

func TestServerHardenR260WSAuthMatrixAndCSVHeaderBounds(t *testing.T) {
	t.Parallel()

	signer, err := auth.NewSigner("r260-server-test-secret-0123456789")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hostTok := signer.SignHost("ROOM26")
	playerTok := signer.SignPlayer("ROOM26", "p1")
	otherRoomHost := signer.SignHost("OTHER1")

	t.Run("authenticateHostRequest precedence matrix", func(t *testing.T) {
		// Valid player Bearer + valid host cookie => host cookie wins (200).
		req1 := httptest.NewRequest(http.MethodGet, "/api/rooms/ROOM26/export.csv", nil)
		req1.Header.Set("Authorization", "bearer "+playerTok)
		req1.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
		if status, ok := authenticateHostRequest(req1, signer, "ROOM26"); !ok || status != http.StatusOK {
			t.Fatalf("got (%d,%v), want (200,true)", status, ok)
		}

		// Invalid Bearer + valid player cookie => 403.
		req2 := httptest.NewRequest(http.MethodGet, "/api/rooms/ROOM26/export.csv", nil)
		req2.Header.Set("Authorization", "Bearer invalid")
		req2.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: playerTok})
		if status, ok := authenticateHostRequest(req2, signer, "ROOM26"); ok || status != http.StatusForbidden {
			t.Fatalf("got (%d,%v), want (403,false)", status, ok)
		}

		// Valid player Bearer alone => 403.
		req3 := httptest.NewRequest(http.MethodGet, "/api/rooms/ROOM26/export.csv", nil)
		req3.Header.Set("Authorization", "Bearer "+playerTok)
		if status, ok := authenticateHostRequest(req3, signer, "ROOM26"); ok || status != http.StatusForbidden {
			t.Fatalf("got (%d,%v), want (403,false)", status, ok)
		}

		// Wrong-room host token => 401.
		req4 := httptest.NewRequest(http.MethodGet, "/api/rooms/ROOM26/export.csv", nil)
		req4.Header.Set("Authorization", "Bearer "+otherRoomHost)
		if status, ok := authenticateHostRequest(req4, signer, "ROOM26"); ok || status != http.StatusUnauthorized {
			t.Fatalf("got (%d,%v), want (401,false)", status, ok)
		}
	})

	t.Run("authenticateWS role hint and fail-closed token query", func(t *testing.T) {
		// Uppercase padded role hint accepted for matching cookie.
		reqHost := httptest.NewRequest(http.MethodGet, "/ws?room=ROOM26&role=%20%20HOST%20%20", nil)
		reqHost.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
		if role, _, ok := authenticateWS(reqHost, signer, "ROOM26"); !ok || role != auth.RoleHost {
			t.Fatalf("padded HOST hint: got (%q,%v), want (host,true)", role, ok)
		}

		// Unknown role hint fails closed.
		reqAdmin := httptest.NewRequest(http.MethodGet, "/ws?room=ROOM26&role=admin", nil)
		reqAdmin.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
		if _, _, ok := authenticateWS(reqAdmin, signer, "ROOM26"); ok {
			t.Fatal("expected unknown role=admin to fail closed")
		}

		// Explicit invalid token query does NOT fall back to valid host cookie.
		reqBadTok := httptest.NewRequest(http.MethodGet, "/ws?room=ROOM26&token=expired-or-bad", nil)
		reqBadTok.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
		if _, _, ok := authenticateWS(reqBadTok, signer, "ROOM26"); ok {
			t.Fatal("expected explicit invalid ?token= to fail closed without cookie fallback")
		}

		// role=host ignores valid player cookie; role=player ignores valid host cookie.
		reqMismatch1 := httptest.NewRequest(http.MethodGet, "/ws?room=ROOM26&role=host", nil)
		reqMismatch1.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: playerTok})
		if _, _, ok := authenticateWS(reqMismatch1, signer, "ROOM26"); ok {
			t.Fatal("expected role=host to reject player cookie")
		}
		reqMismatch2 := httptest.NewRequest(http.MethodGet, "/ws?room=ROOM26&role=player", nil)
		reqMismatch2.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
		if _, _, ok := authenticateWS(reqMismatch2, signer, "ROOM26"); ok {
			t.Fatal("expected role=player to reject host cookie")
		}
	})

	t.Run("sanitizeCSVCell handles unicode Cf and fullwidth formula prefixes", func(t *testing.T) {
		dangerous := []string{
			"\u200b=1+1",
			"\u00a0+1",
			"\ufeff@SUM(A1)",
			"\u2060-cmd",
			"\uff1d1+1",
			"\uff0b1",
			"\uff0d1",
			"\uff20SUM",
			"\uff5cpipe",
			"\u22121",
			"\ufe62plus",
			"\ufe63minus",
			"\ufe66eq",
			"\t=cmd",
			"\r+1",
		}
		for _, in := range dangerous {
			got := sanitizeCSVCell(in)
			if !strings.HasPrefix(got, "'") {
				t.Fatalf("sanitizeCSVCell(%q) = %q, want leading apostrophe", in, got)
			}
		}
		for _, safe := range []string{"", "player-1", "score 42", "hello world"} {
			if got := sanitizeCSVCell(safe); got != safe {
				t.Fatalf("sanitizeCSVCell(%q) = %q, want unchanged", safe, got)
			}
		}
	})
}

func TestServerHardenR260ClientIPIPv6AndRateLimiterLRUOrder(t *testing.T) {
	t.Parallel()

	t.Run("clientIP handles IPv6 /64, multiple XFF lines, and untrusted peers", func(t *testing.T) {
		if got := clientIP(nil); got != "unknown" {
			t.Fatalf("nil request clientIP=%q, want unknown", got)
		}

		// Multi-line XFF scanned right-to-left skipping invalid, internal, CGNAT, unspecified, multicast, link-local.
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "100.64.0.1:443"
		req.Header.Add("X-Forwarded-For", "192.0.2.99, 2001:db8:abcd:0001:1111:2222:3333:4444")
		req.Header.Add("X-Forwarded-For", "not-an-ip, 0.0.0.0, 224.0.0.1, 169.254.1.1, 100.64.0.5, 127.0.0.1")
		if got := clientIP(req); got != "2001:db8:abcd:1::" {
			t.Fatalf("IPv6 XFF clientIP=%q, want 2001:db8:abcd:1::", got)
		}

		// Untrusted peer ignores XFF entirely.
		reqUntrusted := httptest.NewRequest(http.MethodGet, "/", nil)
		reqUntrusted.RemoteAddr = "[::ffff:203.0.113.7]:5555"
		reqUntrusted.Header.Set("X-Forwarded-For", "198.51.100.10")
		if got := clientIP(reqUntrusted); got != "203.0.113.7" {
			t.Fatalf("untrusted IPv4-mapped clientIP=%q, want 203.0.113.7", got)
		}

		// Empty RemoteAddr falls back to unknown; bare IP without port is normalized.
		reqEmpty := httptest.NewRequest(http.MethodGet, "/", nil)
		reqEmpty.RemoteAddr = "   "
		if got := clientIP(reqEmpty); got != "unknown" {
			t.Fatalf("empty RemoteAddr clientIP=%q, want unknown", got)
		}
		reqBare := httptest.NewRequest(http.MethodGet, "/", nil)
		reqBare.RemoteAddr = "2001:db8::abcd:1234"
		if got := clientIP(reqBare); got != "2001:db8::" {
			t.Fatalf("bare IPv6 clientIP=%q, want 2001:db8::", got)
		}
	})

	t.Run("ipRateLimiter LRU eviction, stale pruning, and non-positive clamping", func(t *testing.T) {
		lim := newIPRateLimiterWithCap(0, 0, 0)
		if lim.burst != 1 || lim.maxBuckets != defaultMaxRateLimitBuckets {
			t.Fatalf("unexpected clamped defaults: burst=%v maxBuckets=%d", lim.burst, lim.maxBuckets)
		}

		now := time.Unix(1_700_000_000, 0).UTC()
		capped := newIPRateLimiterWithCap(1, time.Minute, 2)
		capped.nowFn = func() time.Time { return now }

		if !capped.Allow("a") {
			t.Fatal("expected a allowed")
		}
		now = now.Add(time.Second)
		if !capped.Allow("b") {
			t.Fatal("expected b allowed")
		}
		// Touching "a" promotes it to MRU so adding "c" evicts "b".
		now = now.Add(time.Second)
		_ = capped.Allow("a")
		now = now.Add(time.Second)
		if !capped.Allow("c") {
			t.Fatal("expected c allowed")
		}
		capped.mu.Lock()
		_, hasA := capped.buckets["a"]
		_, hasB := capped.buckets["b"]
		_, hasC := capped.buckets["c"]
		capped.mu.Unlock()
		if !hasA || hasB || !hasC {
			t.Fatalf("unexpected LRU set: a=%v b=%v c=%v, want a=true b=false c=true", hasA, hasB, hasC)
		}

		// Advancing beyond staleTTL prunes stale entries on next insert.
		now = now.Add(defaultRateLimitStaleTTL + time.Second)
		if !capped.Allow("d") {
			t.Fatal("expected d allowed")
		}
		capped.mu.Lock()
		sizeAfterPrune := len(capped.buckets)
		capped.mu.Unlock()
		if sizeAfterPrune != 1 {
			t.Fatalf("expected stale buckets pruned to 1, got %d", sizeAfterPrune)
		}
	})
}

func TestServerHardenR260ConcurrentProxyOriginLimiterAndWSRace(t *testing.T) {
	t.Parallel()

	proxySecret := []byte("r260-proxy-shared-secret-material")

	var mu sync.Mutex
	seenProxyAuthOK := 0
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-SheetQuiz-Spoofed") != "" {
			t.Errorf("forged X-SheetQuiz-Spoofed header leaked to upstream")
		}
		if r.Header.Get("X-Forwarded-Proto") != "https" {
			t.Errorf("X-Forwarded-Proto=%q, want https", r.Header.Get("X-Forwarded-Proto"))
		}
		if r.Header.Get("X-Forwarded-Host") != "public.example.test" {
			t.Errorf("X-Forwarded-Host=%q, want public.example.test", r.Header.Get("X-Forwarded-Host"))
		}
		if jwt := r.Header.Get(auth.ProxyIAPAssertionHeader); jwt != "" {
			sig := r.Header.Get(auth.ProxyAuthHeader)
			if !auth.VerifyProxyAssertion(proxySecret, jwt, sig, time.Now().UTC()) {
				t.Errorf("invalid proxy HMAC attestation forwarded")
			} else {
				mu.Lock()
				seenProxyAuthOK++
				mu.Unlock()
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()

	upURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parse upstream URL: %v", err)
	}
	upTr := upstream.Client().Transport.(*http.Transport).Clone()
	proxyHandler := newHostProxyHandlerWithTransport(upURL, nil, proxySecret, upTr)

	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	signer, err := auth.NewSigner("r260-race-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hostTok := signer.SignHost(room.Code)
	lim := newIPRateLimiterWithCap(50, time.Minute, 32)
	origins := []string{"public.example.test"}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				req := httptest.NewRequest(http.MethodGet, "http://public.example.test/api/auth/me", nil)
				req.Host = "public.example.test"
				req.RemoteAddr = "100.64.0.9:443"
				req.Header.Set("X-Forwarded-Proto", "https")
				req.Header.Set("X-SheetQuiz-Spoofed", "evil")
				req.Header.Set(auth.ProxyAuthHeader, "forged")
				if i%2 == 0 {
					req.Header.Set(auth.IAPAssertionHeader, "header.payload.signature")
				}
				rec := httptest.NewRecorder()
				proxyHandler.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("proxy req status=%d, want 200", rec.Code)
				}

				wsReq := httptest.NewRequest(http.MethodGet, "http://public.example.test/ws?room="+room.Code+"&token="+hostTok, nil)
				wsReq.Host = "public.example.test"
				wsReq.Header.Set("Origin", "http://public.example.test")
				_ = isAllowedWSOrigin(wsReq, origins)
				_, _, _ = authenticateWS(wsReq, signer, room.Code)
				_ = lim.Allow("198.51.100." + string(rune('1'+id)))
				_, _ = hub.GetRoom(room.Code)
			}
		}(g)
	}
	wg.Wait()

	mu.Lock()
	gotSigned := seenProxyAuthOK
	mu.Unlock()
	if gotSigned != 40 {
		t.Fatalf("seenProxyAuthOK=%d, want 40", gotSigned)
	}
}
