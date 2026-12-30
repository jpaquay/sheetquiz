package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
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

func TestIPRateLimiterLRUPromotionRefillClampAndStaleBatch(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	lim := newIPRateLimiterWithCap(2, time.Minute, 3)
	lim.nowFn = func() time.Time { return now }

	// Fill cap: A, B, C (oldest->newest: A, B, C).
	for _, ip := range []string{"198.51.100.1", "198.51.100.2", "198.51.100.3"} {
		if !lim.Allow(ip) {
			t.Fatalf("first Allow(%s) should succeed", ip)
		}
	}
	// Promote A to MRU by calling it again (exhausts A's burst of 2).
	if !lim.Allow("198.51.100.1") {
		t.Fatal("second Allow(A) should succeed")
	}
	// Inserting D must evict B (the LRU entry), keeping A and C.
	if !lim.Allow("198.51.100.4") {
		t.Fatal("first Allow(D) should succeed")
	}
	if _, ok := lim.buckets["198.51.100.2"]; ok {
		t.Fatal("coldest entry B should have been evicted")
	}
	if lim.Allow("198.51.100.1") {
		t.Fatal("hot entry A should remain tracked and exhausted")
	}

	// Token refill clamps to burst (2), never banking extra tokens over long idle periods.
	now = now.Add(5 * time.Minute)
	if !lim.Allow("198.51.100.1") || !lim.Allow("198.51.100.1") {
		t.Fatal("expected burst=2 tokens after refill")
	}
	if lim.Allow("198.51.100.1") {
		t.Fatal("expected 3rd token rejected due to burst clamping")
	}

	// Exact staleTTL boundary: entry at now - staleTTL is NOT evicted; -1ns IS evicted.
	lim2 := newIPRateLimiterWithCap(2, time.Minute, 10)
	lim2.nowFn = func() time.Time { return now }
	if !lim2.Allow("198.51.100.10") {
		t.Fatal("insert exact-boundary entry")
	}
	now = now.Add(defaultRateLimitStaleTTL)
	if !lim2.Allow("198.51.100.11") {
		t.Fatal("insert probe at exact staleTTL")
	}
	if _, ok := lim2.buckets["198.51.100.10"]; !ok {
		t.Fatal("entry at exact staleTTL boundary should not be evicted before strict expiry")
	}
	now = now.Add(time.Nanosecond)
	if !lim2.Allow("198.51.100.12") {
		t.Fatal("insert probe at staleTTL+1ns")
	}
	if _, ok := lim2.buckets["198.51.100.10"]; ok {
		t.Fatal("entry older than staleTTL by 1ns should be evicted")
	}

	// Stale pruning batch limit (> 64 stale entries) drains up to 64 per insert.
	lim3 := newIPRateLimiterWithCap(1, time.Minute, 200)
	t0 := time.Date(2026, 12, 30, 13, 0, 0, 0, time.UTC)
	lim3.nowFn = func() time.Time { return t0 }
	for i := 0; i < 80; i++ {
		lim3.Allow("203.0.113." + strconv.Itoa(i))
	}
	t1 := t0.Add(defaultRateLimitStaleTTL + time.Second)
	lim3.nowFn = func() time.Time { return t1 }
	lim3.Allow("198.51.100.99")
	if got := len(lim3.buckets); got != 17 {
		// 80 stale - 64 pruned + 1 new = 17.
		t.Fatalf("buckets after single stale prune pass = %d, want 17", got)
	}

	// rateLimitMiddleware returns 429 + Retry-After: 5 + JSON error.
	mwLim := newIPRateLimiter(1, time.Minute)
	mw := rateLimitMiddleware(mwLim, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodGet, "/test", nil)
	req1.RemoteAddr = "203.0.113.50:1234"
	mw.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first request status = %d, want 200", rec1.Code)
	}
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/test", nil)
	req2.RemoteAddr = "203.0.113.50:5678"
	mw.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusTooManyRequests || rec2.Header().Get("Retry-After") != "5" {
		t.Fatalf("rate-limited response status=%d Retry-After=%q, want 429/5", rec2.Code, rec2.Header().Get("Retry-After"))
	}
	var errBody map[string]string
	if err := json.Unmarshal(rec2.Body.Bytes(), &errBody); err != nil || errBody["error"] == "" {
		t.Fatalf("expected JSON error body, got %q (err=%v)", rec2.Body.String(), err)
	}
}

func TestClientIPProxyAndIPv6MaskingEdgeCases(t *testing.T) {
	cases := []struct {
		name       string
		remoteAddr string
		xff        string
		want       string
	}{
		{
			name:       "untrusted remote ignores XFF",
			remoteAddr: "198.51.100.7:4321",
			xff:        "203.0.113.99",
			want:       "198.51.100.7",
		},
		{
			name:       "trusted proxy skips invalid private cgnat and loopback from right",
			remoteAddr: "10.0.0.1:8080",
			xff:        "203.0.113.1, 198.51.100.22, not-an-ip, 100.64.0.5, 192.168.1.2, 127.0.0.1",
			want:       "198.51.100.22",
		},
		{
			name:       "trusted proxy with all-internal XFF falls back to RemoteAddr",
			remoteAddr: "127.0.0.1:9000",
			xff:        "10.1.2.3, 100.64.0.1, ::1",
			want:       "127.0.0.1",
		},
		{
			name:       "IPv6 masked to /64",
			remoteAddr: "[2001:db8:abcd:0012:ffff:1234:5678:9abc]:443",
			want:       "2001:db8:abcd:12::",
		},
		{
			name:       "bare IP without port",
			remoteAddr: "203.0.113.77",
			want:       "203.0.113.77",
		},
		{
			name:       "non-IP remote host preserved",
			remoteAddr: "client-host:5555",
			want:       "client-host",
		},
		{
			name:       "empty remote returns unknown",
			remoteAddr: "",
			want:       "unknown",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tc.remoteAddr
			if tc.xff != "" {
				req.Header.Set("X-Forwarded-For", tc.xff)
			}
			if got := clientIP(req); got != tc.want {
				t.Fatalf("clientIP() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWSMsgRateLimiterHostVsPlayerDeterministic(t *testing.T) {
	// Player limiter: burst=30, rate=15/s.
	pl := newWSMsgRateLimiter(false)
	for i := 0; i < 30; i++ {
		if !pl.allow() {
			t.Fatalf("player allow %d unexpectedly rejected", i)
		}
	}
	if pl.allow() {
		t.Fatal("player 31st message should be rate-limited")
	}
	// Backdate lastSeen by 200ms -> 0.2 * 15 = 3 tokens refilled.
	pl.lastSeen = time.Now().Add(-200 * time.Millisecond)
	for i := 0; i < 3; i++ {
		if !pl.allow() {
			t.Fatalf("player refilled token %d unexpectedly rejected", i)
		}
	}
	if pl.allow() {
		t.Fatal("player should be exhausted again after 3 refilled tokens")
	}
	// Long idle clamps to burst (30).
	pl.lastSeen = time.Now().Add(-10 * time.Minute)
	for i := 0; i < 30; i++ {
		if !pl.allow() {
			t.Fatalf("player post-idle allow %d rejected", i)
		}
	}
	if pl.allow() {
		t.Fatal("player post-idle tokens should clamp at burst=30")
	}

	// Host limiter: burst=120, rate=60/s.
	hl := newWSMsgRateLimiter(true)
	for i := 0; i < 120; i++ {
		if !hl.allow() {
			t.Fatalf("host allow %d unexpectedly rejected", i)
		}
	}
	if hl.allow() {
		t.Fatal("host 121st message should be rate-limited")
	}
	hl.lastSeen = time.Now().Add(-50 * time.Millisecond)
	for i := 0; i < 3; i++ {
		if !hl.allow() {
			t.Fatalf("host refilled token %d unexpectedly rejected", i)
		}
	}
	if hl.allow() {
		t.Fatal("host should be exhausted again after 3 refilled tokens")
	}
}

func TestWSConnTrackerEdgeCases(t *testing.T) {
	var nilTracker *wsConnTracker
	if !nilTracker.acquire() {
		t.Fatal("nil tracker acquire should succeed")
	}
	nilTracker.release()

	zero := int32(0)
	unbounded := &wsConnTracker{limit: &zero}
	if !unbounded.acquire() || !unbounded.acquire() {
		t.Fatal("limit<=0 tracker should always allow acquire")
	}
	unbounded.release()
	unbounded.release()

	noLimit := &wsConnTracker{}
	if !noLimit.acquire() {
		t.Fatal("tracker with nil limit pointer should allow acquire")
	}
	noLimit.release()

	capVal := int32(4)
	capped := &wsConnTracker{limit: &capVal}
	var maxSeen atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				if capped.acquire() {
					cur := capped.active.Load()
					for {
						prev := maxSeen.Load()
						if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
							break
						}
					}
					capped.release()
				}
			}
		}()
	}
	wg.Wait()
	if maxSeen.Load() > capVal {
		t.Fatalf("wsConnTracker exceeded cap: maxSeen=%d cap=%d", maxSeen.Load(), capVal)
	}
	if capped.active.Load() != 0 {
		t.Fatalf("wsConnTracker active leak: got %d, want 0", capped.active.Load())
	}
}

func TestWSMalformedFramesBoundaryAndSpoofedBinary(t *testing.T) {
	signer, err := auth.NewSigner("ws-malformed-cov-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	limit := int32(8)
	tracker := &wsConnTracker{limit: &limit}
	mux := http.NewServeMux()
	mux.Handle("GET /ws", handleWS(hub, signer, nil, tracker))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + url.QueryEscape(room.Code)
	host := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(signer.SignHost(room.Code)), nil)
	defer host.close()
	host.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "host lobby")

	attacker, err := room.JoinPlayer(ctx, "FrameFuzzer")
	if err != nil {
		t.Fatalf("JoinPlayer attacker: %v", err)
	}
	victim, err := room.JoinPlayer(ctx, "HonestPlayer")
	if err != nil {
		t.Fatalf("JoinPlayer victim: %v", err)
	}

	cAtk := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(signer.SignPlayer(room.Code, attacker.ID)), nil)
	defer cAtk.close()
	cVic := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(signer.SignPlayer(room.Code, victim.ID)), nil)
	defer cVic.close()
	cAtk.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "attacker lobby")
	cVic.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "victim lobby")

	malformed := []struct {
		typ  websocket.MessageType
		data []byte
	}{
		{websocket.MessageText, []byte("{")},
		{websocket.MessageText, []byte(`[1,2,3]`)},
		{websocket.MessageText, []byte(`"just-a-string"`)},
		{websocket.MessageText, []byte(`42`)},
		{websocket.MessageText, []byte(`true`)},
		{websocket.MessageText, []byte(`null`)},
		{websocket.MessageText, []byte(`{"type":"HOST_NEXT"} trailing-garbage`)},
		{websocket.MessageText, []byte(`{"type":123}`)},
		{websocket.MessageText, []byte(`{"type":"PLAYER_ANSWER","question_index":"zero","choice":"bad"}`)},
		{websocket.MessageText, []byte(`{"type":"HOST_LOCK","locked":"true"}`)},
		{websocket.MessageText, []byte(`{"type":"HOST_EXTEND_TIMER","seconds":"99"}`)},
		// Spoofed is_host and player_id in both text and binary frames.
		{websocket.MessageText, []byte(`{"type":"HOST_NEXT","is_host":true,"player_id":"` + victim.ID + `"}`)},
		{websocket.MessageBinary, []byte(`{"type":"HOST_LOCK","is_host":true,"locked":true}`)},
		{websocket.MessageBinary, []byte{}},
		{websocket.MessageBinary, []byte{0xff, 0xfe, 0x00, 0x01}},
	}
	for i, frame := range malformed {
		if err := cAtk.conn.Write(ctx, frame.typ, frame.data); err != nil {
			t.Fatalf("malformed frame %d write: %v", i, err)
		}
	}

	// Exact wsReadLimitBytes (4096) valid JSON frame must keep connection alive.
	prefix := `{"type":"UNKNOWN","pad":"`
	suffix := `"}`
	exactPayload := prefix + strings.Repeat("A", wsReadLimitBytes-len(prefix)-len(suffix)) + suffix
	if len(exactPayload) != wsReadLimitBytes {
		t.Fatalf("exactPayload len = %d, want %d", len(exactPayload), wsReadLimitBytes)
	}
	if err := cAtk.conn.Write(ctx, websocket.MessageText, []byte(exactPayload)); err != nil {
		t.Fatalf("exact limit frame write: %v", err)
	}
	if err := cAtk.conn.Ping(ctx); err != nil {
		t.Fatalf("ping after malformed + exact-limit frames failed: %v", err)
	}

	// Room state must remain completely untouched in LOBBY, unlocked, 2 players.
	info, err := room.Info(ctx)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.Phase != game.PhaseLobby || info.Locked || info.PlayerCount != 2 {
		t.Fatalf("malformed/spoofed frames mutated room state: %+v", info)
	}

	// Send raw invalid UTF-8 text frame over TCP followed by a Ping frame;
	// handleWS drops invalid JSON/UTF-8 safely and still answers with Pong.
	sendRawInvalidUTF8WS(t, srv.Listener.Addr().String(), "/ws?room="+url.QueryEscape(room.Code)+"&token="+url.QueryEscape(signer.SignPlayer(room.Code, attacker.ID)))

	// wsReadLimitBytes+1 closes attacker cleanly while victim remains online.
	oversized := `{"type":"UNKNOWN","pad":"` + strings.Repeat("B", wsReadLimitBytes-len(prefix)-len(suffix)+1) + `"}`
	if len(oversized) != wsReadLimitBytes+1 {
		t.Fatalf("oversized len = %d, want %d", len(oversized), wsReadLimitBytes+1)
	}
	_ = cAtk.conn.Write(ctx, websocket.MessageText, []byte(oversized))
	select {
	case <-cAtk.doneCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for oversized conn close")
	}

	if err := cVic.conn.Ping(ctx); err != nil {
		t.Fatalf("honest victim affected by attacker frames: %v", err)
	}
}

func TestWSHostFailoverAndRateLimitIsolation(t *testing.T) {
	signer, err := auth.NewSigner("ws-failover-rl-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	limit := int32(16)
	tracker := &wsConnTracker{limit: &limit}
	mux := http.NewServeMux()
	mux.Handle("GET /ws", handleWS(hub, signer, nil, tracker))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + url.QueryEscape(room.Code)
	hostURL := wsBase + "&token=" + url.QueryEscape(signer.SignHost(room.Code))

	host1 := dialWSTestClient(t, ctx, hostURL, nil)
	host1.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "host1 lobby")

	spammer, err := room.JoinPlayer(ctx, "Spammer")
	if err != nil {
		t.Fatalf("JoinPlayer spammer: %v", err)
	}
	honest, err := room.JoinPlayer(ctx, "Honest")
	if err != nil {
		t.Fatalf("JoinPlayer honest: %v", err)
	}
	cSpam := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(signer.SignPlayer(room.Code, spammer.ID)), nil)
	defer cSpam.close()
	cHon := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(signer.SignPlayer(room.Code, honest.ID)), nil)
	defer cHon.close()
	cSpam.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "spammer lobby")
	cHon.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "honest lobby")

	// Host1 starts Q0.
	if err := host1.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_NEXT"}`)); err != nil {
		t.Fatalf("host1 HOST_NEXT: %v", err)
	}
	cHon.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 0 }, "honest q0")

	// Spammer floods far past player wsMsgRateLimiter burst (30); must not stall host or honest player.
	for i := 0; i < 80; i++ {
		if err := cSpam.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_NEXT"}`)); err != nil {
			t.Fatalf("spam write %d: %v", i, err)
		}
	}

	// Host1 disconnects abruptly; host2 fails over and takes control cleanly.
	host1.close()
	host2 := dialWSTestClient(t, ctx, hostURL, nil)
	defer host2.close()
	sync2 := host2.waitSync(t, ctx, func(m game.StateSyncMsg) bool {
		return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 0
	}, "host2 failover q0")
	if !sync2.IsHost || len(sync2.Questions) == 0 {
		t.Fatalf("host2 missing host metadata after failover: is_host=%v questions=%d", sync2.IsHost, len(sync2.Questions))
	}

	// Honest player submits answer and receives ACK despite spammer flood.
	if err := cHon.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"PLAYER_ANSWER","question_index":0,"choice":0}`)); err != nil {
		t.Fatalf("honest answer write: %v", err)
	}
	if ack := cHon.waitAck(t, ctx); !ack.Accepted {
		t.Fatalf("expected honest ack accepted, got %+v", ack)
	}

	// Failover host2 advances to REVEAL -> PODIUM.
	if err := host2.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_NEXT"}`)); err != nil {
		t.Fatalf("host2 reveal: %v", err)
	}
	host2.waitReveal(t, ctx)

	// Closing the room while clients are connected must disconnect all sockets and release tracker slots.
	room.Stop()
	for name, tc := range map[string]*wsTestClient{"host2": host2, "cHon": cHon, "cSpam": cSpam} {
		select {
		case <-tc.doneCh:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s close after room.Stop", name)
		}
	}
	waitWSActiveZero(t, tracker, 3*time.Second)
}

func sendRawInvalidUTF8WS(t *testing.T, addr, reqPath string) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("raw tcp dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	var keyRaw [16]byte
	if _, err := rand.Read(keyRaw[:]); err != nil {
		t.Fatalf("rand key: %v", err)
	}
	wsKey := base64.StdEncoding.EncodeToString(keyRaw[:])
	handshake := "GET " + reqPath + " HTTP/1.1\r\n" +
		"Host: " + addr + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + wsKey + "\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := conn.Write([]byte(handshake)); err != nil {
		t.Fatalf("write handshake: %v", err)
	}
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("unexpected upgrade status: %q (err=%v)", statusLine, err)
	}
	sum := sha1.Sum([]byte(wsKey + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	wantAccept := base64.StdEncoding.EncodeToString(sum[:])
	sawAccept := false
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read handshake header: %v", err)
		}
		if line == "\r\n" {
			break
		}
		if strings.HasPrefix(strings.ToLower(line), "sec-websocket-accept:") && strings.Contains(line, wantAccept) {
			sawAccept = true
		}
	}
	if !sawAccept {
		t.Fatal("missing or mismatched Sec-WebSocket-Accept header")
	}

	// Send FIN=1, opcode=0x1 (text), MASK=1, payload = invalid UTF-8 bytes 0xff 0xfe 0xfd.
	payload := []byte{0xff, 0xfe, 0xfd}
	mask := []byte{0x12, 0x34, 0x56, 0x78}
	frame := []byte{0x81, 0x80 | byte(len(payload))}
	frame = append(frame, mask...)
	for i, b := range payload {
		frame = append(frame, b^mask[i%4])
	}
	if _, err := conn.Write(frame); err != nil {
		t.Fatalf("write invalid UTF-8 frame: %v", err)
	}

	// Send a masked Ping frame (opcode 0x9) with a short payload and wait for matching Pong (0xA).
	pingData := []byte("ok")
	pingFrame := []byte{0x89, 0x80 | byte(len(pingData))}
	pingFrame = append(pingFrame, mask...)
	for i, b := range pingData {
		pingFrame = append(pingFrame, b^mask[i%4])
	}
	if _, err := conn.Write(pingFrame); err != nil {
		t.Fatalf("write ping frame: %v", err)
	}

	for {
		hdr := make([]byte, 2)
		if _, err := io.ReadFull(br, hdr); err != nil {
			t.Fatalf("read ws frame header after invalid UTF-8: %v", err)
		}
		opcode := hdr[0] & 0x0f
		pLen := uint64(hdr[1] & 0x7f)
		switch pLen {
		case 126:
			ext := make([]byte, 2)
			if _, err := io.ReadFull(br, ext); err != nil {
				t.Fatalf("read ext16 len: %v", err)
			}
			pLen = uint64(ext[0])<<8 | uint64(ext[1])
		case 127:
			ext := make([]byte, 8)
			if _, err := io.ReadFull(br, ext); err != nil {
				t.Fatalf("read ext64 len: %v", err)
			}
			pLen = 0
			for _, b := range ext {
				pLen = (pLen << 8) | uint64(b)
			}
		}
		if pLen > 0 {
			body := make([]byte, pLen)
			if _, err := io.ReadFull(br, body); err != nil {
				t.Fatalf("read ws frame payload: %v", err)
			}
			if opcode == 0x0a && string(body) == string(pingData) {
				return
			}
		} else if opcode == 0x0a {
			return
		}
		if opcode == 0x08 {
			// Server chose to close cleanly on invalid UTF-8 — also acceptable.
			return
		}
	}
}
