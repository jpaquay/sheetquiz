package game

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

// Excludes visually ambiguous 0/O and 1/I/L characters.
const roomCodeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

// DefaultMaxRooms caps concurrent rooms to bound memory on 512Mi instances.
const DefaultMaxRooms = 200

var ErrTooManyRooms = errors.New("too many active rooms")

// DefaultEmptyRoomTTL bounds how long an abandoned room with zero connected clients is retained.
const DefaultEmptyRoomTTL = 5 * time.Minute

// Hub manages active quiz rooms and cleans up idle rooms after ttl.
type Hub struct {
	mu       sync.RWMutex
	rooms    map[string]*Room
	ttl      time.Duration
	emptyTTL time.Duration
	maxRooms int
	ctx      context.Context
	stop     context.CancelFunc
	gcDone   chan struct{}
}

// NewHub initializes a Hub with DefaultMaxRooms and starts its background TTL garbage collector.
func NewHub(ttl, gcInterval time.Duration) *Hub {
	return NewHubWithMaxRooms(ttl, gcInterval, DefaultMaxRooms)
}

// NewHubWithMaxRooms initializes a Hub with an explicit concurrent room limit.
func NewHubWithMaxRooms(ttl, gcInterval time.Duration, maxRooms int) *Hub {
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}
	if gcInterval <= 0 {
		gcInterval = time.Minute
	}
	if maxRooms <= 0 {
		maxRooms = DefaultMaxRooms
	}
	emptyTTL := ttl
	if DefaultEmptyRoomTTL < emptyTTL {
		emptyTTL = DefaultEmptyRoomTTL
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &Hub{
		rooms:    make(map[string]*Room),
		ttl:      ttl,
		emptyTTL: emptyTTL,
		maxRooms: maxRooms,
		ctx:      ctx,
		stop:     cancel,
		gcDone:   make(chan struct{}),
	}
	go h.gcLoop(gcInterval)
	return h
}

// CreateRoom allocates a unique 6-character room code, starts its actor loop, and registers it.
func (h *Hub) CreateRoom(quiz *sheets.QuizSpec) (*Room, error) {
	var expired []*Room
	defer func() {
		for _, r := range expired {
			r.Stop()
		}
	}()

	h.mu.Lock()
	defer h.mu.Unlock()

	if h.ctx.Err() != nil {
		return nil, ErrRoomClosed
	}

	if len(h.rooms) >= h.maxRooms {
		expired = h.collectExpiredLocked(time.Now().UTC())
	}
	if len(h.rooms) >= h.maxRooms {
		return nil, ErrTooManyRooms
	}

	for range 16 {
		code, err := generateRoomCode(6)
		if err != nil {
			return nil, err
		}
		if _, exists := h.rooms[code]; exists {
			continue
		}
		r := NewRoom(code, quiz)
		r.Start(h.ctx)
		h.rooms[code] = r
		return r, nil
	}
	return nil, fmt.Errorf("failed to allocate unique room code")
}

// GetRoom fetches an active room by code (case-insensitive).
func (h *Hub) GetRoom(code string) (*Room, bool) {
	code = strings.ToUpper(strings.TrimSpace(code))
	h.mu.RLock()
	defer h.mu.RUnlock()
	r, ok := h.rooms[code]
	return r, ok
}

// Close stops all active rooms and the garbage collector.
func (h *Hub) Close() {
	h.stop()
	h.mu.Lock()
	rooms := make([]*Room, 0, len(h.rooms))
	for _, r := range h.rooms {
		rooms = append(rooms, r)
	}
	h.rooms = make(map[string]*Room)
	h.mu.Unlock()

	for _, r := range rooms {
		r.Stop()
	}
	<-h.gcDone
}

func (h *Hub) gcLoop(interval time.Duration) {
	defer close(h.gcDone)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-ticker.C:
			h.SweepExpired()
		}
	}
}

func (h *Hub) collectExpiredLocked(now time.Time) []*Room {
	var expired []*Room
	for code, r := range h.rooms {
		idle := now.Sub(r.LastActivity())
		if idle > h.ttl || (r.ConnectedCount() == 0 && idle > h.emptyTTL) {
			delete(h.rooms, code)
			expired = append(expired, r)
		}
	}
	return expired
}

// SweepExpired stops and deletes rooms that have been idle longer than ttl.
func (h *Hub) SweepExpired() int {
	h.mu.Lock()
	expired := h.collectExpiredLocked(time.Now().UTC())
	h.mu.Unlock()

	for _, r := range expired {
		r.Stop()
	}
	return len(expired)
}

func generateRoomCode(length int) (string, error) {
	max := big.NewInt(int64(len(roomCodeAlphabet)))
	out := make([]byte, length)
	for i := range out {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", fmt.Errorf("generate room code: %w", err)
		}
		out[i] = roomCodeAlphabet[n.Int64()]
	}
	return string(out), nil
}
