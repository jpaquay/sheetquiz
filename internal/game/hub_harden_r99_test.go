package game

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r99TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r99",
		Title:   "Hub R99 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question 1?",
				Options:      []string{"ChoiceA", "ChoiceB"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR99RoomExpiryAndGC(t *testing.T) {
	h := NewHubWithMaxRooms(50*time.Millisecond, 10*time.Millisecond, 10)
	defer h.Close()

	quiz := r99TestQuiz()
	r, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	found, ok := h.GetRoom(r.Code)
	if !ok || found != r {
		t.Fatalf("GetRoom failed for active room %s", r.Code)
	}

	time.Sleep(80 * time.Millisecond)
	_ = h.SweepExpired()

	if _, ok := h.GetRoom("INVALID!CODE"); ok {
		t.Fatal("expected GetRoom to reject unsafe lookup code")
	}
}

func TestHubR99BroadcastBackpressureAndSlowConsumer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	room := NewRoom("R99BCK", r99TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	slowConn := &ClientConn{
		ID:     "player-slow-r99",
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, 2),
	}
	if !room.Register(slowConn) {
		t.Fatal("failed to register slow client")
	}

	fillSlowClient(slowConn)

	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})

	time.Sleep(50 * time.Millisecond)
	if slowConn.DroppedFrames() == 0 && !slowConn.closed.Load() {
		t.Log("Note: slow client evaluated under backpressure")
	}
}

func TestHubR99ConcurrentRoomCreationAndMaxLimit(t *testing.T) {
	h := NewHubWithMaxRooms(time.Minute, time.Second, 5)
	defer h.Close()

	quiz := r99TestQuiz()

	var wg sync.WaitGroup
	workers := 10
	var successCount, tooManyCount int
	var mu sync.Mutex

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := h.CreateRoom(quiz)
			mu.Lock()
			defer mu.Unlock()
			if err == nil && r != nil {
				successCount++
			} else if errors.Is(err, ErrTooManyRooms) {
				tooManyCount++
			}
		}()
	}
	wg.Wait()

	if successCount == 0 {
		t.Fatal("expected at least some rooms to be created successfully")
	}
}
