package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r277BuildMultipart(t *testing.T, fields map[string]string, files map[string][]byte) (string, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("WriteField(%s): %v", k, err)
		}
	}
	for k, data := range files {
		fw, err := mw.CreateFormFile(k, k+".csv")
		if err != nil {
			t.Fatalf("CreateFormFile(%s): %v", k, err)
		}
		if _, err := fw.Write(data); err != nil {
			t.Fatalf("Write(%s): %v", k, err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("multipart close: %v", err)
	}
	return mw.FormDataContentType(), &buf
}

func TestServerHardenR277HostProxyNilTLSConfigAndHeaderStripping(t *testing.T) {
	var (
		gotProto      string
		gotHost       string
		gotSpoof      string
		gotLowerSpoof string
		gotProxyAuth  string
		gotProxyJWT   string
		gotUpstream   string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotProto = r.Header.Get("X-Forwarded-Proto")
		gotHost = r.Header.Get("X-Forwarded-Host")
		gotSpoof = r.Header.Get("X-SheetQuiz-Spoof")
		gotLowerSpoof = r.Header.Get("x-sheetquiz-role")
		gotProxyAuth = r.Header.Get(auth.ProxyAuthHeader)
		gotProxyJWT = r.Header.Get(auth.ProxyIAPAssertionHeader)
		gotUpstream = r.Host
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()

	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parse upstream URL: %v", err)
	}

	base := &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   nil,
	}
	proxySecret := []byte("0123456789abcdef0123456789abcdef")
	handler := newHostProxyHandlerWithTransport(target, nil, proxySecret, base)

	if !base.ForceAttemptHTTP2 {
		t.Fatal("caller base transport must not be mutated (ForceAttemptHTTP2)")
	}
	if base.TLSClientConfig != nil && len(base.TLSClientConfig.NextProtos) == 1 && base.TLSClientConfig.NextProtos[0] == "http/1.1" {
		t.Fatal("caller base transport NextProtos must not be forced to http/1.1")
	}

	req := httptest.NewRequest(http.MethodGet, "https://public.example.invalid/host", nil)
	req.Host = "public.example.invalid"
	req.TLS = &tls.ConnectionState{}
	req.Header.Set("X-SheetQuiz-Spoof", "evil")
	req.Header.Set("x-sheetquiz-role", "admin")
	req.Header.Set(auth.IAPAssertionHeader, "dummy-iap-jwt-token")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("got status %d, want 200 (body=%q)", rec.Code, rec.Body.String())
	}
	if gotProto != "https" {
		t.Fatalf("got X-Forwarded-Proto %q, want https", gotProto)
	}
	if gotHost != "public.example.invalid" {
		t.Fatalf("got X-Forwarded-Host %q, want public.example.invalid", gotHost)
	}
	if gotUpstream != target.Host {
		t.Fatalf("got upstream Host %q, want %q", gotUpstream, target.Host)
	}
	if gotSpoof != "" || gotLowerSpoof != "" {
		t.Fatalf("expected X-SheetQuiz-* spoof headers stripped, got %q / %q", gotSpoof, gotLowerSpoof)
	}
	if gotProxyJWT != "dummy-iap-jwt-token" {
		t.Fatalf("expected proxied IAP assertion header, got %q", gotProxyJWT)
	}
	if !auth.VerifyProxyAssertion(proxySecret, gotProxyJWT, gotProxyAuth, time.Now().UTC()) {
		t.Fatalf("expected valid signed proxy auth header, got %q", gotProxyAuth)
	}
}

func TestServerHardenR277AuthenticateHostRequestWhitespaceBearerPrecedence(t *testing.T) {
	signer, err := auth.NewSigner("r277-server-auth-secret-material-32")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	const roomCode = "R277AA"
	hostTok := signer.SignHost(roomCode)
	playerTok := signer.SignPlayer(roomCode, "player-1")

	cases := []struct {
		name       string
		authHeader string
		cookies    []*http.Cookie
		wantStatus int
		wantOK     bool
	}{
		{
			name:       "whitespace bearer alone returns 401",
			authHeader: "Bearer   \t  ",
			wantStatus: http.StatusUnauthorized,
			wantOK:     false,
		},
		{
			name:       "whitespace bearer falls back to valid host cookie",
			authHeader: "Bearer   ",
			cookies:    []*http.Cookie{{Name: auth.HostCookieName, Value: hostTok}},
			wantStatus: http.StatusOK,
			wantOK:     true,
		},
		{
			name:       "whitespace bearer with valid player cookie returns 403",
			authHeader: "Bearer \t",
			cookies:    []*http.Cookie{{Name: auth.PlayerCookieName, Value: playerTok}},
			wantStatus: http.StatusForbidden,
			wantOK:     false,
		},
		{
			name:       "valid player bearer with valid host cookie still succeeds",
			authHeader: "Bearer " + playerTok,
			cookies:    []*http.Cookie{{Name: auth.HostCookieName, Value: hostTok}},
			wantStatus: http.StatusOK,
			wantOK:     true,
		},
		{
			name:       "invalid bearer with valid player cookie returns 403",
			authHeader: "Bearer not-a-valid-token",
			cookies:    []*http.Cookie{{Name: auth.PlayerCookieName, Value: playerTok}},
			wantStatus: http.StatusForbidden,
			wantOK:     false,
		},
		{
			name:       "lowercase bearer prefix accepted for valid host token",
			authHeader: "bearer " + hostTok,
			wantStatus: http.StatusOK,
			wantOK:     true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+roomCode+"/export.csv", nil)
			if tc.authHeader != "" {
				req.Header.Set("Authorization", tc.authHeader)
			}
			for _, c := range tc.cookies {
				req.AddCookie(c)
			}
			gotStatus, gotOK := authenticateHostRequest(req, signer, roomCode)
			if gotStatus != tc.wantStatus || gotOK != tc.wantOK {
				t.Fatalf("got (%d, %v), want (%d, %v)", gotStatus, gotOK, tc.wantStatus, tc.wantOK)
			}
		})
	}
}

func TestServerHardenR277CreateRoomMultipartMetaOverflowAndInputGuards(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	signer, err := auth.NewSigner("r277-create-room-secret-material-32")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	handler := handleCreateRoom(hub, signer, nil, nil, pickerConfig{}, "https://quiz.example.invalid")

	validQCSV := "question,option_a,option_b,correct_option\n2+2=?,3,4,B\n"

	t.Run("oversized meta_csv form field returns 413", func(t *testing.T) {
		bigMeta := "title\n" + strings.Repeat("a", sheets.MaxCSVBytes+16)
		ct, body := r277BuildMultipart(t, map[string]string{
			"questions": validQCSV,
			"meta_csv":  bigMeta,
		}, nil)
		req := httptest.NewRequest(http.MethodPost, "/api/rooms", body)
		req.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("got status %d, want 413 (body=%q)", rec.Code, rec.Body.String())
		}
	})

	t.Run("invalid default_time_sec in multipart returns 422", func(t *testing.T) {
		ct, body := r277BuildMultipart(t, map[string]string{
			"questions":        validQCSV,
			"default_time_sec": "not-an-int",
		}, nil)
		req := httptest.NewRequest(http.MethodPost, "/api/rooms", body)
		req.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("got status %d, want 422 (body=%q)", rec.Code, rec.Body.String())
		}
	})

	t.Run("demo multipart ignores invalid bool/int and clamps practice_count", func(t *testing.T) {
		ct, body := r277BuildMultipart(t, map[string]string{
			"demo":           "true",
			"wait_for_read":  "maybe",
			"practice_count": "9",
			"lang":           strings.Repeat("x", maxLangLen+5),
		}, nil)
		req := httptest.NewRequest(http.MethodPost, "/api/rooms", body)
		req.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("got status %d, want 201 (body=%q)", rec.Code, rec.Body.String())
		}
		var out struct {
			RoomCode      string `json:"room_code"`
			QuestionCount int    `json:"question_count"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if out.RoomCode == "" {
			t.Fatal("expected non-empty room_code")
		}
		demoCount := len(sheets.DemoQuizForLang("").Questions)
		if out.QuestionCount != demoCount+2 {
			t.Fatalf("got question_count %d, want %d (demo + clamped 2 practice)", out.QuestionCount, demoCount+2)
		}
	})

	t.Run("json csv alias creates room and rejects unsafe picker token", func(t *testing.T) {
		payload := map[string]any{
			"csv":   validQCSV,
			"title": "R277 Quiz",
		}
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/rooms", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("csv alias: got status %d, want 201 (body=%q)", rec.Code, rec.Body.String())
		}

		badPicker, _ := json.Marshal(map[string]any{
			"sheet_url":           "https://docs.google.com/spreadsheets/d/1234567890abcdef/edit",
			"google_access_token": "tok\r\ninjected",
		})
		req2 := httptest.NewRequest(http.MethodPost, "/api/rooms", bytes.NewReader(badPicker))
		req2.Header.Set("Content-Type", "application/json")
		rec2 := httptest.NewRecorder()
		handler.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusUnauthorized || !strings.Contains(rec2.Body.String(), "google_picker_token_expired") {
			t.Fatalf("unsafe picker token: got status %d body=%q", rec2.Code, rec2.Body.String())
		}

		longURL, _ := json.Marshal(map[string]any{
			"sheet_url": "https://docs.google.com/spreadsheets/d/" + strings.Repeat("a", maxSheetURLLen),
		})
		req3 := httptest.NewRequest(http.MethodPost, "/api/rooms", bytes.NewReader(longURL))
		req3.Header.Set("Content-Type", "application/json")
		rec3 := httptest.NewRecorder()
		handler.ServeHTTP(rec3, req3)
		if rec3.Code != http.StatusBadRequest {
			t.Fatalf("oversized sheet_url: got status %d, want 400", rec3.Code)
		}
	})
}

func TestServerHardenR277WSUpgradeFailureReleasesTrackerAndDecodeInbound(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	signer, err := auth.NewSigner("r277-ws-secret-material-32-bytes!!")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	limit := int32(1)
	tracker := &wsConnTracker{limit: &limit}
	handler := handleWS(hub, signer, []string{"quiz.example.invalid"}, tracker)

	// Missing WebSocket upgrade headers causes websocket.Accept to fail;
	// tracker must be released so the single slot remains usable.
	for i := 0; i < 3; i++ {
		req := httptest.NewRequest(http.MethodGet, "/ws?room="+room.Code, nil)
		req.Header.Set("Origin", "https://quiz.example.invalid")
		req.Header.Set("Authorization", "Bearer "+signer.SignHost(room.Code))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if tracker.active.Load() != 0 {
			t.Fatalf("iter %d: tracker leaked, active=%d", i, tracker.active.Load())
		}
	}

	// Ensure slot is actually still acquirable.
	if !tracker.acquire() {
		t.Fatal("expected tracker slot available after failed WS upgrades")
	}
	tracker.release()

	t.Run("decodeWSInbound handles PLAYER_ANSWER choice semantics", func(t *testing.T) {
		if _, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER"}`)); ok {
			t.Fatal("missing question_index must be rejected")
		}
		if _, ok := decodeWSInbound([]byte(`["not","an","object"]`)); ok {
			t.Fatal("non-object JSON must be rejected")
		}
		msg, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":2,"choice":0}`))
		if !ok || msg.QuestionIndex != 2 || msg.Choice != 0 {
			t.Fatalf("explicit choice 0: got (%+v, %v)", msg, ok)
		}
		msgNull, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":1,"choice":null}`))
		if !ok || msgNull.QuestionIndex != 1 || msgNull.Choice != -1 {
			t.Fatalf("null choice: got (%+v, %v), want choice=-1", msgNull, ok)
		}
		msgOmit, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":0}`))
		if !ok || msgOmit.QuestionIndex != 0 || msgOmit.Choice != -1 {
			t.Fatalf("omitted choice: got (%+v, %v), want choice=-1", msgOmit, ok)
		}
		msgOther, ok := decodeWSInbound([]byte(`{"type":"HOST_NEXT","question_index":3,"choice":1}`))
		if !ok || msgOther.QuestionIndex != 3 || msgOther.Choice != 1 {
			t.Fatalf("non-answer message: got (%+v, %v)", msgOther, ok)
		}
	})
}

func TestServerHardenR277RateLimiterCapAndStaleEviction(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	var mu sync.Mutex
	lim := newIPRateLimiterWithCap(2, time.Second, 4)
	lim.nowFn = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	keys := []string{"client-a", "client-b", "client-c", "client-d", "client-e"}
	for _, k := range keys {
		if !lim.Allow(k) {
			t.Fatalf("initial Allow(%s) should succeed", k)
		}
	}
	lim.mu.Lock()
	if got := len(lim.buckets); got > 4 {
		lim.mu.Unlock()
		t.Fatalf("bucket map exceeded maxBuckets: got %d, want <= 4", got)
	}
	lim.mu.Unlock()

	// Advance past staleTTL and trigger eviction with a new key.
	mu.Lock()
	now = now.Add(lim.staleTTL + time.Minute)
	mu.Unlock()
	if !lim.Allow("client-fresh") {
		t.Fatal("Allow(client-fresh) after staleTTL should succeed")
	}
	lim.mu.Lock()
	if got := len(lim.buckets); got != 1 {
		lim.mu.Unlock()
		t.Fatalf("expected stale buckets evicted leaving 1, got %d", got)
	}
	lim.mu.Unlock()
}

func TestServerHardenR277ConcurrentProxyAuthMultipartAndTrackerRace(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parse upstream URL: %v", err)
	}
	proxy := newHostProxyHandlerWithTransport(target, nil, []byte("0123456789abcdef0123456789abcdef"), &http.Transport{})

	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	signer, err := auth.NewSigner("r277-concurrent-server-secret-32")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	hostTok := signer.SignHost(room.Code)
	playerTok := signer.SignPlayer(room.Code, "player-race")
	exportHandler := handleExportRoomCSV(hub, signer)
	createHandler := handleCreateRoom(hub, signer, nil, nil, pickerConfig{}, "https://quiz.example.invalid")
	wsLimit := int32(8)
	tracker := &wsConnTracker{limit: &wsLimit}
	lim := newIPRateLimiterWithCap(4, time.Second, 16)

	var (
		wg       sync.WaitGroup
		failures atomic.Int64
	)
	const workers = 6
	const iters = 12

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < iters; j++ {
				// Proxy request with spoofed headers and IAP assertion.
				pr := httptest.NewRequest(http.MethodGet, "https://public.example.invalid/host", nil)
				pr.Header.Set("X-SheetQuiz-Spoof", "bad")
				pr.Header.Set(auth.IAPAssertionHeader, "dummy-jwt")
				prec := httptest.NewRecorder()
				proxy.ServeHTTP(prec, pr)
				if prec.Code != http.StatusOK {
					failures.Add(1)
				}

				// Host export with whitespace bearer + host cookie fallback.
				er := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
				er.SetPathValue("code", room.Code)
				er.Header.Set("Authorization", "Bearer   ")
				if (id+j)%2 == 0 {
					er.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
				} else {
					er.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: playerTok})
				}
				erec := httptest.NewRecorder()
				exportHandler.ServeHTTP(erec, er)
				want := http.StatusOK
				if (id+j)%2 != 0 {
					want = http.StatusForbidden
				}
				if erec.Code != want {
					failures.Add(1)
				}

				// Multipart create-room with invalid default_time_sec (fast 422 path).
				ct, body := r277BuildMultipart(t, map[string]string{
					"questions":        "question,option_a,correct_option\nQ?,A,A\n",
					"default_time_sec": "bad",
				}, nil)
				cr := httptest.NewRequest(http.MethodPost, "/api/rooms", body)
				cr.Header.Set("Content-Type", ct)
				crec := httptest.NewRecorder()
				createHandler.ServeHTTP(crec, cr)
				if crec.Code != http.StatusUnprocessableEntity {
					failures.Add(1)
				}

				// Tracker + rate limiter churn.
				if tracker.acquire() {
					tracker.release()
				}
				_ = lim.Allow("bucket-" + string(rune('a'+(id+j)%10)))
				_, _ = decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":0,"choice":0}`))

				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				_, _ = room.Info(ctx)
				cancel()
			}
		}(i)
	}
	wg.Wait()
	if got := failures.Load(); got != 0 {
		t.Fatalf("concurrent race checks recorded %d failures", got)
	}
	if tracker.active.Load() != 0 {
		t.Fatalf("tracker active leaked: %d", tracker.active.Load())
	}
}
