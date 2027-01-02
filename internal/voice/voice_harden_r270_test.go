package voice

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestVoiceHardenR270AudioFramingDecodeAndAlignPCM16(t *testing.T) {
	t.Parallel()

	// decodeBoundedPCM16 bounds.
	if pcm, err := decodeBoundedPCM16("", 0); err != nil || len(pcm) != 0 {
		t.Fatalf("empty decode = (%d, %v)", len(pcm), err)
	}
	exact4 := base64.StdEncoding.EncodeToString([]byte{0x01, 0x02, 0x03})
	if len(exact4) != 4 {
		t.Fatalf("setup len=%d", len(exact4))
	}
	if pcm, err := decodeBoundedPCM16(exact4, 4); err != nil || len(pcm) != 3 {
		t.Fatalf("exact bound decode = (%d, %v)", len(pcm), err)
	}
	if _, err := decodeBoundedPCM16(exact4, 3); !errors.Is(err, errOversizedAudioFrame) {
		t.Fatalf("oversized decode err=%v, want errOversizedAudioFrame", err)
	}
	if _, err := decodeBoundedPCM16("!!!invalid!!!", 64); !errors.Is(err, errMalformedAudioFrame) {
		t.Fatalf("malformed decode err=%v, want errMalformedAudioFrame", err)
	}

	// alignPCM16 invariants & no aliasing between aligned and nextCarry.
	if a, c := alignPCM16(nil, nil); a != nil || c != nil {
		t.Fatalf("empty align = (%v, %v)", a, c)
	}
	a, c := alignPCM16(nil, []byte{1})
	if a != nil || len(c) != 1 || c[0] != 1 {
		t.Fatalf("single odd align = (%v, %v)", a, c)
	}
	a, c = alignPCM16([]byte{1}, []byte{2})
	if len(a) != 2 || a[0] != 1 || a[1] != 2 || c != nil {
		t.Fatalf("carry+1 align = (%v, %v)", a, c)
	}
	a, c = alignPCM16([]byte{1}, []byte{2, 3, 4, 5})
	if len(a) != 4 || len(c) != 1 || c[0] != 5 {
		t.Fatalf("carry+4 align = (%v, %v)", a, c)
	}
	a[0] = 0xff
	if c[0] != 5 {
		t.Fatal("mutating aligned frame corrupted nextCarry")
	}
	if got := maxPCMChunkSize(0); got != DefaultMaxPCMFrameBytes {
		t.Fatalf("maxPCMChunkSize(0) = %d", got)
	}
	if got := maxPCMChunkSize(1); got != 2 {
		t.Fatalf("maxPCMChunkSize(1) = %d, want 2", got)
	}
	if got := maxPCMChunkSize(15); got != 14 {
		t.Fatalf("maxPCMChunkSize(15) = %d, want 14", got)
	}

	// sendBinaryForEpoch splits oversized PCM into even chunks and drops stale epoch frames.
	ctrlCh := make(chan outFrame, 4)
	audioCh := make(chan outFrame, 8)
	writerDone := make(chan struct{})
	defer close(writerDone)
	b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	b.mu.Lock()
	b.epoch = 2
	b.mu.Unlock()

	b.sendBinaryForEpoch([]byte{1, 2, 3, 4}, 1) // stale
	if m := b.Metrics(); m.StaleFramesDropped != 1 || len(audioCh) != 0 {
		t.Fatalf("stale binary not dropped: %+v len=%d", m, len(audioCh))
	}

	// Odd-length PCM is rejected cleanly without emitting.
	b.sendBinaryForEpoch(make([]byte, DefaultMaxPCMFrameBytes+5), 2)
	if m := b.Metrics(); m.MalformedAudioFrames != 1 || m.DroppedAudioFrames != 1 || len(audioCh) != 0 {
		t.Fatalf("odd binary not rejected: %+v len=%d", m, len(audioCh))
	}

	// Even-length oversized PCM splits into even chunks capped at DefaultMaxPCMFrameBytes.
	big := make([]byte, DefaultMaxPCMFrameBytes+4)
	b.sendBinaryForEpoch(big, 2)
	if len(audioCh) != 2 {
		t.Fatalf("expected 2 chunked frames, got %d", len(audioCh))
	}
	f1 := <-audioCh
	f2 := <-audioCh
	if len(f1.data) != DefaultMaxPCMFrameBytes || len(f2.data) != 4 || len(f1.data)%2 != 0 || len(f2.data)%2 != 0 {
		t.Fatalf("unexpected chunk lengths: %d, %d", len(f1.data), len(f2.data))
	}
}

func TestVoiceHardenR270UpstreamCarryResetAndEpochIsolation(t *testing.T) {
	t.Parallel()

	sendCh := make(chan struct {
		typ  websocket.MessageType
		data []byte
	}, 32)
	doneCh := make(chan struct{})

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		for {
			select {
			case msg := <-sendCh:
				_ = conn.Write(r.Context(), msg.typ, msg.data)
			case <-doneCh:
				return
			case <-r.Context().Done():
				return
			}
		}
	}))
	defer upstream.Close()
	defer close(doneCh)

	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(upstream.URL, "http"), nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	conn.SetReadLimit(DefaultUpstreamWSReadLimit)

	ctrlCh := make(chan outFrame, 16)
	audioCh := make(chan outFrame, 16)
	writerDone := make(chan struct{})
	defer close(writerDone)
	b := newUpstreamBridge(Config{IdleUpstreamTimeout: 2 * time.Second}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	b.mu.Lock()
	b.conn = conn
	b.epoch = 1
	b.turnActive = true
	b.transitionLocked(StateSpeaking)
	b.mu.Unlock()

	b.wg.Add(1)
	go b.readUpstreamLoop(conn, 1)

	audioMsg := func(raw []byte) []byte {
		b64 := base64.StdEncoding.EncodeToString(raw)
		data, _ := json.Marshal(map[string]any{
			"serverContent": map[string]any{
				"modelTurn": map[string]any{
					"parts": []map[string]any{{"inlineData": map[string]string{"data": b64}}},
				},
			},
		})
		return data
	}
	sendText := func(payload []byte) {
		sendCh <- struct {
			typ  websocket.MessageType
			data []byte
		}{websocket.MessageText, payload}
	}

	// 1. Odd byte (1) + transcript + odd bytes (3) => aligned 4-byte PCM emitted across frames.
	sendText(audioMsg([]byte{0x10}))
	sendText([]byte(`{"serverContent":{"outputTranscription":{"text":"hi"}}}`))
	sendText(audioMsg([]byte{0x20, 0x30, 0x40}))

	// 2. Odd byte + malformed JSON resets carry => next 2-byte chunk emits length 2 (not 3).
	sendText(audioMsg([]byte{0xaa}))
	sendText([]byte("{not-json"))
	sendText(audioMsg([]byte{0x11, 0x22}))

	// 3. Binary message resets carry and increments MalformedJSONFrames.
	sendText(audioMsg([]byte{0xbb}))
	sendCh <- struct {
		typ  websocket.MessageType
		data []byte
	}{websocket.MessageBinary, []byte{0x01, 0x02}}

	// 4. Malformed base64 & oversized payload increment counters and reset carry.
	sendText([]byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"!!!"}}]}}}`))
	oversized := strings.Repeat("A", DefaultMaxAudioBase64Len+4)
	sendText([]byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"` + oversized + `"}}]}}}`))

	// 5. Invalid resume handles ignored; valid handle stored.
	sendText([]byte(`{"sessionResumptionUpdate":{"newHandle":"bad handle"}}`))
	sendText([]byte(`{"sessionResumptionUpdate":{"newHandle":"good-handle-r270"}}`))

	// 6. Interrupted and turnComplete.
	sendText([]byte(`{"serverContent":{"interrupted":true,"turnComplete":true}}`))

	// Collect expected binary frames and control frames.
	var bins [][]byte
	deadline := time.After(3 * time.Second)
	gotTurnDone := false
	for !gotTurnDone || len(bins) < 2 {
		select {
		case f := <-audioCh:
			if f.msgType == websocket.MessageBinary {
				bins = append(bins, f.data)
			}
		case f := <-ctrlCh:
			var m map[string]string
			if json.Unmarshal(f.data, &m) == nil && m["type"] == "TURN_COMPLETE" {
				gotTurnDone = true
			}
		case <-deadline:
			t.Fatalf("timed out: bins=%d gotTurnDone=%v metrics=%+v", len(bins), gotTurnDone, b.Metrics())
		}
	}

	if len(bins[0]) != 4 || bins[0][0] != 0x10 || bins[0][3] != 0x40 {
		t.Fatalf("cross-frame aligned PCM = %x, want 10203040", bins[0])
	}
	if len(bins[1]) != 2 || bins[1][0] != 0x11 || bins[1][1] != 0x22 {
		t.Fatalf("post-malformed PCM = %x, want 1122", bins[1])
	}

	m := b.Metrics()
	if m.MalformedJSONFrames < 2 {
		t.Fatalf("MalformedJSONFrames = %d, want >= 2", m.MalformedJSONFrames)
	}
	if m.MalformedAudioFrames < 1 || m.OversizedAudioFrames < 1 || m.DroppedAudioFrames < 2 {
		t.Fatalf("unexpected audio error counters: %+v", m)
	}
	if m.InterruptCount < 1 {
		t.Fatalf("InterruptCount = %d, want >= 1", m.InterruptCount)
	}

	b.mu.Lock()
	gotHandle := b.resumeHandle
	b.mu.Unlock()
	if gotHandle != "good-handle-r270" {
		t.Fatalf("resumeHandle = %q, want good-handle-r270", gotHandle)
	}

	_ = conn.Close(websocket.StatusNormalClosure, "done")
	b.wg.Wait()
}

type cycleErr struct{ next error }

func (e *cycleErr) Error() string { return "cycle" }
func (e *cycleErr) Unwrap() error { return e.next }

func TestVoiceHardenR270ControlQueueEpochCancelAndStateMachineBounds(t *testing.T) {
	t.Parallel()

	ctrlCh := make(chan outFrame, 1)
	audioCh := make(chan outFrame, 2)
	writerDone := make(chan struct{})
	defer close(writerDone)
	b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	// Fill ctrlCh to force slow path.
	ctrlCh <- outFrame{msgType: websocket.MessageText, data: []byte("fill")}

	b.mu.Lock()
	b.epoch = 1
	b.mu.Unlock()

	// Pre-canceled context returns immediately without blocking.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if b.sendControlFrameForEpochCtx(canceledCtx, outFrame{data: []byte("x")}, 1) {
		t.Fatal("pre-canceled ctx must return false")
	}

	// Blocked epoch-scoped sender unblocks when bumpEpochLocked advances epoch.
	done := make(chan bool, 1)
	go func() {
		done <- b.sendControlFrameForEpochCtx(context.Background(), outFrame{data: []byte("stale")}, 1)
	}()
	time.Sleep(15 * time.Millisecond)
	b.mu.Lock()
	b.bumpEpochLocked()
	b.mu.Unlock()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("superseded control frame must return false")
		}
	case <-time.After(time.Second):
		t.Fatal("sendControlFrameForEpochCtx did not unblock on epoch bump")
	}

	// Bounded audio queue eviction increments EvictedAudioFrames and DroppedAudioFrames.
	b.sendAudioFrameForEpoch(outFrame{data: []byte("a1")}, 2)
	b.sendAudioFrameForEpoch(outFrame{data: []byte("a2")}, 2)
	b.sendAudioFrameForEpoch(outFrame{data: []byte("a3")}, 2) // evicts a1
	if m := b.Metrics(); m.EvictedAudioFrames != 1 || m.DroppedAudioFrames != 1 {
		t.Fatalf("eviction counters mismatch: %+v", m)
	}
	if first := <-audioCh; string(first.data) != "a2" {
		t.Fatalf("oldest frame = %q, want a2 after evicting a1", string(first.data))
	}

	// StateClosed is strictly terminal; transition buffer capped at maxRecordedTransitions.
	b.mu.Lock()
	for i := 0; i < maxRecordedTransitions+10; i++ {
		if i%2 == 0 {
			b.transitionLocked(StateSpeaking)
		} else {
			b.transitionLocked(StateIdle)
		}
	}
	if !b.transitionLocked(StateClosed) {
		t.Fatal("transition to StateClosed should succeed")
	}
	if b.transitionLocked(StateIdle) {
		t.Fatal("StateClosed must reject transition to StateIdle")
	}
	b.mu.Unlock()
	if trs := b.Transitions(); len(trs) > maxRecordedTransitions {
		t.Fatalf("Transitions length %d exceeds cap %d", len(trs), maxRecordedTransitions)
	}
	if b.Metrics().InvalidTransitions < 1 {
		t.Fatal("expected InvalidTransitions >= 1")
	}

	// hasNonNilGeminiAPIError handles typed nil, deep wrap chain, and self-cycle safely.
	var typedNil *geminiAPIError
	if hasNonNilGeminiAPIError(typedNil, 0) {
		t.Fatal("typed nil geminiAPIError must return false")
	}
	var errChain error = &geminiAPIError{msg: "deep"}
	for i := 0; i < maxErrorUnwrapDepth+5; i++ {
		errChain = fmt.Errorf("layer %d: %w", i, errChain)
	}
	if hasNonNilGeminiAPIError(errChain, 0) {
		t.Fatal("error nested beyond maxErrorUnwrapDepth must stop safely and return false")
	}
	cyc := &cycleErr{}
	cyc.next = cyc
	if hasNonNilGeminiAPIError(cyc, 0) {
		t.Fatal("cyclic error must return false without infinite recursion")
	}
}

func TestVoiceHardenR270ConcurrentBridgeFramingAndOriginRace(t *testing.T) {
	t.Parallel()

	ctrlCh := make(chan outFrame, 8)
	audioCh := make(chan outFrame, 8)
	writerDone := make(chan struct{})
	b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)

	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		for {
			select {
			case <-ctrlCh:
			case <-audioCh:
			case <-writerDone:
				return
			}
		}
	}()

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 30 {
				if (id+i)%6 == 0 {
					b.mu.Lock()
					b.bumpEpochLocked()
					b.mu.Unlock()
				}
				b.sendBinaryForEpoch([]byte{byte(id), byte(i), 0x01, 0x02}, 0)
				b.sendAudioFrameForEpoch(outFrame{data: []byte("aud")}, 0)
				_ = b.sendControlFrameForEpochCtx(context.Background(), outFrame{data: []byte("ctl")}, 0)
				_ = b.State()
				_ = b.Metrics()
				_ = b.Transitions()

				req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/ws/voice", nil)
				req.TLS = &tls.ConnectionState{}
				req.Host = "quiz.example.test"
				req.Header.Set("Origin", "https://quiz.example.test")
				if !isAllowedWSOrigin(req, []string{"quiz.example.test"}) {
					t.Errorf("valid HTTPS same-host origin rejected")
				}
				_ = isValidResumeHandle(fmt.Sprintf("handle-%d-%d", id, i))
			}
		}(g)
	}
	wg.Wait()
	b.Close()
	close(writerDone)
	<-drainDone
}
