package voice

import (
	"context"
	"sync"
	"testing"

	"github.com/coder/websocket"
)

func TestLiveHardenR93EpochAndSupersededEdges(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bridge := &upstreamBridge{
		ctx:     ctx,
		cancel:  cancel,
		ctrlCh:  make(chan outFrame, 16),
		audioCh: make(chan outFrame, 16),
		epochCh: make(chan struct{}),
		epoch:   1,
	}

	bridge.mu.Lock()
	bridge.bumpEpochLocked()
	if bridge.epoch != 2 {
		t.Fatalf("expected epoch 2 after bump, got %d", bridge.epoch)
	}
	bridge.mu.Unlock()

	frame := outFrame{msgType: websocket.MessageText, data: []byte("test-r93")}
	if bridge.sendAudioFrameForEpoch(frame, 1) {
		t.Fatal("expected stale epoch frame to be rejected/skipped")
	}
	if !bridge.sendAudioFrameForEpoch(frame, 2) {
		t.Fatal("expected matching epoch frame to be accepted")
	}
	if !bridge.sendAudioFrameForEpoch(frame, 0) {
		t.Fatal("expected epoch 0 (unscoped) frame to be accepted")
	}

	bridge.sendControlJSONForEpoch(map[string]string{"type": "TEST"}, 1)
	bridge.sendControlJSONForEpoch(map[string]string{"type": "TEST"}, 2)
	bridge.sendErrorForEpoch("test-err", 1)
	bridge.sendErrorForEpoch("test-err", 2)
	bridge.sendStatusForEpoch("idle", "r93", 1)
	bridge.sendStatusForEpoch("idle", "r93", 2)
	bridge.sendBinaryForEpoch([]byte{0, 1, 2}, 1)
	bridge.sendBinaryForEpoch([]byte{0, 1, 2}, 2)
}

func TestLiveHardenR93ConcurrentEpochAndSlotStress(t *testing.T) {
	svc := NewService(Config{
		MaxConnsPerRoom: 2,
		MaxGlobalConns:  10,
	})
	defer svc.Close()

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			room := "ROOM_R93"
			if worker%2 == 0 {
				room = "ROOM_R93_ALT"
			}
			for j := 0; j < 30; j++ {
				_ = svc.acquireSlot(room)
				svc.releaseSlot(room)
				_ = svc.allowTurn(room)
			}
		}(i)
	}
	wg.Wait()
}
