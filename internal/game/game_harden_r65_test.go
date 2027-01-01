package game

import (
	"context"
	"sync"
	"testing"
)

func TestGameHardenR65NilQuizAndNilCtx(t *testing.T) {
	room := NewRoom("R65Q", nil)
	if room.Quiz == nil {
		t.Fatal("NewRoom(nil) must initialize non-nil Quiz")
	}

	var nilCtx context.Context
	room.Start(nilCtx)
	defer room.Stop()

	info, err := room.Info(nilCtx)
	if err != nil {
		t.Fatalf("Info(nilCtx) error = %v", err)
	}
	if info.RoomCode != "R65Q" || info.QuestionCount != 0 {
		t.Fatalf("unexpected info: %+v", info)
	}

	if _, err := room.QuestionSnapshot(nilCtx, 0); err != ErrInvalidQuestion {
		t.Fatalf("QuestionSnapshot(0) err = %v, want ErrInvalidQuestion", err)
	}

	p, err := room.JoinPlayer(nilCtx, "player.r65.local")
	if err != nil {
		t.Fatalf("JoinPlayer error = %v", err)
	}
	if p.Name != "player.r65.local" {
		t.Fatalf("JoinPlayer name = %q, want player.r65.local", p.Name)
	}

	standings, err := room.Standings(nilCtx)
	if err != nil || len(standings) != 1 {
		t.Fatalf("Standings = %v (err=%v), want 1 entry", standings, err)
	}
}

func TestGameHardenR65ClientConnEnqueueCloseRace(t *testing.T) {
	var nilConn *ClientConn
	if nilConn.DroppedFrames() != 0 {
		t.Fatal("nil ClientConn.DroppedFrames() must be 0")
	}
	if nilConn.Enqueue([]byte("dummy-token-r65")) {
		t.Fatal("nil ClientConn.Enqueue must return false")
	}
	nilConn.closeSend()

	c := &ClientConn{
		ID:     "player.r65.local",
		SendCh: make(chan []byte, 4),
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				_ = c.Enqueue([]byte(`{"type":"PING"}`))
				_ = c.DroppedFrames()
			}
		}()
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		c.closeSend()
	}()
	go func() {
		defer wg.Done()
		c.closeSend()
	}()
	wg.Wait()

	if c.Enqueue([]byte(`{"type":"AFTER_CLOSE"}`)) {
		t.Fatal("Enqueue after closeSend must return false")
	}
}
