package game

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR249WireRedactionAndInboundJSONTags(t *testing.T) {
	// InboundMsg must ignore attacker-supplied identity/privilege fields in JSON.
	raw := `{"type":"HOST_KICK","player_id":"spoofed-id","is_host":true,"PlayerID":"spoofed-id2","IsHost":true,"target_player_id":"p1"}`
	var msg InboundMsg
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		t.Fatalf("unmarshal InboundMsg: %v", err)
	}
	if msg.PlayerID != "" || msg.IsHost {
		t.Fatalf("expected json:\"-\" protection on PlayerID/IsHost, got PlayerID=%q IsHost=%v", msg.PlayerID, msg.IsHost)
	}
	if msg.Type != "HOST_KICK" || msg.TargetPlayerID != "p1" {
		t.Fatalf("unexpected decoded fields: %+v", msg)
	}

	// PlayerState must omit internal-only fields when marshaled.
	ps := PlayerState{
		ID:               "p1",
		PublicID:         "secret-pub-sentinel",
		Name:             "UnitAlpha",
		Score:            1200,
		Streak:           2,
		Connected:        true,
		HasEverConnected: true,
		LastDelta:        1100,
		RankDelta:        1,
		AnsweredRound:    3,
		LastChoice:       2,
		LastText:         "secret-text-sentinel",
		LastCorrect:      true,
		Answers: map[int]RoundAnswer{
			0: {Choice: 1, Text: "secret-ans-sentinel", Correct: true, Points: 1000, ResponseMs: 400},
		},
	}
	encoded, err := json.Marshal(ps)
	if err != nil {
		t.Fatalf("marshal PlayerState: %v", err)
	}
	out := string(encoded)
	for _, leaked := range []string{"secret-pub-sentinel", "secret-text-sentinel", "secret-ans-sentinel", "has_ever_connected", "answered_round"} {
		if strings.Contains(out, leaked) {
			t.Errorf("PlayerState JSON leaked %q: %s", leaked, out)
		}
	}

	// RoundAnswer must serialize strictly as empty JSON object.
	raBytes, err := json.Marshal(RoundAnswer{
		Choice:     2,
		Text:       "classified",
		Correct:    true,
		Points:     1500,
		ResponseMs: 321,
		AnsweredAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("marshal RoundAnswer: %v", err)
	}
	if string(raBytes) != "{}" {
		t.Fatalf("expected RoundAnswer JSON to be {}, got %s", string(raBytes))
	}
}

func TestModelHardenR249CalculateScoreStreakRampAndRoundingHalves(t *testing.T) {
	wantStandard := []int{1000, 1000, 1100, 1200, 1300, 1400, 1500, 1500, 1500}
	for streak, want := range wantStandard {
		if got := CalculateScore("standard", 7*time.Second, 10*time.Second, streak); got != want {
			t.Errorf("standard streak=%d: got %d, want %d", streak, got, want)
		}
	}

	// Speed rounding check: ratio = 1 - elapsed / (2*duration).
	// duration=2000ms, elapsed=1ms => ratio = 0.99975 => 999.75 -> 1000.
	if got := CalculateScore("speed", time.Millisecond, 2*time.Second, 1); got != 1000 {
		t.Errorf("speed 1ms/2s: got %d, want 1000", got)
	}
	// duration=1000ms, elapsed=3ms => 1000*(1 - 3/2000) = 998.5 -> math.Round rounds half away from zero => 999.
	if got := CalculateScore("speed", 3*time.Millisecond, time.Second, 1); got != 999 {
		t.Errorf("speed 3ms/1s (.5 rounding): got %d, want 999", got)
	}
	// duration=1000ms, elapsed=1ms => 1000*(1 - 1/2000) = 999.5 -> 1000.
	if got := CalculateScore("speed", time.Millisecond, time.Second, 1); got != 1000 {
		t.Errorf("speed 1ms/1s (.5 rounding): got %d, want 1000", got)
	}
	// Combined speed floor + streak cap: 500 + 500 = 1000.
	if got := CalculateScore("speed", time.Hour, 10*time.Second, 9); got != 1000 {
		t.Errorf("speed floor + streak cap: got %d, want 1000", got)
	}
}

func TestModelHardenR249NumericFormatsAndRejections(t *testing.T) {
	qEuro := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"1.234,56"},
		Tolerance:       0,
	}
	for _, valid := range []string{"1,234.56", "1.234,56", "1\u00a0234,56", "1\u202f234.56"} {
		if !IsOpenAnswerCorrect(qEuro, valid) {
			t.Errorf("expected %q to match 1.234,56", valid)
		}
	}

	qNeg := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"\u22121000"},
	}
	if !IsOpenAnswerCorrect(qNeg, "-1\u00a0000") {
		t.Error("expected NBSP grouped negative number to match unicode minus target")
	}

	for _, invalid := range []string{"NaN", "Inf", "-Inf", "+Inf", "0x10", "1_000", "1.2.3.4"} {
		if IsOpenAnswerCorrect(qEuro, invalid) {
			t.Errorf("expected invalid numeric input %q to be rejected", invalid)
		}
	}

	// Text wildcard with combining mark + digit vs combining mark + format char.
	qWild := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"*"},
	}
	if !IsOpenAnswerCorrect(qWild, "\u03017\u200b") {
		t.Error("expected wildcard to accept combining mark + digit")
	}
	if IsOpenAnswerCorrect(qWild, "\u0301\u200d\u202e") {
		t.Error("expected wildcard to reject combining mark + format chars only")
	}

	// Capital sharp S (\u1e9e), uppercase ligatures, and punctuation-only normalization.
	if got := normalizeAnswerText("GRO\u1e9eE \u0152UVRE \u00c6ON"); got != "grosse oeuvre aeon" {
		t.Errorf("normalizeAnswerText uppercase ligatures = %q, want %q", got, "grosse oeuvre aeon")
	}
	if got := normalizeAnswerText("... --- ___"); got != "" {
		t.Errorf("normalizeAnswerText punctuation-only = %q, want empty", got)
	}
}

func TestModelHardenR249ConcurrentMixedQuestionsRace(t *testing.T) {
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"1.234,56"},
		Tolerance:       0.01,
	}
	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"große œuvre"},
	}
	qWild := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"*"},
	}

	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := range 20 {
				_ = CalculateScore("speed", time.Duration(idx+j)*100*time.Millisecond, 5*time.Second, (idx+j)%8)
				if !IsOpenAnswerCorrect(qNum, "1\u202f234.56") {
					t.Error("concurrent euro/narrow-NBSP numeric mismatch")
				}
				if IsOpenAnswerCorrect(qNum, "NaN") {
					t.Error("concurrent NaN should be rejected")
				}
				if !IsOpenAnswerCorrect(qText, "GRO\u1e9eE OEUVRE") {
					t.Error("concurrent capital sharp-S ligature mismatch")
				}
				if !IsOpenAnswerCorrect(qWild, "ok\u200b1") {
					t.Error("concurrent wildcard mismatch")
				}
				var msg InboundMsg
				_ = json.Unmarshal([]byte(`{"type":"PLAYER_ANSWER","is_host":true,"player_id":"bad"}`), &msg)
				if msg.IsHost || msg.PlayerID != "" {
					t.Error("concurrent json:\"-\" violation on InboundMsg")
				}
				_, _ = json.Marshal(PlayerState{ID: "p1", PublicID: "hidden", Name: "Unit"})
			}
		}(i)
	}
	wg.Wait()
}
