package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAuthEdgesR29AdminAllowlistAndSignerRace(t *testing.T) {
	adminRaw := "Admin.User@Example.com, Other.Admin@Example.com, " + strings.Repeat("a", 10) + "@test.com"
	admins := ParseAdminEmails(adminRaw)
	if _, ok := admins["admin.user@example.com"]; !ok {
		t.Error("expected lowercase admin email in lookup set")
	}

	keyMat := strings.Repeat("k", 32)
	signer, err := NewSigner(keyMat)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	room := strings.Repeat("R", 12)
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			pid := strings.Repeat("p", idx%8+2)
			token := signer.SignPlayerWithTTL(room, pid, time.Hour)
			if token == "" {
				return
			}
			role, verifiedPID, ok := signer.Verify(token, room)
			if ok && (role != RolePlayer || verifiedPID != pid) {
				t.Errorf("mismatch: role=%v pid=%v", role, verifiedPID)
			}
		}(i)
	}
	wg.Wait()
}

func TestAuthEdgesR29IAPVerifierConfig(t *testing.T) {
	secret := []byte(strings.Repeat("s", 32))
	cfg := IAPConfig{
		Required:          true,
		Audience:          "https://example.com/client",
		AdminEmails:       ParseAdminEmails("admin@example.com"),
		JWKURL:            "http://127.0.0.1:1/jwk",
		ProxySharedSecret: secret,
	}

	verifier := NewIAPVerifier(cfg)
	if verifier == nil {
		t.Fatal("expected non-nil verifier")
	}

	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	_, err := verifier.VerifyRequest(context.Background(), req)
	if err != ErrIAPMissingHeader {
		t.Errorf("expected ErrIAPMissingHeader, got %v", err)
	}
}
