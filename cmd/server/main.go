package main

import (
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/qr"
	"github.com/jpaquay/sheetquiz/internal/sheets"
	"github.com/jpaquay/sheetquiz/internal/voice"
	"github.com/jpaquay/sheetquiz/web"
)

type config struct {
	port              string
	publicBaseURL     string
	hostBaseURL       string
	allowedOrigins    string
	hostProxyTarget   string
	sessionSecret     string
	roomTTL           time.Duration
	iapRequired       bool
	iapAudience       string
	iapAdminEmails    map[string]struct{}
	googleClientID    string
	googleClientSec   string
	googleRedirectURL string
	picker            pickerConfig
	gaMeasurementID   string
	gaCookieDomain    string
	voice             voice.Config
}

type pickerConfig struct {
	ClientID string
	APIKey   string
	AppID    string
}

func (p pickerConfig) Enabled() bool {
	return p.ClientID != "" && p.APIKey != "" && p.AppID != ""
}

var (
	gaMeasurementIDRe = regexp.MustCompile(`^G-[A-Z0-9]{6,14}$`)
	gaCookieDomainRe  = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$`)
)

func validGAMeasurementID(raw string) string {
	trimmed := strings.ToUpper(strings.TrimSpace(raw))
	if gaMeasurementIDRe.MatchString(trimmed) {
		return trimmed
	}
	return ""
}

func parseGAMeasurementID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if valid := validGAMeasurementID(trimmed); valid != "" {
		return valid
	}
	log.Printf("WARN: ignoring invalid GA_MEASUREMENT_ID %q", trimmed)
	return ""
}

func validGACookieDomain(raw string) string {
	trimmed := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw)), ".")
	if gaCookieDomainRe.MatchString(trimmed) {
		return trimmed
	}
	return ""
}

func parseGACookieDomain(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if valid := validGACookieDomain(trimmed); valid != "" {
		return valid
	}
	log.Printf("WARN: ignoring invalid GA_COOKIE_DOMAIN %q", trimmed)
	return ""
}

func loadConfig() config {
	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "8080"
	}
	ttl := 30 * time.Minute
	if raw := strings.TrimSpace(os.Getenv("ROOM_TTL")); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 {
			ttl = parsed
		}
	}
	iapReq, _ := strconv.ParseBool(strings.TrimSpace(os.Getenv("IAP_REQUIRED")))
	googleClientID := strings.TrimSpace(os.Getenv("GOOGLE_OAUTH_CLIENT_ID"))
	pickerClientID := strings.TrimSpace(os.Getenv("GOOGLE_PICKER_CLIENT_ID"))
	if pickerClientID == "" {
		pickerClientID = googleClientID
	}
	return config{
		port:              port,
		publicBaseURL:     strings.TrimSpace(os.Getenv("PUBLIC_BASE_URL")),
		hostBaseURL:       strings.TrimSpace(os.Getenv("HOST_BASE_URL")),
		allowedOrigins:    strings.TrimSpace(os.Getenv("ALLOWED_ORIGINS")),
		hostProxyTarget:   strings.TrimSpace(os.Getenv("HOST_PROXY_TARGET")),
		sessionSecret:     os.Getenv("SESSION_SECRET"),
		roomTTL:           ttl,
		iapRequired:       iapReq,
		iapAudience:       strings.TrimSpace(os.Getenv("IAP_AUDIENCE")),
		iapAdminEmails:    auth.ParseAdminEmails(os.Getenv("IAP_ADMIN_EMAILS")),
		googleClientID:    googleClientID,
		googleClientSec:   strings.TrimSpace(os.Getenv("GOOGLE_OAUTH_CLIENT_SECRET")),
		googleRedirectURL: strings.TrimSpace(os.Getenv("GOOGLE_OAUTH_REDIRECT_URL")),
		picker: pickerConfig{
			ClientID: pickerClientID,
			APIKey:   strings.TrimSpace(os.Getenv("GOOGLE_PICKER_API_KEY")),
			AppID:    strings.TrimSpace(os.Getenv("GOOGLE_PICKER_APP_ID")),
		},
		gaMeasurementID:   parseGAMeasurementID(os.Getenv("GA_MEASUREMENT_ID")),
		gaCookieDomain:    parseGACookieDomain(os.Getenv("GA_COOKIE_DOMAIN")),
		voice:             voice.ConfigFromEnv(),
	}
}

func main() {
	cfg := loadConfig()
	signer, err := auth.NewSigner(cfg.sessionSecret)
	if err != nil {
		log.Fatalf("init signer: %v", err)
	}

	var (
		iapSharedSecret []byte
	)
	if cfg.hostProxyTarget == "" {
		iapSharedSecret = signer.KeyMaterial()
	}

	iapVerifier := auth.NewIAPVerifier(auth.IAPConfig{
		Required:          cfg.iapRequired,
		Audience:          cfg.iapAudience,
		AdminEmails:       cfg.iapAdminEmails,
		ProxySharedSecret: iapSharedSecret,
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealth)
	mux.HandleFunc("GET /readyz", handleHealth)

	var (
		googleConfigured bool
		hub              *game.Hub
		handler          http.Handler
	)
	if cfg.hostProxyTarget != "" {
		targetURL, err := url.Parse(cfg.hostProxyTarget)
		if err != nil || targetURL.Scheme == "" || targetURL.Host == "" {
			log.Fatalf("invalid HOST_PROXY_TARGET %q", cfg.hostProxyTarget)
		}
		mux.Handle("/", newHostProxyHandler(targetURL, iapVerifier, signer.KeyMaterial()))
		handler = securityHeadersMiddleware(buildContentSecurityPolicy(cfg.gaMeasurementID != "", cfg.picker.Enabled()), mux)
	} else {
		googleOAuth, err := auth.NewGoogleOAuth(auth.GoogleOAuthConfig{
			ClientID:      cfg.googleClientID,
			ClientSecret:  cfg.googleClientSec,
			RedirectURL:   cfg.googleRedirectURL,
			PublicBaseURL: cfg.publicBaseURL,
			CookieKey:     signer.KeyMaterial(),
		})
		if err != nil {
			log.Fatalf("init google oauth: %v", err)
		}
		googleConfigured = googleOAuth.Configured()
		origins := allowedOriginPatterns(cfg.publicBaseURL, cfg.hostBaseURL, cfg.allowedOrigins)
		cfg.voice.AllowedOriginPatterns = origins
		voiceService := voice.NewService(cfg.voice)

		hub = game.NewHub(cfg.roomTTL, time.Minute)
		defer hub.Close()

		handler = buildAppHandler(mux, hub, signer, iapVerifier, googleOAuth, voiceService, cfg.publicBaseURL, cfg.hostBaseURL, origins, cfg.gaMeasurementID, cfg.gaCookieDomain, cfg.picker)
	}

	srv := &http.Server{
		Addr:              ":" + cfg.port,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Printf("sheetquiz listening on :%s (proxy_mode=%v, iap_required=%v, google_oauth=%v, google_picker=%v, gemini_live=%v, voice_model=%s, ga_enabled=%v)",
			cfg.port, cfg.hostProxyTarget != "", cfg.iapRequired, googleConfigured, cfg.picker.Enabled(), cfg.voice.Enabled(), cfg.voice.Model, cfg.gaMeasurementID != "")
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("http server: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("shutting down gracefully...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}

func buildAppHandler(
	mux *http.ServeMux,
	hub *game.Hub,
	signer *auth.Signer,
	iapVerifier *auth.IAPVerifier,
	googleOAuth *auth.GoogleOAuth,
	voiceService *voice.Service,
	publicBaseURL string,
	hostBaseURL string,
	wsOrigins []string,
	gaMeasurementID string,
	gaCookieDomain string,
	picker ...pickerConfig,
) http.Handler {
	var pickerCfg pickerConfig
	if len(picker) > 0 {
		pickerCfg = picker[0]
	}
	createLimiter := newIPRateLimiter(10, time.Minute)
	joinLimiter := newIPRateLimiter(30, time.Minute)

	cleanGAID := validGAMeasurementID(gaMeasurementID)
	cleanGADomain := validGACookieDomain(gaCookieDomain)
	indexHandler := handleIndexPage(renderIndexHTML(cleanGAID, cleanGADomain))
	mux.HandleFunc("GET /{$}", indexHandler)
	mux.HandleFunc("GET /index.html", indexHandler)
	mux.HandleFunc("GET /host", indexHandler)
	mux.HandleFunc("GET /host/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/host", http.StatusMovedPermanently)
	})
	mux.HandleFunc("GET /api/auth/me", handleAuthMe(iapVerifier, googleOAuth, pickerCfg, hostBaseURL))
	if googleOAuth != nil {
		mux.HandleFunc("GET /api/oauth/google/start", googleOAuth.HandleStart(iapVerifier))
		mux.HandleFunc("GET /api/oauth/google/callback", googleOAuth.HandleCallback(iapVerifier))
		mux.Handle("POST /api/oauth/google/disconnect", csrfOriginGuard(wsOrigins, googleOAuth.HandleDisconnect()))
	}
	if voiceService != nil {
		mux.HandleFunc("GET /api/voice/status", voiceService.HandleStatus)
		mux.HandleFunc("GET /ws/voice", voiceService.HandleWS(hub, signer))
	}
	mux.Handle("POST /api/rooms", csrfOriginGuard(wsOrigins, rateLimitMiddleware(createLimiter, handleCreateRoom(hub, signer, iapVerifier, googleOAuth, pickerCfg, publicBaseURL))))
	mux.HandleFunc("GET /api/rooms/{code}", handleGetRoom(hub))
	mux.HandleFunc("GET /api/rooms/{code}/qr", qr.Handler(hub, publicBaseURL))
	mux.Handle("POST /api/rooms/{code}/join", rateLimitMiddleware(joinLimiter, handleJoinRoom(hub, signer)))
	mux.HandleFunc("GET /ws", handleWS(hub, signer, wsOrigins))
	mux.Handle("GET /", http.FileServerFS(web.Assets))

	return securityHeadersMiddleware(buildContentSecurityPolicy(cleanGAID != "", pickerCfg.Enabled()), cacheControlMiddleware(gzipMiddleware(mux)))
}

func allowedOriginPatterns(publicBaseURL, hostBaseURL, extraOrigins string) []string {
	seen := make(map[string]struct{})
	var origins []string
	addHost := func(h string) {
		clean := strings.ToLower(strings.TrimSpace(h))
		if clean == "" || clean == "*" || strings.Contains(clean, "*") {
			return
		}
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		origins = append(origins, clean)
	}
	for _, rawURL := range []string{publicBaseURL, hostBaseURL} {
		if rawURL == "" {
			continue
		}
		if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil && u.Host != "" {
			addHost(u.Host)
		}
	}
	for _, entry := range strings.Split(extraOrigins, ",") {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			continue
		}
		if strings.Contains(trimmed, "://") {
			if u, err := url.Parse(trimmed); err == nil && u.Host != "" {
				addHost(u.Host)
			}
			continue
		}
		addHost(trimmed)
	}
	return origins
}

func handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

const analyticsPlaceholder = "<!-- __SQ_ANALYTICS__ -->"

func renderIndexHTML(gaID, gaCookieDomain string) []byte {
	raw, err := fs.ReadFile(web.Assets, "index.html")
	if err != nil {
		log.Fatalf("read embedded index.html: %v", err)
	}
	html := string(raw)
	if !strings.Contains(html, analyticsPlaceholder) {
		return raw
	}
	cleanID := validGAMeasurementID(gaID)
	if cleanID == "" {
		return []byte(strings.ReplaceAll(html, analyticsPlaceholder, ""))
	}
	var snippet strings.Builder
	snippet.WriteString(`<meta name="sq-ga-id" content="`)
	snippet.WriteString(cleanID)
	snippet.WriteString(`">`)
	if cleanDomain := validGACookieDomain(gaCookieDomain); cleanDomain != "" {
		snippet.WriteString("\n  ")
		snippet.WriteString(`<meta name="sq-ga-domain" content="`)
		snippet.WriteString(cleanDomain)
		snippet.WriteString(`">`)
	}
	snippet.WriteString("\n  ")
	snippet.WriteString(`<script defer src="./analytics.js"></script>`)
	return []byte(strings.ReplaceAll(html, analyticsPlaceholder, snippet.String()))
}

func handleIndexPage(indexHTML []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(indexHTML)
	}
}

func newHostProxyHandler(target *url.URL, iap *auth.IAPVerifier, proxySecret []byte) http.Handler {
	return newHostProxyHandlerWithTransport(target, iap, proxySecret, nil)
}

func newHostProxyHandlerWithTransport(target *url.URL, iap *auth.IAPVerifier, proxySecret []byte, base *http.Transport) http.Handler {
	var tr *http.Transport
	if base != nil {
		tr = base.Clone()
	} else {
		tr = http.DefaultTransport.(*http.Transport).Clone()
	}
	// Force HTTP/1.1 (including TLS ALPN NextProtos) so HTTPS upstreams advertising h2
	// negotiate http/1.1 instead of failing HTTP/1.x requests with an h2 handshake frame.
	tr.ForceAttemptHTTP2 = false
	tr.TLSNextProto = make(map[string]func(string, *tls.Conn) http.RoundTripper)
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	} else {
		tr.TLSClientConfig = tr.TLSClientConfig.Clone()
	}
	tr.TLSClientConfig.NextProtos = []string{"http/1.1"}

	rp := &httputil.ReverseProxy{
		Transport: tr,
		Rewrite: func(pr *httputil.ProxyRequest) {
			origHost := pr.In.Host
			pr.SetURL(target)
			pr.Out.Host = target.Host
			proto := "http"
			if auth.IsHTTPS(pr.In) {
				proto = "https"
			}
			pr.Out.Header.Set("X-Forwarded-Proto", proto)
			if origHost != "" {
				pr.Out.Header.Set("X-Forwarded-Host", origHost)
			}
			for k := range pr.Out.Header {
				if strings.HasPrefix(strings.ToLower(k), "x-sheetquiz-") {
					pr.Out.Header.Del(k)
				}
			}
			if rawJWT := strings.TrimSpace(pr.In.Header.Get(auth.IAPAssertionHeader)); rawJWT != "" && len(proxySecret) > 0 {
				pr.Out.Header.Set(auth.ProxyIAPAssertionHeader, rawJWT)
				pr.Out.Header.Set(auth.ProxyAuthHeader, auth.SignProxyAssertion(proxySecret, rawJWT, time.Now().UTC()))
			}
		},
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-sheetquiz-") {
				r.Header.Del(k)
			}
		}
		if iap != nil && iap.Required() {
			if _, err := iap.VerifyRequest(r.Context(), r); err != nil {
				status := http.StatusUnauthorized
				if errors.Is(err, auth.ErrIAPUnauthorized) {
					status = http.StatusForbidden
				}
				writeError(w, status, err.Error())
				return
			}
		}
		rp.ServeHTTP(w, r)
	})
}

func handleAuthMe(iap *auth.IAPVerifier, googleOAuth *auth.GoogleOAuth, picker pickerConfig, hostURL string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		oauthConfigured := googleOAuth != nil && googleOAuth.Configured()
		pickerConfigured := picker.Enabled()
		googleConnected := false
		googleEmail := ""
		if googleOAuth != nil {
			if sess, ok := googleOAuth.ReadSession(r); ok {
				googleConnected = true
				googleEmail = sess.Email
			}
		}

		addPickerFields := func(m map[string]any, allow bool) {
			if allow && pickerConfigured {
				m["picker_configured"] = true
				m["picker_client_id"] = picker.ClientID
				m["picker_api_key"] = picker.APIKey
				m["picker_app_id"] = picker.AppID
			} else {
				m["picker_configured"] = false
			}
		}

		if !iap.Required() {
			resp := map[string]any{
				"iap_required":     false,
				"authenticated":    false,
				"is_admin":         true,
				"host_url":         hostURL,
				"oauth_configured": oauthConfigured,
				"google_connected": googleConnected,
				"google_email":     googleEmail,
			}
			addPickerFields(resp, true)
			writeJSON(w, http.StatusOK, resp)
			return
		}
		ident, err := iap.VerifyRequest(r.Context(), r)
		if err != nil {
			email := ""
			if ident != nil {
				email = ident.Email
			}
			resp := map[string]any{
				"iap_required":     true,
				"authenticated":    ident != nil,
				"email":            email,
				"is_admin":         false,
				"host_url":         hostURL,
				"oauth_configured": oauthConfigured,
				"google_connected": false,
				"google_email":     "",
			}
			addPickerFields(resp, false)
			writeJSON(w, http.StatusOK, resp)
			return
		}
		resp := map[string]any{
			"iap_required":     true,
			"authenticated":    true,
			"email":            ident.Email,
			"is_admin":         ident.IsAdmin,
			"host_url":         hostURL,
			"oauth_configured": oauthConfigured,
			"google_connected": googleConnected,
			"google_email":     googleEmail,
		}
		addPickerFields(resp, ident.IsAdmin)
		writeJSON(w, http.StatusOK, resp)
	}
}

func handleCreateRoom(hub *game.Hub, signer *auth.Signer, iap *auth.IAPVerifier, googleOAuth *auth.GoogleOAuth, picker pickerConfig, publicBaseURL string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if iap.Required() {
			if _, err := iap.VerifyRequest(r.Context(), r); err != nil {
				status := http.StatusUnauthorized
				if errors.Is(err, auth.ErrIAPUnauthorized) {
					status = http.StatusForbidden
				}
				writeError(w, status, err.Error())
				return
			}
		}

		var req struct {
			SheetURL          string `json:"sheet_url"`
			Demo              bool   `json:"demo"`
			Lang              string `json:"lang"`
			GoogleAccessToken string `json:"google_access_token"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON request body")
			return
		}

		var (
			spec *sheets.QuizSpec
			err  error
		)
		if req.Demo {
			spec = sheets.DemoQuizForLang(req.Lang)
		} else {
			if strings.TrimSpace(req.SheetURL) == "" {
				writeError(w, http.StatusBadRequest, "sheet_url is required")
				return
			}
			if pickerTok := strings.TrimSpace(req.GoogleAccessToken); pickerTok != "" {
				spec, err = sheets.LoadFromURLWithOAuth(r.Context(), req.SheetURL, pickerTok)
				if errors.Is(err, sheets.ErrOAuthTokenExpired) {
					writeError(w, http.StatusUnauthorized, "google_picker_token_expired")
					return
				}
			} else if googleOAuth != nil {
				if oauthSess, ok := googleOAuth.ReadSession(r); ok {
					spec, err = sheets.LoadFromURLWithOAuth(r.Context(), req.SheetURL, oauthSess.AccessToken)
					if errors.Is(err, sheets.ErrOAuthTokenExpired) {
						googleOAuth.ClearSession(w, r)
						writeError(w, http.StatusUnauthorized, "google_oauth_expired")
						return
					}
				}
			}
			if spec == nil && err == nil {
				spec, err = sheets.LoadFromURL(r.Context(), req.SheetURL)
				if errors.Is(err, sheets.ErrPublicSheetAuthGate) {
					switch {
					case picker.Enabled() && googleOAuth != nil && googleOAuth.Configured():
						writeError(w, http.StatusUnprocessableEntity, "Sheet is private; use 'Browse Google Drive' or 'Connect Google Sheets', or share it publicly.")
						return
					case picker.Enabled():
						writeError(w, http.StatusUnprocessableEntity, "Sheet is private; click 'Browse Google Drive' to pick it with one-file access, or share it publicly.")
						return
					case googleOAuth != nil && googleOAuth.Configured():
						writeError(w, http.StatusUnprocessableEntity, "Sheet is private; click 'Connect Google Sheets' to read it with your Google account, or share it publicly.")
						return
					}
				}
			}
			if err != nil {
				writeError(w, http.StatusUnprocessableEntity, err.Error())
				return
			}
		}

		room, err := hub.CreateRoom(spec)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to create room")
			return
		}

		hostToken := signer.SignHost(room.Code)
		auth.SetHostCookie(w, r, hostToken)

		writeJSON(w, http.StatusCreated, map[string]any{
			"room_code":      room.Code,
			"host_token":     hostToken,
			"title":          spec.Title,
			"question_count": len(spec.Questions),
			"scoring_mode":   spec.ScoringMode,
			"join_url":       qr.JoinURL(r, publicBaseURL, room.Code),
		})
	}
}

func handleGetRoom(hub *game.Hub) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		code := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
		room, ok := hub.GetRoom(code)
		if !ok {
			writeError(w, http.StatusNotFound, "room not found")
			return
		}
		info, err := room.Info(r.Context())
		if err != nil {
			writeError(w, http.StatusGone, "room unavailable")
			return
		}
		writeJSON(w, http.StatusOK, info)
	}
}

func handleJoinRoom(hub *game.Hub, signer *auth.Signer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		code := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
		room, ok := hub.GetRoom(code)
		if !ok {
			writeError(w, http.StatusNotFound, "room not found")
			return
		}

		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON request body")
			return
		}

		player, err := room.JoinPlayer(r.Context(), req.Name)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, game.ErrRoomEnded) || errors.Is(err, game.ErrRoomClosed) {
				status = http.StatusConflict
			}
			writeError(w, status, err.Error())
			return
		}

		playerToken := signer.SignPlayer(room.Code, player.ID)
		auth.SetPlayerCookie(w, r, playerToken)

		writeJSON(w, http.StatusCreated, map[string]any{
			"room_code":    room.Code,
			"player_id":    player.ID,
			"name":         player.Name,
			"player_token": playerToken,
		})
	}
}

func handleWS(hub *game.Hub, signer *auth.Signer, originPatterns []string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		code := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("room")))
		room, ok := hub.GetRoom(code)
		if !ok {
			http.Error(w, "room not found", http.StatusNotFound)
			return
		}

		role, playerID, ok := authenticateWS(r, signer, code)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			OriginPatterns:  originPatterns,
			CompressionMode: websocket.CompressionDisabled,
		})
		if err != nil {
			return
		}

		client := &game.ClientConn{
			ID:     playerID,
			IsHost: role == auth.RoleHost,
			Conn:   conn,
			SendCh: make(chan []byte, 32),
		}

		select {
		case room.RegisterCh <- client:
		case <-room.Done():
			_ = conn.Close(websocket.StatusGoingAway, "room closed")
			return
		case <-r.Context().Done():
			_ = conn.Close(websocket.StatusGoingAway, "closing")
			return
		}

		defer func() {
			select {
			case room.UnregisterCh <- client:
			case <-room.Done():
			}
			_ = conn.Close(websocket.StatusNormalClosure, "")
		}()

		// Dedicated outbound writer goroutine keeps room actor non-blocking.
		writeDone := make(chan struct{})
		go func() {
			defer close(writeDone)
			for data := range client.SendCh {
				writeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				err := conn.Write(writeCtx, websocket.MessageText, data)
				cancel()
				if err != nil {
					_ = conn.Close(websocket.StatusGoingAway, "write failed")
					return
				}
			}
		}()

	readLoop:
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				break
			}
			var msg game.InboundMsg
			if err := json.Unmarshal(data, &msg); err != nil {
				continue
			}
			msg.IsHost = client.IsHost
			msg.PlayerID = client.ID
			select {
			case room.InboundCh <- msg:
			case <-room.Done():
				break readLoop
			case <-r.Context().Done():
				break readLoop
			}
		}

		<-writeDone
	}
}

func authenticateWS(r *http.Request, signer *auth.Signer, roomCode string) (auth.Role, string, bool) {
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

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func csrfOriginGuard(allowedHosts []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		secFetchSite := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))

		if origin != "" {
			if !isTrustedOriginHost(r, origin, allowedHosts) {
				writeError(w, http.StatusForbidden, "cross-origin request blocked")
				return
			}
		} else if secFetchSite == "cross-site" {
			writeError(w, http.StatusForbidden, "cross-site request blocked")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isTrustedOriginHost(r *http.Request, origin string, allowedHosts []string) bool {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	originHost := strings.ToLower(u.Host)
	if reqHost := strings.ToLower(strings.TrimSpace(r.Host)); reqHost != "" && originHost == reqHost {
		return true
	}
	if fwdHost := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); fwdHost != "" {
		if idx := strings.Index(fwdHost, ","); idx != -1 {
			fwdHost = strings.TrimSpace(fwdHost[:idx])
		}
		if fwdHost != "" && originHost == strings.ToLower(fwdHost) {
			return true
		}
	}
	for _, allowed := range allowedHosts {
		if strings.EqualFold(originHost, strings.TrimSpace(allowed)) {
			return true
		}
	}
	return false
}

func buildContentSecurityPolicy(analyticsEnabled, pickerEnabled bool) string {
	scriptSrc := "'self'"
	if analyticsEnabled {
		scriptSrc += " https://www.googletagmanager.com https://*.googletagmanager.com"
	}
	if pickerEnabled {
		scriptSrc += " https://apis.google.com https://accounts.google.com"
	}

	styleSrc := "'self' 'unsafe-inline'"
	if pickerEnabled {
		styleSrc += " https://accounts.google.com"
	}

	connectSrc := "'self' wss: ws:"
	if analyticsEnabled {
		connectSrc += " https://*.google-analytics.com https://*.analytics.google.com https://*.googletagmanager.com"
	}
	if pickerEnabled {
		connectSrc += " https://apis.google.com https://accounts.google.com https://docs.google.com https://www.googleapis.com"
	}

	csp := "default-src 'self'; script-src " + scriptSrc +
		"; style-src " + styleSrc +
		"; img-src 'self' https: data:; media-src 'self' blob:; connect-src " + connectSrc +
		"; font-src 'self' data:"
	if pickerEnabled {
		csp += "; frame-src 'self' https://docs.google.com https://accounts.google.com"
	}
	csp += "; object-src 'none'; base-uri 'self'; frame-ancestors 'none'"
	return csp
}

func securityHeadersMiddleware(csp string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("Content-Security-Policy", csp)
		if auth.IsHTTPS(r) {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

func isWebSocketRequest(r *http.Request) bool {
	if r.URL.Path == "/ws" || r.URL.Path == "/ws/voice" {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket")
}

func cacheControlMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isWebSocketRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		p := r.URL.Path
		switch {
		case p == "/" || p == "/index.html" || p == "/host" || p == "/host/" || strings.HasPrefix(p, "/api/"):
			w.Header().Set("Cache-Control", "no-store")
		default:
			switch strings.ToLower(path.Ext(p)) {
			case ".js", ".css", ".svg", ".png", ".jpg", ".jpeg", ".webp", ".ico", ".woff2":
				w.Header().Set("Cache-Control", "public, max-age=300, stale-while-revalidate=600")
			}
		}
		next.ServeHTTP(w, r)
	})
}

var gzipWriterPool = sync.Pool{
	New: func() any {
		return gzip.NewWriter(io.Discard)
	},
}

func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Never wrap WebSocket upgrade routes so http.Hijacker remains directly available.
		if isWebSocketRequest(r) || r.Method == http.MethodHead || r.Header.Get("Range") != "" {
			next.ServeHTTP(w, r)
			return
		}
		if !strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		ext := strings.ToLower(path.Ext(r.URL.Path))
		if ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".webp" || ext == ".woff2" || strings.HasSuffix(r.URL.Path, "/qr") {
			next.ServeHTTP(w, r)
			return
		}

		gw := &gzipResponseWriter{ResponseWriter: w}
		defer gw.close()
		next.ServeHTTP(gw, r)
	})
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gz          *gzip.Writer
	decided     bool
	compress    bool
	wroteHeader bool
}

func (g *gzipResponseWriter) decide(status int, sniff []byte) {
	if g.decided {
		return
	}
	g.decided = true

	if status == http.StatusNoContent || status == http.StatusNotModified || (status >= 100 && status < 200) || (status >= 300 && status < 400) {
		return
	}
	h := g.ResponseWriter.Header()
	if h.Get("Content-Encoding") != "" {
		return
	}
	ct := strings.ToLower(h.Get("Content-Type"))
	if ct == "" && len(sniff) > 0 {
		ct = strings.ToLower(http.DetectContentType(sniff))
	}
	if strings.HasPrefix(ct, "text/") ||
		strings.Contains(ct, "application/json") ||
		strings.Contains(ct, "javascript") ||
		strings.Contains(ct, "image/svg+xml") {
		g.compress = true
		h.Del("Content-Length")
		h.Set("Content-Encoding", "gzip")
		h.Add("Vary", "Accept-Encoding")
		gz := gzipWriterPool.Get().(*gzip.Writer)
		gz.Reset(g.ResponseWriter)
		g.gz = gz
	}
}

func (g *gzipResponseWriter) WriteHeader(status int) {
	if g.wroteHeader {
		return
	}
	g.wroteHeader = true
	g.decide(status, nil)
	g.ResponseWriter.WriteHeader(status)
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.wroteHeader {
		g.wroteHeader = true
		g.decide(http.StatusOK, p)
		g.ResponseWriter.WriteHeader(http.StatusOK)
	}
	if g.compress && g.gz != nil {
		return g.gz.Write(p)
	}
	return g.ResponseWriter.Write(p)
}

func (g *gzipResponseWriter) Flush() {
	if g.gz != nil {
		_ = g.gz.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (g *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return g.ResponseWriter
}

func (g *gzipResponseWriter) close() {
	if g.gz != nil {
		_ = g.gz.Close()
		g.gz.Reset(io.Discard)
		gzipWriterPool.Put(g.gz)
		g.gz = nil
	}
}

type tokenBucket struct {
	tokens   float64
	lastSeen time.Time
}

type ipRateLimiter struct {
	mu       sync.Mutex
	buckets  map[string]*tokenBucket
	burst    float64
	ratePerS float64
	nowFn    func() time.Time
}

func newIPRateLimiter(burst int, window time.Duration) *ipRateLimiter {
	return &ipRateLimiter{
		buckets:  make(map[string]*tokenBucket),
		burst:    float64(burst),
		ratePerS: float64(burst) / window.Seconds(),
		nowFn:    time.Now,
	}
}

func (l *ipRateLimiter) Allow(ip string) bool {
	now := l.nowFn()
	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.buckets) > 1000 {
		cutoff := now.Add(-10 * time.Minute)
		for k, b := range l.buckets {
			if b.lastSeen.Before(cutoff) {
				delete(l.buckets, k)
			}
		}
	}

	b, ok := l.buckets[ip]
	if !ok {
		l.buckets[ip] = &tokenBucket{
			tokens:   l.burst - 1,
			lastSeen: now,
		}
		return true
	}

	elapsed := now.Sub(b.lastSeen).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * l.ratePerS
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
	}
	b.lastSeen = now
	if b.tokens < 1 {
		return false
	}
	b.tokens -= 1
	return true
}

func rateLimitMiddleware(limiter *ipRateLimiter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !limiter.Allow(clientIP(r)) {
			w.Header().Set("Retry-After", "5")
			writeError(w, http.StatusTooManyRequests, "too many requests, please retry shortly")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func clientIP(r *http.Request) string {
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		parts := strings.Split(xff, ",")
		var fallback string
		for i := len(parts) - 1; i >= 0; i-- {
			raw := strings.TrimSpace(parts[i])
			ip := net.ParseIP(raw)
			if ip == nil {
				continue
			}
			if fallback == "" {
				fallback = ip.String()
			}
			if !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
				return ip.String()
			}
		}
		if fallback != "" {
			return fallback
		}
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	if r.RemoteAddr != "" {
		return strings.TrimSpace(r.RemoteAddr)
	}
	return "unknown"
}
