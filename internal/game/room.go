package game

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

// DefaultMaxPlayers bounds per-room players to protect memory on 512Mi instances.
const DefaultMaxPlayers = 200

var (
	ErrRoomEnded       = errors.New("quiz has already finished")
	ErrRoomFull        = errors.New("room is full")
	ErrEmptyNickname   = errors.New("nickname is required")
	ErrRoomClosed      = errors.New("room is closed")
	ErrInvalidQuestion = errors.New("invalid question index")
)

// ClientConn represents a connected WebSocket client (host or player).
type ClientConn struct {
	ID        string
	IsHost    bool
	Conn      *websocket.Conn
	SendCh    chan []byte
	closeOnce sync.Once
	closed    atomic.Bool
}

// Enqueue schedules a serialized JSON frame for asynchronous delivery without blocking the room actor.
// Returns true if queued, false if the client buffer is full or closed.
func (c *ClientConn) Enqueue(data []byte) bool {
	if c == nil || c.SendCh == nil || c.closed.Load() {
		return false
	}
	select {
	case c.SendCh <- data:
		return true
	default:
		// Slow client buffer full; drop frame rather than stalling room actor.
		return false
	}
}

func (c *ClientConn) closeSend() {
	if c == nil {
		return
	}
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		if c.SendCh != nil {
			close(c.SendCh)
		}
	})
}

type joinReq struct {
	nickname string
	respCh   chan joinResp
}

type joinResp struct {
	player PlayerState
	err    error
}

type infoReq struct {
	respCh chan RoomInfo
}

type qSnapReq struct {
	index  int
	respCh chan qSnapResp
}

type qSnapResp struct {
	snap QuestionSnapshot
	err  error
}

// Room is a single-goroutine actor managing one quiz session and its WebSocket connections.
type Room struct {
	Code             string
	Quiz             *sheets.QuizSpec
	Phase            Phase
	QIndex           int
	QStart           time.Time
	QDeadline        time.Time
	QuestionStatuses []QuestionStatus
	CompletedOrder   []int
	webhookSent      bool

	Players map[string]*PlayerState
	Clients map[*websocket.Conn]*ClientConn

	RegisterCh   chan *ClientConn
	UnregisterCh chan *ClientConn
	InboundCh    chan InboundMsg

	joinCh  chan joinReq
	infoCh  chan infoReq
	qSnapCh chan qSnapReq

	lastActivityUnixNano atomic.Int64
	maxPlayers           atomic.Int32
	cancel               context.CancelFunc
	doneCh               chan struct{}
}

// NewRoom constructs a Room actor ready to run.
func NewRoom(code string, quiz *sheets.QuizSpec) *Room {
	statuses := make([]QuestionStatus, len(quiz.Questions))
	for i := range statuses {
		statuses[i] = QuestionUnplayed
	}
	r := &Room{
		Code:             code,
		Quiz:             quiz,
		Phase:            PhaseLobby,
		QuestionStatuses: statuses,
		Players:          make(map[string]*PlayerState),
		Clients:          make(map[*websocket.Conn]*ClientConn),
		RegisterCh:       make(chan *ClientConn, 32),
		UnregisterCh:     make(chan *ClientConn, 32),
		InboundCh:        make(chan InboundMsg, 64),
		joinCh:           make(chan joinReq, 32),
		infoCh:           make(chan infoReq, 16),
		qSnapCh:          make(chan qSnapReq, 16),
		doneCh:           make(chan struct{}),
	}
	r.maxPlayers.Store(DefaultMaxPlayers)
	r.touch()
	return r
}

// SetMaxPlayers overrides the maximum number of players allowed to join this room.
func (r *Room) SetMaxPlayers(limit int) {
	if limit > 0 {
		r.maxPlayers.Store(int32(limit))
	}
}

func (r *Room) maxPlayersLimit() int {
	n := int(r.maxPlayers.Load())
	if n <= 0 {
		return DefaultMaxPlayers
	}
	return n
}

// Start launches the room actor goroutine bound to parentCtx.
func (r *Room) Start(parentCtx context.Context) {
	ctx, cancel := context.WithCancel(parentCtx)
	r.cancel = cancel
	go r.Run(ctx)
}

// Stop terminates the room actor loop.
func (r *Room) Stop() {
	if r.cancel != nil {
		r.cancel()
	}
	<-r.doneCh
}

// Done returns a channel that is closed once the room actor loop has exited.
func (r *Room) Done() <-chan struct{} {
	return r.doneCh
}

// LastActivity returns the timestamp of the last room event.
func (r *Room) LastActivity() time.Time {
	return time.Unix(0, r.lastActivityUnixNano.Load()).UTC()
}

func (r *Room) touch() {
	r.lastActivityUnixNano.Store(time.Now().UTC().UnixNano())
}

// JoinPlayer registers a new player inside the room actor, deduplicating nicknames case-insensitively.
func (r *Room) JoinPlayer(ctx context.Context, nickname string) (PlayerState, error) {
	req := joinReq{
		nickname: nickname,
		respCh:   make(chan joinResp, 1),
	}
	select {
	case r.joinCh <- req:
	case <-r.doneCh:
		return PlayerState{}, ErrRoomClosed
	case <-ctx.Done():
		return PlayerState{}, ctx.Err()
	}

	select {
	case resp := <-req.respCh:
		return resp.player, resp.err
	case <-r.doneCh:
		return PlayerState{}, ErrRoomClosed
	case <-ctx.Done():
		return PlayerState{}, ctx.Err()
	}
}

// Info queries a consistent snapshot of room metadata from the actor.
func (r *Room) Info(ctx context.Context) (RoomInfo, error) {
	req := infoReq{respCh: make(chan RoomInfo, 1)}
	select {
	case r.infoCh <- req:
	case <-r.doneCh:
		return RoomInfo{}, ErrRoomClosed
	case <-ctx.Done():
		return RoomInfo{}, ctx.Err()
	}

	select {
	case info := <-req.respCh:
		return info, nil
	case <-r.doneCh:
		return RoomInfo{}, ErrRoomClosed
	case <-ctx.Done():
		return RoomInfo{}, ctx.Err()
	}
}

// QuestionSnapshot retrieves a race-free snapshot of a question and its reveal state.
func (r *Room) QuestionSnapshot(ctx context.Context, index int) (QuestionSnapshot, error) {
	req := qSnapReq{
		index:  index,
		respCh: make(chan qSnapResp, 1),
	}
	select {
	case r.qSnapCh <- req:
	case <-r.doneCh:
		return QuestionSnapshot{}, ErrRoomClosed
	case <-ctx.Done():
		return QuestionSnapshot{}, ctx.Err()
	}

	select {
	case resp := <-req.respCh:
		return resp.snap, resp.err
	case <-r.doneCh:
		return QuestionSnapshot{}, ErrRoomClosed
	case <-ctx.Done():
		return QuestionSnapshot{}, ctx.Err()
	}
}

// Run executes the single-goroutine room actor loop until ctx is cancelled.
func (r *Room) Run(ctx context.Context) {
	defer close(r.doneCh)

	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			for _, c := range r.Clients {
				c.closeSend()
			}
			r.Clients = make(map[*websocket.Conn]*ClientConn)
			return

		case req := <-r.joinCh:
			r.touch()
			p, err := r.handleJoin(req.nickname)
			req.respCh <- joinResp{player: p, err: err}

		case req := <-r.infoCh:
			req.respCh <- RoomInfo{
				RoomCode:      r.Code,
				QuizTitle:     r.Quiz.Title,
				ScoringMode:   r.Quiz.ScoringMode,
				QuestionCount: len(r.Quiz.Questions),
				Phase:         r.Phase,
				PlayerCount:   len(r.Players),
			}

		case req := <-r.qSnapCh:
			snap, err := r.buildQuestionSnapshot(req.index)
			req.respCh <- qSnapResp{snap: snap, err: err}

		case c := <-r.RegisterCh:
			r.touch()
			if c == nil || c.Conn == nil {
				if c != nil {
					c.closeSend()
				}
				continue
			}
			maxClients := r.maxPlayersLimit()*2 + 16
			if !c.IsHost && len(r.Clients) >= maxClients {
				c.closeSend()
				continue
			}
			if old, exists := r.Clients[c.Conn]; exists && old != c {
				old.closeSend()
			}
			r.Clients[c.Conn] = c
			if !c.IsHost {
				if p, ok := r.Players[c.ID]; ok {
					p.Connected = true
					r.broadcastLobby()
				}
			}
			r.sendStateSync(c)

		case c := <-r.UnregisterCh:
			r.touch()
			if c == nil {
				continue
			}
			if existing, ok := r.Clients[c.Conn]; ok {
				delete(r.Clients, c.Conn)
				existing.closeSend()
				if !existing.IsHost && !r.hasOtherConn(existing.ID) {
					if p, ok := r.Players[existing.ID]; ok {
						p.Connected = false
						r.broadcastLobby()
					}
				}
			}

		case msg := <-r.InboundCh:
			r.touch()
			r.handleInbound(msg, timer)

		case <-timer.C:
			if r.Phase == PhaseQuestionActive {
				r.touch()
				r.transitionToReveal()
			}
		}
	}
}

func (r *Room) hasOtherConn(playerID string) bool {
	for _, c := range r.Clients {
		if !c.IsHost && c.ID == playerID {
			return true
		}
	}
	return false
}

func (r *Room) handleJoin(rawName string) (PlayerState, error) {
	if r.Phase == PhasePodium {
		return PlayerState{}, ErrRoomEnded
	}
	if len(r.Players) >= r.maxPlayersLimit() {
		return PlayerState{}, ErrRoomFull
	}

	name := sanitizeNickname(rawName)
	if name == "" {
		return PlayerState{}, ErrEmptyNickname
	}

	uniqueName := r.deduplicateName(name)
	id, err := randomPlayerID()
	if err != nil {
		return PlayerState{}, err
	}

	p := &PlayerState{
		ID:            id,
		Name:          uniqueName,
		Connected:     false,
		AnsweredRound: -1,
		LastChoice:    -1,
		Answers:       make(map[int]RoundAnswer),
	}
	r.Players[id] = p
	r.broadcastLobby()
	return *p, nil
}

func sanitizeNickname(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	joined := strings.Join(fields, " ")
	if utf8.RuneCountInString(joined) > 24 {
		runes := []rune(joined)
		joined = strings.TrimSpace(string(runes[:24]))
	}
	return joined
}

func (r *Room) deduplicateName(base string) string {
	taken := make(map[string]struct{}, len(r.Players))
	for _, p := range r.Players {
		taken[strings.ToLower(p.Name)] = struct{}{}
	}
	if _, exists := taken[strings.ToLower(base)]; !exists {
		return base
	}
	for n := 2; ; n++ {
		candidate := base + " #" + strconv.Itoa(n)
		if _, exists := taken[strings.ToLower(candidate)]; !exists {
			return candidate
		}
	}
}

func randomPlayerID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate player id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func (r *Room) handleInbound(msg InboundMsg, timer *time.Timer) {
	switch msg.Type {
	case "HOST_NEXT":
		if !msg.IsHost {
			return
		}
		switch r.Phase {
		case PhaseLobby:
			if len(r.Quiz.Questions) == 0 {
				return
			}
			if nextIdx, ok := r.nextUnrevealedQuestion(0); ok {
				r.QIndex = nextIdx
				r.startQuestion(timer, false)
			} else {
				r.QIndex = 0
				r.Phase = PhaseQuestionReveal
				r.recomputeAllStats()
				r.broadcastStateSync()
			}
		case PhaseQuestionActive:
			stopTimer(timer)
			r.transitionToReveal()
		case PhaseQuestionReveal:
			r.Phase = PhaseLeaderboard
			r.broadcastStateSync()
		case PhaseLeaderboard:
			if nextIdx, ok := r.nextUnrevealedQuestion(r.QIndex + 1); ok {
				r.QIndex = nextIdx
				r.startQuestion(timer, false)
			} else {
				r.enterPodium()
			}
		}

	case "HOST_GOTO":
		if !msg.IsHost {
			return
		}
		if msg.QuestionIndex < 0 || msg.QuestionIndex >= len(r.Quiz.Questions) {
			return
		}
		stopTimer(timer)
		if msg.QuestionIndex != r.QIndex {
			r.releaseIdleActiveQuestion()
		}
		r.QIndex = msg.QuestionIndex
		if r.QuestionStatuses[r.QIndex] == QuestionRevealed {
			r.Phase = PhaseQuestionReveal
			r.recomputeAllStats()
			r.broadcastStateSync()
		} else {
			r.startQuestion(timer, false)
		}

	case "HOST_REOPEN":
		if !msg.IsHost {
			return
		}
		if msg.QuestionIndex < 0 || msg.QuestionIndex >= len(r.Quiz.Questions) {
			return
		}
		stopTimer(timer)
		if msg.QuestionIndex != r.QIndex {
			r.releaseIdleActiveQuestion()
		}
		r.QIndex = msg.QuestionIndex
		r.startQuestion(timer, true)

	case "HOST_PHASE":
		if !msg.IsHost {
			return
		}
		switch msg.Phase {
		case PhaseLobby, PhaseLeaderboard:
			stopTimer(timer)
			r.releaseIdleActiveQuestion()
			r.Phase = msg.Phase
			r.recomputeAllStats()
			r.broadcastStateSync()
		case PhasePodium:
			stopTimer(timer)
			r.releaseIdleActiveQuestion()
			r.enterPodium()
		}

	case "PLAYER_ANSWER":
		if msg.IsHost || r.Phase != PhaseQuestionActive || msg.QuestionIndex != r.QIndex {
			return
		}
		p, ok := r.Players[msg.PlayerID]
		if !ok {
			return
		}
		if _, already := p.Answers[r.QIndex]; already {
			return // Enforce single submission per question
		}
		q := r.Quiz.Questions[r.QIndex]
		now := time.Now().UTC()
		if now.After(r.QDeadline) {
			return
		}

		qType := q.Type
		if qType == "" {
			qType = sheets.QuestionTypeMCQ
		}

		var isCorrect bool
		var ackChoice = -1
		var ackText string

		if qType == sheets.QuestionTypeText || qType == sheets.QuestionTypeNumber {
			text := strings.TrimSpace(msg.Text)
			if text == "" {
				return
			}
			if utf8.RuneCountInString(text) > 120 {
				runes := []rune(text)
				text = strings.TrimSpace(string(runes[:120]))
			}
			isCorrect = IsOpenAnswerCorrect(q, text)
			ackText = text
		} else {
			if msg.Choice < 0 || msg.Choice >= len(q.Options) {
				return
			}
			isCorrect = msg.Choice == q.CorrectIndex
			ackChoice = msg.Choice
		}

		pts := 0
		if isCorrect {
			newStreak := r.trailingStreak(p) + 1
			pts = CalculateScore(
				r.Quiz.ScoringMode,
				now.Sub(r.QStart),
				time.Duration(q.TimeSec)*time.Second,
				newStreak,
			)
		}
		p.Answers[r.QIndex] = RoundAnswer{
			Choice:     ackChoice,
			Text:       ackText,
			Correct:    isCorrect,
			Points:     pts,
			AnsweredAt: now,
		}
		r.recomputePlayerStats(p)

		r.sendPlayerAck(p.ID, msg.QuestionIndex, ackChoice, ackText)
		r.broadcastAnswerCount()

		if r.allConnectedAnswered() {
			stopTimer(timer)
			r.transitionToReveal()
		}
	}
}

func stopTimer(t *time.Timer) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
}

func (r *Room) nextUnrevealedQuestion(start int) (int, bool) {
	n := len(r.Quiz.Questions)
	for i := start; i < n; i++ {
		if r.QuestionStatuses[i] != QuestionRevealed {
			return i, true
		}
	}
	for i := 0; i < start && i < n; i++ {
		if r.QuestionStatuses[i] != QuestionRevealed {
			return i, true
		}
	}
	return 0, false
}

func (r *Room) releaseIdleActiveQuestion() {
	if r.Phase != PhaseQuestionActive || r.QIndex < 0 || r.QIndex >= len(r.QuestionStatuses) {
		return
	}
	if r.QuestionStatuses[r.QIndex] != QuestionActive {
		return
	}
	if r.questionAnswerCount(r.QIndex) == 0 {
		r.QuestionStatuses[r.QIndex] = QuestionUnplayed
	}
}

func (r *Room) enterPodium() {
	r.Phase = PhasePodium
	r.recomputeAllStats()
	r.broadcastStateSync()
	if r.Quiz.WebhookURL != "" && !r.webhookSent {
		r.webhookSent = true
		go r.postWebhookSummary(r.Quiz.WebhookURL, r.Code, r.Quiz.Title, r.sortedLeaderboard())
	}
}

func (r *Room) trailingStreak(p *PlayerState) int {
	streak := 0
	for i := len(r.CompletedOrder) - 1; i >= 0; i-- {
		qIdx := r.CompletedOrder[i]
		if qIdx == r.QIndex {
			continue
		}
		ans, ok := p.Answers[qIdx]
		if !ok || !ans.Correct {
			break
		}
		streak++
	}
	return streak
}

func (r *Room) recomputeAllStats() {
	for _, p := range r.Players {
		r.recomputePlayerStats(p)
	}
}

func (r *Room) recomputePlayerStats(p *PlayerState) {
	total := 0
	for _, ans := range p.Answers {
		total += ans.Points
	}
	p.Score = total

	streak := r.trailingStreak(p)
	if r.QIndex >= 0 && r.QIndex < len(r.QuestionStatuses) {
		if ans, ok := p.Answers[r.QIndex]; ok {
			p.AnsweredRound = r.QIndex
			p.LastChoice = ans.Choice
			p.LastText = ans.Text
			p.LastCorrect = ans.Correct
			p.LastDelta = ans.Points
			if ans.Correct {
				streak++
			} else {
				streak = 0
			}
		} else {
			p.AnsweredRound = -1
			p.LastChoice = -1
			p.LastText = ""
			p.LastCorrect = false
			p.LastDelta = 0
			if r.QuestionStatuses[r.QIndex] == QuestionRevealed {
				streak = 0
			}
		}
	}
	p.Streak = streak
}

func (r *Room) removeCompletedOrder(qIdx int) {
	out := r.CompletedOrder[:0]
	for _, idx := range r.CompletedOrder {
		if idx != qIdx {
			out = append(out, idx)
		}
	}
	r.CompletedOrder = out
}

func (r *Room) appendCompletedOrder(qIdx int) {
	for _, idx := range r.CompletedOrder {
		if idx == qIdx {
			return
		}
	}
	r.CompletedOrder = append(r.CompletedOrder, qIdx)
}

func (r *Room) startQuestion(timer *time.Timer, forceReset bool) {
	if r.QIndex < 0 || r.QIndex >= len(r.Quiz.Questions) {
		return
	}
	q := r.Quiz.Questions[r.QIndex]
	timeSec := q.TimeSec
	if timeSec <= 0 {
		timeSec = 15
	}
	if forceReset {
		for _, p := range r.Players {
			delete(p.Answers, r.QIndex)
		}
		r.removeCompletedOrder(r.QIndex)
		r.QuestionStatuses[r.QIndex] = QuestionUnplayed
	}
	r.QuestionStatuses[r.QIndex] = QuestionActive
	r.Phase = PhaseQuestionActive
	r.recomputeAllStats()

	r.QStart = time.Now().UTC()
	r.QDeadline = r.QStart.Add(time.Duration(timeSec) * time.Second)
	stopTimer(timer)

	if r.allConnectedAnswered() {
		r.transitionToReveal()
		return
	}

	timer.Reset(time.Duration(timeSec) * time.Second)
	r.broadcastStateSync()
}

func (r *Room) transitionToReveal() {
	if r.QIndex < 0 || r.QIndex >= len(r.Quiz.Questions) {
		return
	}
	r.Phase = PhaseQuestionReveal
	if r.QIndex >= 0 && r.QIndex < len(r.QuestionStatuses) {
		r.QuestionStatuses[r.QIndex] = QuestionRevealed
		r.appendCompletedOrder(r.QIndex)
	}
	r.recomputeAllStats()

	q := r.Quiz.Questions[r.QIndex]
	var counts []int
	var openAnswers []OpenAnswerEntry
	if q.Type == sheets.QuestionTypeText || q.Type == sheets.QuestionTypeNumber {
		openAnswers = r.openAnswerEntries()
	} else {
		counts = r.optionCounts()
	}
	lb := r.sortedLeaderboard()

	r.broadcastJSON(RevealMsg{
		Type:          "REVEAL",
		CorrectIndex:  q.CorrectIndex,
		CorrectAnswer: q.CorrectAnswer,
		Counts:        counts,
		OpenAnswers:   openAnswers,
		Leaderboard:   lb,
	})
	r.broadcastStateSync()
}

func (r *Room) questionAnswerCount(qIdx int) int {
	count := 0
	for _, p := range r.Players {
		if _, ok := p.Answers[qIdx]; ok {
			count++
		}
	}
	return count
}

func (r *Room) openAnswerEntries() []OpenAnswerEntry {
	var out []OpenAnswerEntry
	for _, p := range r.sortedLeaderboard() {
		if ans, ok := p.Answers[r.QIndex]; ok && ans.Text != "" {
			out = append(out, OpenAnswerEntry{
				PlayerID:   p.ID,
				PlayerName: p.Name,
				Text:       ans.Text,
				Correct:    ans.Correct,
			})
		}
	}
	return out
}

func (r *Room) optionCounts() []int {
	if r.QIndex < 0 || r.QIndex >= len(r.Quiz.Questions) {
		return nil
	}
	q := r.Quiz.Questions[r.QIndex]
	counts := make([]int, len(q.Options))
	for _, p := range r.Players {
		if ans, ok := p.Answers[r.QIndex]; ok && ans.Choice >= 0 && ans.Choice < len(counts) {
			counts[ans.Choice]++
		}
	}
	return counts
}

func (r *Room) answerCounts() (answered, totalConnected int) {
	for _, p := range r.Players {
		if p.Connected {
			totalConnected++
		}
		if _, ok := p.Answers[r.QIndex]; ok {
			answered++
		}
	}
	return answered, totalConnected
}

func (r *Room) allConnectedAnswered() bool {
	connected := 0
	for _, p := range r.Players {
		if p.Connected {
			connected++
			if _, ok := p.Answers[r.QIndex]; !ok {
				return false
			}
		}
	}
	return connected > 0
}

func (r *Room) sortedLeaderboard() []PlayerState {
	list := make([]PlayerState, 0, len(r.Players))
	for _, p := range r.Players {
		list = append(list, *p)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Score == list[j].Score {
			return list[i].Name < list[j].Name
		}
		return list[i].Score > list[j].Score
	})
	return list
}

func (r *Room) sendToClient(c *ClientConn, data []byte) (playerDisconnected bool) {
	if c.Enqueue(data) {
		return false
	}
	// Evict slow/stalled client so its SendCh is closed cleanly without stalling room actor.
	delete(r.Clients, c.Conn)
	c.closeSend()
	if !c.IsHost && !r.hasOtherConn(c.ID) {
		if p, ok := r.Players[c.ID]; ok && p.Connected {
			p.Connected = false
			return true
		}
	}
	return false
}

func (r *Room) broadcastBytes(data []byte) (lobbyDirty bool) {
	for _, c := range r.Clients {
		if r.sendToClient(c, data) {
			lobbyDirty = true
		}
	}
	return lobbyDirty
}

func (r *Room) broadcastLobby() {
	for {
		data, err := json.Marshal(LobbyUpdateMsg{
			Type:    "LOBBY_UPDATE",
			Players: r.sortedLeaderboard(),
		})
		if err != nil {
			return
		}
		if !r.broadcastBytes(data) {
			return
		}
	}
}

func (r *Room) broadcastAnswerCount() {
	answered, total := r.answerCounts()
	r.broadcastJSON(AnswerCountMsg{
		Type:     "ANSWER_COUNT",
		Answered: answered,
		Total:    total,
	})
}

func (r *Room) sendPlayerAck(playerID string, qIndex, choice int, text string) {
	data, err := json.Marshal(AnswerAckMsg{
		Type:          "ANSWER_ACK",
		Accepted:      true,
		QuestionIndex: qIndex,
		Choice:        choice,
		Text:          text,
	})
	if err != nil {
		return
	}
	lobbyDirty := false
	for _, c := range r.Clients {
		if !c.IsHost && c.ID == playerID {
			if r.sendToClient(c, data) {
				lobbyDirty = true
			}
		}
	}
	if lobbyDirty {
		r.broadcastLobby()
	}
}

type stateSyncSnapshot struct {
	nowMs          int64
	lb             []PlayerState
	rankByID       map[string]int
	answered       int
	totalConnected int
	qStatus        QuestionStatus
	completed      int
	question       *PublicQuestion
	counts         []int
	openAnswers    []OpenAnswerEntry
	leaderboard    []PlayerState
}

func (r *Room) buildStateSyncSnapshot() stateSyncSnapshot {
	lb := r.sortedLeaderboard()
	rankByID := make(map[string]int, len(lb))
	for i, entry := range lb {
		rankByID[entry.ID] = i + 1
	}
	answered, totalConnected := r.answerCounts()

	var qStatus QuestionStatus
	if r.QIndex >= 0 && r.QIndex < len(r.QuestionStatuses) {
		qStatus = r.QuestionStatuses[r.QIndex]
	}

	snap := stateSyncSnapshot{
		nowMs:          time.Now().UTC().UnixMilli(),
		lb:             lb,
		rankByID:       rankByID,
		answered:       answered,
		totalConnected: totalConnected,
		qStatus:        qStatus,
		completed:      len(r.CompletedOrder),
	}

	if r.Phase != PhaseLobby && r.Phase != PhasePodium && r.QIndex >= 0 && r.QIndex < len(r.Quiz.Questions) {
		q := r.Quiz.Questions[r.QIndex]
		qType := q.Type
		if qType == "" {
			qType = sheets.QuestionTypeMCQ
		}
		pq := &PublicQuestion{
			Index:     q.Index,
			Type:      qType,
			Prompt:    q.Prompt,
			Options:   q.Options,
			Tolerance: q.Tolerance,
			TimeSec:   q.TimeSec,
			ImageURL:  q.ImageURL,
		}
		// SECURITY: Only reveal CorrectIndex / CorrectAnswer after QUESTION_ACTIVE ends.
		if r.Phase == PhaseQuestionReveal || r.Phase == PhaseLeaderboard {
			if qType == sheets.QuestionTypeText || qType == sheets.QuestionTypeNumber {
				pq.CorrectAnswer = q.CorrectAnswer
				snap.openAnswers = r.openAnswerEntries()
			} else {
				ci := q.CorrectIndex
				pq.CorrectIndex = &ci
				snap.counts = r.optionCounts()
			}
		}
		snap.question = pq
	}

	if r.Phase == PhaseQuestionReveal || r.Phase == PhaseLeaderboard || r.Phase == PhasePodium {
		snap.leaderboard = lb
	}
	return snap
}

func (r *Room) broadcastStateSync() {
	snap := r.buildStateSyncSnapshot()
	lobbyDirty := false
	for _, c := range r.Clients {
		if r.sendStateSyncWithSnapshot(c, snap) {
			lobbyDirty = true
		}
	}
	if lobbyDirty {
		r.broadcastLobby()
	}
}

func (r *Room) buildQuestionSnapshot(idx int) (QuestionSnapshot, error) {
	if idx < 0 || idx >= len(r.Quiz.Questions) {
		return QuestionSnapshot{}, ErrInvalidQuestion
	}
	q := r.Quiz.Questions[idx]
	qType := q.Type
	if qType == "" {
		qType = sheets.QuestionTypeMCQ
	}
	status := r.QuestionStatuses[idx]
	revealed := status == QuestionRevealed

	opts := make([]string, len(q.Options))
	copy(opts, q.Options)

	snap := QuestionSnapshot{
		Index:        idx,
		Total:        len(r.Quiz.Questions),
		Type:         qType,
		Prompt:       q.Prompt,
		Options:      opts,
		Tolerance:    q.Tolerance,
		Status:       status,
		Revealed:     revealed,
		CorrectIndex: -1,
	}
	if revealed {
		if qType == sheets.QuestionTypeText || qType == sheets.QuestionTypeNumber {
			snap.CorrectAnswer = q.CorrectAnswer
		} else if q.CorrectIndex >= 0 && q.CorrectIndex < len(q.Options) {
			snap.CorrectIndex = q.CorrectIndex
			snap.CorrectAnswer = q.Options[q.CorrectIndex]
		}
	}
	return snap, nil
}

func (r *Room) hostQuestionNav() ([]QuestionNavItem, int) {
	items := make([]QuestionNavItem, 0, len(r.Quiz.Questions))
	completed := 0
	for i, q := range r.Quiz.Questions {
		qType := q.Type
		if qType == "" {
			qType = sheets.QuestionTypeMCQ
		}
		st := r.QuestionStatuses[i]
		if st == QuestionRevealed {
			completed++
		}
		items = append(items, QuestionNavItem{
			Index:         i,
			Type:          qType,
			Prompt:        q.Prompt,
			Status:        st,
			AnsweredCount: r.questionAnswerCount(i),
			OptionCount:   len(q.Options),
		})
	}
	return items, completed
}

func (r *Room) sendStateSync(c *ClientConn) {
	snap := r.buildStateSyncSnapshot()
	if r.sendStateSyncWithSnapshot(c, snap) {
		r.broadcastLobby()
	}
}

func (r *Room) sendStateSyncWithSnapshot(c *ClientConn, snap stateSyncSnapshot) bool {
	msg := StateSyncMsg{
		Type:            "STATE_SYNC",
		RoomCode:        r.Code,
		QuizTitle:       r.Quiz.Title,
		ScoringMode:     r.Quiz.ScoringMode,
		Phase:           r.Phase,
		IsHost:          c.IsHost,
		QuestionIndex:   r.QIndex,
		TotalQuestions:  len(r.Quiz.Questions),
		CompletedCount:  snap.completed,
		QuestionStatus:  snap.qStatus,
		ServerNowUnixMs: snap.nowMs,
		Players:         snap.lb,
		Answered:        snap.answered,
		TotalConnected:  snap.totalConnected,
		Question:        snap.question,
		Counts:          snap.counts,
		OpenAnswers:     snap.openAnswers,
		Leaderboard:     snap.leaderboard,
	}
	if c.IsHost {
		items, doneCount := r.hostQuestionNav()
		msg.Questions = items
		msg.CompletedCount = doneCount
	}

	if r.Phase == PhaseQuestionActive {
		msg.EndsAtUnixMs = r.QDeadline.UnixMilli()
	}

	if !c.IsHost {
		if p, ok := r.Players[c.ID]; ok {
			rank := snap.rankByID[p.ID]
			ans, hasAnswered := p.Answers[r.QIndex]
			lastChoice := -1
			lastText := ""
			lastDelta := 0
			if hasAnswered {
				lastChoice = ans.Choice
				lastText = ans.Text
				lastDelta = ans.Points
			}
			msg.Self = &PlayerSelfView{
				ID:          p.ID,
				Name:        p.Name,
				Score:       p.Score,
				Streak:      p.Streak,
				LastDelta:   lastDelta,
				Rank:        rank,
				HasAnswered: hasAnswered,
				LastChoice:  lastChoice,
				LastText:    lastText,
			}
		}
	}

	data, err := json.Marshal(msg)
	if err != nil {
		return false
	}
	return r.sendToClient(c, data)
}

func (r *Room) broadcastJSON(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	if r.broadcastBytes(data) {
		r.broadcastLobby()
	}
}

func (r *Room) postWebhookSummary(webhookURL, roomCode, title string, standings []PlayerState) {
	payload := struct {
		RoomCode  string        `json:"room_code"`
		QuizTitle string        `json:"quiz_title"`
		EndedAt   string        `json:"ended_at"`
		Standings []PlayerState `json:"standings"`
	}{
		RoomCode:  roomCode,
		QuizTitle: title,
		EndedAt:   time.Now().UTC().Format(time.RFC3339),
		Standings: standings,
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	client := sheets.NewSafeHTTPClient(10 * time.Second)
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	_ = resp.Body.Close()
}
