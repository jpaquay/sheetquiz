package main

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestHasUnsafeHeaderValueCharR45(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"empty", "", false},
		{"printable ascii token", "ya29.a0-AbC_123+xyz/456=", false},
		{"space", "tok en", true},
		{"tab", "tok\ten", true},
		{"cr", "tok\ren", true},
		{"lf", "tok\nen", true},
		{"nul", "tok\x00en", true},
		{"del", "tok\x7fen", true},
		{"high byte 0x80", "tok\x80en", true},
		{"high byte 0xff", "tok\xffen", true},
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, tc := range cases {
				if got := hasUnsafeHeaderValueChar(tc.in); got != tc.want {
					t.Errorf("hasUnsafeHeaderValueChar(%q) = %v, want %v", tc.in, got, tc.want)
				}
			}
		}()
	}
	wg.Wait()
}

func TestParseAndValidateOriginHelpersR45(t *testing.T) {
	invalidOrigins := []struct {
		name   string
		origin string
	}{
		{"null literal", "null"},
		{"malformed url", "://bad"},
		{"non-http scheme", "ws://app.example.com"},
		{"empty host", "https://"},
		{"userinfo spoof", "https://attacker.example@app.example.com"},
		{"opaque url", "https:app.example.com"},
		{"path present", "https://app.example.com/ws"},
		{"query present", "https://app.example.com?next=evil"},
		{"fragment present", "https://app.example.com#frag"},
	}

	for _, tc := range invalidOrigins {
		t.Run(tc.name, func(t *testing.T) {
			if host, ok := parseOriginHost(tc.origin); ok || host != "" {
				t.Fatalf("parseOriginHost(%q) = (%q, %v), want (\"\", false)", tc.origin, host, ok)
			}

			req := httptest.NewRequest(http.MethodGet, "https://app.example.com/ws", nil)
			req.Host = "app.example.com"
			req.Header.Set("Origin", tc.origin)
			if isAllowedWSOrigin(req, []string{"app.example.com", "*.example.com"}) {
				t.Fatalf("isAllowedWSOrigin accepted invalid origin %q", tc.origin)
			}
			if isTrustedOriginHost(req, tc.origin, []string{"app.example.com"}) {
				t.Fatalf("isTrustedOriginHost accepted invalid origin %q", tc.origin)
			}
		})
	}

	// Same-host match (case-insensitive) and empty/malformed pattern handling.
	sameHostReq := httptest.NewRequest(http.MethodGet, "https://app.example.com/ws", nil)
	sameHostReq.Host = "APP.EXAMPLE.COM"
	sameHostReq.Header.Set("Origin", "https://app.example.com")
	if !isAllowedWSOrigin(sameHostReq, nil) {
		t.Fatal("expected same-host WS origin match")
	}

	patternReq := httptest.NewRequest(http.MethodGet, "https://api.example.com/ws", nil)
	patternReq.Host = "api.example.com"
	patternReq.Header.Set("Origin", "https://play.example.com")
	if !isAllowedWSOrigin(patternReq, []string{"  ", "[invalid", "play.example.com"}) {
		t.Fatal("expected exact origin pattern match after skipping empty/malformed patterns")
	}
	if isAllowedWSOrigin(patternReq, []string{"", "[invalid"}) {
		t.Fatal("expected unmatched origin with empty/malformed patterns to be rejected")
	}
}

func TestCSRFOriginGuardAndWSOriginEnforcementR45(t *testing.T) {
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	guarded := csrfOriginGuard([]string{"extra.example.com"}, okHandler)
	wsHandler := handleWS(nil, nil, []string{"allowed.example.com"}, nil)

	cases := []struct {
		name         string
		origin       string
		secFetchSite string
		wantStatus   int
	}{
		{"cross-site without origin", "", "cross-site", http.StatusForbidden},
		{"same-origin without origin", "", "same-origin", http.StatusNoContent},
		{"spoofed userinfo origin", "https://attacker.example@app.example.com", "", http.StatusForbidden},
		{"origin with path", "https://app.example.com/extra", "", http.StatusForbidden},
		{"same-host origin", "https://app.example.com", "", http.StatusNoContent},
		{"explicitly allowed host", "https://extra.example.com", "", http.StatusNoContent},
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, tc := range cases {
				req := httptest.NewRequest(http.MethodPost, "https://app.example.com/api/rooms", nil)
				req.Host = "app.example.com"
				if tc.origin != "" {
					req.Header.Set("Origin", tc.origin)
				}
				if tc.secFetchSite != "" {
					req.Header.Set("Sec-Fetch-Site", tc.secFetchSite)
				}
				rec := httptest.NewRecorder()
				guarded.ServeHTTP(rec, req)
				if rec.Code != tc.wantStatus {
					t.Errorf("%s: csrfOriginGuard status = %d, want %d", tc.name, rec.Code, tc.wantStatus)
				}
			}

			wsReq := httptest.NewRequest(http.MethodGet, "https://app.example.com/ws?room=ABCD", nil)
			wsReq.Host = "app.example.com"
			wsReq.Header.Set("Origin", "https://attacker.example@app.example.com")
			wsRec := httptest.NewRecorder()
			wsHandler.ServeHTTP(wsRec, wsReq)
			if wsRec.Code != http.StatusForbidden {
				t.Errorf("handleWS spoofed origin status = %d, want %d", wsRec.Code, http.StatusForbidden)
			}
		}()
	}
	wg.Wait()
}

func TestDecodeWSInboundNonPlayerAnswerFieldsR45(t *testing.T) {
	msg, ok := decodeWSInbound([]byte(`{"type":"HOST_PREVIEW","question_index":2,"choice":1}`))
	if !ok {
		t.Fatal("decodeWSInbound failed for non-PLAYER_ANSWER message with index and choice")
	}
	if msg.Type != "HOST_PREVIEW" || msg.QuestionIndex != 2 || msg.Choice != 1 {
		t.Fatalf("decoded msg = %+v, want type=HOST_PREVIEW question_index=2 choice=1", msg)
	}
}
