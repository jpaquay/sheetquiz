package game

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestPhaseAndQuestionStatusConstants(t *testing.T) {
	phases := map[Phase]string{
		PhaseLobby:          "LOBBY",
		PhaseQuestionActive: "QUESTION_ACTIVE",
		PhaseQuestionReveal: "QUESTION_REVEAL",
		PhaseLeaderboard:    "LEADERBOARD",
		PhasePodium:         "PODIUM",
	}
	for got, want := range phases {
		if string(got) != want {
			t.Errorf("Phase constant = %q, want %q", got, want)
		}
	}

	statuses := map[QuestionStatus]string{
		QuestionUnplayed: "unplayed",
		QuestionActive:   "active",
		QuestionRevealed: "revealed",
	}
	for got, want := range statuses {
		if string(got) != want {
			t.Errorf("QuestionStatus constant = %q, want %q", got, want)
		}
	}
}

func TestInboundMsgRedactionAndOptionalFields(t *testing.T) {
	// Untrusted JSON must never populate server-authoritative PlayerID or IsHost.
	raw := `{
		"player_id": "forged-player",
		"PlayerID": "forged-player-2",
		"is_host": true,
		"IsHost": true,
		"type": "ANSWER",
		"question_index": 2,
		"choice": 1,
		"text": "Paris",
		"phase": "LOBBY",
		"target_player_id": "p2",
		"source_player_id": "p1",
		"locked": false,
		"seconds": 30,
		"correct": false,
		"wait_for_read": true,
		"practice_count": 0,
		"expected_question_index": 0,
		"lang": "fr"
	}`
	var msg InboundMsg
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		t.Fatalf("unmarshal InboundMsg: %v", err)
	}
	if msg.PlayerID != "" {
		t.Fatalf("PlayerID must not unmarshal from JSON, got %q", msg.PlayerID)
	}
	if msg.IsHost {
		t.Fatal("IsHost must not unmarshal from JSON")
	}
	if msg.Type != "ANSWER" || msg.QuestionIndex != 2 || msg.Choice != 1 || msg.Text != "Paris" || msg.Phase != PhaseLobby {
		t.Fatalf("unexpected decoded InboundMsg core fields: %+v", msg)
	}
	if msg.TargetPlayerID != "p2" || msg.SourcePlayerID != "p1" || msg.Seconds != 30 || msg.Lang != "fr" {
		t.Fatalf("unexpected decoded InboundMsg extra fields: %+v", msg)
	}
	if msg.Locked == nil || *msg.Locked != false {
		t.Fatalf("Locked = %v, want *false", msg.Locked)
	}
	if msg.Correct == nil || *msg.Correct != false {
		t.Fatalf("Correct = %v, want *false", msg.Correct)
	}
	if msg.WaitForRead == nil || *msg.WaitForRead != true {
		t.Fatalf("WaitForRead = %v, want *true", msg.WaitForRead)
	}
	if msg.PracticeCount == nil || *msg.PracticeCount != 0 {
		t.Fatalf("PracticeCount = %v, want *0", msg.PracticeCount)
	}
	if msg.ExpectedQuestionIndex == nil || *msg.ExpectedQuestionIndex != 0 {
		t.Fatalf("ExpectedQuestionIndex = %v, want *0", msg.ExpectedQuestionIndex)
	}

	// Marshaling must omit PlayerID and IsHost and nil optional pointers,
	// while retaining explicit zero/false pointer values when set.
	msg.PlayerID = "secret-player-id"
	msg.IsHost = true
	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal InboundMsg: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("unmarshal marshaled InboundMsg: %v", err)
	}
	for _, forbidden := range []string{"player_id", "PlayerID", "is_host", "IsHost"} {
		if _, exists := m[forbidden]; exists {
			t.Errorf("InboundMsg JSON leaked forbidden key %q: %s", forbidden, data)
		}
	}
	if strings.Contains(string(data), "secret-player-id") {
		t.Errorf("InboundMsg JSON leaked PlayerID value: %s", data)
	}
	for _, wantKey := range []string{"locked", "correct", "wait_for_read", "practice_count", "expected_question_index"} {
		if _, exists := m[wantKey]; !exists {
			t.Errorf("InboundMsg JSON dropped explicit optional key %q: %s", wantKey, data)
		}
	}

	// Zero-value InboundMsg should omit optional fields.
	emptyData, err := json.Marshal(InboundMsg{Type: "PING"})
	if err != nil {
		t.Fatalf("marshal empty InboundMsg: %v", err)
	}
	var emptyMap map[string]any
	if err := json.Unmarshal(emptyData, &emptyMap); err != nil {
		t.Fatalf("unmarshal empty InboundMsg: %v", err)
	}
	for _, omitted := range []string{
		"expected_question_index", "target_player_id", "source_player_id",
		"locked", "seconds", "correct", "wait_for_read", "practice_count", "lang",
	} {
		if _, exists := emptyMap[omitted]; exists {
			t.Errorf("empty InboundMsg should omit %q, got %s", omitted, emptyData)
		}
	}
}

func TestRoundAnswerNeverSerializes(t *testing.T) {
	ra := RoundAnswer{
		Choice:     2,
		Text:       "secret answer",
		Correct:    true,
		Points:     1200,
		ResponseMs: 3456,
		AnsweredAt: time.Now(),
	}
	data, err := json.Marshal(ra)
	if err != nil {
		t.Fatalf("marshal RoundAnswer: %v", err)
	}
	if string(data) != "{}" {
		t.Fatalf("RoundAnswer marshaled to %s, want {}", data)
	}

	var decoded RoundAnswer
	raw := `{"choice":3,"Choice":3,"text":"x","Text":"x","correct":true,"Correct":true,"points":999,"Points":999,"response_ms":10,"ResponseMs":10}`
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("unmarshal RoundAnswer: %v", err)
	}
	if decoded != (RoundAnswer{}) {
		t.Fatalf("RoundAnswer should ignore JSON fields, got %+v", decoded)
	}
}

func TestPlayerStateRedactsInternalFields(t *testing.T) {
	p := PlayerState{
		ID:               "pub-id-01",
		PublicID:         "internal-public-alias",
		Name:             "Alice",
		Score:            1200,
		Streak:           2,
		Connected:        true,
		HasEverConnected: true,
		LastDelta:        1000,
		RankDelta:        0,
		AnsweredRound:    3,
		LastChoice:       1,
		LastText:         "hidden draft",
		LastCorrect:      true,
		Answers: map[int]RoundAnswer{
			0: {Choice: 1, Text: "secret-history", Correct: true, Points: 1000, ResponseMs: 500},
		},
	}

	data, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal PlayerState: %v", err)
	}
	encoded := string(data)
	for _, secret := range []string{"internal-public-alias", "hidden draft", "secret-history", "has_ever_connected", "answered_round", "last_choice", "last_text", "last_correct", "answers"} {
		if strings.Contains(strings.ToLower(encoded), strings.ToLower(secret)) {
			t.Errorf("PlayerState JSON leaked %q: %s", secret, encoded)
		}
	}

	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("unmarshal PlayerState map: %v", err)
	}
	if _, exists := m["rank_delta"]; exists {
		t.Errorf("expected zero rank_delta to be omitted, got %s", encoded)
	}
	wantKeys := map[string]bool{"id": true, "name": true, "score": true, "streak": true, "connected": true, "last_delta": true}
	if len(m) != len(wantKeys) {
		t.Fatalf("unexpected PlayerState keys: got %v, want %v", m, wantKeys)
	}
	for k := range wantKeys {
		if _, ok := m[k]; !ok {
			t.Errorf("missing expected PlayerState key %q in %s", k, encoded)
		}
	}

	// Non-zero RankDelta must be emitted.
	p.RankDelta = -2
	data2, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal PlayerState with RankDelta: %v", err)
	}
	var m2 map[string]any
	if err := json.Unmarshal(data2, &m2); err != nil {
		t.Fatalf("unmarshal PlayerState map 2: %v", err)
	}
	if got, ok := m2["rank_delta"].(float64); !ok || int(got) != -2 {
		t.Errorf("rank_delta = %v, want -2", m2["rank_delta"])
	}
}

func TestPublicQuestionAntiSpoilerSerialization(t *testing.T) {
	// Active question omits answer key fields.
	active := PublicQuestion{
		Index:   0,
		Type:    sheets.QuestionTypeMCQ,
		Prompt:  "Capital of France?",
		Options: []string{"Paris", "Rome"},
		TimeSec: 20,
	}
	activeJSON, err := json.Marshal(active)
	if err != nil {
		t.Fatalf("marshal active PublicQuestion: %v", err)
	}
	var am map[string]any
	if err := json.Unmarshal(activeJSON, &am); err != nil {
		t.Fatalf("unmarshal active PublicQuestion map: %v", err)
	}
	for _, secretKey := range []string{"correct_index", "correct_answer", "explanation", "tolerance", "image_url", "image_alt", "points_multiplier", "practice"} {
		if _, exists := am[secretKey]; exists {
			t.Errorf("active PublicQuestion must omit %q, got %s", secretKey, activeJSON)
		}
	}

	// Revealed question with CorrectIndex == 0 MUST serialize "correct_index": 0.
	zero := 0
	revealed := PublicQuestion{
		Index:            0,
		Type:             sheets.QuestionTypeMCQ,
		Practice:         true,
		Prompt:           "Capital of France?",
		Options:          []string{"Paris", "Rome"},
		TimeSec:          20,
		ImageURL:         "https://example.com/paris.png",
		ImageAlt:         "Paris skyline",
		PointsMultiplier: 2,
		Explanation:      "Paris is the capital.",
		CorrectIndex:     &zero,
		CorrectAnswer:    "Paris",
	}
	revJSON, err := json.Marshal(revealed)
	if err != nil {
		t.Fatalf("marshal revealed PublicQuestion: %v", err)
	}
	var rm map[string]any
	if err := json.Unmarshal(revJSON, &rm); err != nil {
		t.Fatalf("unmarshal revealed PublicQuestion map: %v", err)
	}
	if ci, ok := rm["correct_index"].(float64); !ok || int(ci) != 0 {
		t.Fatalf("revealed PublicQuestion correct_index = %v (present=%v), want 0", rm["correct_index"], ok)
	}
	if rm["correct_answer"] != "Paris" || rm["explanation"] != "Paris is the capital." || rm["practice"] != true {
		t.Fatalf("unexpected revealed PublicQuestion fields: %s", revJSON)
	}
}

func TestModelEnvelopeJSONRoundTrip(t *testing.T) {
	correctIdx := 1
	state := StateSyncMsg{
		Type:            "STATE_SYNC",
		RoomCode:        "TEST01",
		QuizTitle:       "Model Suite",
		QuizLang:        "en",
		ScoringMode:     "speed",
		Phase:           PhaseQuestionReveal,
		IsHost:          true,
		Locked:          true,
		Paused:          false,
		Reading:         false,
		WaitForRead:     true,
		PracticeCount:   1,
		RemainingMs:     4200,
		QuestionIndex:   1,
		TotalQuestions:  3,
		CompletedCount:  2,
		ScoredTotal:     2,
		ScoredCompleted: 1,
		QuestionStatus:  QuestionRevealed,
		Questions: []QuestionNavItem{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Practice: true, Prompt: "Warmup", Status: QuestionRevealed, AnsweredCount: 2, OptionCount: 2},
		},
		ServerNowUnixMs: 1700000000000,
		EndsAtUnixMs:    1700000004200,
		Players:         []PlayerState{{ID: "pub1", Name: "Alice", Score: 900, Streak: 1, Connected: true, LastDelta: 900}},
		Leaderboard:     []PlayerState{{ID: "pub1", Name: "Alice", Score: 900, Streak: 1, Connected: true, LastDelta: 900, RankDelta: 1}},
		Question:        &PublicQuestion{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q2", Options: []string{"A", "B"}, TimeSec: 15, CorrectIndex: &correctIdx, CorrectAnswer: "B"},
		Counts:          []int{0, 2},
		OpenAnswers:     []OpenAnswerEntry{{PlayerID: "pub1", PlayerName: "Alice", Text: "B", Correct: true}},
		Answered:        2,
		TotalConnected:  2,
		Self:            &PlayerSelfView{ID: "priv1", PublicID: "pub1", Name: "Alice", Score: 900, Streak: 1, LastDelta: 900, LastCorrect: true, Rank: 1, RankDelta: 1, HasAnswered: true, LastChoice: 1, LastText: "B"},
		QuestionStats:   &QuestionStats{AnsweredCount: 2, CorrectCount: 1, AccuracyPct: 50, AvgResponseMs: 1200, FastestCorrect: &FastestResponder{ID: "pub1", Name: "Alice", ResponseMs: 900}},
		PodiumStats:     &PodiumStats{TotalQuestionsPlayed: 2, AvgAccuracyPct: 75, FastestPlayer: &FastestPlayerStat{ID: "pub1", Name: "Alice", AvgResponseMs: 1000}, LongestStreakPlayer: &StreakPlayerStat{ID: "pub1", Name: "Alice", Streak: 2}},
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal StateSyncMsg: %v", err)
	}
	var decoded StateSyncMsg
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal StateSyncMsg: %v", err)
	}
	if !reflect.DeepEqual(decoded, state) {
		t.Fatalf("StateSyncMsg round-trip mismatch:\ngot:  %+v\nwant: %+v", decoded, state)
	}

	// Verify auxiliary message structs round-trip cleanly.
	lobby := LobbyUpdateMsg{Type: "LOBBY_UPDATE", Players: state.Players}
	ansCount := AnswerCountMsg{Type: "ANSWER_COUNT", Answered: 3, Total: 5}
	reveal := RevealMsg{Type: "REVEAL", CorrectIndex: 0, CorrectAnswer: "A", Explanation: "Because", Counts: []int{3, 2}, OpenAnswers: state.OpenAnswers, Leaderboard: state.Leaderboard, QuestionStats: state.QuestionStats}
	ack := AnswerAckMsg{Type: "ANSWER_ACK", Accepted: false, QuestionIndex: 1, Choice: -1, Text: "nope", Reason: "locked"}
	info := RoomInfo{RoomCode: "TEST01", QuizTitle: "Model Suite", ScoringMode: "speed", QuestionCount: 3, Phase: PhaseLobby, PlayerCount: 2, Locked: true}

	for name, v := range map[string]any{
		"LobbyUpdateMsg": lobby,
		"AnswerCountMsg": ansCount,
		"RevealMsg":      reveal,
		"AnswerAckMsg":   ack,
		"RoomInfo":       info,
	} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Errorf("marshal %s: %v", name, err)
			continue
		}
		if len(b) == 0 || b[0] != '{' {
			t.Errorf("%s marshaled to unexpected JSON: %s", name, b)
		}
	}
}

func TestPhaseTransitionsAndQuestionBounds(t *testing.T) {
	quiz := &sheets.QuizSpec{
		SheetID:        "model-phase-test",
		Title:          "Phase Bounds",
		DefaultTimeSec: 15,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"Yes", "No"}, CorrectIndex: 0, Explanation: "Yes is right", TimeSec: 15},
			{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "Q1", AcceptedAnswers: []string{"42"}, CorrectAnswer: "42", Tolerance: 1, TimeSec: 15},
		},
	}

	room := NewRoom("PHAS01", quiz)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	room.Start(ctx)
	defer room.Stop()

	playerConn := &ClientConn{Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
	hostConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}

	p, err := room.JoinPlayer(ctx, "Bob")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}
	playerConn.ID = p.ID

	if !room.Register(hostConn) || !room.Register(playerConn) {
		t.Fatal("failed to register host/player connections")
	}

	drainLatestState := func(c *ClientConn, wantPhase Phase) StateSyncMsg {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case raw, ok := <-c.SendCh:
				if !ok {
					t.Fatalf("SendCh closed while waiting for phase %s", wantPhase)
				}
				var probe struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(raw, &probe) != nil || probe.Type != "STATE_SYNC" {
					continue
				}
				var sync StateSyncMsg
				if err := json.Unmarshal(raw, &sync); err != nil {
					t.Fatalf("unmarshal STATE_SYNC: %v", err)
				}
				if sync.Phase == wantPhase {
					return sync
				}
			case <-deadline:
				t.Fatalf("timed out waiting for phase %s", wantPhase)
			}
		}
	}

	// 1. Initial LOBBY state + out-of-bounds QuestionSnapshot checks.
	lobbySync := drainLatestState(playerConn, PhaseLobby)
	if lobbySync.Question != nil {
		t.Fatalf("expected nil question in LOBBY, got %+v", lobbySync.Question)
	}
	for _, badIdx := range []int{-1, 2, 99} {
		if _, err := room.QuestionSnapshot(ctx, badIdx); !errors.Is(err, ErrInvalidQuestion) {
			t.Errorf("QuestionSnapshot(%d) err = %v, want ErrInvalidQuestion", badIdx, err)
		}
	}
	snap, err := room.QuestionSnapshot(ctx, 0)
	if err != nil {
		t.Fatalf("QuestionSnapshot(0): %v", err)
	}
	if snap.Status != QuestionUnplayed || snap.Revealed || snap.CorrectIndex != -1 || snap.CorrectAnswer != "" {
		t.Fatalf("unexpected unplayed QuestionSnapshot: %+v", snap)
	}

	// Non-host attempts to change phase or jump questions must be ignored.
	room.SendInbound(InboundMsg{PlayerID: p.ID, IsHost: false, Type: "HOST_PHASE", Phase: PhasePodium})
	room.SendInbound(InboundMsg{PlayerID: p.ID, IsHost: false, Type: "HOST_GOTO", QuestionIndex: 1})
	// Host out-of-bounds jumps and unknown phase must be ignored.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: -1})
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 2})
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: -1})
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 5})
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: Phase("INVALID_PHASE")})

	info, err := room.Info(ctx)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.Phase != PhaseLobby {
		t.Fatalf("phase changed unexpectedly after invalid commands: got %s, want LOBBY", info.Phase)
	}

	// 2. LOBBY -> QUESTION_ACTIVE: answer key must be redacted.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0})
	activeSync := drainLatestState(playerConn, PhaseQuestionActive)
	if activeSync.QuestionStatus != QuestionActive || activeSync.Question == nil {
		t.Fatalf("expected active question in QUESTION_ACTIVE, got %+v", activeSync)
	}
	if activeSync.Question.CorrectIndex != nil || activeSync.Question.CorrectAnswer != "" || activeSync.Question.Explanation != "" {
		t.Fatalf("answer key leaked during QUESTION_ACTIVE: %+v", activeSync.Question)
	}

	// 3. Player submits correct answer -> auto-advances to QUESTION_REVEAL.
	room.SendInbound(InboundMsg{PlayerID: p.ID, IsHost: false, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0})
	revealSync := drainLatestState(playerConn, PhaseQuestionReveal)
	if revealSync.QuestionStatus != QuestionRevealed || revealSync.Question == nil {
		t.Fatalf("expected revealed question in QUESTION_REVEAL, got %+v", revealSync)
	}
	if revealSync.Question.CorrectIndex == nil || *revealSync.Question.CorrectIndex != 0 {
		t.Fatalf("expected CorrectIndex=0 on reveal, got %v", revealSync.Question.CorrectIndex)
	}
	if revealSync.Question.Explanation != "Yes is right" {
		t.Fatalf("expected explanation on reveal, got %q", revealSync.Question.Explanation)
	}
	revSnap, err := room.QuestionSnapshot(ctx, 0)
	if err != nil {
		t.Fatalf("QuestionSnapshot(0) revealed: %v", err)
	}
	if revSnap.Status != QuestionRevealed || !revSnap.Revealed || revSnap.CorrectIndex != 0 || revSnap.CorrectAnswer != "Yes" {
		t.Fatalf("unexpected revealed QuestionSnapshot: %+v", revSnap)
	}

	// 4. QUESTION_REVEAL -> LEADERBOARD.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhaseLeaderboard})
	lbSync := drainLatestState(playerConn, PhaseLeaderboard)
	if len(lbSync.Leaderboard) != 1 || lbSync.Leaderboard[0].Score != 1000 {
		t.Fatalf("unexpected leaderboard in LEADERBOARD phase: %+v", lbSync.Leaderboard)
	}

	// 5. LEADERBOARD -> PODIUM.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhasePodium})
	podiumSync := drainLatestState(playerConn, PhasePodium)
	if podiumSync.PodiumStats == nil || podiumSync.PodiumStats.TotalQuestionsPlayed != 1 {
		t.Fatalf("unexpected podium stats: %+v", podiumSync.PodiumStats)
	}

	// 6. Verify number QuestionSnapshot after revealing Q1.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1})
	drainLatestState(playerConn, PhaseQuestionActive)
	room.SendInbound(InboundMsg{PlayerID: p.ID, IsHost: false, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "42.5"})
	drainLatestState(playerConn, PhaseQuestionReveal)
	numSnap, err := room.QuestionSnapshot(ctx, 1)
	if err != nil {
		t.Fatalf("QuestionSnapshot(1): %v", err)
	}
	if numSnap.CorrectAnswer != "42" || numSnap.Tolerance != 1 || numSnap.CorrectIndex != -1 {
		t.Fatalf("unexpected number QuestionSnapshot: %+v", numSnap)
	}
}

func TestCalculateScoreBoundsAndEdgeCases(t *testing.T) {
	tests := []struct {
		name      string
		mode      string
		elapsed   time.Duration
		duration  time.Duration
		newStreak int
		want      int
	}{
		{"standard ignores elapsed", "standard", 19 * time.Second, 20 * time.Second, 1, 1000},
		{"standard negative elapsed", "standard", -5 * time.Second, 20 * time.Second, 1, 1000},
		{"standard zero duration", "standard", 5 * time.Second, 0, 1, 1000},
		{"unknown mode uses standard base", "custom", 20 * time.Second, 20 * time.Second, 2, 1100},
		{"speed negative elapsed clamps to 1000", "speed", -3 * time.Second, 20 * time.Second, 1, 1000},
		{"speed instant", "speed", 0, 20 * time.Second, 1, 1000},
		{"speed quarter duration", "speed", 5 * time.Second, 20 * time.Second, 1, 875},
		{"speed half duration", "speed", 10 * time.Second, 20 * time.Second, 1, 750},
		{"speed one third rounds", "speed", 10 * time.Second, 30 * time.Second, 1, 833},
		{"speed two thirds rounds", "speed", 20 * time.Second, 30 * time.Second, 1, 667},
		{"speed at deadline", "speed", 20 * time.Second, 20 * time.Second, 1, 500},
		{"speed past deadline clamps to 500", "speed", 45 * time.Second, 20 * time.Second, 1, 500},
		{"speed zero duration falls back to 1000", "speed", 10 * time.Second, 0, 1, 1000},
		{"speed negative duration falls back to 1000", "speed", 10 * time.Second, -10 * time.Second, 1, 1000},
		{"streak zero has no bonus", "standard", 0, 20 * time.Second, 0, 1000},
		{"streak negative has no bonus", "standard", 0, 20 * time.Second, -3, 1000},
		{"streak 2 adds 100", "standard", 0, 20 * time.Second, 2, 1100},
		{"streak 5 adds 400", "standard", 0, 20 * time.Second, 5, 1400},
		{"streak 6 reaches cap 500", "standard", 0, 20 * time.Second, 6, 1500},
		{"streak 7 stays capped at 500", "standard", 0, 20 * time.Second, 7, 1500},
		{"streak 100 stays capped at 500", "standard", 0, 20 * time.Second, 100, 1500},
		{"streak MaxInt/100+2 avoids overflow", "standard", 0, 20 * time.Second, math.MaxInt/100 + 2, 1500},
		{"streak MaxInt avoids overflow", "standard", 0, 20 * time.Second, math.MaxInt, 1500},
		{"streak MinInt has no bonus", "standard", 0, 20 * time.Second, math.MinInt, 1000},
		{"speed MaxInt64 elapsed clamps to 500", "speed", time.Duration(math.MaxInt64), time.Nanosecond, 1, 500},
		{"speed MaxInt64 duration stays finite", "speed", time.Nanosecond, time.Duration(math.MaxInt64), 1, 1000},
		{"speed plus capped streak", "speed", 20 * time.Second, 20 * time.Second, 9, 1000},
		{"speed mid plus streak 3", "speed", 10 * time.Second, 20 * time.Second, 3, 950},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := CalculateScore(tc.mode, tc.elapsed, tc.duration, tc.newStreak); got != tc.want {
				t.Errorf("CalculateScore(%q, %v, %v, %d) = %d, want %d", tc.mode, tc.elapsed, tc.duration, tc.newStreak, got, tc.want)
			}
		})
	}
}

func TestApplyPointsMultiplier(t *testing.T) {
	tests := []struct {
		pts  int
		mult float64
		want int
	}{
		{1000, 0, 1000},
		{1000, -2, 1000},
		{1000, 1, 1000},
		{1000, 2, 2000},
		{750, 1.5, 1125},
		{833, 1.5, 1250},
		{1000, 0.5, 500},
	}
	for _, tc := range tests {
		if got := applyPointsMultiplier(tc.pts, tc.mult); got != tc.want {
			t.Errorf("applyPointsMultiplier(%d, %v) = %d, want %d", tc.pts, tc.mult, got, tc.want)
		}
	}
}

func TestIsOpenAnswerCorrectEdgeCases(t *testing.T) {
	t.Run("empty input and empty accepted answers", func(t *testing.T) {
		q := sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"*"}}
		if IsOpenAnswerCorrect(q, "") || IsOpenAnswerCorrect(q, "   \t\n  ") {
			t.Fatal("empty or whitespace input must fail even with wildcard")
		}
		if IsOpenAnswerCorrect(q, "!!! ??? ...") {
			t.Fatal("punctuation-only input normalizing to empty must fail even with wildcard")
		}
		if IsOpenAnswerCorrect(q, "\u0301\u200b\u00ad") {
			t.Fatal("diacritic/invisible-only input normalizing to empty must fail even with wildcard")
		}
		empty := sheets.QuestionSpec{Type: sheets.QuestionTypeText}
		if IsOpenAnswerCorrect(empty, "anything") {
			t.Fatal("empty AcceptedAnswers must return false")
		}
	})

	t.Run("wildcard matches non-empty normalized text", func(t *testing.T) {
		q := sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{" * "}}
		if !IsOpenAnswerCorrect(q, "any answer 123") {
			t.Fatal("expected wildcard to accept non-empty normalized text")
		}
	})

	t.Run("numeric edge cases", func(t *testing.T) {
		negTol := sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"10"}, Tolerance: -5}
		if !IsOpenAnswerCorrect(negTol, "10") || IsOpenAnswerCorrect(negTol, "10.1") {
			t.Fatal("negative tolerance must clamp to 0")
		}

		nanTol := sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"10"}, Tolerance: math.NaN()}
		if !IsOpenAnswerCorrect(nanTol, "10") || IsOpenAnswerCorrect(nanTol, "10.01") {
			t.Fatal("NaN tolerance must clamp to 0")
		}

		posInfTol := sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"10"}, Tolerance: math.Inf(1)}
		if !IsOpenAnswerCorrect(posInfTol, "10") || IsOpenAnswerCorrect(posInfTol, "999999") {
			t.Fatal("+Inf tolerance must clamp to 0")
		}

		negInfTol := sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"10"}, Tolerance: math.Inf(-1)}
		if !IsOpenAnswerCorrect(negInfTol, "10") || IsOpenAnswerCorrect(negInfTol, "10.01") {
			t.Fatal("-Inf tolerance must clamp to 0")
		}

		extremeDiff := sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"-1e308"}, Tolerance: 1}
		if IsOpenAnswerCorrect(extremeDiff, "1e308") {
			t.Fatal("overflowing float subtraction must return false")
		}

		skipBad := sheets.QuestionSpec{
			Type:            sheets.QuestionTypeNumber,
			AcceptedAnswers: []string{"not-a-number", "\u221212.5"},
			Tolerance:       0.5,
		}
		if !IsOpenAnswerCorrect(skipBad, "-12") || !IsOpenAnswerCorrect(skipBad, "\u221213") {
			t.Fatal("expected valid target after unparseable entry to match within tolerance")
		}
		if IsOpenAnswerCorrect(skipBad, "-13.1") {
			t.Fatal("expected value outside tolerance to fail")
		}
		if IsOpenAnswerCorrect(skipBad, "NaN") {
			t.Fatal("expected non-numeric/NaN input to fail")
		}

		onlyBad := sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"oops"}}
		if IsOpenAnswerCorrect(onlyBad, "10") {
			t.Fatal("expected all-unparseable targets to return false")
		}
	})

	t.Run("multiple text answers fallback", func(t *testing.T) {
		q := sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"Alpha", "Βeta", "Γαμμα"}}
		if !IsOpenAnswerCorrect(q, "γαμμα") {
			t.Fatal("expected non-first Greek accepted answer to match")
		}
		if IsOpenAnswerCorrect(q, "delta") {
			t.Fatal("expected unmatched text answer to fail")
		}
	})
}

func TestNormalizeAnswerText(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   \t\n ", ""},
		{"!!!---???", ""},
		{"  Hello,   WORLD!!  ", "hello world"},
		{"Cœur d'Æther & Straße", "coeur d aether strasse"},
		{"e\u0301cole", "ecole"},
		{"pa\u200bris\u00ad", "paris"},
		{"Room #42 — Floor 3!", "room 42 floor 3"},
	}
	for _, tc := range tests {
		if got := normalizeAnswerText(tc.in); got != tc.want {
			t.Errorf("normalizeAnswerText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFoldAccentCoverage(t *testing.T) {
	groups := []struct {
		want  rune
		runes string
	}{
		{'a', "àáâãäåāăą"},
		{'c', "çćĉċč"},
		{'d', "ďđ"},
		{'e', "èéêëēĕėęě"},
		{'g', "ğĝġģ"},
		{'i', "ìíîïĩīĭįı"},
		{'l', "ł"},
		{'n', "ñńņň"},
		{'o', "òóôõöøōŏő"},
		{'r', "ŕŗř"},
		{'s', "śŝşš"},
		{'t', "ţťŧ"},
		{'u', "ùúûüũūŭůűų"},
		{'y', "ýÿŷ"},
		{'z', "źżž"},
	}
	for _, g := range groups {
		for _, r := range g.runes {
			if got := foldAccent(r); got != g.want {
				t.Errorf("foldAccent(%q) = %q, want %q", r, got, g.want)
			}
		}
	}
	for _, r := range []rune{'a', 'z', '0', 'Ω', 'ж', '日'} {
		if got := foldAccent(r); got != r {
			t.Errorf("foldAccent(%q) = %q, want unchanged %q", r, got, r)
		}
	}
}
