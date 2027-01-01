package game

import (
	"context"
	"testing"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestGameHardenR57RoomAndClientEdges(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title: "R57 Game Quiz",
		Questions: []sheets.QuestionSpec{
			{Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 10},
			{Prompt: "Q2", Options: []string{"C", "D"}, CorrectIndex: 1, TimeSec: 10},
		},
	}
	room := NewRoom("R57G", quiz)
	room.SetMaxPlayers(50)
	if room.ConnectedCount() != 0 {
		t.Errorf("expected 0 connected count")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	room.Start(ctx)
	defer room.Stop()

	p, err := room.JoinPlayer(ctx, "PlayerR57")
	if err != nil {
		t.Errorf("failed to join player: %v", err)
	}
	if p.Name != "PlayerR57" {
		t.Errorf("expected name PlayerR57, got %s", p.Name)
	}

	sessP, ok, err := room.PlayerSession(ctx, p.ID)
	if !ok || err != nil || sessP.ID != p.ID {
		t.Errorf("expected player session valid")
	}

	info, err := room.Info(ctx)
	if err != nil || info.RoomCode != "R57G" {
		t.Errorf("expected valid room info")
	}

	standings, err := room.Standings(ctx)
	if err != nil || len(standings) != 1 {
		t.Errorf("expected 1 standing entry")
	}

	snap, err := room.QuestionSnapshot(ctx, 0)
	if err != nil || snap.Prompt != "Q1" {
		t.Errorf("expected question 1 snapshot")
	}

	err = room.SetWaitForRead(true)
	if err != nil {
		t.Errorf("failed to set wait for read: %v", err)
	}
}
