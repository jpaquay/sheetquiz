package voice

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

const (
	DefaultModel    = "gemini-4-live"
	DefaultVoice    = "Puck"
	DefaultEndpoint = "wss://generativelanguage.googleapis.com/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent"
	OutputSampleHz  = 24000
)

var CuratedVoices = []string{
	"Puck",
	"Aoede",
	"Sulafat",
	"Kore",
	"Fenrir",
	"Charon",
	"Zephyr",
	"Leda",
}

// Config configures the Gemini 4 Live voice host bridge.
type Config struct {
	APIKey                string
	Model                 string
	Voice                 string
	Endpoint              string
	AllowedOriginPatterns []string
}

// ConfigFromEnv loads Gemini Live settings from environment variables.
func ConfigFromEnv() Config {
	apiKey := strings.TrimSpace(os.Getenv("GEMINI_API_KEY"))
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("GOOGLE_API_KEY"))
	}
	model := strings.TrimSpace(os.Getenv("GEMINI_LIVE_MODEL"))
	if model == "" {
		model = DefaultModel
	}
	voice := NormalizeVoice(os.Getenv("GEMINI_LIVE_VOICE"))
	endpoint := strings.TrimSpace(os.Getenv("GEMINI_LIVE_ENDPOINT"))
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	return Config{
		APIKey:   apiKey,
		Model:    model,
		Voice:    voice,
		Endpoint: endpoint,
	}
}

// Enabled reports whether a Gemini API key is configured.
func (c Config) Enabled() bool {
	return strings.TrimSpace(c.APIKey) != ""
}

// NormalizeVoice returns a valid curated Gemini Live prebuilt voice name.
func NormalizeVoice(raw string) string {
	trimmed := strings.TrimSpace(raw)
	for _, v := range CuratedVoices {
		if strings.EqualFold(v, trimmed) {
			return v
		}
	}
	return DefaultVoice
}

// Service exposes voice status metadata and the host-authenticated Gemini Live WS bridge.
type Service struct {
	cfg Config
}

// NewService constructs a Gemini Live voice Service.
func NewService(cfg Config) *Service {
	if strings.TrimSpace(cfg.Model) == "" {
		cfg.Model = DefaultModel
	}
	cfg.Voice = NormalizeVoice(cfg.Voice)
	if strings.TrimSpace(cfg.Endpoint) == "" {
		cfg.Endpoint = DefaultEndpoint
	}
	if len(cfg.AllowedOriginPatterns) > 0 {
		cleaned := make([]string, 0, len(cfg.AllowedOriginPatterns))
		for _, p := range cfg.AllowedOriginPatterns {
			if p = strings.TrimSpace(p); p != "" {
				cleaned = append(cleaned, p)
			}
		}
		cfg.AllowedOriginPatterns = cleaned
	}
	return &Service{cfg: cfg}
}

// HandleStatus returns non-secret capability metadata for the frontend voice host UI.
func (s *Service) HandleStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"gemini_live_enabled": s.cfg.Enabled(),
		"model":               s.cfg.Model,
		"default_voice":       s.cfg.Voice,
		"available_voices":    CuratedVoices,
		"sample_rate":         OutputSampleHz,
	})
}

// SystemInstruction returns the host persona prompt for Gemini 4 Live.
func SystemInstruction(lang string) string {
	if strings.EqualFold(strings.TrimSpace(lang), "fr") {
		return "Tu es l'animateur chaleureux, vif et enthousiaste d'un quizz en direct. " +
			"Lis UNIQUEMENT la question et les choix proposés fournis par l'utilisateur en français, " +
			"avec enthousiasme et un rythme dynamique de jeu télévisé. " +
			"Ne commente pas, ne pose pas de questions de suivi, et ne révèle ni ne suggère jamais la bonne réponse sauf si le message te demande explicitement d'annoncer la réponse révélée."
	}
	return "You are a warm, lively, energetic live quiz show host. " +
		"Read ONLY the question and suggested options provided by the user in English, " +
		"at an upbeat game-show pace. " +
		"Do not add follow-up questions, and NEVER reveal or hint at the correct answer unless explicitly asked to announce a revealed answer."
}

// BuildQuestionScript creates a narration prompt covering the question and any multiple-choice options.
// It never includes answer keys.
func BuildQuestionScript(snap game.QuestionSnapshot, lang string) string {
	isFR := strings.EqualFold(strings.TrimSpace(lang), "fr")
	var b strings.Builder

	if isFR {
		fmt.Fprintf(&b, "Lis à voix haute la question %d sur %d :\n%s\n", snap.Index+1, snap.Total, snap.Prompt)
	} else {
		fmt.Fprintf(&b, "Read aloud question %d of %d:\n%s\n", snap.Index+1, snap.Total, snap.Prompt)
	}

	switch snap.Type {
	case sheets.QuestionTypeNumber:
		if isFR {
			if snap.Tolerance > 0 {
				fmt.Fprintf(&b, "Question ouverte chiffrée (tolérance plus ou moins %g). À vos claviers !", snap.Tolerance)
			} else {
				b.WriteString("Question ouverte chiffrée. À vos claviers !")
			}
		} else {
			if snap.Tolerance > 0 {
				fmt.Fprintf(&b, "Open numeric guess (within plus or minus %g). Type your estimate!", snap.Tolerance)
			} else {
				b.WriteString("Open numeric guess. Type your answer!")
			}
		}
	case sheets.QuestionTypeText:
		if isFR {
			b.WriteString("Question ouverte. Écrivez votre réponse !")
		} else {
			b.WriteString("Open question. Type your answer!")
		}
	default:
		if len(snap.Options) > 0 {
			if isFR {
				b.WriteString("Les choix possibles sont :\n")
			} else {
				b.WriteString("The choices are:\n")
			}
			letters := []string{"A", "B", "C", "D"}
			for i, opt := range snap.Options {
				label := fmt.Sprintf("%d", i+1)
				if i < len(letters) {
					label = letters[i]
				}
				if isFR {
					fmt.Fprintf(&b, "Option %s : %s.\n", label, opt)
				} else {
					fmt.Fprintf(&b, "Option %s: %s.\n", label, opt)
				}
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// BuildRevealScript creates a short celebratory reveal script once a question is revealed.
func BuildRevealScript(snap game.QuestionSnapshot, lang string) (string, error) {
	if !snap.Revealed {
		return "", errors.New("question has not been revealed yet")
	}
	isFR := strings.EqualFold(strings.TrimSpace(lang), "fr")
	letters := []string{"A", "B", "C", "D"}

	if snap.Type == sheets.QuestionTypeText || snap.Type == sheets.QuestionTypeNumber || snap.CorrectIndex < 0 {
		if isFR {
			return fmt.Sprintf("Annonce brièvement et joyeusement : la bonne réponse est %s !", snap.CorrectAnswer), nil
		}
		return fmt.Sprintf("Briefly and enthusiastically announce: the correct answer is %s!", snap.CorrectAnswer), nil
	}

	letter := ""
	if snap.CorrectIndex < len(letters) {
		letter = letters[snap.CorrectIndex]
	}
	if isFR {
		return fmt.Sprintf("Annonce brièvement et joyeusement : la bonne réponse est l'option %s, %s !", letter, snap.CorrectAnswer), nil
	}
	return fmt.Sprintf("Briefly and enthusiastically announce: the correct answer is option %s, %s!", letter, snap.CorrectAnswer), nil
}

type clientCmd struct {
	Type          string `json:"type"`
	QuestionIndex int    `json:"question_index"`
	Lang          string `json:"lang"`
	Voice         string `json:"voice"`
	RequestID     int64  `json:"request_id,omitempty"`
}

type outFrame struct {
	msgType websocket.MessageType
	data    []byte
}

// HandleWS upgrades a host-only WebSocket and bridges narration commands to Gemini 4 Live.
func (s *Service) HandleWS(hub *game.Hub, signer *auth.Signer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		code := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("room")))
		room, ok := hub.GetRoom(code)
		if !ok {
			writeJSONError(w, http.StatusNotFound, "room not found")
			return
		}

		role, _, ok := authenticateHost(r, signer, code)
		if !ok {
			writeJSONError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if role != auth.RoleHost {
			writeJSONError(w, http.StatusForbidden, "host role required")
			return
		}

		if !s.cfg.Enabled() {
			writeJSONError(w, http.StatusServiceUnavailable, "Gemini Live API key not configured")
			return
		}

		clientConn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			CompressionMode: websocket.CompressionDisabled,
			OriginPatterns:  s.cfg.AllowedOriginPatterns,
		})
		if err != nil {
			return
		}
		clientConn.SetReadLimit(1 << 20)
		defer clientConn.Close(websocket.StatusNormalClosure, "")

		outCh := make(chan outFrame, 256)
		writerDone := make(chan struct{})
		go func() {
			defer close(writerDone)
			for f := range outCh {
				wCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				err := clientConn.Write(wCtx, f.msgType, f.data)
				cancel()
				if err != nil {
					_ = clientConn.Close(websocket.StatusGoingAway, "write failed")
					return
				}
			}
		}()

		bridge := newUpstreamBridge(s.cfg, outCh)
		var (
			activeSpeakCancel context.CancelFunc
			activeSpeakDone   chan struct{}
		)
		cancelActiveSpeak := func() {
			if activeSpeakCancel != nil {
				activeSpeakCancel()
				<-activeSpeakDone
				activeSpeakCancel = nil
				activeSpeakDone = nil
			}
		}
		defer func() {
			cancelActiveSpeak()
			bridge.Close()
			close(outCh)
			<-writerDone
		}()

		bridge.sendStatus("ready", "")

		for {
			_, raw, err := clientConn.Read(r.Context())
			if err != nil {
				return
			}
			var cmd clientCmd
			if err := json.Unmarshal(raw, &cmd); err != nil {
				continue
			}

			switch cmd.Type {
			case "PING":
				bridge.sendJSON(map[string]string{"type": "PONG"})

			case "STOP":
				cancelActiveSpeak()
				bridge.Stop()

			case "SPEAK_QUESTION", "SPEAK_REVEAL":
				cancelActiveSpeak()
				snap, err := room.QuestionSnapshot(r.Context(), cmd.QuestionIndex)
				if err != nil {
					bridge.sendError(err.Error())
					continue
				}
				lang := normalizeLang(cmd.Lang)
				voice := s.cfg.Voice
				if strings.TrimSpace(cmd.Voice) != "" {
					voice = NormalizeVoice(cmd.Voice)
				}
				var script string
				if cmd.Type == "SPEAK_REVEAL" {
					script, err = BuildRevealScript(snap, lang)
					if err != nil {
						bridge.sendError(err.Error())
						continue
					}
				} else {
					script = BuildQuestionScript(snap, lang)
				}

				speakCtx, speakCancel := context.WithCancel(r.Context())
				speakDone := make(chan struct{})
				activeSpeakCancel = speakCancel
				activeSpeakDone = speakDone

				go func(ctx context.Context, done chan struct{}, c clientCmd, sc string, l, v string, qIdx int) {
					defer close(done)
					if err := bridge.Speak(ctx, l, v, sc, qIdx, c.RequestID); err != nil {
						if !errors.Is(err, context.Canceled) {
							bridge.sendError(err.Error())
						}
					}
				}(speakCtx, speakDone, cmd, script, lang, voice, snap.Index)
			}
		}
	}
}

func normalizeLang(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "fr") {
		return "fr"
	}
	return "en"
}

func authenticateHost(r *http.Request, signer *auth.Signer, roomCode string) (auth.Role, string, bool) {
	if tok := strings.TrimSpace(r.URL.Query().Get("token")); tok != "" {
		if role, pid, ok := signer.Verify(tok, roomCode); ok {
			return role, pid, true
		}
	}
	if c, err := r.Cookie(auth.HostCookieName); err == nil {
		if role, pid, ok := signer.Verify(c.Value, roomCode); ok {
			return role, pid, true
		}
	}
	if c, err := r.Cookie(auth.PlayerCookieName); err == nil {
		if role, pid, ok := signer.Verify(c.Value, roomCode); ok {
			return role, pid, true
		}
	}
	return "", "", false
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

type upstreamBridge struct {
	cfg   Config
	outCh chan outFrame
	wg    sync.WaitGroup

	mu           sync.Mutex
	conn         *websocket.Conn
	epoch        uint64
	activeLang   string
	activeVoice  string
	resumeHandle string
	turnActive   bool
	closed       bool
}

func newUpstreamBridge(cfg Config, outCh chan outFrame) *upstreamBridge {
	return &upstreamBridge{
		cfg:   cfg,
		outCh: outCh,
	}
}

func (b *upstreamBridge) sendFrame(frame outFrame) {
	b.mu.Lock()
	closed := b.closed
	b.mu.Unlock()
	if closed {
		return
	}
	select {
	case b.outCh <- frame:
	default:
	}
}

func (b *upstreamBridge) sendJSON(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	b.sendFrame(outFrame{msgType: websocket.MessageText, data: data})
}

func (b *upstreamBridge) sendBinary(pcm []byte) {
	b.sendFrame(outFrame{msgType: websocket.MessageBinary, data: pcm})
}

func (b *upstreamBridge) sendStatus(state, detail string) {
	b.sendJSON(map[string]string{
		"type":   "STATUS",
		"state":  state,
		"detail": detail,
	})
}

func (b *upstreamBridge) sendError(msg string) {
	b.sendJSON(map[string]string{
		"type":  "ERROR",
		"error": msg,
	})
}

func (b *upstreamBridge) Stop() {
	b.mu.Lock()
	conn := b.conn
	b.conn = nil
	b.epoch++
	b.turnActive = false
	b.resumeHandle = ""
	b.mu.Unlock()

	if conn != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "stopped")
	}
	b.sendJSON(map[string]string{"type": "INTERRUPTED"})
}

func (b *upstreamBridge) Close() {
	b.mu.Lock()
	b.closed = true
	conn := b.conn
	b.conn = nil
	b.epoch++
	b.turnActive = false
	b.mu.Unlock()
	if conn != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "closing")
	}
	b.wg.Wait()
}

func (b *upstreamBridge) Speak(ctx context.Context, lang, voice, script string, qIndex int, requestID int64) error {
	payload := map[string]any{
		"clientContent": map[string]any{
			"turns": []map[string]any{
				{
					"role": "user",
					"parts": []map[string]string{
						{"text": script},
					},
				},
			},
			"turnComplete": true,
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return errors.New("voice bridge closed")
	}
	if ctx.Err() != nil {
		b.mu.Unlock()
		return ctx.Err()
	}

	// Reuse the existing session only if idle and persona/voice match; otherwise barge-in
	// cleanly by closing the active connection so no stale audio frames leak across questions.
	canReuse := b.conn != nil && !b.turnActive && b.activeLang == lang && b.activeVoice == voice
	var conn *websocket.Conn
	if canReuse {
		conn = b.conn
		b.turnActive = true
		b.mu.Unlock()

		// Emit SPEAKING_START before writing the turn so the client accepts incoming
		// audio/transcript/turnComplete frames even if Gemini responds immediately.
		b.emitSpeakingStart(qIndex, voice, lang, requestID)

		wCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := conn.Write(wCtx, websocket.MessageText, raw)
		cancel()
		if err == nil {
			return nil
		}
		// Existing connection went stale; close and fall through to fresh dial.
		b.mu.Lock()
		if b.conn == conn {
			b.conn = nil
			b.epoch++
			b.turnActive = false
		}
		_ = conn.Close(websocket.StatusGoingAway, "write retry")
	}

	oldConn := b.conn
	b.conn = nil
	b.epoch++
	if b.activeLang != lang || b.activeVoice != voice || b.turnActive {
		b.resumeHandle = ""
	}
	b.turnActive = false
	resumeHandle := b.resumeHandle
	b.mu.Unlock()

	if oldConn != nil {
		_ = oldConn.Close(websocket.StatusNormalClosure, "reconfigure")
	}

	b.sendStatus("connecting", "")
	newConn, err := b.dialAndSetup(ctx, lang, voice, resumeHandle)
	if err != nil {
		return err
	}

	b.mu.Lock()
	if b.closed || ctx.Err() != nil {
		b.mu.Unlock()
		_ = newConn.Close(websocket.StatusNormalClosure, "superseded")
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("voice bridge closed")
	}
	b.conn = newConn
	b.activeLang = lang
	b.activeVoice = voice
	b.turnActive = true
	epoch := b.epoch
	b.wg.Add(1)
	b.mu.Unlock()

	b.emitSpeakingStart(qIndex, voice, lang, requestID)
	go b.readUpstreamLoop(newConn, epoch)

	wCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = newConn.Write(wCtx, websocket.MessageText, raw)
	cancel()
	if err != nil {
		b.mu.Lock()
		if b.conn == newConn && b.epoch == epoch {
			b.conn = nil
			b.epoch++
			b.turnActive = false
		}
		b.mu.Unlock()
		_ = newConn.Close(websocket.StatusGoingAway, "gemini live write")
		return fmt.Errorf("gemini live write: %w", err)
	}

	return nil
}

func (b *upstreamBridge) emitSpeakingStart(qIndex int, voice, lang string, requestID int64) {
	ev := map[string]any{
		"type":           "SPEAKING_START",
		"question_index": qIndex,
		"voice":          voice,
		"lang":           lang,
	}
	if requestID != 0 {
		ev["request_id"] = requestID
	}
	b.sendJSON(ev)
}

func (b *upstreamBridge) dialAndSetup(ctx context.Context, lang, voice, resumeHandle string) (*websocket.Conn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	headers := http.Header{}
	headers.Set("x-goog-api-key", b.cfg.APIKey)

	conn, _, err := websocket.Dial(dialCtx, b.cfg.Endpoint, &websocket.DialOptions{
		HTTPHeader:      headers,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		return nil, fmt.Errorf("connect gemini live: %w", err)
	}
	conn.SetReadLimit(4 << 20)

	model := b.cfg.Model
	if !strings.HasPrefix(model, "models/") {
		model = "models/" + model
	}

	resumption := map[string]any{}
	if resumeHandle != "" {
		resumption["handle"] = resumeHandle
	}

	setupPayload := map[string]any{
		"setup": map[string]any{
			"model": model,
			"generationConfig": map[string]any{
				"responseModalities": []string{"AUDIO"},
				"speechConfig": map[string]any{
					"voiceConfig": map[string]any{
						"prebuiltVoiceConfig": map[string]any{
							"voiceName": voice,
						},
					},
				},
			},
			"systemInstruction": map[string]any{
				"parts": []map[string]string{
					{"text": SystemInstruction(lang)},
				},
			},
			"outputAudioTranscription": map[string]any{},
			"sessionResumption":        resumption,
			"contextWindowCompression": map[string]any{
				"slidingWindow": map[string]any{},
			},
		},
	}

	setupRaw, err := json.Marshal(setupPayload)
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "marshal setup")
		return nil, err
	}
	if err := conn.Write(dialCtx, websocket.MessageText, setupRaw); err != nil {
		_ = conn.Close(websocket.StatusGoingAway, "send setup")
		return nil, fmt.Errorf("send gemini live setup: %w", err)
	}

	// Wait for setupComplete before sending any turns.
	for {
		_, msgRaw, err := conn.Read(dialCtx)
		if err != nil {
			_ = conn.Close(websocket.StatusGoingAway, "setup handshake failed")
			return nil, fmt.Errorf("gemini live setupComplete: %w", err)
		}
		var resp geminiServerMessage
		if err := json.Unmarshal(msgRaw, &resp); err != nil {
			continue
		}
		if resp.SetupComplete != nil {
			break
		}
	}

	b.sendStatus("connected", "")
	return conn, nil
}

func (b *upstreamBridge) readUpstreamLoop(conn *websocket.Conn, epoch uint64) {
	defer b.wg.Done()
	ctx := context.Background()
	for {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			b.mu.Lock()
			isCurrent := b.conn == conn && b.epoch == epoch
			if isCurrent {
				b.conn = nil
				b.turnActive = false
			}
			b.mu.Unlock()
			if isCurrent {
				b.sendStatus("idle", "")
			}
			return
		}

		// Discard frames from a superseded upstream connection.
		b.mu.Lock()
		isCurrent := b.conn == conn && b.epoch == epoch
		b.mu.Unlock()
		if !isCurrent {
			return
		}

		var msg geminiServerMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}

		if msg.SessionResumptionUpdate != nil && msg.SessionResumptionUpdate.NewHandle != "" {
			b.mu.Lock()
			if b.epoch == epoch {
				b.resumeHandle = msg.SessionResumptionUpdate.NewHandle
			}
			b.mu.Unlock()
		}

		if msg.GoAway != nil {
			b.sendStatus("reconnecting", msg.GoAway.TimeLeft)
		}

		if sc := msg.ServerContent; sc != nil {
			if sc.Interrupted {
				b.mu.Lock()
				if b.epoch == epoch {
					b.turnActive = false
				}
				b.mu.Unlock()
				b.sendJSON(map[string]string{"type": "INTERRUPTED"})
			}
			if sc.ModelTurn != nil {
				for _, part := range sc.ModelTurn.Parts {
					if part.InlineData != nil && part.InlineData.Data != "" {
						pcm, err := base64.StdEncoding.DecodeString(part.InlineData.Data)
						if err == nil && len(pcm) > 0 {
							b.sendBinary(pcm)
						}
					}
				}
			}
			if sc.OutputTranscription != nil && sc.OutputTranscription.Text != "" {
				b.sendJSON(map[string]string{
					"type": "TRANSCRIPT",
					"text": sc.OutputTranscription.Text,
				})
			}
			if sc.TurnComplete {
				b.mu.Lock()
				if b.epoch == epoch {
					b.turnActive = false
				}
				b.mu.Unlock()
				b.sendJSON(map[string]string{"type": "TURN_COMPLETE"})
			}
		}
	}
}

type geminiServerMessage struct {
	SetupComplete *json.RawMessage `json:"setupComplete"`
	ServerContent *struct {
		ModelTurn *struct {
			Parts []struct {
				InlineData *struct {
					MimeType string `json:"mimeType"`
					Data     string `json:"data"`
				} `json:"inlineData"`
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"modelTurn"`
		OutputTranscription *struct {
			Text string `json:"text"`
		} `json:"outputTranscription"`
		Interrupted  bool `json:"interrupted"`
		TurnComplete bool `json:"turnComplete"`
	} `json:"serverContent"`
	SessionResumptionUpdate *struct {
		NewHandle string `json:"newHandle"`
	} `json:"sessionResumptionUpdate"`
	GoAway *struct {
		TimeLeft string `json:"timeLeft"`
	} `json:"goAway"`
}
