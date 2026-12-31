package voice

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"sync"
	"testing"
	"time"
)

type voiceR4FakeClock struct {
	mu    sync.Mutex
	now   time.Time
	steps []time.Duration
}

func newVoiceR4FakeClock(start time.Time) *voiceR4FakeClock {
	return &voiceR4FakeClock{now: start}
}

func (c *voiceR4FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *voiceR4FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.steps = append(c.steps, d)
}

func TestVoiceEdgesR4ConfigVoiceAndLimits(t *testing.T) {
	if NormalizeVoice("  PUCK  ") != "Puck" {
		t.Fatalf("NormalizeVoice PUCK = %q, want Puck", NormalizeVoice("  PUCK  "))
	}
	if NormalizeVoice("unknown-voice") != DefaultVoice {
		t.Fatalf("NormalizeVoice unknown = %q, want %q", NormalizeVoice("unknown-voice"), DefaultVoice)
	}

	cfgDisabled := Config{APIKey: "   "}
	if cfgDisabled.Enabled() {
		t.Fatal("cfgDisabled should not be enabled")
	}

	cfgEnabled := Config{APIKey: "secret-key"}
	if !cfgEnabled.Enabled() {
		t.Fatal("cfgEnabled should be enabled")
	}
}

func TestVoiceEdgesR4ServiceRateLimitsAndTurnBuckets(t *testing.T) {
	svc := NewService(Config{
		MaxConnsPerRoom: 2,
		MaxGlobalConns:  5,
		TurnBurst:       2,
		TurnInterval:    time.Second,
	})
	defer svc.Close()

	room := "ROOM1"
	if !svc.allowTurn(room) {
		t.Fatal("allowTurn 1 failed")
	}
	if !svc.allowTurn(room) {
		t.Fatal("allowTurn 2 failed")
	}
	if svc.allowTurn(room) {
		t.Fatal("allowTurn 3 should be rate-limited by TurnBurst=2")
	}
}

func TestVoiceEdgesR4ReconnectBackoffAndFakeClock(t *testing.T) {
	clk := newVoiceR4FakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	cfg := Config{
		APIKey:               "test-key",
		Endpoint:             "wss://example.invalid/ws",
		MaxReconnectAttempts: 3,
		ReconnectBaseBackoff: 10 * time.Millisecond,
		ReconnectMaxBackoff:  100 * time.Millisecond,
		Clock:                clk.Now,
		Sleep: func(ctx context.Context, d time.Duration) error {
			clk.Advance(d)
			return nil
		},
	}

	ctrlCh := make(chan outFrame, 16)
	audioCh := make(chan outFrame, 16)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(cfg, ctrlCh, audioCh, writerDone)
	defer b.Close()

	if b.reconnectBackoff(0) < cfg.ReconnectBaseBackoff {
		t.Fatal("initial backoff too small")
	}
	if b.reconnectBackoff(10) > cfg.ReconnectMaxBackoff {
		t.Fatal("backoff exceeded max limit")
	}
}

func TestVoiceEdgesR4PCMAndAudioDecodingBoundaries(t *testing.T) {
	if sz := maxPCMChunkSize(0); sz != DefaultMaxPCMFrameBytes {
		t.Fatalf("maxPCMChunkSize(0) = %d, want %d", sz, DefaultMaxPCMFrameBytes)
	}

	raw := []byte{0x10, 0x20, 0x30, 0x40}
	encoded := base64.StdEncoding.EncodeToString(raw)

	decoded, err := decodeBoundedPCM16(encoded, 64)
	if err != nil || !bytes.Equal(decoded, raw) {
		t.Fatalf("decodeBoundedPCM16 failed: err=%v decoded=%x", err, decoded)
	}

	_, errOversized := decodeBoundedPCM16(encoded, 2)
	if !errors.Is(errOversized, errOversizedAudioFrame) {
		t.Fatalf("expected errOversizedAudioFrame, got %v", errOversized)
	}

	_, errMalformed := decodeBoundedPCM16("@@@", 64)
	if !errors.Is(errMalformed, errMalformedAudioFrame) {
		t.Fatalf("expected errMalformedAudioFrame, got %v", errMalformed)
	}
}

func TestVoiceEdgesR4BridgeStateTransitionsAndRace(t *testing.T) {
	ctrlCh := make(chan outFrame, 16)
	audioCh := make(chan outFrame, 16)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 32; j++ {
				b.mu.Lock()
				b.transitionLocked(StateSpeaking)
				b.epoch++
				b.mu.Unlock()
				_ = b.State()
				_ = b.Metrics()
			}
		}(i)
	}
	wg.Wait()
}
