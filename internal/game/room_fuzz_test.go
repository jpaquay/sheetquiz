package game

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func FuzzSanitizeNickname(f *testing.F) {
	seeds := []string{
		"",
		"   \t\n  ",
		"Alice",
		"  Alice   Bob  ",
		"A\u202eB\u200bC\ufeffD",
		"\x00\x01\x07\x1fHello\x7fWorld",
		strings.Repeat("é", 40),
		strings.Repeat("🎯", 30),
		"=CMD|' /C calc'!A0",
		"+1-2@SUM(A1:A2)",
		"<script>alert(1)</script>",
		"Valid\r\nNickname\tHere",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, raw string) {
		got := sanitizeNickname(raw)
		if utf8.RuneCountInString(got) > maxNicknameRunes {
			t.Fatalf("sanitizeNickname(%q) returned %d runes > max %d", raw, utf8.RuneCountInString(got), maxNicknameRunes)
		}
		if got != strings.TrimSpace(got) {
			t.Fatalf("sanitizeNickname(%q) has leading/trailing whitespace: %q", raw, got)
		}
		if strings.Contains(got, "  ") {
			t.Fatalf("sanitizeNickname(%q) contains consecutive spaces: %q", raw, got)
		}
		for _, r := range got {
			if unicode.Is(unicode.Cf, r) {
				t.Fatalf("sanitizeNickname(%q) leaked format rune %U in %q", raw, r, got)
			}
			if unicode.IsControl(r) {
				t.Fatalf("sanitizeNickname(%q) leaked control rune %U in %q", raw, r, got)
			}
		}
	})
}

func FuzzRoomJoinAndAnswer(f *testing.F) {
	f.Add("Alice", 0, 1, "Paris")
	f.Add("  \u202eBob\u200b  ", 1, -1, "42,5")
	f.Add("=HYPERLINK(\"http://evil\")", 2, 99, strings.Repeat("x", 200))
	f.Add("", -5, 0, "   ")
	f.Add("🎯Player\x00Name", 1, 0, "Éléphant\u0301 Œuvre")
	f.Add("Alice", 71, 99, strings.Repeat("x", 200))

	f.Fuzz(func(t *testing.T, rawName string, qIdx int, choice int, answerText string) {
		quiz := &sheets.QuizSpec{
			SheetID:        "fuzz-sheet",
			Title:          "Fuzz Quiz",
			DefaultTimeSec: 30,
			ScoringMode:    "speed",
			Questions: []sheets.QuestionSpec{
				{
					Index:        0,
					Type:         sheets.QuestionTypeMCQ,
					Prompt:       "Capital of France?",
					Options:      []string{"Lyon", "Paris", "Marseille"},
					CorrectIndex: 1,
					Explanation:  "Paris is the capital of France.",
					TimeSec:      30,
				},
				{
					Index:           1,
					Type:            sheets.QuestionTypeText,
					Prompt:          "Name a French city",
					CorrectIndex:    -1,
					AcceptedAnswers: []string{"Paris", "Éléphant"},
					CorrectAnswer:   "Paris",
					Explanation:     "Paris is accepted.",
					TimeSec:         30,
				},
				{
					Index:           2,
					Type:            sheets.QuestionTypeNumber,
					Prompt:          "What is 42.5?",
					CorrectIndex:    -1,
					AcceptedAnswers: []string{"42.5"},
					CorrectAnswer:   "42.5",
					Tolerance:       0.5,
					Explanation:     "42.5 +- 0.5",
					TimeSec:         30,
				},
			},
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		room := NewRoom("FUZZ", quiz)
		room.Start(ctx)
		defer room.Stop()

		// Directly fuzz open-answer evaluation as well.
		_ = IsOpenAnswerCorrect(quiz.Questions[1], answerText)
		_ = IsOpenAnswerCorrect(quiz.Questions[2], answerText)

		p, err := room.JoinPlayer(ctx, rawName)
		if err != nil {
			if sanitizeNickname(rawName) != "" {
				t.Fatalf("JoinPlayer(%q) unexpected error: %v", rawName, err)
			}
			return
		}
		if utf8.RuneCountInString(p.Name) == 0 || utf8.RuneCountInString(p.Name) > maxNicknameRunes {
			t.Fatalf("joined player name %q out of bounds", p.Name)
		}

		// Register host + player with buffered channels so room never drops frames.
		hostConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
		playerConn := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
		room.Register(hostConn)
		room.Register(playerConn)

		// Move into an active question (choose based on fuzz input mod len(Questions)).
		targetQ := qIdx
		if targetQ < 0 {
			targetQ = -targetQ
		}
		targetQ = targetQ % len(quiz.Questions)
		room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: targetQ})

		// Wait until player receives QUESTION_ACTIVE STATE_SYNC and verify anti-spoiler invariants.
		deadline := time.After(500 * time.Millisecond)
		sawActive := false
		for !sawActive {
			select {
			case raw, ok := <-playerConn.SendCh:
				if !ok {
					t.Fatalf("player channel closed unexpectedly")
				}
				var syncMsg StateSyncMsg
				if err := json.Unmarshal(raw, &syncMsg); err == nil && syncMsg.Type == "STATE_SYNC" {
					if syncMsg.Phase == PhaseQuestionActive {
						assertNoActiveSpoilers(t, syncMsg, map[string]struct{}{p.ID: {}})
						sawActive = true
					}
				}
			case <-deadline:
				t.Fatalf("timed out waiting for QUESTION_ACTIVE")
			}
		}

		// Submit fuzzed answer payload.
		room.SendInbound(InboundMsg{
			PlayerID:      p.ID,
			Type:          "PLAYER_ANSWER",
			QuestionIndex: qIdx,
			Choice:        choice,
			Text:          answerText,
		})

		// Verify we get an ANSWER_ACK without panicking and bounded text length.
		ackDeadline := time.After(500 * time.Millisecond)
		for {
			select {
			case raw, ok := <-playerConn.SendCh:
				if !ok {
					return
				}
				var probe struct {
					Type string `json:"type"`
				}
				if err := json.Unmarshal(raw, &probe); err != nil {
					continue
				}
				switch probe.Type {
				case "STATE_SYNC":
					var syncMsg StateSyncMsg
					if err := json.Unmarshal(raw, &syncMsg); err == nil && syncMsg.Phase == PhaseQuestionActive {
						assertNoActiveSpoilers(t, syncMsg, map[string]struct{}{p.ID: {}})
					}
				case "ANSWER_ACK":
					var ack AnswerAckMsg
					if err := json.Unmarshal(raw, &ack); err != nil {
						t.Fatalf("unmarshal ANSWER_ACK: %v", err)
					}
					if utf8.RuneCountInString(ack.Text) > 120 {
						t.Fatalf("ANSWER_ACK text exceeded 120 runes: %d", utf8.RuneCountInString(ack.Text))
					}
					return
				}
			case <-ackDeadline:
				t.Fatalf("timed out waiting for ANSWER_ACK")
			}
		}
	})
}

func assertNoActiveSpoilers(t testing.TB, syncMsg StateSyncMsg, secretPlayerIDs map[string]struct{}) {
	t.Helper()
	if syncMsg.Phase != PhaseQuestionActive {
		return
	}
	if syncMsg.Question == nil {
		t.Errorf("STATE_SYNC during QUESTION_ACTIVE missing question payload")
		return
	}
	if syncMsg.Question.CorrectIndex != nil {
		t.Errorf("SPOILER: correct_index leaked during QUESTION_ACTIVE: %d", *syncMsg.Question.CorrectIndex)
	}
	if syncMsg.Question.CorrectAnswer != "" {
		t.Errorf("SPOILER: correct_answer leaked during QUESTION_ACTIVE: %q", syncMsg.Question.CorrectAnswer)
	}
	if syncMsg.Question.Explanation != "" {
		t.Errorf("SPOILER: explanation leaked during QUESTION_ACTIVE: %q", syncMsg.Question.Explanation)
	}
	if len(syncMsg.Counts) != 0 {
		t.Errorf("SPOILER: option counts leaked during QUESTION_ACTIVE: %v", syncMsg.Counts)
	}
	if len(syncMsg.OpenAnswers) != 0 {
		t.Errorf("SPOILER: open_answers leaked during QUESTION_ACTIVE: %v", syncMsg.OpenAnswers)
	}
	if len(syncMsg.Leaderboard) != 0 {
		t.Errorf("SPOILER: leaderboard leaked during QUESTION_ACTIVE: %d entries", len(syncMsg.Leaderboard))
	}
	for _, pl := range syncMsg.Players {
		if pl.LastDelta != 0 {
			t.Errorf("SPOILER: player %q last_delta=%d leaked during QUESTION_ACTIVE", pl.Name, pl.LastDelta)
		}
		if pl.RankDelta != 0 {
			t.Errorf("SPOILER: player %q rank_delta=%d leaked during QUESTION_ACTIVE", pl.Name, pl.RankDelta)
		}
		if _, leakedSecret := secretPlayerIDs[pl.ID]; leakedSecret {
			t.Errorf("SECURITY: internal player ID %q leaked in public players list", pl.ID)
		}
	}
	if syncMsg.Self != nil {
		if syncMsg.Self.LastDelta != 0 {
			t.Errorf("SPOILER: self.last_delta=%d leaked during QUESTION_ACTIVE", syncMsg.Self.LastDelta)
		}
		if syncMsg.Self.RankDelta != 0 {
			t.Errorf("SPOILER: self.rank_delta=%d leaked during QUESTION_ACTIVE", syncMsg.Self.RankDelta)
		}
	}
}

// TestRoomConcurrentStressAndAntiSpoiler hammers a single Room actor with concurrent players,
// host controls, snapshot queries, and reconnects under -race, asserting zero panics,
// zero data races, and strict anti-spoiler isolation before reveal.
func TestRoomConcurrentStressAndAntiSpoiler(t *testing.T) {
	quiz := &sheets.QuizSpec{
		SheetID:        "stress-sheet",
		Title:          "Concurrency Stress Quiz",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "MCQ 1",
				Options:      []string{"A", "B", "C", "D"},
				CorrectIndex: 2,
				Explanation:  "Secret explanation 1",
				TimeSec:      20,
			},
			{
				Index:           1,
				Type:            sheets.QuestionTypeText,
				Prompt:          "Open Text 2",
				CorrectIndex:    -1,
				AcceptedAnswers: []string{"Go", "Golang"},
				CorrectAnswer:   "Go",
				Explanation:     "Secret explanation 2",
				TimeSec:         20,
			},
			{
				Index:           2,
				Type:            sheets.QuestionTypeNumber,
				Prompt:          "Open Number 3",
				CorrectIndex:    -1,
				AcceptedAnswers: []string{"3.14"},
				CorrectAnswer:   "3.14",
				Tolerance:       0.05,
				Explanation:     "Secret explanation 3",
				TimeSec:         20,
			},
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	hub := NewHub(30*time.Minute, time.Minute)
	defer hub.Close()

	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	hostConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 128)}
	if !room.Register(hostConn) {
		t.Fatalf("failed to register host")
	}

	const numPlayers = 32
	var (
		secretIDsMu sync.RWMutex
		secretIDs   = make(map[string]struct{}, numPlayers)
		playersMu   sync.Mutex
		joined      = make([]PlayerState, 0, numPlayers)
		spoilerErrs atomic.Int32
		activeSeen  atomic.Int64
	)

	// Drain host frames in the background so host connection is never evicted,
	// and assert anti-spoiler invariants on host active frames as well.
	var hostWg sync.WaitGroup
	hostWg.Add(1)
	go func() {
		defer hostWg.Done()
		for raw := range hostConn.SendCh {
			var syncMsg StateSyncMsg
			if err := json.Unmarshal(raw, &syncMsg); err == nil && syncMsg.Type == "STATE_SYNC" && syncMsg.Phase == PhaseQuestionActive {
				activeSeen.Add(1)
				if syncMsg.Question != nil && (syncMsg.Question.CorrectIndex != nil || syncMsg.Question.CorrectAnswer != "" || syncMsg.Question.Explanation != "") {
					spoilerErrs.Add(1)
					t.Errorf("SPOILER in host active STATE_SYNC question: %+v", syncMsg.Question)
				}
				if syncMsg.QuestionStats != nil || syncMsg.PodiumStats != nil {
					spoilerErrs.Add(1)
					t.Errorf("SPOILER in host active STATE_SYNC stats: q=%+v p=%+v", syncMsg.QuestionStats, syncMsg.PodiumStats)
				}
			}
		}
	}()

	// Phase 1: Concurrent player joins (including duplicate & dirty nicknames).
	var joinWg sync.WaitGroup
	for i := 0; i < numPlayers; i++ {
		joinWg.Add(1)
		go func(idx int) {
			defer joinWg.Done()
			name := fmt.Sprintf("  Player_%d\u200b ", idx%8) // deliberate duplicates + Cf rune
			p, jerr := room.JoinPlayer(ctx, name)
			if jerr != nil {
				t.Errorf("JoinPlayer(%d): %v", idx, jerr)
				return
			}
			secretIDsMu.Lock()
			secretIDs[p.ID] = struct{}{}
			secretIDsMu.Unlock()

			playersMu.Lock()
			joined = append(joined, p)
			playersMu.Unlock()
		}(i)
	}
	joinWg.Wait()

	if len(joined) != numPlayers {
		t.Fatalf("expected %d joined players, got %d", numPlayers, len(joined))
	}

	// Verify case-insensitive uniqueness of sanitized nicknames.
	seenNames := make(map[string]struct{}, len(joined))
	for _, p := range joined {
		low := strings.ToLower(p.Name)
		if _, dup := seenNames[low]; dup {
			t.Fatalf("duplicate nickname assigned: %q", p.Name)
		}
		seenNames[low] = struct{}{}
	}

	// Phase 2: Concurrent player connections, answers, reconnects, and anti-spoiler frame checks.
	stopReaders := make(chan struct{})
	var stressWg sync.WaitGroup

	// Snapshot & Info concurrent reader goroutines.
	for rIdx := 0; rIdx < 4; rIdx++ {
		stressWg.Add(1)
		go func() {
			defer stressWg.Done()
			for i := 0; i < 40; i++ {
				if _, err := room.Info(ctx); err != nil {
					return
				}
				for q := 0; q < len(quiz.Questions); q++ {
					snap, err := room.QuestionSnapshot(ctx, q)
					if err != nil {
						return
					}
					if !snap.Revealed {
						if snap.CorrectIndex != -1 || snap.CorrectAnswer != "" {
							spoilerErrs.Add(1)
							t.Errorf("SPOILER in QuestionSnapshot(%d): revealed=false but correctIndex=%d correctAnswer=%q",
								q, snap.CorrectIndex, snap.CorrectAnswer)
						}
					}
				}
			}
		}()
	}

	// Player worker goroutines.
	var registeredWg sync.WaitGroup
	registeredWg.Add(len(joined))
	for i, p := range joined {
		stressWg.Add(1)
		go func(idx int, pl PlayerState) {
			defer stressWg.Done()
			conn := &ClientConn{ID: pl.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
			room.Register(conn)
			registeredWg.Done()

			readerDone := make(chan struct{})
			go func(ch chan []byte) {
				defer close(readerDone)
				for {
					select {
					case raw, ok := <-ch:
						if !ok {
							return
						}
						var syncMsg StateSyncMsg
						if err := json.Unmarshal(raw, &syncMsg); err == nil && syncMsg.Type == "STATE_SYNC" {
							if syncMsg.Phase == PhaseQuestionActive {
								activeSeen.Add(1)
								secretIDsMu.RLock()
								// Copy keys check inline under read lock.
								if syncMsg.Question != nil && (syncMsg.Question.CorrectIndex != nil || syncMsg.Question.CorrectAnswer != "" || syncMsg.Question.Explanation != "") {
									spoilerErrs.Add(1)
									t.Errorf("SPOILER in active STATE_SYNC question: %+v", syncMsg.Question)
								}
								if len(syncMsg.Counts) != 0 || len(syncMsg.OpenAnswers) != 0 || len(syncMsg.Leaderboard) != 0 {
									spoilerErrs.Add(1)
									t.Errorf("SPOILER in active STATE_SYNC aggregates: counts=%v open=%v lb=%d",
										syncMsg.Counts, syncMsg.OpenAnswers, len(syncMsg.Leaderboard))
								}
								for _, entry := range syncMsg.Players {
									if entry.LastDelta != 0 || entry.RankDelta != 0 {
										spoilerErrs.Add(1)
										t.Errorf("SPOILER in active STATE_SYNC player delta: %+v", entry)
									}
									if _, leaked := secretIDs[entry.ID]; leaked {
										spoilerErrs.Add(1)
										t.Errorf("SECURITY: leaked internal player ID %q", entry.ID)
									}
								}
								if syncMsg.Self != nil && (syncMsg.Self.LastDelta != 0 || syncMsg.Self.RankDelta != 0) {
									spoilerErrs.Add(1)
									t.Errorf("SPOILER in active STATE_SYNC self delta: %+v", syncMsg.Self)
								}
								secretIDsMu.RUnlock()
							}
						}
					case <-stopReaders:
						return
					}
				}
			}(conn.SendCh)

			// Submit answers across questions, including invalid choices & duplicate submits.
			for round := 0; round < 3; round++ {
				room.SendInbound(InboundMsg{
					PlayerID:      pl.ID,
					Type:          "PLAYER_ANSWER",
					QuestionIndex: round,
					Choice:        idx % 5, // includes out-of-range 4
					Text:          []string{"Go", "3,14", "wrong", "", strings.Repeat("a", 150)}[idx%5],
				})
				// Attempt duplicate submission immediately.
				room.SendInbound(InboundMsg{
					PlayerID:      pl.ID,
					Type:          "PLAYER_ANSWER",
					QuestionIndex: round,
					Choice:        2,
					Text:          "Golang",
				})
				time.Sleep(2 * time.Millisecond)
			}

			// Simulate a mid-game reconnect for every 4th player.
			if idx%4 == 0 {
				room.Unregister(conn)
				reconn := &ClientConn{ID: pl.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
				room.Register(reconn)
				go func(ch chan []byte) {
					for {
						select {
						case _, ok := <-ch:
							if !ok {
								return
							}
						case <-stopReaders:
							return
						}
					}
				}(reconn.SendCh)
			}
			<-readerDone
		}(i, p)
	}

	// Host controller goroutine stepping through active rounds, pause/resume, extend, lock, and reveal.
	stressWg.Add(1)
	go func() {
		defer stressWg.Done()
		registeredWg.Wait()
		lockTrue := true
		lockFalse := false
		for q := 0; q < len(quiz.Questions); q++ {
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: q})
			time.Sleep(5 * time.Millisecond)
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 5})
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK", Locked: &lockTrue})
			time.Sleep(5 * time.Millisecond)
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}) // -> reveal
			time.Sleep(3 * time.Millisecond)
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK", Locked: &lockFalse})
		}
		room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhasePodium})
		time.Sleep(5 * time.Millisecond)
		close(stopReaders)
	}()

	stressWg.Wait()

	if spoilerErrs.Load() > 0 {
		t.Fatalf("detected %d anti-spoiler or ID-leak violations", spoilerErrs.Load())
	}
	if activeSeen.Load() == 0 {
		t.Fatalf("expected to observe at least one QUESTION_ACTIVE STATE_SYNC frame during stress test")
	}

	room.Stop()
	hostWg.Wait()
}
