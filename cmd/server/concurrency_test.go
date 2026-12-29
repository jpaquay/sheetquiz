package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

// setupTestServer creates an httptest.Server with authenticating signer,
// an active Hub, and a pre-created Room with DemoQuiz.
func setupTestServer(t *testing.T) (*httptest.Server, *auth.Signer, *game.Hub, *game.Room) {
	t.Helper()
	signer, err := auth.NewSigner("test-concurrency-signer-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(30*time.Minute, time.Minute)
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})

	mux := http.NewServeMux()
	srv := httptest.NewServer(buildAppHandler(mux, hub, signer, iap, nil, nil, "", "", nil, "", ""))

	quiz := &sheets.QuizSpec{
		SheetID:        "ws-concurrency-sheet",
		Title:          "WS Concurrency Quiz",
		DefaultTimeSec: 10,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question 1 (MCQ)",
				Options:      []string{"Paris", "London", "Berlin"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
			{
				Index:           1,
				Type:            sheets.QuestionTypeText,
				Prompt:          "Question 2 (Text)",
				CorrectIndex:    -1,
				AcceptedAnswers: []string{"Go", "Golang"},
				CorrectAnswer:   "Go",
				TimeSec:         10,
			},
		},
	}

	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	t.Cleanup(func() {
		hub.Close()
		srv.Close()
	})

	return srv, signer, hub, room
}

func readUntilMatch(ctx context.Context, c *websocket.Conn, target string, maxFrames int) (bool, error) {
	for i := 0; i < maxFrames; i++ {
		_, raw, err := c.Read(ctx)
		if err != nil {
			return false, err
		}
		if strings.Contains(string(raw), target) {
			return true, nil
		}
	}
	return false, nil
}

// TestWSConcurrentRoomJoinsLeavesAndReconnect tests concurrent WebSocket
// client connections, disconnections, and reconnects with real HTTP upgrades.
func TestWSConcurrentRoomJoinsLeavesAndReconnect(t *testing.T) {
	srv, signer, _, room := setupTestServer(t)

	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + url.QueryEscape(room.Code)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	const numPlayers = 16
	players := make([]game.PlayerState, numPlayers)
	for i := 0; i < numPlayers; i++ {
		p, err := room.JoinPlayer(ctx, fmt.Sprintf("ConnPlayer_%02d", i))
		if err != nil {
			t.Fatalf("JoinPlayer %d: %v", i, err)
		}
		players[i] = p
	}

	var wg sync.WaitGroup
	wg.Add(numPlayers)

	for i := 0; i < numPlayers; i++ {
		go func(idx int) {
			defer wg.Done()
			token := signer.SignPlayer(room.Code, players[idx].ID)
			dialURL := wsBase + "&token=" + url.QueryEscape(token)

			// 1. Initial connect
			conn1, _, err := websocket.Dial(ctx, dialURL, nil)
			if err != nil {
				t.Errorf("player %d initial dial: %v", idx, err)
				return
			}

			// Read until STATE_SYNC (may receive concurrent LOBBY_UPDATE frames from sibling joins)
			found, err := readUntilMatch(ctx, conn1, "STATE_SYNC", 10)
			if err != nil || !found {
				t.Errorf("player %d initial STATE_SYNC: found=%v err=%v", idx, found, err)
			}

			// 2. Disconnect conn1
			_ = conn1.Close(websocket.StatusNormalClosure, "reconnecting")

			// 3. Reconnect conn2 with same token
			conn2, _, err := websocket.Dial(ctx, dialURL, nil)
			if err != nil {
				t.Errorf("player %d reconnect dial: %v", idx, err)
				return
			}
			defer conn2.Close(websocket.StatusNormalClosure, "done")

			// Read state sync on reconnected socket
			found2, err := readUntilMatch(ctx, conn2, "STATE_SYNC", 10)
			if err != nil || !found2 {
				t.Errorf("player %d reconnect STATE_SYNC: found=%v err=%v", idx, found2, err)
			}
		}(i)
	}
	wg.Wait()
}

// TestWSSimultaneousAnswerSubmissionsAndScoringRace tests real WebSocket clients
// submitting answers simultaneously under the race detector.
func TestWSSimultaneousAnswerSubmissionsAndScoringRace(t *testing.T) {
	srv, signer, _, room := setupTestServer(t)

	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + url.QueryEscape(room.Code)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	// Connect host WS
	hostURL := wsBase + "&token=" + url.QueryEscape(signer.SignHost(room.Code))
	hostConn, _, err := websocket.Dial(ctx, hostURL, nil)
	if err != nil {
		t.Fatalf("host dial: %v", err)
	}
	defer hostConn.Close(websocket.StatusNormalClosure, "")

	// Read host initial state sync
	found, err := readUntilMatch(ctx, hostConn, "STATE_SYNC", 5)
	if err != nil || !found {
		t.Fatalf("host initial read: found=%v err=%v", found, err)
	}

	const numPlayers = 12
	playerConns := make([]*websocket.Conn, numPlayers)
	playerIDs := make([]string, numPlayers)

	for i := 0; i < numPlayers; i++ {
		p, err := room.JoinPlayer(ctx, fmt.Sprintf("WSScorer_%02d", i))
		if err != nil {
			t.Fatalf("JoinPlayer %d: %v", i, err)
		}
		playerIDs[i] = p.ID
		token := signer.SignPlayer(room.Code, p.ID)
		conn, _, err := websocket.Dial(ctx, wsBase+"&token="+url.QueryEscape(token), nil)
		if err != nil {
			t.Fatalf("player %d dial: %v", i, err)
		}
		playerConns[i] = conn
		defer conn.Close(websocket.StatusNormalClosure, "")

		// Read player initial state sync
		found, err := readUntilMatch(ctx, conn, "STATE_SYNC", 10)
		if err != nil || !found {
			t.Fatalf("player %d initial read: found=%v err=%v", i, found, err)
		}
	}

	// Host advances to Question 0
	hostCmd := `{"type":"HOST_NEXT"}`
	if err := hostConn.Write(ctx, websocket.MessageText, []byte(hostCmd)); err != nil {
		t.Fatalf("host write HOST_NEXT: %v", err)
	}

	// Wait until all players receive QUESTION_ACTIVE so registration lobby updates are cleared
	for i := 0; i < numPlayers; i++ {
		found, err := readUntilMatch(ctx, playerConns[i], "QUESTION_ACTIVE", 25)
		if err != nil || !found {
			t.Fatalf("player %d waiting for QUESTION_ACTIVE: found=%v err=%v", i, found, err)
		}
	}

	// All players submit answers concurrently over WebSocket
	var answWg sync.WaitGroup
	answWg.Add(numPlayers)
	var acksReceived atomic.Int32

	for i := 0; i < numPlayers; i++ {
		go func(idx int, c *websocket.Conn) {
			defer answWg.Done()
			choice := 0 // Correct choice is 0 (Paris)
			if idx%2 == 1 {
				choice = 1 // London
			}
			ansPayload := fmt.Sprintf(`{"type":"PLAYER_ANSWER","question_index":0,"choice":%d}`, choice)
			if err := c.Write(ctx, websocket.MessageText, []byte(ansPayload)); err != nil {
				t.Errorf("player %d write answer: %v", idx, err)
				return
			}
			// Attempt duplicate answer immediately
			_ = c.Write(ctx, websocket.MessageText, []byte(ansPayload))

			// Read frames until we receive ANSWER_ACK
			foundAck, err := readUntilMatch(ctx, c, "ANSWER_ACK", 15)
			if err == nil && foundAck {
				acksReceived.Add(1)
			} else {
				t.Errorf("player %d waiting for ANSWER_ACK: found=%v err=%v", idx, foundAck, err)
			}
		}(i, playerConns[i])
	}
	answWg.Wait()

	if int(acksReceived.Load()) < numPlayers {
		t.Fatalf("expected all %d players to receive ANSWER_ACK, got %d", numPlayers, acksReceived.Load())
	}

	// Verify all connected players answered triggered reveal
	standings, err := room.Standings(ctx)
	if err != nil {
		t.Fatalf("Standings: %v", err)
	}
	if len(standings) != numPlayers {
		t.Fatalf("expected %d players in standings, got %d", numPlayers, len(standings))
	}
}

// TestWSMalformedPayloadsUnderRace verifies that real WebSocket connections
// sending invalid JSON, binary frames, oversized frames, and spoofed host
// commands are handled safely without panicking, deadlocking, or data races.
func TestWSMalformedPayloadsUnderRace(t *testing.T) {
	srv, signer, _, room := setupTestServer(t)

	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + url.QueryEscape(room.Code)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	p, err := room.JoinPlayer(ctx, "Attacker")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}

	token := signer.SignPlayer(room.Code, p.ID)
	dialURL := wsBase + "&token=" + url.QueryEscape(token)

	conn, _, err := websocket.Dial(ctx, dialURL, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	// Read initial state sync
	found, err := readUntilMatch(ctx, conn, "STATE_SYNC", 5)
	if err != nil || !found {
		t.Fatalf("initial read: found=%v err=%v", found, err)
	}

	// Ongoing reader to process inbound server messages and control frames
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			_, _, rerr := conn.Read(ctx)
			if rerr != nil {
				return
			}
		}
	}()

	malformedFrames := []struct {
		msgType websocket.MessageType
		payload []byte
	}{
		{websocket.MessageText, []byte("{not valid json")},
		{websocket.MessageText, []byte(`{"type": null}`)},
		{websocket.MessageText, []byte(`{"type": "UNKNOWN_ACTION_HERE"}`)},
		{websocket.MessageText, []byte(`{"type": "HOST_NEXT"}`)}, // Spoofed host action from player
		{websocket.MessageText, []byte(`{"type": "HOST_KICK", "target_player_id": "none"}`)},
		{websocket.MessageText, []byte(`{"type": "PLAYER_ANSWER", "question_index": -500, "choice": -1}`)},
		{websocket.MessageText, []byte(`{"type": "PLAYER_ANSWER", "question_index": 999999, "choice": 999999}`)},
		{websocket.MessageBinary, []byte{0x00, 0x01, 0x02, 0xff, 0xfe}}, // Binary frame
		{websocket.MessageText, []byte(`{"type": "PLAYER_ANSWER", "text": "` + strings.Repeat("x", 2000) + `"}`)},
	}

	for i, mf := range malformedFrames {
		if err := conn.Write(ctx, mf.msgType, mf.payload); err != nil {
			t.Fatalf("frame %d write error: %v", i, err)
		}
	}

	// Verify the connection remains alive and responsive with a ping
	pingCtx, pingCancel := context.WithTimeout(ctx, 2*time.Second)
	defer pingCancel()
	if err := conn.Ping(pingCtx); err != nil {
		t.Fatalf("ping failed after malformed frames: %v", err)
	}

	// Room state must remain intact
	info, err := room.Info(ctx)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.PlayerCount != 1 {
		t.Fatalf("expected 1 player, got %d", info.PlayerCount)
	}
}
