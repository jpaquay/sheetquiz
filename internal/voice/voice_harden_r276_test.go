package voice

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

func wsURLFromHTTPServerR276(srvURL string) string {
	return "ws" + strings.TrimPrefix(srvURL, "http")
}

func TestVoiceHardenR276OriginValidationAndConfigBoundaries(t *testing.T) {
	t.Run("isAllowedWSOrigin strict matrix", func(t *testing.T) {
		if isAllowedWSOrigin(nil, nil) {
			t.Fatal("nil request must be rejected")
		}

		// Empty Origin allowed.
		rEmpty := httptest.NewRequest(http.MethodGet, "/api/voice/ws", nil)
		rEmpty.Host = "quiz.example.invalid"
		if !isAllowedWSOrigin(rEmpty, nil) {
			t.Fatal("empty Origin must be allowed")
		}

		// Multiple Origin headers rejected.
		rMulti := httptest.NewRequest(http.MethodGet, "/api/voice/ws", nil)
		rMulti.Host = "quiz.example.invalid"
		rMulti.Header.Add("Origin", "https://quiz.example.invalid")
		rMulti.Header.Add("Origin", "https://quiz.example.invalid")
		if isAllowedWSOrigin(rMulti, nil) {
			t.Fatal("multiple Origin headers must be rejected")
		}

		// Case-insensitive host match and wildcard pattern ignored.
		rHost := httptest.NewRequest(http.MethodGet, "/api/voice/ws", nil)
		rHost.Host = "Quiz.Example.Invalid"
		rHost.Header.Set("Origin", "http://quiz.example.invalid")
		if !isAllowedWSOrigin(rHost, nil) {
			t.Fatal("case-insensitive host match must succeed")
		}
		rEvil := httptest.NewRequest(http.MethodGet, "/api/voice/ws", nil)
		rEvil.Host = "quiz.example.invalid"
		rEvil.Header.Set("Origin", "https://attacker.example.invalid")
		if isAllowedWSOrigin(rEvil, []string{"", "*"}) {
			t.Fatal("empty and '*' patterns must not allow arbitrary origins")
		}
		if !isAllowedWSOrigin(rEvil, []string{"*.example.invalid"}) {
			t.Fatal("glob pattern *.example.invalid should match attacker.example.invalid")
		}

		// HTTP origin over HTTPS request rejected.
		rDowngrade := httptest.NewRequest(http.MethodGet, "/api/voice/ws", nil)
		rDowngrade.TLS = &tls.ConnectionState{}
		rDowngrade.Host = "quiz.example.invalid"
		rDowngrade.Header.Set("Origin", "http://quiz.example.invalid")
		if isAllowedWSOrigin(rDowngrade, nil) {
			t.Fatal("http Origin on TLS request must be rejected")
		}

		// Malformed origins rejected.
		for _, bad := range []string{
			"ftp://quiz.example.invalid",
			"https://user:pass@quiz.example.invalid",
			"https://quiz.example.invalid/path",
			"https://quiz.example.invalid?x=1",
			"https://quiz.example.invalid?",
			"https://quiz.example.invalid#frag",
			"https://quiz.example.invalid\\",
			"https://quiz.example.invalid:",
			"https://quiz.example.invalid:0",
			"https://quiz.example.invalid:65536",
			"https://quiz.example.invalid:080",
			"https://quiz\u200b.example.invalid",
		} {
			r := httptest.NewRequest(http.MethodGet, "/api/voice/ws", nil)
			r.Host = "quiz.example.invalid"
			r.Header.Set("Origin", bad)
			if isAllowedWSOrigin(r, []string{"quiz.example.invalid"}) {
				t.Fatalf("bad Origin %q must be rejected", bad)
			}
		}
	})

	t.Run("negative MaxReconnectAttempts disables retries and AllowedOriginPatterns trims", func(t *testing.T) {
		var dialCount atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dialCount.Add(1)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		svc := NewService(Config{
			APIKey:                "dummy-key-r276",
			Endpoint:              wsURLFromHTTPServerR276(srv.URL),
			MaxReconnectAttempts:  -1,
			AllowedOriginPatterns: []string{"  ", " *.example.invalid "},
		})
		defer svc.Close()
		if len(svc.cfg.AllowedOriginPatterns) != 1 || svc.cfg.AllowedOriginPatterns[0] != "*.example.invalid" {
			t.Fatalf("unexpected cleaned AllowedOriginPatterns: %#v", svc.cfg.AllowedOriginPatterns)
		}

		b := newUpstreamBridge(svc.cfg, make(chan outFrame, 8), make(chan outFrame, 8), make(chan struct{}))
		defer b.Close()
		if err := b.Speak(t.Context(), "en", DefaultVoice, "hello", 0, 1); err == nil {
			t.Fatal("expected Speak error when server rejects upgrade")
		}
		m := b.Metrics()
		if dialCount.Load() != 1 || m.ReconnectAttempts != 0 || m.ReconnectFailures != 1 {
			t.Fatalf("negative MaxReconnectAttempts should not retry: dials=%d metrics=%+v", dialCount.Load(), m)
		}
	})

	t.Run("BuildQuestionScriptWithOptions omits MCQ options when readOptions false", func(t *testing.T) {
		snap := game.QuestionSnapshot{
			Index:   0,
			Total:   1,
			Type:    sheets.QuestionTypeMCQ,
			Prompt:  "Sample prompt?",
			Options: []string{"OptOne", "OptTwo"},
		}
		noOpts := BuildQuestionScriptWithOptions(snap, "en", false)
		if strings.Contains(noOpts, "OptOne") || strings.Contains(noOpts, "OptTwo") {
			t.Fatalf("expected MCQ options omitted, got %q", noOpts)
		}
		if !strings.Contains(noOpts, "<quiz_content>") || !strings.Contains(noOpts, "</quiz_content>") {
			t.Fatalf("missing quiz_content delimiters: %q", noOpts)
		}
	})
}

func TestVoiceHardenR276StaleReusedWriteClearsResumeAndTurnLimitRotates(t *testing.T) {
	t.Run("stale reused conn write failure clears resumeHandle on fresh dial", func(t *testing.T) {
		var (
			dialCount   atomic.Int32
			mu          sync.Mutex
			seenHandles []string
			seenModels  []string
			conn1Ready  = make(chan struct{})
			dropConn1   = make(chan struct{})
		)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := dialCount.Add(1)
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()

			_, setupRaw, err := c.Read(r.Context())
			if err != nil {
				return
			}
			var setup struct {
				Setup struct {
					Model             string `json:"model"`
					SessionResumption struct {
						Handle string `json:"handle"`
					} `json:"sessionResumption"`
				} `json:"setup"`
			}
			_ = json.Unmarshal(setupRaw, &setup)
			mu.Lock()
			seenHandles = append(seenHandles, setup.Setup.SessionResumption.Handle)
			seenModels = append(seenModels, setup.Setup.Model)
			mu.Unlock()

			_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
			if n == 1 {
				// Read turn 1 payload, send resume handle + turnComplete, then wait to close.
				_, _, _ = c.Read(r.Context())
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"sessionResumptionUpdate":{"newHandle":"handle-r276-1"}}`))
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"turnComplete":true}}`))
				close(conn1Ready)
				<-dropConn1
				_ = c.Close(websocket.StatusGoingAway, "drop")
				return
			}
			// Subsequent conns read turn payload and complete.
			_, _, _ = c.Read(r.Context())
			_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"turnComplete":true}}`))
			time.Sleep(30 * time.Millisecond)
		}))
		defer srv.Close()

		ctrlCh := make(chan outFrame, 32)
		audioCh := make(chan outFrame, 32)
		b := newUpstreamBridge(Config{
			APIKey:               "dummy-key-r276",
			Model:                "models/gemini-4-live",
			Endpoint:             wsURLFromHTTPServerR276(srv.URL),
			MaxReconnectAttempts: 1,
		}, ctrlCh, audioCh, make(chan struct{}))
		defer b.Close()

		if err := b.Speak(t.Context(), "en", DefaultVoice, "turn one", 0, 1); err != nil {
			t.Fatalf("turn 1 Speak: %v", err)
		}
		<-conn1Ready
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			b.mu.Lock()
			ready := b.resumeHandle == "handle-r276-1" && !b.turnActive && b.conn != nil
			b.mu.Unlock()
			if ready {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}

		// Gracefully observed server drop preserves resumeHandle for turn 2.
		close(dropConn1)
		deadline = time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			b.mu.Lock()
			dropped := b.conn == nil
			b.mu.Unlock()
			if dropped {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if err := b.Speak(t.Context(), "en", DefaultVoice, "turn two resume", 1, 2); err != nil {
			t.Fatalf("turn 2 resume Speak: %v", err)
		}

		// Deterministically force a stale reused-connection Write failure while resumeHandle is set.
		staleConn, _, err := websocket.Dial(t.Context(), wsURLFromHTTPServerR276(srv.URL), nil)
		if err != nil {
			t.Fatalf("dial staleConn: %v", err)
		}
		_ = staleConn.CloseNow()
		b.mu.Lock()
		if prev := b.conn; prev != nil {
			_ = prev.CloseNow()
		}
		b.conn = staleConn
		b.activeLang = "en"
		b.activeVoice = DefaultVoice
		b.turnActive = false
		b.turnsOnConn = 1
		b.resumeHandle = "stale-handle-r276"
		b.mu.Unlock()
		audioCh <- outFrame{msgType: websocket.MessageBinary, data: []byte{1, 2}}

		if err := b.Speak(t.Context(), "en", DefaultVoice, "turn three stale", 2, 3); err != nil {
			t.Fatalf("turn 3 stale Speak: %v", err)
		}

		mu.Lock()
		handles := append([]string(nil), seenHandles...)
		models := append([]string(nil), seenModels...)
		mu.Unlock()
		// Expected dials: turn1 (""), turn2 resumed ("handle-r276-1"), turn3 fresh after stale write ("").
		// (manual staleConn is closed before sending setup, so it never records a handle.)
		if len(handles) != 3 || handles[0] != "" || handles[1] != "handle-r276-1" || handles[2] != "" {
			t.Fatalf("unexpected resume handles sequence: %#v", handles)
		}
		if models[0] != "models/gemini-4-live" {
			t.Fatalf("model must not be double-prefixed, got %q", models[0])
		}
	})

	t.Run("maxTurnsPerUpstreamConn reuses 6 turns then rotates on turn 7", func(t *testing.T) {
		var dialCount atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dialCount.Add(1)
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			_, _, err = c.Read(r.Context()) // setup
			if err != nil {
				return
			}
			_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
			for {
				_, _, err := c.Read(r.Context())
				if err != nil {
					return
				}
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"sessionResumptionUpdate":{"newHandle":"h-rot"}}`))
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"turnComplete":true}}`))
			}
		}))
		defer srv.Close()

		b := newUpstreamBridge(Config{
			APIKey:   "dummy-key-r276",
			Model:    "gemini-4-live",
			Endpoint: wsURLFromHTTPServerR276(srv.URL),
		}, make(chan outFrame, 64), make(chan outFrame, 32), make(chan struct{}))
		defer b.Close()

		for turn := 1; turn <= maxTurnsPerUpstreamConn+1; turn++ {
			if err := b.Speak(t.Context(), "en", DefaultVoice, "line", turn, int64(turn)); err != nil {
				t.Fatalf("turn %d Speak: %v", turn, err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				b.mu.Lock()
				idle := !b.turnActive
				b.mu.Unlock()
				if idle {
					break
				}
				time.Sleep(2 * time.Millisecond)
			}
		}
		if dialCount.Load() != 2 {
			t.Fatalf("expected 2 dials across %d turns, got %d", maxTurnsPerUpstreamConn+1, dialCount.Load())
		}
	})
}

func TestVoiceHardenR276SetupMalformedThresholdInterruptedTurnCompleteAndIdleTimeout(t *testing.T) {
	t.Run("7 malformed setup frames succeed while 8 fail", func(t *testing.T) {
		runCase := func(badCount int, wantErr bool) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer c.CloseNow()
				_, _, err = c.Read(r.Context())
				if err != nil {
					return
				}
				for i := range badCount {
					if i%2 == 0 {
						_ = c.Write(r.Context(), websocket.MessageBinary, []byte{0x01, 0x02})
					} else {
						_ = c.Write(r.Context(), websocket.MessageText, []byte(`{bad-json`))
					}
				}
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"unknown":true}`))
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
				time.Sleep(20 * time.Millisecond)
			}))
			defer srv.Close()

			b := newUpstreamBridge(Config{
				APIKey:   "dummy-key-r276",
				Endpoint: wsURLFromHTTPServerR276(srv.URL),
			}, make(chan outFrame, 8), make(chan outFrame, 8), make(chan struct{}))
			defer b.Close()

			conn, err := b.dialAndSetupForEpoch(t.Context(), "en", DefaultVoice, "", 1)
			if conn != nil {
				_ = conn.CloseNow()
			}
			if wantErr && err == nil {
				t.Fatalf("badCount=%d expected setup error", badCount)
			}
			if !wantErr && err != nil {
				t.Fatalf("badCount=%d unexpected setup error: %v", badCount, err)
			}
			if got := b.Metrics().MalformedJSONFrames; got != uint64(badCount) {
				t.Fatalf("badCount=%d MalformedJSONFrames=%d", badCount, got)
			}
		}

		runCase(maxInvalidSetupFrames-1, false)
		runCase(maxInvalidSetupFrames, true)
	})

	t.Run("combined interrupted and turnComplete emits both frames and drains audio", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"interrupted":true,"turnComplete":true}}`))
			time.Sleep(40 * time.Millisecond)
		}))
		defer srv.Close()

		conn, _, err := websocket.Dial(t.Context(), wsURLFromHTTPServerR276(srv.URL), nil)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		ctrlCh := make(chan outFrame, 8)
		audioCh := make(chan outFrame, 8)
		audioCh <- outFrame{msgType: websocket.MessageBinary, data: []byte{1, 2, 3, 4}}
		b := newUpstreamBridge(Config{}, ctrlCh, audioCh, make(chan struct{}))
		defer b.Close()

		b.mu.Lock()
		b.conn = conn
		b.epoch = 1
		b.turnActive = true
		b.state = StateSpeaking
		b.wg.Add(1)
		b.mu.Unlock()

		go b.readUpstreamLoop(conn, 1)

		var seenTypes []string
		deadline := time.After(2 * time.Second)
		for len(seenTypes) < 2 {
			select {
			case f := <-ctrlCh:
				var m map[string]string
				if err := json.Unmarshal(f.data, &m); err == nil {
					seenTypes = append(seenTypes, m["type"])
				}
			case <-deadline:
				t.Fatalf("timed out waiting for INTERRUPTED+TURN_COMPLETE, got %v", seenTypes)
			}
		}
		if seenTypes[0] != "INTERRUPTED" || seenTypes[1] != "TURN_COMPLETE" {
			t.Fatalf("unexpected frame order: %v", seenTypes)
		}
		if b.Metrics().DrainedAudioFrames != 1 || b.State() != StateIdle {
			t.Fatalf("unexpected metrics/state: %+v", b.Metrics())
		}
	})

	t.Run("IdleUpstreamTimeout closes conn transitions to idle and emits STATUS idle", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			time.Sleep(300 * time.Millisecond)
		}))
		defer srv.Close()

		conn, _, err := websocket.Dial(t.Context(), wsURLFromHTTPServerR276(srv.URL), nil)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		ctrlCh := make(chan outFrame, 8)
		b := newUpstreamBridge(Config{IdleUpstreamTimeout: 40 * time.Millisecond}, ctrlCh, make(chan outFrame, 4), make(chan struct{}))
		defer b.Close()

		b.mu.Lock()
		b.conn = conn
		b.epoch = 1
		b.turnActive = true
		b.state = StateSpeaking
		b.wg.Add(1)
		b.mu.Unlock()

		go b.readUpstreamLoop(conn, 1)

		select {
		case f := <-ctrlCh:
			var m map[string]string
			_ = json.Unmarshal(f.data, &m)
			if m["type"] != "STATUS" || m["state"] != "idle" {
				t.Fatalf("expected STATUS idle, got %#v", m)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for idle timeout status")
		}
		if b.State() != StateIdle {
			t.Fatalf("expected StateIdle after timeout, got %s", b.State())
		}
	})
}

func TestVoiceHardenR276HandleWSRateLimitAndConcurrentLifecycleRace(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	signer, err := auth.NewSigner("dummy-voice-auth-r276")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hostTok := signer.SignHost(room.Code)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		_, _, err = c.Read(r.Context()) // setup
		if err != nil {
			return
		}
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
		for {
			_, _, err := c.Read(r.Context())
			if err != nil {
				return
			}
			_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"turnComplete":true}}`))
		}
	}))
	defer upstream.Close()

	svc := NewService(Config{
		APIKey:       "dummy-key-r276",
		Endpoint:     wsURLFromHTTPServerR276(upstream.URL),
		TurnBurst:    1,
		TurnInterval: time.Minute,
	})
	defer svc.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/api/voice/status", svc.HandleStatus)
	mux.HandleFunc("/api/voice/ws", svc.HandleWS(hub, signer))
	app := httptest.NewServer(mux)
	defer app.Close()

	wsURL := wsURLFromHTTPServerR276(app.URL) + "/api/voice/ws?room=" + room.Code + "&token=" + hostTok
	conn, _, err := websocket.Dial(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatalf("HandleWS dial: %v", err)
	}
	defer conn.CloseNow()

	readJSON := func() map[string]any {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("ws read: %v", err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("json unmarshal %q: %v", raw, err)
		}
		return m
	}

	// Initial STATUS ready.
	if m := readJSON(); m["type"] != "STATUS" || m["state"] != "ready" {
		t.Fatalf("expected ready status, got %#v", m)
	}

	// Invalid question index returns ERROR without consuming burst token.
	_ = conn.Write(t.Context(), websocket.MessageText, []byte(`{"type":"SPEAK_QUESTION","question_index":99}`))
	if m := readJSON(); m["type"] != "ERROR" {
		t.Fatalf("expected invalid question ERROR, got %#v", m)
	}

	// Unrevealed SPEAK_REVEAL returns ERROR without consuming burst token.
	_ = conn.Write(t.Context(), websocket.MessageText, []byte(`{"type":"SPEAK_REVEAL","question_index":0}`))
	if m := readJSON(); m["type"] != "ERROR" {
		t.Fatalf("expected unrevealed ERROR, got %#v", m)
	}

	// First valid SPEAK_QUESTION with read_options=false succeeds (consumes single burst token).
	_ = conn.Write(t.Context(), websocket.MessageText, []byte(`{"type":"SPEAK_QUESTION","question_index":0,"read_options":false}`))
	sawTurnComplete := false
	for !sawTurnComplete {
		m := readJSON()
		if m["type"] == "TURN_COMPLETE" {
			sawTurnComplete = true
		}
	}

	// Second SPEAK_QUESTION hits rate limit error.
	_ = conn.Write(t.Context(), websocket.MessageText, []byte(`{"type":"SPEAK_QUESTION","question_index":0}`))
	if m := readJSON(); m["type"] != "ERROR" || !strings.Contains(m["error"].(string), "rate limit") {
		t.Fatalf("expected rate limit ERROR, got %#v", m)
	}

	// PING still returns PONG even when rate limited.
	_ = conn.Write(t.Context(), websocket.MessageText, []byte(`{"type":"PING"}`))
	if m := readJSON(); m["type"] != "PONG" {
		t.Fatalf("expected PONG, got %#v", m)
	}

	// STOP emits INTERRUPTED.
	_ = conn.Write(t.Context(), websocket.MessageText, []byte(`{"type":"STOP"}`))
	if m := readJSON(); m["type"] != "INTERRUPTED" {
		t.Fatalf("expected INTERRUPTED, got %#v", m)
	}

	// Concurrent HandleStatus and Service.Close race check.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				rec := httptest.NewRecorder()
				svc.HandleStatus(rec, httptest.NewRequest(http.MethodGet, "/api/voice/status", nil))
			}
		}()
	}
	svc.Close()
	wg.Wait()
}
