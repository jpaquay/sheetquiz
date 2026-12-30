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

// RoomCodeLength is the fixed length of generated room codes.
const RoomCodeLength = 6

// MaxRoomCodeRetries bounds collision retries when allocating a unique room code.
const MaxRoomCodeRetries = 16

// DefaultMaxRooms caps concurrent rooms to bound memory on 512Mi instances.
const DefaultMaxRooms = 200

const maxLookupRoomCodeLen = 32

var (
	ErrTooManyRooms      = errors.New("too many active rooms")
	ErrRoomCodeExhausted = errors.New("failed to allocate unique room code")
)

// DefaultEmptyRoomTTL bounds how long an abandoned room with zero connected clients is retained.
const DefaultEmptyRoomTTL = 5 * time.Minute

// Hub manages active quiz rooms and cleans up idle rooms after ttl.
type Hub struct {
	mu       sync.RWMutex
	rooms    map[string]*Room
	ttl      time.Duration
	emptyTTL time.Duration
	maxRooms int
	codeGen  func(int) (string, error)
	ctx      context.Context
	stop     context.CancelFunc
	gcDone   chan struct{}
	stopWG   sync.WaitGroup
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
		codeGen:  generateRoomCode,
		ctx:      ctx,
		stop:     cancel,
		gcDone:   make(chan struct{}),
	}
	go h.gcLoop(gcInterval)
	return h
}

// CreateRoom allocates a unique 6-character room code, starts its actor loop, and registers it.
func (h *Hub) CreateRoom(quiz *sheets.QuizSpec) (*Room, error) {
	if quiz == nil {
		return nil, errors.New("quiz spec is required")
	}
	var expired []*Room
	defer func() {
		h.stopExpired(expired)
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

	codeGen := h.codeGen
	if codeGen == nil {
		codeGen = generateRoomCode
	}
	for range MaxRoomCodeRetries {
		rawCode, err := codeGen(RoomCodeLength)
		if err != nil {
			return nil, err
		}
		code := NormalizeRoomCode(rawCode)
		if !IsValidRoomCode(code) {
			return nil, fmt.Errorf("invalid generated room code")
		}
		if _, exists := h.rooms[code]; exists {
			continue
		}
		r := NewRoom(code, quiz)
		r.Start(h.ctx)
		h.rooms[code] = r
		return r, nil
	}
	return nil, ErrRoomCodeExhausted
}

// NormalizeRoomCode trims surrounding whitespace and uppercases a room code.
func NormalizeRoomCode(code string) string {
	return strings.ToUpper(strings.TrimSpace(code))
}

// IsValidRoomCode reports whether code has exact length RoomCodeLength and uses only roomCodeAlphabet characters.
func IsValidRoomCode(code string) bool {
	if len(code) != RoomCodeLength {
		return false
	}
	for i := 0; i < len(code); i++ {
		if strings.IndexByte(roomCodeAlphabet, code[i]) < 0 {
			return false
		}
	}
	return true
}

func isSafeLookupCode(code string) bool {
	if len(code) == 0 || len(code) > maxLookupRoomCodeLen {
		return false
	}
	for i := 0; i < len(code); i++ {
		ch := code[i]
		if !((ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')) {
			return false
		}
	}
	return true
}

// GetRoom fetches an active room by code (case-insensitive).
func (h *Hub) GetRoom(code string) (*Room, bool) {
	code = NormalizeRoomCode(code)
	if !isSafeLookupCode(code) {
		return nil, false
	}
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
	if len(rooms) > 0 {
		h.stopWG.Add(len(rooms))
	}
	h.mu.Unlock()

	h.stopExpired(rooms)
	<-h.gcDone
	h.stopWG.Wait()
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
	if len(expired) > 0 {
		h.stopWG.Add(len(expired))
	}
	return expired
}

func (h *Hub) stopExpired(expired []*Room) {
	for _, r := range expired {
		func() {
			defer h.stopWG.Done()
			r.Stop()
		}()
	}
}

// SweepExpired stops and deletes rooms that have been idle longer than ttl.
func (h *Hub) SweepExpired() int {
	h.mu.Lock()
	expired := h.collectExpiredLocked(time.Now().UTC())
	h.mu.Unlock()

	h.stopExpired(expired)
	return len(expired)
}

func generateRoomCode(length int) (string, error) {
	if length < 0 {
		return "", fmt.Errorf("generate room code: negative length %d", length)
	}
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
