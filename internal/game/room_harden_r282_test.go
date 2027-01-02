package game

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func makeR282Quiz(scoringMode string) *sheets.QuizSpec {
	return &sheets.QuizSpec{
		Title:       "R282 Quiz",
		Lang:        "en",
		ScoringMode: scoringMode,
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question zero?",
				Options:      []string{"A0", "B0", "C0"},
				CorrectIndex: 0,
				Explanation:  "Because A0",
				TimeSec:      30,
			},
			{
				Index:        1,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question one?",
				Options:      []string{"A1", "B1", "C1"},
				CorrectIndex: 1,
				Explanation:  "Because B1",
				TimeSec:      30,
			},
			{
				Index:         2,
				Type:          sheets.QuestionTypeText,
				Practice:      true,
				Prompt:        "Warmup?",
				CorrectAnswer: "ok",
				AcceptedAnswers: []string{
					"ok",
				},
				TimeSec: 30,
			},
		},
	}
}

func r282ClientConn(id string, isHost bool, buf int) *ClientConn {
	return &ClientConn{
		ID:     id,
		IsHost: isHost,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, buf),
	}
}

func r282DrainLastFrame(t *testing.T, ch <-chan []byte) []byte {
	t.Helper()
	var last []byte
	for {
		select {
		case f, ok := <-ch:
			if !ok {
				return last
			}
			last = f
		default:
			return last
		}
	}
}

func TestRoomHardenR282JoinCookieMismatchOfflineTieBreakAndUTF8Dedup(t *testing.T) {
	r := NewRoom("R282A1", makeR282Quiz("standard"))

	// Cookie reclaim with mismatched non-empty nickname creates a new player when unlocked
	// and returns ErrRoomLocked when locked.
	orig, reclaimed, err := r.handleJoinWithCookie("Player Alpha", "")
	if err != nil || reclaimed {
		t.Fatalf("initial join failed: reclaimed=%v err=%v", reclaimed, err)
	}
	r.Locked = true
	if _, _, err := r.handleJoinWithCookie("Other Name", orig.ID); !errors.Is(err, ErrRoomLocked) {
		t.Fatalf("expected ErrRoomLocked for cookie+mismatched name while locked, got %v", err)
	}
	r.Locked = false
	other, reclaimed, err := r.handleJoinWithCookie("Other Name", orig.ID)
	if err != nil || reclaimed || other.ID == orig.ID {
		t.Fatalf("expected distinct new player for mismatched cookie name: other=%+v reclaimed=%v err=%v", other, reclaimed, err)
	}

	// Never-connected offline player must NOT be reclaimed by nickname.
	never, _, err := r.handleJoinWithCookie("Solo User", "")
	if err != nil {
		t.Fatalf("join Solo User: %v", err)
	}
	dupNever, reclaimed, err := r.handleJoinWithCookie("solo user", "")
	if err != nil || reclaimed || dupNever.ID == never.ID {
		t.Fatalf("never-connected player should not be reclaimed: dup=%+v reclaimed=%v err=%v", dupNever, reclaimed, err)
	}

	// Offline reclaim precedence: exact case-insensitive match beats accent-folded match even with lower score.
	r2 := NewRoom("R282A2", makeR282Quiz("standard"))
	folded, _, _ := r2.handleJoinWithCookie("Caf\u00e9", "")
	exactLow, _, _ := r2.handleJoinWithCookie("Cafe", "")
	exactHigh, _, _ := r2.handleJoinWithCookie("CAFE", "")
	r2.Players[folded.ID].HasEverConnected = true
	r2.Players[folded.ID].Connected = false
	r2.Players[folded.ID].Score = 5000
	r2.Players[exactLow.ID].HasEverConnected = true
	r2.Players[exactLow.ID].Connected = false
	r2.Players[exactLow.ID].Score = 100
	r2.Players[exactHigh.ID].HasEverConnected = true
	r2.Players[exactHigh.ID].Connected = false
	r2.Players[exactHigh.ID].Score = 200
	r2.Players[exactHigh.ID].Name = "Cafe" // force exact case tie with exactLow

	gotReclaim, reclaimed, err := r2.handleJoinWithCookie("cafe", "")
	if err != nil || !reclaimed || gotReclaim.ID != exactHigh.ID {
		t.Fatalf("expected exactHigh reclaim (%s), got id=%s reclaimed=%v err=%v", exactHigh.ID, gotReclaim.ID, reclaimed, err)
	}

	// Tie on score and name breaks by PublicID ascending.
	r2.Players[exactLow.ID].Score = 200
	r2.Players[exactLow.ID].Name = "Cafe"
	gotTie, reclaimed, err := r2.handleJoinWithCookie("cafe", "")
	if err != nil || !reclaimed || gotTie.ID != exactLow.ID {
		t.Fatalf("expected PublicID tie-break (%s), got id=%s reclaimed=%v err=%v", exactLow.ID, gotTie.ID, reclaimed, err)
	}

	// sanitizeNickname strips Cf, controls, invalid UTF-8, normalizes Zl/Zp, and returns "" if empty.
	if got := sanitizeNickname("\x80\u202e\u200b\x00\u2028"); got != "" {
		t.Fatalf("expected empty sanitized nickname, got %q", got)
	}
	if got := sanitizeNickname("\x80A\u202e\u2028B\u2029C\x07"); got != "A B C" {
		t.Fatalf("unexpected sanitized nickname: %q", got)
	}

	// Multibyte UTF-8 deduplication up to #11 preserves valid UTF-8 and <= maxNicknameRunes.
	r3 := NewRoom("R282A3", makeR282Quiz("standard"))
	longName := strings.Repeat("\u00e9", maxNicknameRunes)
	seen := make(map[string]struct{}, 12)
	for i := range 12 {
		p, err := r3.handleJoin(longName)
		if err != nil {
			t.Fatalf("join %d failed: %v", i, err)
		}
		if !utf8.ValidString(p.Name) || utf8.RuneCountInString(p.Name) > maxNicknameRunes {
			t.Fatalf("invalid deduped name at %d: %q (runes=%d)", i, p.Name, utf8.RuneCountInString(p.Name))
		}
		key := strings.ToLower(p.Name)
		if _, dup := seen[key]; dup {
			t.Fatalf("duplicate name emitted at %d: %q", i, p.Name)
		}
		seen[key] = struct{}{}
	}
}

func TestRoomHardenR282StartTimerHostConfigPracticeAndOverrideGuards(t *testing.T) {
	r := NewRoom("R282B1", makeR282Quiz("standard"))
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	r.activeTimer = timer

	// HOST_CONFIG clamps practiceCount to [0, 2] in lobby with no answers.
	neg := -3
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_CONFIG", PracticeCount: &neg}, timer)
	if r.PracticeCount != 0 {
		t.Fatalf("expected clamped practiceCount 0, got %d", r.PracticeCount)
	}
	over := 5
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_CONFIG", PracticeCount: &over, Lang: "en"}, timer)
	if r.PracticeCount != 2 {
		t.Fatalf("expected clamped practiceCount 2, got %d", r.PracticeCount)
	}

	// Reset practiceCount to 0 and enable WaitForRead before starting.
	zero := 0
	waitTrue := true
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_CONFIG", PracticeCount: &zero, WaitForRead: &waitTrue}, timer)
	if !r.WaitForRead || r.PracticeCount != 0 {
		t.Fatalf("unexpected room config: wait=%v practice=%d", r.WaitForRead, r.PracticeCount)
	}

	// HOST_LOCK explicit true, explicit false, and nil toggle.
	tVal, fVal := true, false
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK", Locked: &tVal}, timer)
	if !r.Locked {
		t.Fatal("expected room locked")
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK", Locked: &fVal}, timer)
	if r.Locked {
		t.Fatal("expected room unlocked")
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}, timer)
	if !r.Locked {
		t.Fatal("expected nil Locked to toggle true")
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}, timer)
	if r.Locked {
		t.Fatal("expected nil Locked to toggle false")
	}

	p1, _ := r.handleJoin("Player One")
	p2, _ := r.handleJoin("Player Two")
	r.handleRegister(r282ClientConn(p1.ID, false, 16))
	r.handleRegister(r282ClientConn(p2.ID, false, 16))

	// Invalid HOST_PHASE ignored.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhaseQuestionActive}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: Phase("BOGUS")}, timer)
	if r.Phase != PhaseLobby {
		t.Fatalf("expected invalid HOST_PHASE ignored, got %s", r.Phase)
	}

	// Start Q0 in reading mode; HOST_START_TIMER with wrong ExpectedQuestionIndex ignored.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	if r.Phase != PhaseQuestionActive || !r.Reading {
		t.Fatalf("expected reading active on Q0, got phase=%s reading=%v", r.Phase, r.Reading)
	}
	wrongIdx := 1
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &wrongIdx}, timer)
	if !r.Reading {
		t.Fatal("wrong ExpectedQuestionIndex must not start timer")
	}

	// Moving unanswered active Q0 back to Lobby releases status to QuestionUnplayed.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhaseLobby}, timer)
	if r.Phase != PhaseLobby || r.QuestionStatuses[0] != QuestionUnplayed {
		t.Fatalf("expected Q0 released to unplayed, got phase=%s status=%s", r.Phase, r.QuestionStatuses[0])
	}

	// HOST_CONFIG practiceCount ignored once room left lobby or has answers.
	one := 1
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_CONFIG", PracticeCount: &one}, timer)
	if r.PracticeCount != 0 {
		t.Fatalf("practiceCount must be ignored outside lobby, got %d", r.PracticeCount)
	}

	// Matching ExpectedQuestionIndex starts timer and clears Reading.
	rightIdx := 0
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &rightIdx}, timer)
	if r.Reading {
		t.Fatal("matching ExpectedQuestionIndex should start timer")
	}
	// Repeat HOST_START_TIMER while not reading is a safe no-op.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER"}, timer)

	// Unrevealed HOST_OVERRIDE_ANSWER is ignored.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p1.ID, Correct: &tVal}, timer)
	if len(r.Players[p1.ID].Answers) != 0 {
		t.Fatal("override on unrevealed question with no answer must be no-op")
	}

	// Reveal Q0 with p1 correct, p2 unanswered.
	r.WaitForRead = false
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer) // reveal Q0
	if r.Phase != PhaseQuestionReveal || r.Players[p1.ID].Score != 1000 {
		t.Fatalf("expected Q0 reveal with score 1000, got phase=%s score=%d", r.Phase, r.Players[p1.ID].Score)
	}
	// Override on player with no answer for Q0 is no-op.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p2.ID, Correct: &tVal}, timer)
	if _, ok := r.Players[p2.ID].Answers[0]; ok {
		t.Fatal("override must not fabricate answer for unanswered player")
	}

	// Practice Q2 revealed and overridden to false/true must leave Score/Streak unchanged.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 2}, timer)
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 2, Text: "ok"}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer) // reveal Q2
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 2, TargetPlayerID: p1.ID, Correct: &fVal}, timer)
	if r.Players[p1.ID].Score != 1000 || r.Players[p1.ID].Streak != 1 || r.Players[p1.ID].Answers[2].Points != 0 {
		t.Fatalf("practice override disturbed scored totals: %+v ans=%+v", r.Players[p1.ID], r.Players[p1.ID].Answers[2])
	}
}

func TestRoomHardenR282StateSyncIsolationStatsAndHubEdgeCases(t *testing.T) {
	r := NewRoom("R282C1", makeR282Quiz("standard"))
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	r.activeTimer = timer

	h1 := r282ClientConn("host-1", true, 16)
	h2 := r282ClientConn("host-2", true, 16)
	p1, _ := r.handleJoin("Player Alpha")
	p2, _ := r.handleJoin("Player Beta")
	pc1 := r282ClientConn(p1.ID, false, 16)
	pc2 := r282ClientConn(p2.ID, false, 16)
	r.handleRegister(h1)
	r.handleRegister(h2)
	r.handleRegister(pc1)
	r.handleRegister(pc2)

	// Start Q0 and have p1 answer correctly while Q0 remains active.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	r.broadcastStateSync()

	var pSync StateSyncMsg
	if err := json.Unmarshal(r282DrainLastFrame(t, pc1.SendCh), &pSync); err != nil {
		t.Fatalf("unmarshal player STATE_SYNC: %v", err)
	}
	if pSync.Question == nil || pSync.Question.CorrectIndex != nil || pSync.Question.CorrectAnswer != "" || pSync.Question.Explanation != "" {
		t.Fatalf("active STATE_SYNC leaked answer key: %+v", pSync.Question)
	}
	if len(pSync.Questions) != 0 {
		t.Fatalf("player STATE_SYNC must not include host nav: %+v", pSync.Questions)
	}
	if pSync.Self == nil || pSync.Self.ID != p1.ID || pSync.Self.LastDelta != 0 || pSync.Self.LastCorrect || pSync.Self.RankDelta != 0 || !pSync.Self.HasAnswered {
		t.Fatalf("unexpected active Self view: %+v", pSync.Self)
	}
	for _, peer := range pSync.Players {
		if peer.ID == p1.ID || peer.ID == p2.ID {
			t.Fatalf("peer list leaked internal player ID: %+v", peer)
		}
		if peer.LastDelta != 0 || peer.RankDelta != 0 {
			t.Fatalf("active peer list leaked round delta: %+v", peer)
		}
	}

	h1Bytes := r282DrainLastFrame(t, h1.SendCh)
	h2Bytes := r282DrainLastFrame(t, h2.SendCh)
	var hSync StateSyncMsg
	if err := json.Unmarshal(h1Bytes, &hSync); err != nil || len(hSync.Questions) != 3 || string(h1Bytes) != string(h2Bytes) {
		t.Fatalf("host STATE_SYNC mismatch or missing nav: err=%v nav=%d", err, len(hSync.Questions))
	}

	// computeQuestionStats returns nil for unrevealed, clamps negative ResponseMs, and tie-breaks cleanly.
	if s := r.computeQuestionStats(0); s != nil {
		t.Fatalf("expected nil stats for unrevealed question, got %+v", s)
	}
	r.Players[p1.ID].Answers[0] = RoundAnswer{Choice: 0, Correct: true, Points: 1000, ResponseMs: -50}
	r.Players[p2.ID].Answers[0] = RoundAnswer{Choice: 0, Correct: true, Points: 1000, ResponseMs: 0}
	r.Players[p1.ID].Score = 100
	r.Players[p2.ID].Score = 200
	r.QuestionStatuses[0] = QuestionRevealed
	qStats := r.computeQuestionStats(0)
	if qStats == nil || qStats.AvgResponseMs != 0 || qStats.FastestCorrect == nil || qStats.FastestCorrect.ID != p2.PublicID {
		t.Fatalf("unexpected question stats tie-break: %+v", qStats)
	}

	// computePodiumStats deduplicates CompletedOrder, ignores OOB/practice, and omits zero-correct players.
	r.CompletedOrder = []int{-1, 99, 0, 0, 2}
	r.Players[p2.ID].Answers[0] = RoundAnswer{Choice: 1, Correct: false, Points: 0, ResponseMs: 10}
	podium := r.computePodiumStats()
	if podium.TotalQuestionsPlayed != 1 || podium.FastestPlayer == nil || podium.FastestPlayer.ID != p1.PublicID || podium.LongestStreakPlayer.ID != p1.PublicID {
		t.Fatalf("unexpected podium stats: %+v", podium)
	}

	// buildQuestionSnapshot edge cases.
	var nilRoom *Room
	if _, err := nilRoom.buildQuestionSnapshot(0); !errors.Is(err, ErrInvalidQuestion) {
		t.Fatalf("nil room snapshot err=%v", err)
	}
	r.Quiz.Questions[1].Type = ""
	r.Quiz.Questions[1].CorrectIndex = 99
	r.QuestionStatuses[1] = QuestionRevealed
	snap, err := r.buildQuestionSnapshot(1)
	if err != nil || snap.Type != sheets.QuestionTypeMCQ || snap.CorrectIndex != -1 || snap.CorrectAnswer != "" {
		t.Fatalf("unexpected OOB CorrectIndex snapshot: snap=%+v err=%v", snap, err)
	}

	// ClientConn nil/closed/full guards and Room.SetMaxPlayers bounds.
	var nilCC *ClientConn
	if nilCC.DroppedFrames() != 0 || nilCC.Enqueue([]byte("x")) {
		t.Fatal("nil ClientConn should return 0 dropped and false enqueue")
	}
	nilChCC := &ClientConn{ID: "x"}
	if nilChCC.Enqueue([]byte("x")) {
		t.Fatal("nil SendCh should return false enqueue")
	}
	fullCC := r282ClientConn("full", false, 1)
	if !fullCC.Enqueue([]byte("1")) || fullCC.Enqueue([]byte("2")) || fullCC.DroppedFrames() != 1 {
		t.Fatalf("expected drop on full buffer, dropped=%d", fullCC.DroppedFrames())
	}
	fullCC.closeSend()
	if fullCC.Enqueue([]byte("3")) {
		t.Fatal("closed ClientConn must reject enqueue")
	}
	r.SetMaxPlayers(0)
	if got := r.maxPlayersLimit(); got != DefaultMaxPlayers {
		t.Fatalf("SetMaxPlayers(0) should be ignored, got %d", got)
	}
	r.SetMaxPlayers(math.MaxInt32)
	if got := r.maxPlayersLimit(); got != math.MaxInt32/(MaxConnsPerPlayer+1) {
		t.Fatalf("expected safe clamped maxPlayers, got %d", got)
	}

	// Hub edge cases: emptyTTL cap, nil codeGen fallback, lowercase valid code, invalid code, collision exhaustion.
	h := NewHubWithMaxRooms(90*time.Second, time.Hour, 4)
	defer h.Close()
	if h.emptyTTL != 90*time.Second {
		t.Fatalf("expected emptyTTL capped at 90s, got %v", h.emptyTTL)
	}
	h.codeGen = nil
	autoRoom, err := h.CreateRoom(makeR282Quiz("standard"))
	if err != nil || !IsValidRoomCode(autoRoom.Code) {
		t.Fatalf("nil codeGen fallback failed: room=%v err=%v", autoRoom, err)
	}
	h.codeGen = func(int) (string, error) { return "abcdef", nil }
	lcRoom, err := h.CreateRoom(makeR282Quiz("standard"))
	if err != nil || lcRoom.Code != "ABCDEF" {
		t.Fatalf("expected normalized ABCDEF, got room=%v err=%v", lcRoom, err)
	}
	if _, err := h.CreateRoom(makeR282Quiz("standard")); !errors.Is(err, ErrRoomCodeExhausted) {
		t.Fatalf("expected ErrRoomCodeExhausted, got %v", err)
	}
	h.codeGen = func(int) (string, error) { return "000000", nil }
	if _, err := h.CreateRoom(makeR282Quiz("standard")); err == nil {
		t.Fatal("expected invalid generated room code error")
	}
}

func TestRoomHardenR282ConcurrentConfigLockOverrideAndReadOnlyRace(t *testing.T) {
	h := NewHubWithMaxRooms(5*time.Minute, time.Hour, 10)
	defer h.Close()

	room, err := h.CreateRoom(makeR282Quiz("speed"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	// Concurrent joins & session lookups.
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 8 {
				name := fmt.Sprintf("Runner %d-%d", id, i)
				p, _, err := room.JoinOrReclaimPlayer(ctx, name, "")
				if err != nil {
					continue
				}
				_, _, _ = room.PlayerSession(ctx, p.ID)
				cc := r282ClientConn(p.ID, false, 8)
				room.Register(cc)
				room.SendInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: i % 3})
				room.Unregister(cc)
			}
		}(g)
	}

	// Concurrent config, lock, start timer, extend, override, and read-only snapshots.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 30 {
			w := i%2 == 0
			pCount := i % 3
			_ = room.ConfigureRoom(ctx, &w, &pCount, "en")
			_, _ = room.Info(ctx)
			_, _ = room.Standings(ctx)
			_, _ = room.QuestionSnapshot(ctx, i%3)
			_ = h.SweepExpired()
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 30 {
			l := i%2 == 0
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK", Locked: &l})
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
			qIdx := i % 2
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &qIdx})
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 5})
			cVal := i%2 == 0
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: qIdx, TargetPlayerID: "p1", Correct: &cVal})
		}
	}()

	wg.Wait()

	// Verify canceled context returns ctx.Err() on all actor RPCs.
	cCtx, cCancel := context.WithCancel(context.Background())
	cCancel()
	if _, _, err := room.JoinOrReclaimPlayer(cCtx, "Late", ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on JoinOrReclaimPlayer, got %v", err)
	}
	if _, _, err := room.PlayerSession(cCtx, "x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on PlayerSession, got %v", err)
	}
	if err := room.ConfigureRoom(cCtx, nil, nil, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on ConfigureRoom, got %v", err)
	}
	if _, err := room.Info(cCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on Info, got %v", err)
	}
	if _, err := room.Standings(cCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on Standings, got %v", err)
	}
	if _, err := room.QuestionSnapshot(cCtx, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on QuestionSnapshot, got %v", err)
	}
}
