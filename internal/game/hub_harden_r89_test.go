package game

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r89TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r89",
		Title:   "Hub R89 Quiz",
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

func TestHubR89ConstructorAndTTLClampEdges(t *testing.T) {
	h := NewHubWithMaxRooms(time.Millisecond, time.Millisecond, 5)
	defer h.Close()

	if h.maxRooms != 5 || h.ttl != time.Millisecond {
		t.Fatalf("NewHubWithMaxRooms parameters not set correctly: maxRooms=%d ttl=%v", h.maxRooms, h.ttl)
	}

	quiz := r89TestQuiz()
	r, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	defer r.Stop()

	found, ok := h.GetRoom(r.Code)
	if !ok || found != r {
		t.Fatalf("GetRoom failed for active room %s", r.Code)
	}
}

func TestHubR89CodeGeneratorErrorAndExhaustion(t *testing.T) {
	h := NewHubWithMaxRooms(time.Hour, time.Hour, 10)
	defer h.Close()

	quiz := r89TestQuiz()

	h.codeGen = func(int) (string, error) {
		return "", errors.New("forced generator failure")
	}

	_, err := h.CreateRoom(quiz)
	if err == nil || !strings.Contains(err.Error(), "forced generator failure") {
		t.Fatalf("expected forced generator error, got %v", err)
	}

	h.codeGen = func(int) (string, error) {
		return "INVALID-CODE", nil
	}
	_, err = h.CreateRoom(quiz)
	if err == nil {
		t.Fatal("expected error on invalid generated room code, got nil")
	}
}

func TestHubR89ConcurrentLifecycleAndCloseRace(t *testing.T) {
	h := NewHubWithMaxRooms(50*time.Millisecond, 10*time.Millisecond, 20)
	quiz := r89TestQuiz()

	var wg sync.WaitGroup
	workers := 8
	iterations := 40

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				r, err := h.CreateRoom(quiz)
				if err == nil && r != nil {
					_, _ = h.GetRoom(r.Code)
					_ = h.SweepExpired()
				}
			}
		}(w)
	}

	time.Sleep(15 * time.Millisecond)
	h.Close()
	wg.Wait()
}
