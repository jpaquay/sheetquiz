package game

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"net/http"
	"slices"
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
const (
	DefaultMaxPlayers = 200
	MaxConnsPerPlayer = 3
	MaxConnsPerHost   = 6
)

const (
	maxNicknameRunes     = 24
	maxAnswerTextRunes   = 120
	maxQuestionRemaining = 15 * time.Minute
	MaxPlayerIDRetries   = 16
)

var (
	ErrRoomEnded         = errors.New("quiz has already finished")
	ErrRoomFull          = errors.New("room is full")
	ErrRoomLocked        = errors.New("room is locked")
	ErrEmptyNickname     = errors.New("nickname is required")
	ErrRoomClosed        = errors.New("room is closed")
	ErrInvalidQuestion   = errors.New("invalid question index")
	ErrPlayerIDExhausted = errors.New("failed to allocate unique player id")
)

// ClientConn represents a connected WebSocket client (host or player).
type ClientConn struct {
	ID            string
	IsHost        bool
	Conn          *websocket.Conn
	SendCh        chan []byte
	connectedSeq  uint64
	closeOnce     sync.Once
	closed        atomic.Bool
	droppedFrames atomic.Uint64
	sendMu        sync.RWMutex
}

// DroppedFrames returns the number of outbound frames dropped because this client's send buffer was full.
func (c *ClientConn) DroppedFrames() uint64 {
	if c == nil {
		return 0
	}
	return c.droppedFrames.Load()
}

// Enqueue schedules a serialized JSON frame for asynchronous delivery without blocking the room actor.
// Returns true if queued, false if the client buffer is full or closed.
func (c *ClientConn) Enqueue(data []byte) bool {
	if c == nil || c.SendCh == nil {
		return false
	}
	c.sendMu.RLock()
	defer c.sendMu.RUnlock()
	if c.closed.Load() {
		return false
	}
	select {
	case c.SendCh <- data:
		return true
	default:
		// Slow client buffer full; drop frame rather than stalling room actor.
		c.droppedFrames.Add(1)
		return false
	}
}

func (c *ClientConn) closeSend() {
	if c == nil {
		return
	}
	c.closeOnce.Do(func() {
		c.sendMu.Lock()
		c.closed.Store(true)
		if c.SendCh != nil {
			close(c.SendCh)
		}
		c.sendMu.Unlock()
	})
}

type joinReq struct {
	nickname       string
	cookiePlayerID string
	respCh         chan joinResp
}

type joinResp struct {
	player    PlayerState
	reclaimed bool
	err       error
}

type playerSessionReq struct {
	playerID string
	respCh   chan playerSessionResp
}

type playerSessionResp struct {
	player PlayerState
	ok     bool
}

type roomConfigReq struct {
	waitForRead   *bool
	practiceCount *int
	lang          string
	respCh        chan error
}

type infoReq struct {
	respCh chan RoomInfo
}

type standingsReq struct {
	respCh chan []PlayerState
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
	BaseQuestions    []sheets.QuestionSpec
	PracticeCount    int
	WaitForRead      bool
	Reading          bool
	readingDuration  time.Duration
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
	nextConnSeq      uint64
	webhookSent      bool

	Players         map[string]*PlayerState
	Clients         map[*websocket.Conn]*ClientConn
	clientsByPlayer map[string]map[*websocket.Conn]*ClientConn
	hostClients     map[*websocket.Conn]*ClientConn
	kickedIDs       map[string]struct{}

	RegisterCh      chan *ClientConn
	UnregisterCh    chan *ClientConn
	InboundCh       chan InboundMsg
	lifecycleCh     chan roomEvent
	hostInboundCh   chan InboundMsg
	playerInboundCh chan InboundMsg

	joinCh      chan joinReq
	sessionCh   chan playerSessionReq
	configCh    chan roomConfigReq
	infoCh      chan infoReq
	standingsCh chan standingsReq
	qSnapCh     chan qSnapReq

	startMu              sync.Mutex
	lastActivityUnixNano atomic.Int64
	maxPlayers           atomic.Int32
	connectedClients     atomic.Int32
	started              atomic.Bool
	cancel               context.CancelFunc
	activeTimer          *time.Timer
	doneCh               chan struct{}
	playerIDGen          func() (string, error)
}

// NewRoom constructs a Room actor ready to run.
func NewRoom(code string, quiz *sheets.QuizSpec) *Room {
	if quiz == nil {
		quiz = &sheets.QuizSpec{}
	}
	statuses := make([]QuestionStatus, len(quiz.Questions))
	for i := range statuses {
		statuses[i] = QuestionUnplayed
	}
	baseQuestions := slices.Clone(quiz.Questions)
	r := &Room{
		Code:             code,
		Quiz:             quiz,
		BaseQuestions:    baseQuestions,
		Phase:            PhaseLobby,
		QuestionStatuses: statuses,
		prevRanks:        make(map[string]int),
		Players:          make(map[string]*PlayerState),
		Clients:          make(map[*websocket.Conn]*ClientConn),
		clientsByPlayer:  make(map[string]map[*websocket.Conn]*ClientConn),
		hostClients:      make(map[*websocket.Conn]*ClientConn),
		kickedIDs:        make(map[string]struct{}),
		RegisterCh:       make(chan *ClientConn, 32),
		UnregisterCh:     make(chan *ClientConn, 32),
		InboundCh:        make(chan InboundMsg, 64),
		lifecycleCh:      make(chan roomEvent, 256),
		hostInboundCh:    make(chan InboundMsg, 64),
		playerInboundCh:  make(chan InboundMsg, 1024),
		joinCh:           make(chan joinReq, 32),
		sessionCh:        make(chan playerSessionReq, 32),
		configCh:         make(chan roomConfigReq, 16),
		infoCh:           make(chan infoReq, 16),
		standingsCh:      make(chan standingsReq, 16),
		qSnapCh:          make(chan qSnapReq, 16),
		doneCh:           make(chan struct{}),
		playerIDGen:      randomPlayerID,
	}
	r.maxPlayers.Store(DefaultMaxPlayers)
	r.touch()
	return r
}

// SetMaxPlayers overrides the maximum number of players allowed to join this room.
func (r *Room) SetMaxPlayers(limit int) {
	if limit <= 0 {
		return
	}
	const maxSafePlayers = math.MaxInt32 / (MaxConnsPerPlayer + 1)
	if limit > maxSafePlayers {
		limit = maxSafePlayers
	}
	r.maxPlayers.Store(int32(limit))
}

func (r *Room) maxPlayersLimit() int {
	n := int(r.maxPlayers.Load())
	if n <= 0 {
		return DefaultMaxPlayers
	}
	return n
}

// ConnectedCount returns the current number of active WebSocket connections in this room.
func (r *Room) ConnectedCount() int {
	return int(r.connectedClients.Load())
}

// Start launches the room actor goroutine bound to parentCtx.
func (r *Room) Start(parentCtx context.Context) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	r.startMu.Lock()
	defer r.startMu.Unlock()
	if r.started.Load() {
		return
	}
	ctx, cancel := context.WithCancel(parentCtx)
	r.cancel = cancel
	r.started.Store(true)
	go r.Run(ctx)
}

// Stop terminates the room actor loop.
func (r *Room) Stop() {
	r.startMu.Lock()
	if !r.started.Load() {
		r.startMu.Unlock()
		return
	}
	if r.cancel != nil {
		r.cancel()
	}
	r.startMu.Unlock()
	<-r.doneCh
}

// Done returns a channel that is closed once the room actor loop has exited.
func (r *Room) Done() <-chan struct{} {
	return r.doneCh
}

func (r *Room) enqueueLifecycle(ev roomEvent) bool {
	select {
	case <-r.doneCh:
		return false
	default:
	}
	if !r.started.Load() {
		select {
		case r.lifecycleCh <- ev:
			return true
		default:
			return false
		}
	}
	select {
	case r.lifecycleCh <- ev:
		return true
	case <-r.doneCh:
		return false
	}
}

// Register enqueues a client registration without being starved by player inbound traffic.
// Returns false if the room has stopped.
func (r *Room) Register(c *ClientConn) bool {
	if c == nil {
		return false
	}
	return r.enqueueLifecycle(roomEvent{kind: roomEventRegister, client: c})
}

// Unregister enqueues a client unregistration reliably while the room is running.
// Returns false if the room has stopped.
func (r *Room) Unregister(c *ClientConn) bool {
	if c == nil {
		return false
	}
	return r.enqueueLifecycle(roomEvent{kind: roomEventUnregister, client: c})
}

// SendInbound enqueues an inbound WebSocket command.
// Host commands are routed to a dedicated priority channel so player bursts never drop them.
// Player commands use a bounded buffer and return false if the room has stopped or the buffer is full.
func (r *Room) SendInbound(msg InboundMsg) bool {
	select {
	case <-r.doneCh:
		return false
	default:
	}
	if msg.IsHost {
		if !r.started.Load() {
			select {
			case r.hostInboundCh <- msg:
				return true
			default:
				return false
			}
		}
		select {
		case r.hostInboundCh <- msg:
			return true
		case <-r.doneCh:
			return false
		}
	}
	select {
	case r.playerInboundCh <- msg:
		return true
	case <-r.doneCh:
		return false
	default:
		return false
	}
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
	p, _, err := r.JoinOrReclaimPlayer(ctx, nickname, "")
	return p, err
}

// JoinOrReclaimPlayer joins a new player or reclaims an existing player via cookie ID or offline nickname match.
func (r *Room) JoinOrReclaimPlayer(ctx context.Context, nickname, cookiePlayerID string) (PlayerState, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	} else if err := ctx.Err(); err != nil {
		return PlayerState{}, false, err
	}
	req := joinReq{
		nickname:       nickname,
		cookiePlayerID: cookiePlayerID,
		respCh:         make(chan joinResp, 1),
	}
	select {
	case r.joinCh <- req:
	case <-r.doneCh:
		return PlayerState{}, false, ErrRoomClosed
	case <-ctx.Done():
		return PlayerState{}, false, ctx.Err()
	}

	select {
	case resp := <-req.respCh:
		return resp.player, resp.reclaimed, resp.err
	case <-r.doneCh:
		return PlayerState{}, false, ErrRoomClosed
	case <-ctx.Done():
		return PlayerState{}, false, ctx.Err()
	}
}

// PlayerSession verifies whether an existing cookie playerID is still active in this room.
func (r *Room) PlayerSession(ctx context.Context, playerID string) (PlayerState, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	} else if err := ctx.Err(); err != nil {
		return PlayerState{}, false, err
	}
	req := playerSessionReq{
		playerID: playerID,
		respCh:   make(chan playerSessionResp, 1),
	}
	select {
	case r.sessionCh <- req:
	case <-r.doneCh:
		return PlayerState{}, false, ErrRoomClosed
	case <-ctx.Done():
		return PlayerState{}, false, ctx.Err()
	}

	select {
	case resp := <-req.respCh:
		return resp.player, resp.ok, nil
	case <-r.doneCh:
		return PlayerState{}, false, ErrRoomClosed
	case <-ctx.Done():
		return PlayerState{}, false, ctx.Err()
	}
}

// SetWaitForRead configures whether question timers wait for narration completion.
func (r *Room) SetWaitForRead(enabled bool) error {
	return r.ConfigureRoom(context.Background(), &enabled, nil, "")
}

// ConfigureRoom updates room-level reading and lobby practice settings via the room actor.
func (r *Room) ConfigureRoom(ctx context.Context, waitForRead *bool, practiceCount *int, lang string) error {
	if ctx == nil {
		ctx = context.Background()
	} else if err := ctx.Err(); err != nil {
		return err
	}
	r.startMu.Lock()
	if !r.started.Load() {
		err := r.applyRoomConfig(waitForRead, practiceCount, lang)
		r.startMu.Unlock()
		return err
	}
	r.startMu.Unlock()

	req := roomConfigReq{
		waitForRead:   waitForRead,
		practiceCount: practiceCount,
		lang:          lang,
		respCh:        make(chan error, 1),
	}
	select {
	case r.configCh <- req:
	case <-r.doneCh:
		return ErrRoomClosed
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-req.respCh:
		return err
	case <-r.doneCh:
		return ErrRoomClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Info queries a consistent snapshot of room metadata from the actor.
func (r *Room) Info(ctx context.Context) (RoomInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	} else if err := ctx.Err(); err != nil {
		return RoomInfo{}, err
	}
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

// Standings queries a consistent, peer-redacted snapshot of ranked player standings
// without registering an observer WebSocket client or updating room TTL activity.
func (r *Room) Standings(ctx context.Context) ([]PlayerState, error) {
	if ctx == nil {
		ctx = context.Background()
	} else if err := ctx.Err(); err != nil {
		return nil, err
	}
	req := standingsReq{respCh: make(chan []PlayerState, 1)}
	select {
	case r.standingsCh <- req:
	case <-r.doneCh:
		return nil, ErrRoomClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	select {
	case standings := <-req.respCh:
		return standings, nil
	case <-r.doneCh:
		return nil, ErrRoomClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// QuestionSnapshot retrieves a race-free snapshot of a question and its reveal state.
func (r *Room) QuestionSnapshot(ctx context.Context, index int) (QuestionSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	} else if err := ctx.Err(); err != nil {
		return QuestionSnapshot{}, err
	}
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
	if ctx == nil {
		ctx = context.Background()
	}
	defer close(r.doneCh)

	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()
	r.activeTimer = timer
	defer func() { r.activeTimer = nil }()

	for {
		// Prioritize shutdown, connection lifecycle, and host control ahead of player traffic.
		select {
		case <-ctx.Done():
			r.shutdown()
			return
		case ev := <-r.lifecycleCh:
			r.handleLifecycleEvent(ev, timer)
			continue
		case msg := <-r.hostInboundCh:
			r.touch()
			r.handleInbound(msg, timer)
			continue
		default:
		}

		select {
		case <-ctx.Done():
			r.shutdown()
			return

		case ev := <-r.lifecycleCh:
			r.handleLifecycleEvent(ev, timer)

		case msg := <-r.hostInboundCh:
			r.touch()
			r.handleInbound(msg, timer)

		case msg := <-r.playerInboundCh:
			r.touch()
			r.handleInbound(msg, timer)

		case req := <-r.joinCh:
			r.touch()
			p, reclaimed, err := r.handleJoinWithCookie(req.nickname, req.cookiePlayerID)
			req.respCh <- joinResp{player: p, reclaimed: reclaimed, err: err}

		case req := <-r.sessionCh:
			p, ok := r.handlePlayerSession(req.playerID)
			req.respCh <- playerSessionResp{player: p, ok: ok}

		case req := <-r.configCh:
			r.touch()
			req.respCh <- r.applyRoomConfig(req.waitForRead, req.practiceCount, req.lang)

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

		case req := <-r.standingsCh:
			req.respCh <- r.publicLeaderboard(r.sortedLeaderboardRaw())

		case req := <-r.qSnapCh:
			snap, err := r.buildQuestionSnapshot(req.index)
			req.respCh <- qSnapResp{snap: snap, err: err}

		case c := <-r.RegisterCh:
			r.handleRegister(c)

		case c := <-r.UnregisterCh:
			r.handleUnregister(c, timer)

		case msg := <-r.InboundCh:
			r.touch()
			r.handleInbound(msg, timer)

		case <-timer.C:
			if r.Phase == PhaseQuestionActive && !r.Reading && !r.Paused && !r.QDeadline.IsZero() {
				r.touch()
				r.transitionToReveal()
			}
		}
	}
}

func (r *Room) handleLifecycleEvent(ev roomEvent, timer *time.Timer) {
	switch ev.kind {
	case roomEventRegister:
		r.handleRegister(ev.client)
	case roomEventUnregister:
		r.handleUnregister(ev.client, timer)
	}
}

func (r *Room) shutdown() {
	stopTimer(r.activeTimer)
	for _, c := range r.Clients {
		c.closeSend()
	}
	for {
		select {
		case ev := <-r.lifecycleCh:
			if ev.client != nil {
				ev.client.closeSend()
			}
		case c := <-r.RegisterCh:
			if c != nil {
				c.closeSend()
			}
		case c := <-r.UnregisterCh:
			if c != nil {
				c.closeSend()
			}
		case <-r.hostInboundCh:
		case <-r.playerInboundCh:
		case <-r.InboundCh:
		default:
			r.Clients = make(map[*websocket.Conn]*ClientConn)
			r.clientsByPlayer = make(map[string]map[*websocket.Conn]*ClientConn)
			r.hostClients = make(map[*websocket.Conn]*ClientConn)
			r.connectedClients.Store(0)
			return
		}
	}
}

func (r *Room) addClient(c *ClientConn) {
	if old, exists := r.Clients[c.Conn]; exists && old != c {
		r.removeClient(old)
		old.closeSend()
	}
	r.nextConnSeq++
	c.connectedSeq = r.nextConnSeq
	r.Clients[c.Conn] = c
	if c.IsHost {
		r.hostClients[c.Conn] = c
	} else {
		conns := r.clientsByPlayer[c.ID]
		if conns == nil {
			conns = make(map[*websocket.Conn]*ClientConn)
			r.clientsByPlayer[c.ID] = conns
		}
		conns[c.Conn] = c
	}
	r.connectedClients.Store(int32(len(r.Clients)))
}

func evictOldestClient(pool map[*websocket.Conn]*ClientConn, r *Room) {
	var oldest *ClientConn
	for _, existing := range pool {
		if oldest == nil || existing.connectedSeq < oldest.connectedSeq {
			oldest = existing
		}
	}
	if oldest != nil {
		r.removeClient(oldest)
		oldest.closeSend()
	}
}

func (r *Room) removeClient(c *ClientConn) {
	if c == nil || c.Conn == nil {
		return
	}
	delete(r.Clients, c.Conn)
	if c.IsHost {
		delete(r.hostClients, c.Conn)
	} else if conns := r.clientsByPlayer[c.ID]; conns != nil {
		delete(conns, c.Conn)
		if len(conns) == 0 {
			delete(r.clientsByPlayer, c.ID)
		}
	}
	r.connectedClients.Store(int32(len(r.Clients)))
}

func (r *Room) handleRegister(c *ClientConn) {
	r.touch()
	if c == nil || c.Conn == nil || c.SendCh == nil {
		if c != nil {
			c.closeSend()
		}
		return
	}
	if !c.IsHost {
		if _, kicked := r.kickedIDs[c.ID]; kicked {
			r.sendKickedAndClose(c)
			return
		}
		if _, exists := r.Players[c.ID]; !exists {
			c.closeSend()
			return
		}
	}
	oldPlayerDisconnected := false
	oldWasPlayer := false
	oldPlayerID := ""
	if old, exists := r.Clients[c.Conn]; exists {
		if old == c {
			r.sendStateSync(c)
			return
		}
		oldWasPlayer = !old.IsHost
		oldPlayerID = old.ID
		r.removeClient(old)
		old.closeSend()
		if oldWasPlayer && !r.hasOtherConn(oldPlayerID) {
			if p, ok := r.Players[oldPlayerID]; ok && p.Connected {
				p.Connected = false
				oldPlayerDisconnected = true
			}
		}
	}
	if c.IsHost {
		for len(r.hostClients) >= MaxConnsPerHost {
			evictOldestClient(r.hostClients, r)
		}
	} else {
		if conns := r.clientsByPlayer[c.ID]; len(conns) >= MaxConnsPerPlayer {
			for len(conns) >= MaxConnsPerPlayer {
				evictOldestClient(conns, r)
			}
		}
		maxClients := r.maxPlayersLimit()*MaxConnsPerPlayer + MaxConnsPerHost
		if len(r.Clients) >= maxClients {
			c.closeSend()
			if oldPlayerDisconnected {
				r.syncAfterPlayerDisconnect(r.activeTimer)
			}
			return
		}
	}
	r.addClient(c)
	if !c.IsHost && oldWasPlayer && c.ID == oldPlayerID {
		oldPlayerDisconnected = false
	}
	lobbyDirty := false
	if !c.IsHost {
		if p, ok := r.Players[c.ID]; ok {
			p.HasEverConnected = true
			if !p.Connected {
				p.Connected = true
				lobbyDirty = true
			}
		}
	}
	if oldPlayerDisconnected {
		r.syncAfterPlayerDisconnect(r.activeTimer)
	} else if lobbyDirty {
		r.broadcastLobby()
	}
	if existing, ok := r.Clients[c.Conn]; ok && existing == c {
		r.sendStateSync(c)
	}
}

func (r *Room) sendKickedAndClose(c *ClientConn) {
	kickedFrame, _ := json.Marshal(struct {
		Type   string `json:"type"`
		Reason string `json:"reason,omitempty"`
	}{Type: "KICKED", Reason: "host_kick"})
	c.Enqueue(kickedFrame)
	c.closeSend()
}

func (r *Room) handleUnregister(c *ClientConn, timer *time.Timer) {
	r.touch()
	if c == nil {
		return
	}
	if existing, ok := r.Clients[c.Conn]; ok && existing == c {
		r.removeClient(existing)
		existing.closeSend()
		if !existing.IsHost && !r.hasOtherConn(existing.ID) {
			if p, ok := r.Players[existing.ID]; ok {
				p.Connected = false
				r.syncAfterPlayerDisconnect(timer)
			}
		}
		return
	}
	c.closeSend()
}

func (r *Room) hasOtherConn(playerID string) bool {
	return len(r.clientsByPlayer[playerID]) > 0
}

func clonePlayerState(p *PlayerState) PlayerState {
	if p == nil {
		return PlayerState{}
	}
	cp := *p
	cp.Answers = maps.Clone(p.Answers)
	return cp
}

func (r *Room) handlePlayerSession(playerID string) (PlayerState, bool) {
	playerID = strings.TrimSpace(playerID)
	if playerID == "" || r.Phase == PhasePodium {
		return PlayerState{}, false
	}
	if _, kicked := r.kickedIDs[playerID]; kicked {
		return PlayerState{}, false
	}
	p, ok := r.Players[playerID]
	if !ok {
		return PlayerState{}, false
	}
	return clonePlayerState(p), true
}

func normalizeNicknameKey(raw string) string {
	return normalizeAnswerText(raw)
}

func (r *Room) handleJoin(rawName string) (PlayerState, error) {
	p, _, err := r.handleJoinWithCookie(rawName, "")
	return p, err
}

func isBetterOfflineReclaim(candidate, current *PlayerState) bool {
	if current == nil {
		return true
	}
	if candidate.Score != current.Score {
		return candidate.Score > current.Score
	}
	if candidate.Name != current.Name {
		return candidate.Name < current.Name
	}
	return candidate.PublicID < current.PublicID
}

func (r *Room) handleJoinWithCookie(rawName, cookiePlayerID string) (PlayerState, bool, error) {
	if r.Phase == PhasePodium {
		return PlayerState{}, false, ErrRoomEnded
	}

	name := sanitizeNickname(rawName)
	normKey := normalizeNicknameKey(name)

	// 1. Cookie-backed silent reclaim (allowed even if the room is locked).
	if cookiePlayerID = strings.TrimSpace(cookiePlayerID); cookiePlayerID != "" {
		if _, kicked := r.kickedIDs[cookiePlayerID]; !kicked {
			if existing, ok := r.Players[cookiePlayerID]; ok {
				existingKey := normalizeNicknameKey(existing.Name)
				if name == "" || (normKey != "" && existingKey == normKey) || (normKey == "" && strings.EqualFold(existing.Name, name)) {
					return clonePlayerState(existing), true, nil
				}
			}
		}
	}

	if name == "" {
		return PlayerState{}, false, ErrEmptyNickname
	}

	// 2. When the room is locked, reject unauthenticated (cookieless) joins and seat reclaims
	// so attackers cannot hijack an offline player's score/identity by guessing a visible nickname.
	if r.Locked {
		return PlayerState{}, false, ErrRoomLocked
	}

	// 3. Offline nickname reclaim (unlocked rooms): restore score, streak, and podium position
	// if a previously connected player dropped without preserving their cookie.
	if normKey != "" {
		var exactOffline *PlayerState
		var foldedOffline *PlayerState
		for _, p := range r.Players {
			if p.Connected || !p.HasEverConnected {
				continue
			}
			if _, kicked := r.kickedIDs[p.ID]; kicked {
				continue
			}
			if strings.EqualFold(p.Name, name) {
				if isBetterOfflineReclaim(p, exactOffline) {
					exactOffline = p
				}
			} else if normalizeNicknameKey(p.Name) == normKey {
				if isBetterOfflineReclaim(p, foldedOffline) {
					foldedOffline = p
				}
			}
		}
		if exactOffline != nil {
			return clonePlayerState(exactOffline), true, nil
		}
		if foldedOffline != nil {
			return clonePlayerState(foldedOffline), true, nil
		}
	}

	if len(r.Players) >= r.maxPlayersLimit() {
		return PlayerState{}, false, ErrRoomFull
	}

	uniqueName := r.deduplicateName(name)
	id, err := r.allocatePlayerID()
	if err != nil {
		return PlayerState{}, false, err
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
	return clonePlayerState(p), false, nil
}

func sanitizeNickname(raw string) string {
	var cleaned strings.Builder
	cleaned.Grow(len(raw))
	for len(raw) > 0 {
		r, size := utf8.DecodeRuneInString(raw)
		raw = raw[size:]
		if r == utf8.RuneError && size == 1 {
			continue
		}
		// Strip Unicode bidi overrides, zero-width/format characters (Cf), and non-whitespace controls.
		if unicode.Is(unicode.Cf, r) {
			continue
		}
		if unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			cleaned.WriteByte(' ')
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

func (r *Room) allocatePlayerID() (string, error) {
	gen := r.playerIDGen
	if gen == nil {
		gen = randomPlayerID
	}
	for range MaxPlayerIDRetries {
		id, err := gen()
		if err != nil {
			return "", err
		}
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, exists := r.Players[id]; exists {
			continue
		}
		if _, kicked := r.kickedIDs[id]; kicked {
			continue
		}
		return id, nil
	}
	return "", ErrPlayerIDExhausted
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
			if r.Reading {
				r.beginQuestionTimer(timer)
			} else {
				stopTimer(timer)
				r.clearPause()
				r.transitionToReveal()
			}
		case PhaseQuestionReveal:
			if r.isQuestionPractice(r.QIndex) {
				if nextIdx, ok := r.nextUnrevealedQuestion(r.QIndex + 1); ok {
					r.QIndex = nextIdx
					r.startQuestion(timer, false)
				} else {
					r.enterPodium()
				}
			} else {
				r.Phase = PhaseLeaderboard
				r.broadcastStateSync()
			}
		case PhaseLeaderboard:
			if nextIdx, ok := r.nextUnrevealedQuestion(r.QIndex + 1); ok {
				r.QIndex = nextIdx
				r.startQuestion(timer, false)
			} else {
				r.enterPodium()
			}
		}

	case "HOST_START_TIMER":
		if !msg.IsHost || r.Phase != PhaseQuestionActive || !r.Reading {
			return
		}
		if msg.ExpectedQuestionIndex != nil && *msg.ExpectedQuestionIndex != r.QIndex {
			return
		}
		r.beginQuestionTimer(timer)

	case "HOST_CONFIG":
		if !msg.IsHost {
			return
		}
		_ = r.applyRoomConfig(msg.WaitForRead, msg.PracticeCount, msg.Lang)
		if r.started.Load() {
			r.broadcastStateSync()
		}

	case "HOST_MERGE_PLAYER":
		if !msg.IsHost {
			return
		}
		src := r.resolvePlayer(msg.SourcePlayerID)
		dst := r.resolvePlayer(msg.TargetPlayerID)
		if src == nil || dst == nil || src.ID == dst.ID {
			return
		}
		for qIdx, srcAns := range src.Answers {
			if dstAns, exists := dst.Answers[qIdx]; !exists || (!dstAns.Correct && srcAns.Correct) {
				dst.Answers[qIdx] = srcAns
			}
		}
		r.kickedIDs[src.ID] = struct{}{}
		delete(r.Players, src.ID)
		delete(r.prevRanks, src.ID)
		mergedFrame, _ := json.Marshal(struct {
			Type   string `json:"type"`
			Reason string `json:"reason,omitempty"`
		}{Type: "KICKED", Reason: "merged"})
		if conns := r.clientsByPlayer[src.ID]; conns != nil {
			toDisconnect := make([]*ClientConn, 0, len(conns))
			for _, c := range conns {
				toDisconnect = append(toDisconnect, c)
			}
			for _, c := range toDisconnect {
				c.Enqueue(mergedFrame)
				r.removeClient(c)
				c.closeSend()
			}
		}
		r.recomputePlayerCompletedPoints(dst)
		r.recomputeActiveQuestionPoints(dst)
		r.recomputeAllStats()
		if r.Phase == PhaseQuestionActive && !r.Reading {
			r.broadcastAnswerCount()
			if !r.Paused && r.allConnectedAnswered() {
				stopTimer(timer)
				r.transitionToReveal()
				return
			}
		}
		r.broadcastStateSync()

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
			r.clearReading()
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
			r.clearReading()
			r.releaseIdleActiveQuestion()
			r.Phase = msg.Phase
			r.recomputeAllStats()
			r.broadcastStateSync()
		case PhasePodium:
			stopTimer(timer)
			r.clearPause()
			r.clearReading()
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
		r.kickedIDs[p.ID] = struct{}{}
		delete(r.Players, p.ID)
		delete(r.prevRanks, p.ID)
		kickedFrame, _ := json.Marshal(struct {
			Type   string `json:"type"`
			Reason string `json:"reason,omitempty"`
		}{Type: "KICKED", Reason: "host_kick"})
		if conns := r.clientsByPlayer[p.ID]; conns != nil {
			toDisconnect := make([]*ClientConn, 0, len(conns))
			for _, c := range conns {
				toDisconnect = append(toDisconnect, c)
			}
			for _, c := range toDisconnect {
				c.Enqueue(kickedFrame)
				r.removeClient(c)
				c.closeSend()
			}
		}
		if r.Phase == PhaseQuestionActive && !r.Reading {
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
		if !msg.IsHost || r.Phase != PhaseQuestionActive || r.Reading {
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
				if pauseDelta := now.Sub(r.pausedAt); pauseDelta > 0 {
					r.QStart = r.QStart.Add(pauseDelta)
				}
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
		if r.Reading {
			if r.readingDuration < 0 || delta > maxQuestionRemaining-r.readingDuration {
				r.readingDuration = maxQuestionRemaining
			} else {
				r.readingDuration += delta
			}
		} else if r.Paused {
			if r.pausedRemaining < 0 || delta > maxQuestionRemaining-r.pausedRemaining {
				r.pausedRemaining = maxQuestionRemaining
			} else {
				r.pausedRemaining += delta
			}
		} else {
			now := time.Now().UTC()
			base := r.QDeadline
			if base.Before(now) {
				base = now
			}
			newDeadline := base.Add(delta)
			if maxDeadline := now.Add(maxQuestionRemaining); newDeadline.After(maxDeadline) {
				newDeadline = maxDeadline
			}
			r.QDeadline = newDeadline
			stopTimer(timer)
			rem := r.QDeadline.Sub(now)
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
		p.Answers[qIdx] = ans
		r.recomputePlayerCompletedPoints(p)
		r.recomputeActiveQuestionPoints(p)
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
		if r.Reading {
			r.sendPlayerAck(p.ID, false, msg.QuestionIndex, msg.Choice, msg.Text, "reading")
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
		if r.QIndex < 0 || r.QIndex >= len(r.Quiz.Questions) {
			r.sendPlayerAck(p.ID, false, msg.QuestionIndex, msg.Choice, msg.Text, "round_not_active")
			return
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
			text := clampAnswerText(msg.Text)
			if text == "" {
				r.sendPlayerAck(p.ID, false, msg.QuestionIndex, -1, "", "empty_answer")
				return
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

		elapsed := now.Sub(r.QStart)
		if elapsed < 0 {
			elapsed = 0
		}
		pts := 0
		if isCorrect && !q.Practice {
			newStreak := r.currentStreak(p) + 1
			pts = CalculateScore(
				r.Quiz.ScoringMode,
				elapsed,
				questionDuration(q.TimeSec),
				newStreak,
			)
			pts = applyPointsMultiplier(pts, q.PointsMultiplier)
		}
		p.Answers[r.QIndex] = RoundAnswer{
			Choice:     ackChoice,
			Text:       ackText,
			Correct:    isCorrect,
			Points:     pts,
			ResponseMs: elapsed.Milliseconds(),
			AnsweredAt: now,
		}
		r.recomputePlayerStats(p)

		r.sendPlayerAck(p.ID, true, msg.QuestionIndex, ackChoice, ackText, "")
		if r.Phase == PhaseQuestionActive && !r.Reading {
			r.broadcastAnswerCount()
			if !r.Paused && r.allConnectedAnswered() {
				stopTimer(timer)
				r.transitionToReveal()
			}
		}
	}
}

func (r *Room) isQuestionPractice(qIdx int) bool {
	if qIdx < 0 || qIdx >= len(r.Quiz.Questions) {
		return false
	}
	return r.Quiz.Questions[qIdx].Practice
}

func (r *Room) hasAnyAnswers() bool {
	for _, p := range r.Players {
		if len(p.Answers) > 0 {
			return true
		}
	}
	return false
}

func (r *Room) applyRoomConfig(waitForRead *bool, practiceCount *int, lang string) error {
	if waitForRead != nil {
		r.WaitForRead = *waitForRead
	}
	if practiceCount != nil && r.Phase == PhaseLobby && len(r.CompletedOrder) == 0 && !r.hasAnyAnswers() {
		count := *practiceCount
		if count < 0 {
			count = 0
		}
		if count > 2 {
			count = 2
		}
		baseCopy := *r.Quiz
		baseCopy.Questions = slices.Clone(r.BaseQuestions)
		updated := sheets.WithPracticeQuestions(&baseCopy, count, lang)
		statuses := make([]QuestionStatus, len(updated.Questions))
		for i := range statuses {
			statuses[i] = QuestionUnplayed
		}
		r.Quiz = updated
		r.PracticeCount = count
		r.QuestionStatuses = statuses
		r.QIndex = 0
	}
	return nil
}

func (r *Room) clearPause() {
	r.Paused = false
	r.pausedRemaining = 0
	r.pausedAt = time.Time{}
}

func (r *Room) clearReading() {
	r.Reading = false
	r.readingDuration = 0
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

func questionDuration(timeSec int) time.Duration {
	if timeSec <= 0 {
		timeSec = 15
	}
	const maxSafeTimeSec = math.MaxInt64 / int64(time.Second)
	if int64(timeSec) > maxSafeTimeSec {
		return time.Duration(maxSafeTimeSec) * time.Second
	}
	return time.Duration(timeSec) * time.Second
}

func applyPointsMultiplier(pts int, mult float64) int {
	if math.IsNaN(mult) || math.IsInf(mult, 0) || mult <= 0 || mult == 1 {
		return pts
	}
	scaled := math.Round(float64(pts) * mult)
	if math.IsNaN(scaled) || math.IsInf(scaled, 0) || scaled > math.MaxInt32 || scaled < math.MinInt32 {
		return pts
	}
	return int(scaled)
}

func stopTimer(t *time.Timer) {
	if t == nil {
		return
	}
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
	r.clearPause()
	r.clearReading()
	r.Phase = PhasePodium
	r.recomputeAllStats()
	r.broadcastStateSync()
	if r.Quiz.WebhookURL != "" && !r.webhookSent {
		r.webhookSent = true
		go r.postWebhookSummary(r.Quiz.WebhookURL, r.Code, r.Quiz.Title, r.sortedLeaderboard())
	}
}

// currentStreak computes the player's trailing consecutive correct answers
// across all completed scored questions in chronological CompletedOrder.
func (r *Room) currentStreak(p *PlayerState) int {
	streak := 0
	var seen map[int]struct{}
	if len(r.CompletedOrder) > 1 {
		seen = make(map[int]struct{}, len(r.CompletedOrder))
	}
	for i := len(r.CompletedOrder) - 1; i >= 0; i-- {
		qIdx := r.CompletedOrder[i]
		if qIdx < 0 || qIdx >= len(r.Quiz.Questions) {
			continue
		}
		if seen != nil {
			if _, dup := seen[qIdx]; dup {
				continue
			}
			seen[qIdx] = struct{}{}
		}
		if r.isQuestionPractice(qIdx) {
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

// recomputePlayerCompletedPoints walks CompletedOrder in chronological reveal order so
// streak bonuses and speed points stay exact for all downstream rounds after HOST_OVERRIDE_ANSWER.
func (r *Room) recomputePlayerCompletedPoints(p *PlayerState) {
	streak := 0
	var seen map[int]struct{}
	if len(r.CompletedOrder) > 1 {
		seen = make(map[int]struct{}, len(r.CompletedOrder))
	}
	for _, qIdx := range r.CompletedOrder {
		if qIdx < 0 || qIdx >= len(r.Quiz.Questions) {
			continue
		}
		if seen != nil {
			if _, dup := seen[qIdx]; dup {
				continue
			}
			seen[qIdx] = struct{}{}
		}
		ans, ok := p.Answers[qIdx]
		if !ok {
			if !r.isQuestionPractice(qIdx) {
				streak = 0
			}
			continue
		}
		if r.isQuestionPractice(qIdx) {
			ans.Points = 0
			p.Answers[qIdx] = ans
			continue
		}
		if !ans.Correct {
			streak = 0
			ans.Points = 0
			p.Answers[qIdx] = ans
			continue
		}
		streak++
		q := r.Quiz.Questions[qIdx]
		dur := questionDuration(q.TimeSec)
		elapsed := time.Duration(ans.ResponseMs) * time.Millisecond
		if elapsed < 0 {
			elapsed = 0
		}
		pts := CalculateScore(r.Quiz.ScoringMode, elapsed, dur, streak)
		ans.Points = applyPointsMultiplier(pts, q.PointsMultiplier)
		p.Answers[qIdx] = ans
	}
}

// recomputeActiveQuestionPoints keeps an already-submitted answer for the active
// unrevealed question synchronized with changes to completed streak history.
func (r *Room) recomputeActiveQuestionPoints(p *PlayerState) {
	if r.Phase != PhaseQuestionActive || r.QIndex < 0 || r.QIndex >= len(r.Quiz.Questions) || r.QIndex >= len(r.QuestionStatuses) || r.QuestionStatuses[r.QIndex] == QuestionRevealed {
		return
	}
	activeAns, ok := p.Answers[r.QIndex]
	if !ok {
		return
	}
	if activeAns.Correct && !r.isQuestionPractice(r.QIndex) {
		q := r.Quiz.Questions[r.QIndex]
		elapsed := time.Duration(activeAns.ResponseMs) * time.Millisecond
		if elapsed < 0 {
			elapsed = 0
		}
		pts := CalculateScore(
			r.Quiz.ScoringMode,
			elapsed,
			questionDuration(q.TimeSec),
			r.currentStreak(p)+1,
		)
		activeAns.Points = applyPointsMultiplier(pts, q.PointsMultiplier)
	} else {
		activeAns.Points = 0
	}
	p.Answers[r.QIndex] = activeAns
}

func (r *Room) recomputeAllStats() {
	for _, p := range r.Players {
		r.recomputePlayerStats(p)
	}
}

func (r *Room) recomputePlayerStats(p *PlayerState) {
	total := 0
	for qIdx, ans := range p.Answers {
		if qIdx >= 0 && qIdx < len(r.QuestionStatuses) && r.QuestionStatuses[qIdx] == QuestionRevealed && !r.isQuestionPractice(qIdx) {
			total += ans.Points
		}
	}
	p.Score = total
	p.Streak = r.currentStreak(p)

	if r.QIndex >= 0 && r.QIndex < len(r.QuestionStatuses) {
		revealedCurrent := r.Phase != PhaseQuestionActive && r.QuestionStatuses[r.QIndex] == QuestionRevealed
		if ans, ok := p.Answers[r.QIndex]; ok {
			p.AnsweredRound = r.QIndex
			p.LastChoice = ans.Choice
			p.LastText = ans.Text
			p.LastCorrect = ans.Correct
			if revealedCurrent {
				p.LastDelta = ans.Points
			} else {
				p.LastDelta = 0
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
	r.Reading = false
	r.readingDuration = 0
	q := r.Quiz.Questions[r.QIndex]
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

	stopTimer(timer)
	dur := questionDuration(q.TimeSec)

	if r.WaitForRead {
		r.Reading = true
		r.readingDuration = dur
		r.QStart = time.Time{}
		r.QDeadline = time.Time{}
		r.broadcastStateSync()
		return
	}

	r.QStart = time.Now().UTC()
	r.QDeadline = r.QStart.Add(dur)

	if r.allConnectedAnswered() {
		r.transitionToReveal()
		return
	}

	timer.Reset(dur)
	r.broadcastStateSync()
}

func (r *Room) beginQuestionTimer(timer *time.Timer) {
	if r.Phase != PhaseQuestionActive || !r.Reading || r.QIndex < 0 || r.QIndex >= len(r.Quiz.Questions) {
		return
	}
	dur := r.readingDuration
	if dur <= 0 {
		q := r.Quiz.Questions[r.QIndex]
		dur = questionDuration(q.TimeSec)
	}
	r.Reading = false
	r.readingDuration = 0
	r.QStart = time.Now().UTC()
	r.QDeadline = r.QStart.Add(dur)
	stopTimer(timer)

	if r.allConnectedAnswered() {
		r.transitionToReveal()
		return
	}

	timer.Reset(dur)
	r.broadcastStateSync()
}

func (r *Room) transitionToReveal() {
	if r.QIndex < 0 || r.QIndex >= len(r.Quiz.Questions) {
		return
	}
	r.clearPause()
	r.Reading = false
	r.readingDuration = 0

	// Snapshot pre-reveal ranks before adding this round's scores so RankDelta reflects this round's movement.
	if !r.isQuestionPractice(r.QIndex) {
		prevRanks := make(map[string]int, len(r.Players))
		for _, qIdx := range r.CompletedOrder {
			if !r.isQuestionPractice(qIdx) {
				for i, entry := range r.sortedLeaderboardRaw() {
					prevRanks[entry.ID] = i + 1
				}
				break
			}
		}
		r.prevRanks = prevRanks
	} else {
		r.prevRanks = make(map[string]int)
	}

	r.Phase = PhaseQuestionReveal
	if r.QIndex >= 0 && r.QIndex < len(r.QuestionStatuses) {
		r.QuestionStatuses[r.QIndex] = QuestionRevealed
		r.appendCompletedOrder(r.QIndex)
	}
	r.recomputeAllStats()

	q := r.Quiz.Questions[r.QIndex]
	snap := r.buildStateSyncSnapshot()

	if revealData, err := json.Marshal(RevealMsg{
		Type:          "REVEAL",
		CorrectIndex:  q.CorrectIndex,
		CorrectAnswer: q.CorrectAnswer,
		Explanation:   q.Explanation,
		Counts:        snap.counts,
		OpenAnswers:   snap.openAnswers,
		Leaderboard:   snap.lb,
		QuestionStats: snap.questionStats,
	}); err == nil {
		if r.broadcastBytes(revealData) {
			r.broadcastLobbyLoop()
			snap = r.buildStateSyncSnapshot()
		}
	}
	r.broadcastStateSyncWithSnapshot(&snap)
}

func (r *Room) openAnswerEntriesFrom(rawLB []PlayerState) []OpenAnswerEntry {
	var out []OpenAnswerEntry
	for _, p := range rawLB {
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

func (r *Room) questionAnswerCount(qIdx int) int {
	count := 0
	for _, p := range r.Players {
		if _, ok := p.Answers[qIdx]; ok {
			count++
		}
	}
	return count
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

func (r *Room) computeQuestionStats(qIdx int) *QuestionStats {
	if qIdx < 0 || qIdx >= len(r.QuestionStatuses) || r.QuestionStatuses[qIdx] != QuestionRevealed {
		return nil
	}
	stats := &QuestionStats{}
	var totalRespMs int64
	var fastest *FastestResponder
	fastestScore := -1
	for _, p := range r.Players {
		ans, ok := p.Answers[qIdx]
		if !ok {
			continue
		}
		stats.AnsweredCount++
		respMs := ans.ResponseMs
		if respMs < 0 {
			respMs = 0
		}
		totalRespMs += respMs
		if ans.Correct {
			stats.CorrectCount++
			if fastest == nil || respMs < fastest.ResponseMs ||
				(respMs == fastest.ResponseMs && (p.Score > fastestScore || (p.Score == fastestScore && (p.Name < fastest.Name || (p.Name == fastest.Name && p.PublicID < fastest.ID))))) {
				fastest = &FastestResponder{
					ID:         p.PublicID,
					Name:       p.Name,
					ResponseMs: respMs,
				}
				fastestScore = p.Score
			}
		}
	}
	if stats.AnsweredCount > 0 {
		stats.AccuracyPct = int(math.Round(float64(stats.CorrectCount) * 100.0 / float64(stats.AnsweredCount)))
		stats.AvgResponseMs = totalRespMs / int64(stats.AnsweredCount)
	}
	stats.FastestCorrect = fastest
	return stats
}

func (r *Room) computePodiumStats() *PodiumStats {
	scoredOrder := make([]int, 0, len(r.CompletedOrder))
	seen := make(map[int]struct{}, len(r.CompletedOrder))
	for _, qIdx := range r.CompletedOrder {
		if qIdx < 0 || qIdx >= len(r.Quiz.Questions) {
			continue
		}
		if _, dup := seen[qIdx]; dup {
			continue
		}
		seen[qIdx] = struct{}{}
		if !r.isQuestionPractice(qIdx) {
			scoredOrder = append(scoredOrder, qIdx)
		}
	}
	stats := &PodiumStats{
		TotalQuestionsPlayed: len(scoredOrder),
	}
	if len(scoredOrder) == 0 || len(r.Players) == 0 {
		return stats
	}

	var totalAnswered int
	var totalCorrect int
	var fastest *FastestPlayerStat
	fastestCorrectCnt := 0
	fastestScore := -1
	var longest *StreakPlayerStat
	longestScore := -1

	for _, p := range r.Players {
		var pCorrect int
		var pCorrectRespMs int64
		var curStreak int
		var maxStreak int

		for _, qIdx := range scoredOrder {
			ans, ok := p.Answers[qIdx]
			if !ok {
				curStreak = 0
				continue
			}
			totalAnswered++
			if ans.Correct {
				totalCorrect++
				pCorrect++
				if ans.ResponseMs > 0 {
					pCorrectRespMs += ans.ResponseMs
				}
				curStreak++
				if curStreak > maxStreak {
					maxStreak = curStreak
				}
			} else {
				curStreak = 0
			}
		}

		if pCorrect > 0 {
			avgMs := pCorrectRespMs / int64(pCorrect)
			if fastest == nil || avgMs < fastest.AvgResponseMs ||
				(avgMs == fastest.AvgResponseMs && (pCorrect > fastestCorrectCnt || (pCorrect == fastestCorrectCnt && (p.Score > fastestScore || (p.Score == fastestScore && (p.Name < fastest.Name || (p.Name == fastest.Name && p.PublicID < fastest.ID))))))) {
				fastest = &FastestPlayerStat{
					ID:            p.PublicID,
					Name:          p.Name,
					AvgResponseMs: avgMs,
				}
				fastestCorrectCnt = pCorrect
				fastestScore = p.Score
			}
		}

		if maxStreak > 0 {
			if longest == nil || maxStreak > longest.Streak ||
				(maxStreak == longest.Streak && (p.Score > longestScore || (p.Score == longestScore && (p.Name < longest.Name || (p.Name == longest.Name && p.PublicID < longest.ID))))) {
				longest = &StreakPlayerStat{
					ID:     p.PublicID,
					Name:   p.Name,
					Streak: maxStreak,
				}
				longestScore = p.Score
			}
		}
	}

	if totalAnswered > 0 {
		stats.AvgAccuracyPct = int(math.Round(float64(totalCorrect) * 100.0 / float64(totalAnswered)))
	}
	stats.FastestPlayer = fastest
	stats.LongestStreakPlayer = longest
	return stats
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
	list := r.sortedLeaderboardRaw()
	for i := range list {
		list[i].Answers = maps.Clone(list[i].Answers)
	}
	return list
}

func (r *Room) sortedLeaderboardRaw() []PlayerState {
	list := make([]PlayerState, 0, len(r.Players))
	for _, p := range r.Players {
		list = append(list, *p)
	}
	slices.SortFunc(list, func(a, b PlayerState) int {
		if a.Score != b.Score {
			return cmp.Compare(b.Score, a.Score)
		}
		if c := cmp.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return cmp.Compare(a.PublicID, b.PublicID)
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
		p.Answers = nil
		if r.Phase == PhaseQuestionActive {
			p.LastDelta = 0
			p.RankDelta = 0
		}
		out[i] = p
	}
	return out
}

func (r *Room) sendToClient(c *ClientConn, data []byte) (playerDisconnected bool) {
	if c == nil {
		return false
	}
	if c.Enqueue(data) {
		return false
	}
	// Evict slow/stalled client so its SendCh is closed cleanly without stalling room actor.
	if existing, ok := r.Clients[c.Conn]; ok && existing == c {
		r.removeClient(c)
		c.closeSend()
		if !c.IsHost && !r.hasOtherConn(c.ID) {
			if p, ok := r.Players[c.ID]; ok && p.Connected {
				p.Connected = false
				return true
			}
		}
		return false
	}
	c.closeSend()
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

func (r *Room) broadcastLobbyLoop() bool {
	evicted := false
	for {
		data, err := json.Marshal(LobbyUpdateMsg{
			Type:    "LOBBY_UPDATE",
			Players: r.publicLeaderboard(r.sortedLeaderboardRaw()),
		})
		if err != nil {
			return evicted
		}
		if !r.broadcastBytes(data) {
			return evicted
		}
		evicted = true
	}
}

func (r *Room) afterPlayerDisconnected(timer *time.Timer) {
	if r.Phase != PhaseQuestionActive || r.Reading {
		return
	}
	r.broadcastAnswerCount()
	if !r.Paused && r.allConnectedAnswered() {
		if timer != nil {
			stopTimer(timer)
		}
		r.transitionToReveal()
	}
}

func (r *Room) syncAfterPlayerDisconnect(timer *time.Timer) {
	r.broadcastLobbyLoop()
	r.afterPlayerDisconnected(timer)
}

func (r *Room) broadcastLobby() {
	if r.broadcastLobbyLoop() {
		r.afterPlayerDisconnected(r.activeTimer)
	}
}

func (r *Room) broadcastAnswerCount() {
	if len(r.hostClients) == 0 {
		return
	}
	answered, total := r.answerCounts()
	data, err := json.Marshal(AnswerCountMsg{
		Type:     "ANSWER_COUNT",
		Answered: answered,
		Total:    total,
	})
	if err != nil {
		return
	}
	for _, c := range r.hostClients {
		r.sendToClient(c, data)
	}
}

func clampAnswerText(raw string) string {
	var b strings.Builder
	b.Grow(min(len(raw), maxAnswerTextRunes*4))
	count := 0
	for len(raw) > 0 && count < maxAnswerTextRunes {
		r, size := utf8.DecodeRuneInString(raw)
		raw = raw[size:]
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if r == '\t' || r == '\n' || r == '\r' || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			if count == 0 {
				continue
			}
			r = ' '
		} else if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if count == 0 && unicode.IsSpace(r) {
			continue
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}

func (r *Room) sendPlayerAck(playerID string, accepted bool, qIndex, choice int, text, reason string) {
	conns := r.clientsByPlayer[playerID]
	if len(conns) == 0 {
		return
	}
	data, err := json.Marshal(AnswerAckMsg{
		Type:          "ANSWER_ACK",
		Accepted:      accepted,
		QuestionIndex: qIndex,
		Choice:        choice,
		Text:          clampAnswerText(text),
		Reason:        reason,
	})
	if err != nil {
		return
	}
	lobbyDirty := false
	for _, c := range conns {
		if r.sendToClient(c, data) {
			lobbyDirty = true
		}
	}
	if lobbyDirty {
		r.syncAfterPlayerDisconnect(r.activeTimer)
	}
}

type stateSyncSnapshot struct {
	nowMs             int64
	lb                []PlayerState
	rankByID          map[string]int
	rankDeltaByID     map[string]int
	answered          int
	totalConnected    int
	qStatus           QuestionStatus
	completed         int
	scoredTotal       int
	scoredCompleted   int
	question          *PublicQuestion
	counts            []int
	openAnswers       []OpenAnswerEntry
	leaderboard       []PlayerState
	questionStats     *QuestionStats
	podiumStats       *PodiumStats
	playersJSON       json.RawMessage
	leaderboardJSON   json.RawMessage
	questionJSON      json.RawMessage
	countsJSON        json.RawMessage
	openAnswersJSON   json.RawMessage
	questionStatsJSON json.RawMessage
	podiumStatsJSON   json.RawMessage
	hostNavBuilt      bool
	hostNav           []QuestionNavItem
	hostDoneCount     int
	hostSyncBytes     []byte
}

type stateSyncWire struct {
	Type            string            `json:"type"`
	RoomCode        string            `json:"room_code"`
	QuizTitle       string            `json:"quiz_title"`
	QuizLang        string            `json:"quiz_lang,omitempty"`
	ScoringMode     string            `json:"scoring_mode"`
	Phase           Phase             `json:"phase"`
	IsHost          bool              `json:"is_host"`
	Locked          bool              `json:"locked,omitempty"`
	Paused          bool              `json:"paused,omitempty"`
	Reading         bool              `json:"reading,omitempty"`
	WaitForRead     bool              `json:"wait_for_read,omitempty"`
	PracticeCount   int               `json:"practice_count,omitempty"`
	RemainingMs     int64             `json:"remaining_ms,omitempty"`
	QuestionIndex   int               `json:"question_index"`
	TotalQuestions  int               `json:"total_questions"`
	CompletedCount  int               `json:"completed_count"`
	ScoredTotal     int               `json:"scored_total,omitempty"`
	ScoredCompleted int               `json:"scored_completed,omitempty"`
	QuestionStatus  QuestionStatus    `json:"question_status,omitempty"`
	Questions       []QuestionNavItem `json:"questions,omitempty"`
	ServerNowUnixMs int64             `json:"server_now_unix_ms"`
	EndsAtUnixMs    int64             `json:"ends_at_unix_ms,omitempty"`
	Players         json.RawMessage   `json:"players"`
	Leaderboard     json.RawMessage   `json:"leaderboard,omitempty"`
	Question        json.RawMessage   `json:"question,omitempty"`
	Counts          json.RawMessage   `json:"counts,omitempty"`
	OpenAnswers     json.RawMessage   `json:"open_answers,omitempty"`
	Answered        int               `json:"answered"`
	TotalConnected  int               `json:"total_connected"`
	Self            *PlayerSelfView   `json:"self,omitempty"`
	QuestionStats   json.RawMessage   `json:"question_stats,omitempty"`
	PodiumStats     json.RawMessage   `json:"podium_stats,omitempty"`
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
	scoredTotal, scoredCompleted := r.scoredProgressCounts()

	snap := stateSyncSnapshot{
		nowMs:           time.Now().UTC().UnixMilli(),
		lb:              pubLB,
		rankByID:        rankByID,
		rankDeltaByID:   rankDeltaByID,
		answered:        answered,
		totalConnected:  totalConnected,
		qStatus:         qStatus,
		completed:       len(r.CompletedOrder),
		scoredTotal:     scoredTotal,
		scoredCompleted: scoredCompleted,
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
			Practice:         q.Practice,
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
				snap.openAnswers = r.openAnswerEntriesFrom(rawLB)
			} else {
				ci := q.CorrectIndex
				pq.CorrectIndex = &ci
				snap.counts = r.optionCounts()
			}
			if r.Phase == PhaseQuestionReveal {
				snap.questionStats = r.computeQuestionStats(r.QIndex)
			}
		}
		snap.question = pq
	}

	if r.Phase == PhaseQuestionReveal || r.Phase == PhaseLeaderboard || r.Phase == PhasePodium {
		snap.leaderboard = pubLB
	}
	if r.Phase == PhasePodium {
		snap.podiumStats = r.computePodiumStats()
	}

	snap.playersJSON, _ = json.Marshal(snap.lb)
	if len(snap.playersJSON) == 0 {
		snap.playersJSON = json.RawMessage("[]")
	}
	if len(snap.leaderboard) > 0 {
		snap.leaderboardJSON, _ = json.Marshal(snap.leaderboard)
	}
	if snap.question != nil {
		snap.questionJSON, _ = json.Marshal(snap.question)
	}
	if len(snap.counts) > 0 {
		snap.countsJSON, _ = json.Marshal(snap.counts)
	}
	if len(snap.openAnswers) > 0 {
		snap.openAnswersJSON, _ = json.Marshal(snap.openAnswers)
	}
	if snap.questionStats != nil {
		snap.questionStatsJSON, _ = json.Marshal(snap.questionStats)
	}
	if snap.podiumStats != nil {
		snap.podiumStatsJSON, _ = json.Marshal(snap.podiumStats)
	}
	return snap
}

func (r *Room) broadcastStateSync() {
	snap := r.buildStateSyncSnapshot()
	r.broadcastStateSyncWithSnapshot(&snap)
}

func (r *Room) broadcastStateSyncWithSnapshot(snap *stateSyncSnapshot) {
	lobbyDirty := false
	for _, c := range r.Clients {
		if r.sendStateSyncWithSnapshot(c, snap) {
			lobbyDirty = true
		}
	}
	if lobbyDirty {
		r.syncAfterPlayerDisconnect(r.activeTimer)
	}
}

func (r *Room) buildQuestionSnapshot(idx int) (QuestionSnapshot, error) {
	if r == nil || r.Quiz == nil || idx < 0 || idx >= len(r.Quiz.Questions) {
		return QuestionSnapshot{}, ErrInvalidQuestion
	}
	q := r.Quiz.Questions[idx]
	qType := q.Type
	if qType == "" {
		qType = sheets.QuestionTypeMCQ
	}
	status := QuestionUnplayed
	if idx < len(r.QuestionStatuses) {
		status = r.QuestionStatuses[idx]
	}
	revealed := status == QuestionRevealed

	opts := make([]string, len(q.Options))
	copy(opts, q.Options)

	snap := QuestionSnapshot{
		Index:        idx,
		Total:        len(r.Quiz.Questions),
		Type:         qType,
		Practice:     q.Practice,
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
	answeredCounts := make([]int, len(r.Quiz.Questions))
	for _, p := range r.Players {
		for qIdx := range p.Answers {
			if qIdx >= 0 && qIdx < len(answeredCounts) {
				answeredCounts[qIdx]++
			}
		}
	}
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
			Practice:      q.Practice,
			Prompt:        q.Prompt,
			Status:        st,
			AnsweredCount: answeredCounts[i],
			OptionCount:   len(q.Options),
			ImageURL:      q.ImageURL,
			ImageAlt:      q.ImageAlt,
		})
	}
	return items, completed
}

func (r *Room) sendStateSync(c *ClientConn) {
	snap := r.buildStateSyncSnapshot()
	if r.sendStateSyncWithSnapshot(c, &snap) {
		r.syncAfterPlayerDisconnect(r.activeTimer)
	}
}

func (r *Room) scoredProgressCounts() (scoredTotal, scoredCompleted int) {
	for i, q := range r.Quiz.Questions {
		if q.Practice {
			continue
		}
		scoredTotal++
		if i < len(r.QuestionStatuses) && r.QuestionStatuses[i] == QuestionRevealed {
			scoredCompleted++
		}
	}
	return scoredTotal, scoredCompleted
}

func (r *Room) sendStateSyncWithSnapshot(c *ClientConn, snap *stateSyncSnapshot) bool {
	if c.IsHost && len(snap.hostSyncBytes) > 0 {
		return r.sendToClient(c, snap.hostSyncBytes)
	}
	wire := stateSyncWire{
		Type:            "STATE_SYNC",
		RoomCode:        r.Code,
		QuizTitle:       r.Quiz.Title,
		QuizLang:        r.Quiz.Lang,
		ScoringMode:     r.Quiz.ScoringMode,
		Phase:           r.Phase,
		IsHost:          c.IsHost,
		Locked:          r.Locked,
		Paused:          r.Paused,
		Reading:         r.Reading,
		WaitForRead:     r.WaitForRead,
		PracticeCount:   r.PracticeCount,
		QuestionIndex:   r.QIndex,
		TotalQuestions:  len(r.Quiz.Questions),
		CompletedCount:  snap.completed,
		ScoredTotal:     snap.scoredTotal,
		ScoredCompleted: snap.scoredCompleted,
		QuestionStatus:  snap.qStatus,
		ServerNowUnixMs: snap.nowMs,
		Players:         snap.playersJSON,
		Answered:        snap.answered,
		TotalConnected:  snap.totalConnected,
		Question:        snap.questionJSON,
		Counts:          snap.countsJSON,
		OpenAnswers:     snap.openAnswersJSON,
		Leaderboard:     snap.leaderboardJSON,
		QuestionStats:   snap.questionStatsJSON,
		PodiumStats:     snap.podiumStatsJSON,
	}
	if c.IsHost {
		if !snap.hostNavBuilt {
			snap.hostNav, snap.hostDoneCount = r.hostQuestionNav()
			snap.hostNavBuilt = true
		}
		wire.Questions = snap.hostNav
		wire.CompletedCount = snap.hostDoneCount
	}

	if r.Phase == PhaseQuestionActive {
		if r.Reading {
			wire.RemainingMs = r.readingDuration.Milliseconds()
		} else if r.Paused {
			wire.RemainingMs = r.pausedRemaining.Milliseconds()
		} else {
			wire.EndsAtUnixMs = r.QDeadline.UnixMilli()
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
			lastCorrect := false
			revealedCurrent := r.Phase != PhaseQuestionActive &&
				r.QIndex >= 0 && r.QIndex < len(r.QuestionStatuses) &&
				r.QuestionStatuses[r.QIndex] == QuestionRevealed
			if hasAnswered {
				lastChoice = ans.Choice
				lastText = ans.Text
				if revealedCurrent {
					lastDelta = ans.Points
					lastCorrect = ans.Correct
				}
			}
			if r.Phase == PhaseQuestionActive {
				rankDelta = 0
			}
			wire.Self = &PlayerSelfView{
				ID:          p.ID,
				PublicID:    p.PublicID,
				Name:        p.Name,
				Score:       p.Score,
				Streak:      p.Streak,
				LastDelta:   lastDelta,
				LastCorrect: lastCorrect,
				Rank:        rank,
				RankDelta:   rankDelta,
				HasAnswered: hasAnswered,
				LastChoice:  lastChoice,
				LastText:    lastText,
			}
		}
	}

	data, err := json.Marshal(wire)
	if err != nil {
		return false
	}
	if c.IsHost {
		snap.hostSyncBytes = data
	}
	return r.sendToClient(c, data)
}

func (r *Room) broadcastJSON(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	if r.broadcastBytes(data) {
		r.syncAfterPlayerDisconnect(r.activeTimer)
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
	webhookURL = strings.TrimSpace(webhookURL)
	if webhookURL == "" {
		return
	}
	client := sheets.NewSafeHTTPClient(10 * time.Second)
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	defer client.CloseIdleConnections()
	r.postWebhookSummaryWithClient(client, webhookURL, roomCode, title, standings)
}

func (r *Room) postWebhookSummaryWithClient(client *http.Client, webhookURL, roomCode, title string, standings []PlayerState) {
	webhookURL = strings.TrimSpace(webhookURL)
	if webhookURL == "" {
		log.Printf("webhook url error (room=%s): empty webhook url", roomCode)
		return
	}
	if client == nil {
		log.Printf("webhook client error (room=%s): nil http client", roomCode)
		return
	}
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
	if resp == nil {
		log.Printf("webhook delivery error (room=%s): nil http response", roomCode)
		return
	}
	if resp.Body != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		log.Printf("webhook non-2xx status (room=%s): %d", roomCode, resp.StatusCode)
	}
}
