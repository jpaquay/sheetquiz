package game

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

// DefaultMaxPlayers bounds per-room players to protect memory on 512Mi instances.
const DefaultMaxPlayers = 200

const maxNicknameRunes = 24

var (
	ErrRoomEnded       = errors.New("quiz has already finished")
	ErrRoomFull        = errors.New("room is full")
	ErrRoomLocked      = errors.New("room is locked")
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

type roomEventKind uint8

const (
	roomEventRegister roomEventKind = iota + 1
	roomEventUnregister
	roomEventInbound
)

type roomEvent struct {
	kind   roomEventKind
	client *ClientConn
	msg    InboundMsg
}

// Room is a single-goroutine actor managing one quiz session and its WebSocket connections.
type Room struct {
	Code             string
	Quiz             *sheets.QuizSpec
	Phase            Phase
	Locked           bool
	Paused           bool
	pausedRemaining  time.Duration
	pausedAt         time.Time
	QIndex           int
	QStart           time.Time
	QDeadline        time.Time
	QuestionStatuses []QuestionStatus
	CompletedOrder   []int
	prevRanks        map[string]int
	nextPublicID     int
	webhookSent      bool

	Players map[string]*PlayerState
	Clients map[*websocket.Conn]*ClientConn

	RegisterCh   chan *ClientConn
	UnregisterCh chan *ClientConn
	InboundCh    chan InboundMsg
	eventCh      chan roomEvent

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
		prevRanks:        make(map[string]int),
		Players:          make(map[string]*PlayerState),
		Clients:          make(map[*websocket.Conn]*ClientConn),
		RegisterCh:       make(chan *ClientConn, 32),
		UnregisterCh:     make(chan *ClientConn, 32),
		InboundCh:        make(chan InboundMsg, 64),
		eventCh:          make(chan roomEvent, 128),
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

func (r *Room) enqueueEvent(ev roomEvent) bool {
	select {
	case <-r.doneCh:
		return false
	default:
	}
	select {
	case r.eventCh <- ev:
		return true
	case <-r.doneCh:
		return false
	default:
		return false
	}
}

// Register attempts to enqueue a client registration without blocking.
// Returns false if the room has stopped or the event buffer is full.
func (r *Room) Register(c *ClientConn) bool {
	return r.enqueueEvent(roomEvent{kind: roomEventRegister, client: c})
}

// Unregister attempts to enqueue a client unregistration without blocking.
// Returns false if the room has stopped or the event buffer is full.
func (r *Room) Unregister(c *ClientConn) bool {
	return r.enqueueEvent(roomEvent{kind: roomEventUnregister, client: c})
}

// SendInbound attempts to enqueue an inbound WebSocket command without blocking.
// Returns false if the room has stopped or the event buffer is full.
func (r *Room) SendInbound(msg InboundMsg) bool {
	return r.enqueueEvent(roomEvent{kind: roomEventInbound, msg: msg})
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
				Locked:        r.Locked,
			}

		case req := <-r.qSnapCh:
			snap, err := r.buildQuestionSnapshot(req.index)
			req.respCh <- qSnapResp{snap: snap, err: err}

		case ev := <-r.eventCh:
			switch ev.kind {
			case roomEventRegister:
				r.handleRegister(ev.client)
			case roomEventUnregister:
				r.handleUnregister(ev.client, timer)
			case roomEventInbound:
				r.touch()
				r.handleInbound(ev.msg, timer)
			}

		case c := <-r.RegisterCh:
			r.handleRegister(c)

		case c := <-r.UnregisterCh:
			r.handleUnregister(c, timer)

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

func (r *Room) handleRegister(c *ClientConn) {
	r.touch()
	if c == nil || c.Conn == nil {
		if c != nil {
			c.closeSend()
		}
		return
	}
	maxClients := r.maxPlayersLimit()*2 + 16
	if !c.IsHost && len(r.Clients) >= maxClients {
		c.closeSend()
		return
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
}

func (r *Room) handleUnregister(c *ClientConn, timer *time.Timer) {
	r.touch()
	if c == nil {
		return
	}
	if existing, ok := r.Clients[c.Conn]; ok {
		delete(r.Clients, c.Conn)
		existing.closeSend()
		if !existing.IsHost && !r.hasOtherConn(existing.ID) {
			if p, ok := r.Players[existing.ID]; ok {
				p.Connected = false
				r.broadcastLobby()
				if r.Phase == PhaseQuestionActive {
					r.broadcastAnswerCount()
					if !r.Paused && r.allConnectedAnswered() {
						stopTimer(timer)
						r.transitionToReveal()
					}
				}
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
	if r.Locked {
		return PlayerState{}, ErrRoomLocked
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

	r.nextPublicID++
	p := &PlayerState{
		ID:            id,
		PublicID:      fmt.Sprintf("p%d", r.nextPublicID),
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
	var cleaned strings.Builder
	cleaned.Grow(len(raw))
	for _, r := range raw {
		// Strip Unicode bidi overrides, zero-width/format characters (Cf), and non-whitespace controls.
		if unicode.Is(unicode.Cf, r) {
			continue
		}
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			continue
		}
		cleaned.WriteRune(r)
	}
	fields := strings.Fields(strings.TrimSpace(cleaned.String()))
	if len(fields) == 0 {
		return ""
	}
	joined := strings.Join(fields, " ")
	if utf8.RuneCountInString(joined) > maxNicknameRunes {
		runes := []rune(joined)
		joined = strings.TrimSpace(string(runes[:maxNicknameRunes]))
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
	baseRunes := []rune(base)
	for n := 2; ; n++ {
		suffix := " #" + strconv.Itoa(n)
		maxBase := maxNicknameRunes - utf8.RuneCountInString(suffix)
		trimmedBase := base
		if maxBase <= 0 {
			trimmedBase = ""
		} else if len(baseRunes) > maxBase {
			trimmedBase = strings.TrimSpace(string(baseRunes[:maxBase]))
		}
		candidate := trimmedBase + suffix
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
			r.clearPause()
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
		r.clearPause()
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
		r.clearPause()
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
			r.clearPause()
			r.releaseIdleActiveQuestion()
			r.Phase = msg.Phase
			r.recomputeAllStats()
			r.broadcastStateSync()
		case PhasePodium:
			stopTimer(timer)
			r.clearPause()
			r.releaseIdleActiveQuestion()
			r.enterPodium()
		}

	case "HOST_KICK":
		if !msg.IsHost {
			return
		}
		p := r.resolvePlayer(msg.TargetPlayerID)
		if p == nil {
			return
		}
		delete(r.Players, p.ID)
		delete(r.prevRanks, p.ID)
		kickedFrame, _ := json.Marshal(struct {
			Type string `json:"type"`
		}{Type: "KICKED"})
		for conn, c := range r.Clients {
			if !c.IsHost && c.ID == p.ID {
				c.Enqueue(kickedFrame)
				delete(r.Clients, conn)
				c.closeSend()
			}
		}
		r.broadcastLobby()
		if r.Phase == PhaseQuestionActive {
			r.broadcastAnswerCount()
			if !r.Paused && r.allConnectedAnswered() {
				stopTimer(timer)
				r.transitionToReveal()
				return
			}
		}
		r.broadcastStateSync()

	case "HOST_LOCK":
		if !msg.IsHost {
			return
		}
		if msg.Locked != nil {
			r.Locked = *msg.Locked
		} else {
			r.Locked = !r.Locked
		}
		r.broadcastStateSync()

	case "HOST_PAUSE":
		if !msg.IsHost || r.Phase != PhaseQuestionActive {
			return
		}
		now := time.Now().UTC()
		if !r.Paused {
			stopTimer(timer)
			rem := r.QDeadline.Sub(now)
			if rem < 0 {
				rem = 0
			}
			r.Paused = true
			r.pausedRemaining = rem
			r.pausedAt = now
			r.broadcastStateSync()
		} else {
			rem := r.pausedRemaining
			if !r.pausedAt.IsZero() {
				r.QStart = r.QStart.Add(now.Sub(r.pausedAt))
			}
			r.clearPause()
			r.QDeadline = now.Add(rem)
			if rem <= 0 || r.allConnectedAnswered() {
				r.transitionToReveal()
				return
			}
			timer.Reset(rem)
			r.broadcastStateSync()
		}

	case "HOST_EXTEND_TIMER":
		if !msg.IsHost || r.Phase != PhaseQuestionActive {
			return
		}
		if msg.Seconds <= 0 || msg.Seconds > 300 {
			return
		}
		delta := time.Duration(msg.Seconds) * time.Second
		if r.Paused {
			r.pausedRemaining += delta
		} else {
			r.QDeadline = r.QDeadline.Add(delta)
			stopTimer(timer)
			rem := time.Until(r.QDeadline)
			if rem < 0 {
				rem = 0
			}
			timer.Reset(rem)
		}
		r.broadcastStateSync()

	case "HOST_OVERRIDE_ANSWER":
		if !msg.IsHost || msg.Correct == nil {
			return
		}
		qIdx := msg.QuestionIndex
		if qIdx < 0 || qIdx >= len(r.Quiz.Questions) || r.QuestionStatuses[qIdx] != QuestionRevealed {
			return
		}
		p := r.resolvePlayer(msg.TargetPlayerID)
		if p == nil {
			return
		}
		ans, ok := p.Answers[qIdx]
		if !ok {
			return
		}
		ans.Correct = *msg.Correct
		if ans.Correct {
			q := r.Quiz.Questions[qIdx]
			dur := time.Duration(q.TimeSec) * time.Second
			var elapsed time.Duration
			if qIdx == r.QIndex && !ans.AnsweredAt.IsZero() && !r.QStart.IsZero() {
				elapsed = ans.AnsweredAt.Sub(r.QStart)
			}
			streakBefore := r.streakBeforeQuestion(p, qIdx)
			pts := CalculateScore(r.Quiz.ScoringMode, elapsed, dur, streakBefore+1)
			ans.Points = applyPointsMultiplier(pts, q.PointsMultiplier)
		} else {
			ans.Points = 0
		}
		p.Answers[qIdx] = ans
		r.recomputeAllStats()
		r.broadcastStateSync()

	case "PLAYER_ANSWER":
		if msg.IsHost {
			return
		}
		p, ok := r.Players[msg.PlayerID]
		if !ok {
			return
		}
		if r.Phase != PhaseQuestionActive {
			r.sendPlayerAck(p.ID, false, msg.QuestionIndex, msg.Choice, msg.Text, "round_not_active")
			return
		}
		if msg.QuestionIndex != r.QIndex {
			r.sendPlayerAck(p.ID, false, msg.QuestionIndex, msg.Choice, msg.Text, "wrong_question")
			return
		}
		if r.Paused {
			r.sendPlayerAck(p.ID, false, msg.QuestionIndex, msg.Choice, msg.Text, "paused")
			return
		}
		if _, already := p.Answers[r.QIndex]; already {
			r.sendPlayerAck(p.ID, false, msg.QuestionIndex, msg.Choice, msg.Text, "already_answered")
			return // Enforce single submission per question
		}
		q := r.Quiz.Questions[r.QIndex]
		now := time.Now().UTC()
		if now.After(r.QDeadline) {
			r.sendPlayerAck(p.ID, false, msg.QuestionIndex, msg.Choice, msg.Text, "deadline_passed")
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
				r.sendPlayerAck(p.ID, false, msg.QuestionIndex, -1, "", "empty_answer")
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
				r.sendPlayerAck(p.ID, false, msg.QuestionIndex, msg.Choice, "", "invalid_choice")
				return
			}
			isCorrect = msg.Choice == q.CorrectIndex
			ackChoice = msg.Choice
		}

		pts := 0
		if isCorrect {
			newStreak := r.currentStreak(p) + 1
			pts = CalculateScore(
				r.Quiz.ScoringMode,
				now.Sub(r.QStart),
				time.Duration(q.TimeSec)*time.Second,
				newStreak,
			)
			pts = applyPointsMultiplier(pts, q.PointsMultiplier)
		}
		p.Answers[r.QIndex] = RoundAnswer{
			Choice:     ackChoice,
			Text:       ackText,
			Correct:    isCorrect,
			Points:     pts,
			AnsweredAt: now,
		}
		r.recomputePlayerStats(p)

		r.sendPlayerAck(p.ID, true, msg.QuestionIndex, ackChoice, ackText, "")
		r.broadcastAnswerCount()

		if r.allConnectedAnswered() {
			stopTimer(timer)
			r.transitionToReveal()
		}
	}
}

func (r *Room) clearPause() {
	r.Paused = false
	r.pausedRemaining = 0
	r.pausedAt = time.Time{}
}

func (r *Room) resolvePlayer(targetID string) *PlayerState {
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return nil
	}
	if p, ok := r.Players[targetID]; ok {
		return p
	}
	for _, p := range r.Players {
		if p.PublicID == targetID {
			return p
		}
	}
	return nil
}

func applyPointsMultiplier(pts int, mult float64) int {
	if mult <= 0 || mult == 1 {
		return pts
	}
	return int(math.Round(float64(pts) * mult))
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

// currentStreak computes the player's trailing consecutive correct answers
// across all completed questions in chronological CompletedOrder.
func (r *Room) currentStreak(p *PlayerState) int {
	streak := 0
	for i := len(r.CompletedOrder) - 1; i >= 0; i-- {
		qIdx := r.CompletedOrder[i]
		ans, ok := p.Answers[qIdx]
		if !ok || !ans.Correct {
			break
		}
		streak++
	}
	return streak
}

// streakBeforeQuestion computes the player's consecutive correct answers immediately
// preceding qIdx in CompletedOrder (used when overriding an answer on a revealed question).
func (r *Room) streakBeforeQuestion(p *PlayerState, targetQIdx int) int {
	pos := -1
	for i, qIdx := range r.CompletedOrder {
		if qIdx == targetQIdx {
			pos = i
			break
		}
	}
	if pos < 0 {
		return r.currentStreak(p)
	}
	streak := 0
	for i := pos - 1; i >= 0; i-- {
		qIdx := r.CompletedOrder[i]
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
	hideActive := r.Phase == PhaseQuestionActive

	total := 0
	for qIdx, ans := range p.Answers {
		if hideActive && qIdx == r.QIndex {
			continue
		}
		total += ans.Points
	}
	p.Score = total
	p.Streak = r.currentStreak(p)

	if r.QIndex >= 0 && r.QIndex < len(r.QuestionStatuses) {
		if ans, ok := p.Answers[r.QIndex]; ok {
			p.AnsweredRound = r.QIndex
			p.LastChoice = ans.Choice
			p.LastText = ans.Text
			p.LastCorrect = ans.Correct
			if hideActive {
				p.LastDelta = 0
			} else {
				p.LastDelta = ans.Points
			}
		} else {
			p.AnsweredRound = -1
			p.LastChoice = -1
			p.LastText = ""
			p.LastCorrect = false
			p.LastDelta = 0
		}
	}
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
	r.clearPause()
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
	r.clearPause()

	// Snapshot pre-reveal ranks before adding this round's scores so RankDelta reflects this round's movement.
	prevRanks := make(map[string]int, len(r.Players))
	if len(r.CompletedOrder) > 0 {
		for i, entry := range r.sortedLeaderboardRaw() {
			prevRanks[entry.ID] = i + 1
		}
	}
	r.prevRanks = prevRanks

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
	lb := r.publicLeaderboard(r.sortedLeaderboardRaw())

	r.broadcastJSON(RevealMsg{
		Type:          "REVEAL",
		CorrectIndex:  q.CorrectIndex,
		CorrectAnswer: q.CorrectAnswer,
		Explanation:   q.Explanation,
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
	for _, p := range r.sortedLeaderboardRaw() {
		if ans, ok := p.Answers[r.QIndex]; ok && ans.Text != "" {
			out = append(out, OpenAnswerEntry{
				PlayerID:   p.PublicID,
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
	return r.sortedLeaderboardRaw()
}

func (r *Room) sortedLeaderboardRaw() []PlayerState {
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
	if r.Phase != PhaseQuestionActive && len(r.prevRanks) > 0 {
		for i := range list {
			if prevRank, ok := r.prevRanks[list[i].ID]; ok {
				list[i].RankDelta = prevRank - (i + 1)
			}
		}
	}
	return list
}

// publicLeaderboard returns a peer-safe copy of the leaderboard with internal player IDs
// replaced by non-secret PublicIDs and pre-reveal round deltas hidden during QUESTION_ACTIVE.
func (r *Room) publicLeaderboard(raw []PlayerState) []PlayerState {
	out := make([]PlayerState, len(raw))
	for i, p := range raw {
		p.ID = p.PublicID
		if r.Phase == PhaseQuestionActive {
			p.LastDelta = 0
			p.RankDelta = 0
		}
		out[i] = p
	}
	return out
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
			Players: r.publicLeaderboard(r.sortedLeaderboardRaw()),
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

func (r *Room) sendPlayerAck(playerID string, accepted bool, qIndex, choice int, text, reason string) {
	data, err := json.Marshal(AnswerAckMsg{
		Type:          "ANSWER_ACK",
		Accepted:      accepted,
		QuestionIndex: qIndex,
		Choice:        choice,
		Text:          text,
		Reason:        reason,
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
	rankDeltaByID  map[string]int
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
	rawLB := r.sortedLeaderboardRaw()
	rankByID := make(map[string]int, len(rawLB))
	rankDeltaByID := make(map[string]int, len(rawLB))
	for i, entry := range rawLB {
		rankByID[entry.ID] = i + 1
		rankDeltaByID[entry.ID] = entry.RankDelta
	}
	pubLB := r.publicLeaderboard(rawLB)
	answered, totalConnected := r.answerCounts()

	var qStatus QuestionStatus
	if r.QIndex >= 0 && r.QIndex < len(r.QuestionStatuses) {
		qStatus = r.QuestionStatuses[r.QIndex]
	}

	snap := stateSyncSnapshot{
		nowMs:          time.Now().UTC().UnixMilli(),
		lb:             pubLB,
		rankByID:       rankByID,
		rankDeltaByID:  rankDeltaByID,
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
			Index:            q.Index,
			Type:             qType,
			Prompt:           q.Prompt,
			Options:          q.Options,
			Tolerance:        q.Tolerance,
			TimeSec:          q.TimeSec,
			ImageURL:         q.ImageURL,
			ImageAlt:         q.ImageAlt,
			PointsMultiplier: q.PointsMultiplier,
		}
		// SECURITY: Only reveal CorrectIndex / CorrectAnswer / Explanation after QUESTION_ACTIVE ends.
		if r.Phase == PhaseQuestionReveal || r.Phase == PhaseLeaderboard {
			pq.Explanation = q.Explanation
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
		snap.leaderboard = pubLB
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
		Locked:          r.Locked,
		Paused:          r.Paused,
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
		if r.Paused {
			msg.RemainingMs = r.pausedRemaining.Milliseconds()
		} else {
			msg.EndsAtUnixMs = r.QDeadline.UnixMilli()
		}
	}

	if !c.IsHost {
		if p, ok := r.Players[c.ID]; ok {
			rank := snap.rankByID[p.ID]
			rankDelta := snap.rankDeltaByID[p.ID]
			ans, hasAnswered := p.Answers[r.QIndex]
			lastChoice := -1
			lastText := ""
			lastDelta := 0
			if hasAnswered {
				lastChoice = ans.Choice
				lastText = ans.Text
				if r.Phase != PhaseQuestionActive {
					lastDelta = ans.Points
				}
			}
			if r.Phase == PhaseQuestionActive {
				rankDelta = 0
			}
			msg.Self = &PlayerSelfView{
				ID:          p.ID,
				PublicID:    p.PublicID,
				Name:        p.Name,
				Score:       p.Score,
				Streak:      p.Streak,
				LastDelta:   lastDelta,
				Rank:        rank,
				RankDelta:   rankDelta,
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

// WebhookStanding is a redacted player standing entry for outbound webhooks (omits internal player ID).
type WebhookStanding struct {
	Rank   int    `json:"rank"`
	Name   string `json:"name"`
	Score  int    `json:"score"`
	Streak int    `json:"streak"`
}

func buildWebhookPayload(roomCode, title string, standings []PlayerState) ([]byte, error) {
	redacted := make([]WebhookStanding, len(standings))
	for i, p := range standings {
		redacted[i] = WebhookStanding{
			Rank:   i + 1,
			Name:   p.Name,
			Score:  p.Score,
			Streak: p.Streak,
		}
	}
	payload := struct {
		RoomCode  string            `json:"room_code"`
		QuizTitle string            `json:"quiz_title"`
		EndedAt   string            `json:"ended_at"`
		Standings []WebhookStanding `json:"standings"`
	}{
		RoomCode:  roomCode,
		QuizTitle: title,
		EndedAt:   time.Now().UTC().Format(time.RFC3339),
		Standings: redacted,
	}
	return json.Marshal(payload)
}

func (r *Room) postWebhookSummary(webhookURL, roomCode, title string, standings []PlayerState) {
	client := sheets.NewSafeHTTPClient(10 * time.Second)
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	r.postWebhookSummaryWithClient(client, webhookURL, roomCode, title, standings)
}

func (r *Room) postWebhookSummaryWithClient(client *http.Client, webhookURL, roomCode, title string, standings []PlayerState) {
	body, err := buildWebhookPayload(roomCode, title, standings)
	if err != nil {
		log.Printf("webhook marshal error (room=%s): %v", roomCode, err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(body))
	if err != nil {
		log.Printf("webhook request error (room=%s): %v", roomCode, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("webhook delivery error (room=%s): %v", roomCode, err)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		log.Printf("webhook non-2xx status (room=%s): %d", roomCode, resp.StatusCode)
	}
}
