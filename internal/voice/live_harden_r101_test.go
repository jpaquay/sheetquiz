package voice

import (
	"sync"
	"testing"
	"time"
)

func TestLiveHardenR101AcquireSessionSlotAndIsClosedConcurrency(t *testing.T) {
	svc := NewService(Config{
		MaxConnsPerRoom: 5,
		MaxGlobalConns:  20,
		TurnInterval:    time.Second,
		TurnBurst:       3,
	})

	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			room := "ROOM_R101_A"
			if id%2 == 1 {
				room = "ROOM_R101_B"
			}
			for j := 0; j < 50; j++ {
				_ = svc.isClosed()
				err := svc.acquireSessionSlot(room)
				if err == nil {
					svc.releaseSlot(room)
					svc.wg.Done()
				}
				_ = svc.allowTurn(room)
			}
		}(i)
	}

	wg.Wait()
	svc.Close()
	if !svc.isClosed() {
		t.Fatal("expected service to be closed after Close()")
	}
}

func TestLiveHardenR101TurnRateLimitingAndBucketEviction(t *testing.T) {
	currentTime := time.Unix(1700000000, 0)
	svc := NewService(Config{
		TurnInterval: time.Second,
		TurnBurst:    2,
		Clock: func() time.Time {
			return currentTime
		},
	})
	defer svc.Close()

	room := "ROOM_R101_LIMIT"
	if !svc.allowTurn(room) {
		t.Fatal("turn 1 should succeed")
	}
	if !svc.allowTurn(room) {
		t.Fatal("turn 2 should succeed")
	}
	if svc.allowTurn(room) {
		t.Fatal("turn 3 should be rate limited")
	}

	currentTime = currentTime.Add(1500 * time.Millisecond)
	if !svc.allowTurn(room) {
		t.Fatal("turn after time advance should succeed")
	}

	svc.roomMu.Lock()
	svc.roomTurns = make(map[string]*turnBucket)
	for i := 0; i < 600; i++ {
		rName := "ROOM_EVICT_" + string(rune('A'+(i%26))) + string(rune('0'+(i/26)))
		svc.roomTurns[rName] = &turnBucket{
			tokens:   1,
			lastSeen: currentTime.Add(-20 * time.Minute),
		}
	}
	svc.roomMu.Unlock()

	if !svc.allowTurn("NEW_ROOM_R101") {
		t.Fatal("allowTurn should trigger cleanup and succeed for NEW_ROOM_R101")
	}
}
