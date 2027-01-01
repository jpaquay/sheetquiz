package game

import (
	"errors"
	"sync"
	"testing"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestBuildQuestionSnapshotGuardsAndDefaultTypeR50(t *testing.T) {
	t.Run("nil_room_and_nil_quiz", func(t *testing.T) {
		var nilRoom *Room
		if _, err := nilRoom.buildQuestionSnapshot(0); !errors.Is(err, ErrInvalidQuestion) {
			t.Fatalf("(*Room)(nil).buildQuestionSnapshot(0) = %v, want ErrInvalidQuestion", err)
		}
		noQuiz := &Room{Code: "R50NQ"}
		if _, err := noQuiz.buildQuestionSnapshot(0); !errors.Is(err, ErrInvalidQuestion) {
			t.Fatalf("nil-quiz buildQuestionSnapshot(0) = %v, want ErrInvalidQuestion", err)
		}
	})

	t.Run("empty_type_defaults_to_mcq_and_short_statuses", func(t *testing.T) {
		r := &Room{
			Code: "R50DEF",
			Quiz: &sheets.QuizSpec{
				Title: "R50 Snapshot",
				Questions: []sheets.QuestionSpec{
					{
						Prompt:       "Default type question?",
						Options:      []string{"A", "B", "C"},
						CorrectIndex: 1,
					},
					{
						Type:         "",
						Prompt:       "Short status slice question?",
						Options:      []string{"X", "Y"},
						CorrectIndex: 0,
					},
				},
			},
			// Intentionally shorter than len(Quiz.Questions) to verify bounds guard.
			QuestionStatuses: []QuestionStatus{QuestionRevealed},
		}

		snap0, err := r.buildQuestionSnapshot(0)
		if err != nil {
			t.Fatalf("buildQuestionSnapshot(0): %v", err)
		}
		if snap0.Type != sheets.QuestionTypeMCQ {
			t.Fatalf("snap0.Type = %q, want %q", snap0.Type, sheets.QuestionTypeMCQ)
		}
		if !snap0.Revealed || snap0.CorrectIndex != 1 || snap0.CorrectAnswer != "B" {
			t.Fatalf("unexpected revealed snapshot: %+v", snap0)
		}
		// Mutating returned options must not corrupt room state.
		snap0.Options[0] = "MUTATED"
		if r.Quiz.Questions[0].Options[0] != "A" {
			t.Fatalf("mutating snapshot options mutated quiz spec: %v", r.Quiz.Questions[0].Options)
		}

		snap1, err := r.buildQuestionSnapshot(1)
		if err != nil {
			t.Fatalf("buildQuestionSnapshot(1): %v", err)
		}
		if snap1.Type != sheets.QuestionTypeMCQ || snap1.Status != QuestionUnplayed || snap1.Revealed {
			t.Fatalf("unexpected short-statuses snapshot: %+v", snap1)
		}
		if snap1.CorrectIndex != -1 || snap1.CorrectAnswer != "" {
			t.Fatalf("unrevealed snapshot leaked answer: %+v", snap1)
		}

		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				if _, err := r.buildQuestionSnapshot(idx % 2); err != nil {
					t.Errorf("concurrent buildQuestionSnapshot(%d) failed: %v", idx%2, err)
				}
			}(i)
		}
		wg.Wait()
	})
}
