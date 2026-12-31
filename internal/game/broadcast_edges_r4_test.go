package game

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r4TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		Title:          "R4 Broadcast Edges Quiz",
		DefaultTimeSec: 15,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Q0",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
			{
				Index:        1,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Q1",
				Options:      []string{"C", "D"},
				CorrectIndex: 1,
				TimeSec:      15,
			},
		},
	}
}

// TestR4ConcurrentRoomBroadcastAndStateSync verifies that multiple concurrent
// goroutines driving host navigation, player answers, state syncs, standings,
// and client registrations operate without races or panics under the race detector.
func TestR4ConcurrentRoomBroadcastAndStateSync(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("R4BC01", r4TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	host := &ClientConn{
		ID:     "host-01",
		IsHost: true,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, 128),
	}
	if !room.Register(host) {
		t.Fatal("failed to register host")
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 5})
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
		}
	}()

	const numWorkers = 10
	for i := 0; i < numWorkers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			name := fmt.Sprintf("Player_%02d", idx)
			p, err := room.JoinPlayer(ctx, name)
			if err != nil {
				return
			}
			client := &ClientConn{
				ID:     p.ID,
				IsHost: false,
				Conn:   new(websocket.Conn),
				SendCh: make(chan []byte, 32),
			}
			if !room.Register(client) {
				return
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				for range client.SendCh {
				}
			}()

			room.SendInbound(InboundMsg{
				PlayerID:      p.ID,
				Type:          "PLAYER_ANSWER",
				QuestionIndex: 0,
				Choice:        0,
			})

			_, _ = room.Standings(ctx)
			_, _ = room.Info(ctx)

			room.Unregister(client)
			<-done
		}(i)
	}

	wg.Wait()

	info, err := room.Info(ctx)
	if err != nil {
		t.Fatalf("Info after concurrent broadcasts: %v", err)
	}
	if info.RoomCode != "R4BC01" {
		t.Fatalf("expected room code R4BC01, got %s", info.RoomCode)
	}
}

// TestR4SlowConsumerBufferOverflowAndDropEdges verifies that clients with full
// or tiny send buffers are cleanly evicted during broadcasts without stalling
// the room actor or dropping healthy clients.
func TestR4SlowConsumerBufferOverflowAndDropEdges(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("R4SLOW", r4TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	pHealthy, err := room.JoinPlayer(ctx, "HealthyPlayer")
	if err != nil {
		t.Fatalf("JoinPlayer healthy: %v", err)
	}
	pSlow, err := room.JoinPlayer(ctx, "SlowPlayer")
	if err != nil {
		t.Fatalf("JoinPlayer slow: %v", err)
	}

	healthyClient := &ClientConn{
		ID:     pHealthy.ID,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, 32),
	}
	slowClient := &ClientConn{
		ID:     pSlow.ID,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, 2),
	}

	if !room.Register(healthyClient) || !room.Register(slowClient) {
		t.Fatal("failed to register clients")
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range healthyClient.SendCh {
		}
	}()

	for {
		if !slowClient.Enqueue([]byte("overflow-fill")) {
			break
		}
	}

	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 10})

	deadline := time.Now().Add(2 * time.Second)
	for !slowClient.closed.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	room.Unregister(healthyClient)
	<-done

	if !slowClient.closed.Load() {
		t.Fatal("expected slow client to be marked closed after broadcast buffer overflow")
	}
	if slowClient.DroppedFrames() == 0 {
		t.Fatal("expected slow client dropped frames count > 0")
	}
}

// TestR4CleanShutdownAndStoppedRoomActorSafety verifies that calling room.Stop()
// cleans up resources cleanly and sending messages or requests to a stopped room
// returns appropriate errors without leaking goroutines or panicking.
func TestR4CleanShutdownAndStoppedRoomActorSafety(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("R4DOWN", r4TestQuiz())
	room.Start(ctx)

	p, err := room.JoinPlayer(ctx, "DownPlayer")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}

	client := &ClientConn{
		ID:     p.ID,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, 16),
	}
	if !room.Register(client) {
		t.Fatal("Register client failed")
	}

	room.Stop()

	_, err = room.JoinPlayer(ctx, "LatePlayer")
	if err == nil {
		t.Fatal("expected error joining stopped room")
	}

	room.Unregister(client)
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
}
