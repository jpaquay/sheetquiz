package sheets

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"
)

func TestSheetsHardenR66SSRFAndRedirectGuards(t *testing.T) {
	// Deprecated IPv4-compatible IPv6 (::/96) must be blocked.
	for _, rawIP := range []string{"::127.0.0.1", "::169.254.169.254", "::10.0.0.1", "::8.8.8.8"} {
		ip := net.ParseIP(rawIP)
		if !IsBlockedIP(ip) {
			t.Errorf("IsBlockedIP(%s) = false, want true", rawIP)
		}
	}

	// Ensure safeDialWithDeps tolerates nil context and fast-fails on zone IDs / blocked literals.
	lookupCalled := false
	lookup := func(ctx context.Context, host string) ([]net.IPAddr, error) {
		lookupCalled = true
		return nil, nil
	}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		t.Fatalf("dial should not be called for blocked target %s", addr)
		return nil, nil
	}
	if _, err := safeDialWithDeps(nil, "tcp", "[fe80::1%eth0]:443", lookup, dial); err == nil {
		t.Fatal("expected zone-id destination to be blocked")
	}
	if _, err := safeDialWithDeps(nil, "tcp", "[::127.0.0.1]:443", lookup, dial); err == nil {
		t.Fatal("expected IPv4-compatible loopback to be blocked")
	}
	if lookupCalled {
		t.Fatal("DNS lookup must not run for blocked literal or zone-id host")
	}

	// Public safe client must strip credentials on cross-port redirects to same host.
	pubClient := NewSafeHTTPClient(2 * time.Second)
	origin, _ := url.Parse("https://quiz.example.com/start")
	crossPort, _ := url.Parse("https://quiz.example.com:8443/next")
	reqCross := &http.Request{
		URL: crossPort,
		Header: http.Header{
			"Authorization":       []string{"Bearer dummy-token-r66"},
			"Proxy-Authorization": []string{"Basic dummy-token-r66"},
			"Cookie":              []string{"sq_host=dummy-token-r66"},
		},
	}
	if err := pubClient.CheckRedirect(reqCross, []*http.Request{{URL: origin}}); err != nil {
		t.Fatalf("unexpected error on public cross-port redirect: %v", err)
	}
	for _, hdr := range []string{"Authorization", "Proxy-Authorization", "Cookie"} {
		if got := reqCross.Header.Get(hdr); got != "" {
			t.Errorf("expected %s to be stripped on cross-port redirect, got %q", hdr, got)
		}
	}
	// .local redirect target must remain blocked as internal hostname.
	localDest, _ := url.Parse("https://player.r66.local/next")
	if err := pubClient.CheckRedirect(&http.Request{URL: localDest}, []*http.Request{{URL: origin}}); err == nil {
		t.Fatal("expected redirect to .local host to be blocked")
	}

	// OAuth client must reject redirects to non-443 port on sheets.googleapis.com.
	oauthClient := newSafeOAuthHTTPClient(2 * time.Second)
	oauthOrigin, _ := url.Parse("https://sheets.googleapis.com/v4/spreadsheets/id")
	oauthBadPort, _ := url.Parse("https://sheets.googleapis.com:8443/v4/spreadsheets/id")
	if err := oauthClient.CheckRedirect(&http.Request{URL: oauthBadPort}, []*http.Request{{URL: oauthOrigin}}); err == nil {
		t.Fatal("expected OAuth redirect to non-443 port to be blocked")
	}
	oauthGoodPort, _ := url.Parse("https://sheets.googleapis.com:443/v4/spreadsheets/id")
	if err := oauthClient.CheckRedirect(&http.Request{URL: oauthGoodPort}, []*http.Request{{URL: oauthOrigin}}); err != nil {
		t.Fatalf("expected OAuth redirect to port 443 to succeed, got %v", err)
	}
}

func TestSheetsHardenR66Race(t *testing.T) {
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = IsBlockedIP(net.ParseIP("::127.0.0.1"))
			_ = IsBlockedIP(net.ParseIP("93.184.216.34"))
			_, _ = ExtractSheetID("https://docs.google.com/spreadsheets/d/dummy-token-r66-sheet-id/edit")
			_, _ = NormalizeQuizLang("en-US")
		}()
	}
	wg.Wait()
}
