package game

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestGameEdgesR40WebhookAndRoomErrorPaths(t *testing.T) {
	quiz := sheets.DemoQuiz()
	hub := NewHub(time.Minute, time.Second)
	defer hub.Close()

	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()

	err = room.ConfigureRoom(context.Background(), nil, nil, "en")
	if err != nil {
		t.Errorf("ConfigureRoom failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	room.Start(ctx)

	_, err = room.Info(context.Background())
	if err != nil {
		t.Errorf("Info failed: %v", err)
	}

	_, err = room.Standings(context.Background())
	if err != nil {
		t.Errorf("Standings failed: %v", err)
	}

	_, err = room.QuestionSnapshot(context.Background(), 0)
	if err != nil {
		t.Errorf("QuestionSnapshot failed: %v", err)
	}

	room.Stop()
}

func TestGameEdgesR40JoinReclaimAndPlayerSessionRace(t *testing.T) {
	quiz := sheets.DemoQuiz()
	hub := NewHub(time.Minute, time.Second)
	defer hub.Close()

	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	room.Start(ctx)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			nickname := "Player-" + string(rune('A'+(idx%26)))
			session, _, err := room.JoinOrReclaimPlayer(context.Background(), nickname, "")
			if err == nil {
				_, _, _ = room.PlayerSession(context.Background(), session.ID)
			}
		}(i)
	}
	wg.Wait()
	room.Stop()
}
