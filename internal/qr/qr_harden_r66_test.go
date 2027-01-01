package qr

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestQRHardenR66HostPrefixAndBaseURLSpoofing(t *testing.T) {
	badHosts := []string{
		"player.r66.local%",
		"player.r66.local%2f",
		"player.r66.local:",
		"player.r66.local:0",
		"player.r66.local:65536",
		"player.r66.local:99999",
		"player.r66.local;foo",
		string([]byte{0xff, 0xfe}),
	}
	for _, h := range badHosts {
		if got := sanitizeHost(h); got != "" {
			t.Errorf("sanitizeHost(%q) = %q, want empty", h, got)
		}
	}
	if got := sanitizeHost("player.r66.local:8443"); got != "player.r66.local:8443" {
		t.Errorf("sanitizeHost valid = %q", got)
	}

	badBases := []string{
		"https://player.r66.local:99999/app",
		"https://player.r66.local:/app",
		"https://player.r66.local/app;param=1",
		"https://player.r66.local\\@evil.invalid",
		"https://player.r66.local/app/" + string([]byte{0xff}),
	}
	for _, raw := range badBases {
		if got := sanitizePublicBaseURL(raw); got != "" {
			t.Errorf("sanitizePublicBaseURL(%q) = %q, want empty", raw, got)
		}
	}
}

func TestQRHardenR66JoinURLNoTLSDowngradeAndRace(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "https://player.r66.local/api/rooms/R66A/qr", nil)
	req.Host = "player.r66.local"
	req.RemoteAddr = ""
	req.TLS = &tls.ConnectionState{}
	req.Header.Set("X-Forwarded-Proto", "http")
	req.Header.Set("X-Forwarded-Host", "player.r66.local:443")

	got := JoinURL(req, "", "r66a")
	if !strings.HasPrefix(got, "https://") {
		t.Fatalf("JoinURL downgraded active TLS request to %q", got)
	}

	// Untrusted host spoofing with % or trailing colon must fall back to request host.
	reqBadFwd := httptest.NewRequest(http.MethodGet, "http://player.r66.local/api/rooms/R66A/qr", nil)
	reqBadFwd.Host = "player.r66.local"
	reqBadFwd.RemoteAddr = ""
	reqBadFwd.Header.Set("X-Forwarded-Host", "player.r66.local%2f")
	if got := JoinURL(reqBadFwd, "", "r66a"); got != "http://player.r66.local/?room=R66A" {
		t.Fatalf("JoinURL with malformed X-Forwarded-Host = %q", got)
	}

	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = sanitizeHost("player.r66.local:8443")
			_ = sanitizeHost("player.r66.local:99999")
			_ = sanitizePrefix("/quiz")
			_ = sanitizePublicBaseURL("https://player.r66.local/quiz")
			_ = JoinURL(req, "", "r66a")
		}()
	}
	wg.Wait()
}
