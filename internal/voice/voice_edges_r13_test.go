package voice

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestVoiceEdgesR13BridgeAndConfig(t *testing.T) {
	cfg := Config{
		APIKey: strings.Repeat("v", 32),
		Model:  "gemini-2.0-flash-exp",
	}
	if !cfg.Enabled() {
		t.Error("expected cfg.Enabled() to be true")
	}

	emptyCfg := Config{}
	if emptyCfg.Enabled() {
		t.Error("expected cfg.Enabled() to be false for empty config")
	}

	// Test UpstreamBridge Speak on closed bridge
	bridge := &upstreamBridge{
		closed: true,
	}
	err := bridge.Speak(context.Background(), "en-US", "Puck", "hello script", 1, 123)
	if err == nil || !strings.Contains(err.Error(), "closed") {
		t.Errorf("expected closed bridge error, got %v", err)
	}

	// Test defaultSleep cancellation
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = defaultSleep(ctx, 1*time.Second)
	if err == nil {
		t.Error("expected error for canceled context sleep")
	}

	// Test isAllowedWSOrigin
	req := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req.Header.Set("Origin", "http://example.com")
	req.Host = "example.com"
	if !isAllowedWSOrigin(req, nil) {
		t.Error("expected origin matching host to be allowed")
	}

	reqNoOrigin := httptest.NewRequest(http.MethodGet, "/ws", nil)
	if !isAllowedWSOrigin(reqNoOrigin, []string{"example.com"}) {
		t.Error("expected request with empty origin to be allowed")
	}
}
