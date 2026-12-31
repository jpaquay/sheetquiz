package voice

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestVoiceEdgesR17DefaultSleepAndStatemachineEdges(t *testing.T) {
	// Test defaultSleep with zero/negative duration
	if err := defaultSleep(context.Background(), 0); err != nil {
		t.Errorf("defaultSleep(0) error: %v", err)
	}
	if err := defaultSleep(context.Background(), -time.Second); err != nil {
		t.Errorf("defaultSleep(-1s) error: %v", err)
	}

	// Test defaultSleep with canceled context
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := defaultSleep(ctx, time.Second); err == nil {
		t.Error("expected error with canceled context in defaultSleep")
	}
}

func TestVoiceEdgesR17ServiceAndConfigEdges(t *testing.T) {
	cfg := Config{
		APIKey: strings.Repeat("v", 32),
		Model:  "gemini-2.0-flash-exp",
	}
	if !cfg.Enabled() {
		t.Error("expected Config.Enabled() to be true with APIKey")
	}

	svc := NewService(cfg)
	if svc == nil {
		t.Fatal("expected non-nil Service")
	}
	defer svc.Close()
}
