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

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func newTestQuizR272(questionCount int) *sheets.QuizSpec {
	qs := make([]sheets.QuestionSpec, questionCount)
	for i := range qs {
		qs[i] = sheets.QuestionSpec{
			Index:        i,
			Prompt:       fmt.Sprintf("Prompt %d", i+1),
			Type:         sheets.QuestionTypeMCQ,
			Options:      []string{"OptA", "OptB", "OptC", "OptD"},
			CorrectIndex: i % 4,
			TimeSec:      15,
		}
	}
	return &sheets.QuizSpec{
		Title:     "Hardening Quiz R272",
		Questions: qs,
	}
}

func TestRoomHardenR272JoinCookieReclaimKickAndLockPrecedence(t *testing.T) {
	t.Parallel()

	r := NewRoom("R272AA", newTestQuizR272(2))

	p1, reclaimed, err := r.handleJoinWithCookie("PlayerOne", "")
	if err != nil || reclaimed {
		t.Fatalf("initial join failed: reclaimed=%v err=%v", reclaimed, err)
	}
	r.Players[p1.ID].HasEverConnected = true
	r.Players[p1.ID].Score = 1500
	r.Players[p1.ID].Connected = false

	// Folded-name offline player vs exact case-insensitive offline player.
	pFold, _, err := r.handleJoinWithCookie("café", "")
	if err != nil {
		t.Fatalf("join folded player failed: %v", err)
	}
	r.Players[pFold.ID].HasEverConnected = true
	r.Players[pFold.ID].Score = 200
	r.Players[pFold.ID].Connected = false

	// Cookie reclaim works while room is locked (both matching name and blank name).
	r.Locked = true
	if got, rec, err := r.handleJoinWithCookie("", p1.ID); err != nil || !rec || got.ID != p1.ID || got.Score != 1500 {
		t.Fatalf("locked blank-name cookie reclaim got=(%s, %d) rec=%v err=%v", got.ID, got.Score, rec, err)
	}
	if got, rec, err := r.handleJoinWithCookie("playerone", p1.ID); err != nil || !rec || got.ID != p1.ID {
		t.Fatalf("locked matching-name cookie reclaim got=%s rec=%v err=%v", got.ID, rec, err)
	}

	// Mismatched name with valid cookie must not reclaim and must hit lock check.
	if _, rec, err := r.handleJoinWithCookie("DifferentPlayer", p1.ID); !errors.Is(err, ErrRoomLocked) || rec {
		t.Fatalf("mismatched name while locked: got rec=%v err=%v, want ErrRoomLocked", rec, err)
	}

	// Empty name with unknown cookie returns ErrEmptyNickname (even when locked).
	if _, rec, err := r.handleJoinWithCookie("   ", "nonexistent-cookie"); !errors.Is(err, ErrEmptyNickname) || rec {
		t.Fatalf("empty name unknown cookie: got rec=%v err=%v, want ErrEmptyNickname", rec, err)
	}

	// Kicked cookie cannot reclaim.
	r.kickedIDs[p1.ID] = struct{}{}
	if _, rec, err := r.handleJoinWithCookie("PlayerOne", p1.ID); !errors.Is(err, ErrRoomLocked) || rec {
		t.Fatalf("kicked cookie while locked: got rec=%v err=%v, want ErrRoomLocked", rec, err)
	}

	// Unlocked room: kicked offline player must be skipped; un-kicked folded player can be reclaimed.
	r.Locked = false
	if got, rec, err := r.handleJoinWithCookie("PlayerOne", p1.ID); err != nil || rec || got.ID == p1.ID {
		t.Fatalf("kicked player must not be reclaimed unlocked: got=%s rec=%v err=%v", got.ID, rec, err)
	}
	if got, rec, err := r.handleJoinWithCookie("cafe", ""); err != nil || !rec || got.ID != pFold.ID {
		t.Fatalf("folded offline reclaim failed: got=%s want=%s rec=%v err=%v", got.ID, pFold.ID, rec, err)
	}

	// Never-connected offline player must not be reclaimed.
	neverConn, _, err := r.handleJoinWithCookie("GhostUnit", "")
	if err != nil {
		t.Fatalf("join neverConn failed: %v", err)
	}
	if got, rec, err := r.handleJoinWithCookie("GhostUnit", ""); err != nil || rec || got.ID == neverConn.ID {
		t.Fatalf("never-connected player must not be reclaimed: got=%s rec=%v err=%v", got.ID, rec, err)
	}

	// Exact case-insensitive match takes precedence over folded match.
	exact, _, err := r.handleJoinWithCookie("CAFE", "")
	if err != nil {
		t.Fatalf("join exact CAFE failed: %v", err)
	}
	r.Players[exact.ID].Name = "cafe"
	r.Players[exact.ID].HasEverConnected = true
	r.Players[exact.ID].Connected = false
	r.Players[pFold.ID].Connected = false
	if got, rec, err := r.handleJoinWithCookie("CAFE", ""); err != nil || !rec || got.ID != exact.ID {
		t.Fatalf("exact match should beat folded match: got=%s want=%s rec=%v err=%v", got.ID, exact.ID, rec, err)
	}

	// PhasePodium rejects even valid cookie reclaim with ErrRoomEnded.
	r.Phase = PhasePodium
	if _, rec, err := r.handleJoinWithCookie("cafe", pFold.ID); !errors.Is(err, ErrRoomEnded) || rec {
		t.Fatalf("podium join should return ErrRoomEnded, got rec=%v err=%v", rec, err)
	}

	// sanitizeNickname strips invalid UTF-8, Cf, controls, normalizes Zl/Zp, and caps runes.
	raw := "Unit\xff\u202e\u200b\x07\u2028Alpha\u2029\t\nBeta" + strings.Repeat("Z", maxNicknameRunes*2)
	clean := sanitizeNickname(raw)
	if len([]rune(clean)) != maxNicknameRunes {
		t.Fatalf("sanitizeNickname rune len = %d, want %d (%q)", len([]rune(clean)), maxNicknameRunes, clean)
	}
	if strings.ContainsAny(clean, "\u202e\u200b\x07\u2028\u2029\t\n") {
		t.Fatalf("sanitizeNickname leaked unsafe rune: %q", clean)
	}

	// deduplicateName caps colliding max-length names within maxNicknameRunes.
	rMax := NewRoom("R272AB", newTestQuizR272(1))
	baseMax := strings.Repeat("M", maxNicknameRunes)
	rMax.Players["id-1"] = &PlayerState{ID: "id-1", Name: baseMax}
	dedup := rMax.deduplicateName(baseMax)
	if dedup == baseMax || len([]rune(dedup)) > maxNicknameRunes || !strings.HasSuffix(dedup, " #2") {
		t.Fatalf("deduplicateName max-length collision = %q (len=%d)", dedup, len([]rune(dedup)))
	}
}

func TestRoomHardenR272QuestionStatsTieBreakAndDurationBounds(t *testing.T) {
	t.Parallel()

	r := NewRoom("R272AC", newTestQuizR272(3))
	if r.computeQuestionStats(-1) != nil || r.computeQuestionStats(3) != nil || r.computeQuestionStats(0) != nil {
		t.Fatal("computeQuestionStats should return nil for out-of-bounds or unrevealed question")
	}

	r.QuestionStatuses[0] = QuestionRevealed
	// Negative ResponseMs clamps to 0; tie-breaking prefers higher Score, then lexicographical Name, then PublicID.
	r.Players["a"] = &PlayerState{
		ID: "a", PublicID: "p3", Name: "UnitB", Score: 500,
		Answers: map[int]RoundAnswer{0: {Correct: true, ResponseMs: -25}},
	}
	r.Players["b"] = &PlayerState{
		ID: "b", PublicID: "p2", Name: "UnitA", Score: 800,
		Answers: map[int]RoundAnswer{0: {Correct: true, ResponseMs: 0}},
	}
	r.Players["c"] = &PlayerState{
		ID: "c", PublicID: "p1", Name: "UnitA", Score: 800,
		Answers: map[int]RoundAnswer{0: {Correct: true, ResponseMs: 0}},
	}
	r.Players["d"] = &PlayerState{
		ID: "d", PublicID: "p4", Name: "UnitC", Score: 100,
		Answers: map[int]RoundAnswer{0: {Correct: false, ResponseMs: 400}},
	}

	stats := r.computeQuestionStats(0)
	if stats == nil {
		t.Fatal("expected non-nil question stats")
	}
	if stats.AnsweredCount != 4 || stats.CorrectCount != 3 || stats.AccuracyPct != 75 || stats.AvgResponseMs != 100 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if stats.FastestCorrect == nil || stats.FastestCorrect.ID != "p1" || stats.FastestCorrect.ResponseMs != 0 {
		t.Fatalf("unexpected fastest responder: %+v", stats.FastestCorrect)
	}

	// computePodiumStats ignores out-of-bounds, duplicate, and practice entries in CompletedOrder.
	r.Quiz.Questions[1].Practice = true
	r.CompletedOrder = []int{-1, 99, 1, 0, 0}
	podium := r.computePodiumStats()
	if podium == nil {
		t.Fatal("expected non-nil podium stats")
	}

	// resolvePlayer trims whitespace and resolves either ID or PublicID.
	if got := r.resolvePlayer("  p2  "); got == nil || got.ID != "b" {
		t.Fatalf("resolvePlayer by public id failed: %+v", got)
	}
	if got := r.resolvePlayer("  a "); got == nil || got.PublicID != "p3" {
		t.Fatalf("resolvePlayer by id failed: %+v", got)
	}
	if r.resolvePlayer("   ") != nil || r.resolvePlayer("missing") != nil {
		t.Fatal("resolvePlayer should return nil for empty or missing id")
	}

	// questionDuration defaults <= 0 and clamps overflow safely.
	if got := questionDuration(0); got != 15*time.Second {
		t.Fatalf("questionDuration(0) = %v, want 15s", got)
	}
	if got := questionDuration(-5); got != 15*time.Second {
		t.Fatalf("questionDuration(-5) = %v, want 15s", got)
	}
	const maxSafeTimeSec = math.MaxInt64 / int64(time.Second)
	if got := questionDuration(math.MaxInt); got != time.Duration(maxSafeTimeSec)*time.Second {
		t.Fatalf("questionDuration(MaxInt) = %v, want %v", got, time.Duration(maxSafeTimeSec)*time.Second)
	}

	// applyPointsMultiplier rejects NaN, Inf, <=0, 1, and int32 overflow.
	for _, mult := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0, -2, 1, 1e20} {
		if got := applyPointsMultiplier(1000, mult); got != 1000 {
			t.Fatalf("applyPointsMultiplier(1000, %v) = %d, want 1000", mult, got)
		}
	}
	if got := applyPointsMultiplier(1000, 1.5); got != 1500 {
		t.Fatalf("applyPointsMultiplier(1000, 1.5) = %d, want 1500", got)
	}

	// clampAnswerText strips leading whitespace/Zl/Zp, invalid UTF-8, Cf/controls, and caps runes.
	ans := clampAnswerText("\t\n\u2028\xff\u202e\x07  hello\u2029world\t!" + strings.Repeat("x", maxAnswerTextRunes*2))
	if len([]rune(ans)) > maxAnswerTextRunes {
		t.Fatalf("clampAnswerText exceeded maxAnswerTextRunes: %d", len([]rune(ans)))
	}
	if !strings.HasPrefix(ans, "hello world !") {
		t.Fatalf("clampAnswerText unexpected normalization: %q", ans)
	}
	if strings.ContainsAny(ans, "\u202e\x07\u2028\u2029\t\n") {
		t.Fatalf("clampAnswerText leaked unsafe rune: %q", ans)
	}
}

func TestRoomHardenR272HandleRegisterHostPlayerEvictionAndShutdown(t *testing.T) {
	t.Parallel()

	r := NewRoom("R272AD", newTestQuizR272(1))
	p, _, err := r.handleJoinWithCookie("UnitOne", "")
	if err != nil {
		t.Fatalf("join failed: %v", err)
	}

	// Defensive handling of nil/incomplete ClientConn.
	r.handleRegister(nil)
	incomplete := &ClientConn{ID: p.ID, SendCh: make(chan []byte, 2)}
	r.handleRegister(incomplete)
	if !incomplete.closed.Load() {
		t.Fatal("ClientConn with nil Conn should be closed")
	}
	noSend := &ClientConn{ID: p.ID, Conn: new(websocket.Conn)}
	r.handleRegister(noSend)
	if !noSend.closed.Load() {
		t.Fatal("ClientConn with nil SendCh should be closed")
	}

	// Unknown player ID rejected and closed.
	unknown := &ClientConn{ID: "unknown-id", Conn: new(websocket.Conn), SendCh: make(chan []byte, 2)}
	r.handleRegister(unknown)
	if !unknown.closed.Load() {
		t.Fatal("unknown player ClientConn should be closed")
	}

	// Kicked player receives KICKED frame and is closed.
	kickedRoom := NewRoom("R272AE", newTestQuizR272(1))
	kickedRoom.kickedIDs["kicked-1"] = struct{}{}
	kickedConn := &ClientConn{ID: "kicked-1", Conn: new(websocket.Conn), SendCh: make(chan []byte, 4)}
	kickedRoom.handleRegister(kickedConn)
	if !kickedConn.closed.Load() {
		t.Fatal("kicked player ClientConn should be closed")
	}
	select {
	case raw := <-kickedConn.SendCh:
		var msg map[string]any
		if err := json.Unmarshal(raw, &msg); err != nil || msg["type"] != "KICKED" {
			t.Fatalf("expected KICKED message, got %q err=%v", string(raw), err)
		}
	default:
		t.Fatal("expected KICKED frame on kicked client SendCh")
	}

	// Host eviction removes oldest connectedSeq when exceeding MaxConnsPerHost.
	hosts := make([]*ClientConn, MaxConnsPerHost+1)
	for i := range hosts {
		hosts[i] = &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4)}
		r.handleRegister(hosts[i])
	}
	if !hosts[0].closed.Load() {
		t.Fatal("oldest host connection should have been evicted")
	}
	if len(r.hostClients) != MaxConnsPerHost {
		t.Fatalf("hostClients = %d, want %d", len(r.hostClients), MaxConnsPerHost)
	}

	// Player eviction removes oldest connectedSeq when exceeding MaxConnsPerPlayer.
	players := make([]*ClientConn, MaxConnsPerPlayer+1)
	for i := range players {
		players[i] = &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4)}
		r.handleRegister(players[i])
	}
	if !players[0].closed.Load() {
		t.Fatal("oldest player connection should have been evicted")
	}
	if len(r.clientsByPlayer[p.ID]) != MaxConnsPerPlayer {
		t.Fatalf("clientsByPlayer = %d, want %d", len(r.clientsByPlayer[p.ID]), MaxConnsPerPlayer)
	}

	// Re-registering exact same ClientConn pointer keeps it open and triggers sync only.
	sameConn := players[len(players)-1]
	r.handleRegister(sameConn)
	if sameConn.closed.Load() {
		t.Fatal("re-registering same ClientConn should not close it")
	}

	// Replacing a different ClientConn sharing the same *websocket.Conn closes the old one.
	replacement := &ClientConn{ID: p.ID, Conn: sameConn.Conn, SendCh: make(chan []byte, 4)}
	r.handleRegister(replacement)
	if !sameConn.closed.Load() || replacement.closed.Load() {
		t.Fatal("replacement should close old ClientConn and keep new one open")
	}

	// Graceful shutdown closes all remaining client channels idempotently.
	r.Start(context.Background())
	r.Stop()
	r.Stop()
	select {
	case <-r.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("room did not stop within timeout")
	}
	if !replacement.closed.Load() {
		t.Fatal("shutdown should close remaining registered client")
	}
	for _, h := range hosts[1:] {
		if !h.closed.Load() {
			t.Fatal("shutdown should close remaining host client")
		}
	}
}

func TestRoomHardenR272ConcurrentJoinConfigRegisterAndStopRace(t *testing.T) {
	t.Parallel()

	r := NewRoom("R272AF", newTestQuizR272(3))
	r.Start(context.Background())

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			for i := range 12 {
				name := fmt.Sprintf("Unit-%d-%d", id, i)
				p, _, err := r.JoinOrReclaimPlayer(ctx, name, "")
				if err != nil {
					if errors.Is(err, ErrRoomClosed) {
						return
					}
					continue
				}
				_, _, _ = r.PlayerSession(ctx, p.ID)
				c := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 8)}
				r.Register(c)
				r.SendInbound(InboundMsg{PlayerID: p.ID, Type: "PING"})
				_ = r.ConnectedCount()
				_ = r.LastActivity()
				r.Unregister(c)
			}
		}(g)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		for i := range 15 {
			wait := i%2 == 0
			practice := i % 3
			_ = r.ConfigureRoom(ctx, &wait, &practice, "en")
			_, _ = r.Info(ctx)
			_, _ = r.Standings(ctx)
			_, _ = r.QuestionSnapshot(ctx, i%3)
		}
	}()

	time.Sleep(15 * time.Millisecond)
	r.Stop()
	wg.Wait()

	select {
	case <-r.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("room did not finish stopping")
	}
}
