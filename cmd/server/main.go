package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"container/list"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"mime"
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
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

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
		gaMeasurementID: parseGAMeasurementID(os.Getenv("GA_MEASUREMENT_ID")),
		gaCookieDomain:  parseGACookieDomain(os.Getenv("GA_COOKIE_DOMAIN")),
		voice:           voice.ConfigFromEnv(),
	}
}

func warnIfEmptySessionSecret(secret string) {
	if strings.TrimSpace(secret) == "" {
		log.Printf("WARN: SESSION_SECRET is empty; using ephemeral random signing key (sessions and proxy auth will not persist across restarts or replicas)")
	}
}

func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
}

func main() {
	cfg := loadConfig()
	warnIfEmptySessionSecret(cfg.sessionSecret)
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
	mux.HandleFunc("GET /api/healthz", handleHealth)
	mux.HandleFunc("GET /readyz", handleHealth)

	allowInsecureWS := isLocalHTTPMode(cfg.publicBaseURL, cfg.hostBaseURL)

	var (
		googleConfigured bool
		hub              *game.Hub
		voiceService     *voice.Service
		handler          http.Handler
	)
	if cfg.hostProxyTarget != "" {
		targetURL, err := url.Parse(cfg.hostProxyTarget)
		if err != nil || (targetURL.Scheme != "http" && targetURL.Scheme != "https") || targetURL.Host == "" {
			log.Fatalf("invalid HOST_PROXY_TARGET %q", cfg.hostProxyTarget)
		}
		handler = buildHostProxyHandler(mux, targetURL, iapVerifier, signer.KeyMaterial(), buildContentSecurityPolicy(validGAMeasurementID(cfg.gaMeasurementID) != "", cfg.picker.Enabled(), allowInsecureWS))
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
		voiceService = voice.NewService(cfg.voice)

		hub = game.NewHub(cfg.roomTTL, time.Minute)
		defer hub.Close()

		handler = buildAppHandler(mux, hub, signer, iapVerifier, googleOAuth, voiceService, cfg.publicBaseURL, cfg.hostBaseURL, origins, cfg.gaMeasurementID, cfg.gaCookieDomain, cfg.picker)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	srv := newHTTPServer(":"+cfg.port, handler)
	srv.BaseContext = func(net.Listener) context.Context { return ctx }

	go func() {
		log.Printf("sheetquiz listening on :%s (proxy_mode=%v, iap_required=%v, google_oauth=%v, google_picker=%v, gemini_live=%v, voice_model=%s, ga_enabled=%v)",
			cfg.port, cfg.hostProxyTarget != "", cfg.iapRequired, googleConfigured, cfg.picker.Enabled(), cfg.voice.Enabled(), cfg.voice.Model, cfg.gaMeasurementID != "")
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("http server: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("shutting down gracefully...")
	if voiceService != nil {
		voiceService.Close()
	}
	if hub != nil {
		hub.Close()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("WARN: graceful shutdown timed out: %v", err)
		_ = srv.Close()
	}
}

func isLocalHTTPMode(publicBaseURL, hostBaseURL string) bool {
	for _, raw := range []string{publicBaseURL, hostBaseURL} {
		trimmed := strings.ToLower(strings.TrimSpace(raw))
		if strings.HasPrefix(trimmed, "https://") {
			return false
		}
	}
	return true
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
	globalCreateLimiter := newIPRateLimiter(60, time.Minute)
	joinLimiter := newIPRateLimiter(120, time.Minute)
	roomInfoLimiter := newIPRateLimiter(240, time.Minute)
	qrLimiter := newIPRateLimiter(60, time.Minute)
	globalQRLimiter := newIPRateLimiter(300, time.Minute)
	exportLimiter := newIPRateLimiter(20, time.Minute)
	globalExportLimiter := newIPRateLimiter(60, time.Minute)
	oauthLimiter := newIPRateLimiter(20, time.Minute)
	wsLimiter := newIPRateLimiter(120, time.Minute)
	authMeLimiter := newIPRateLimiter(120, time.Minute)
	wsTracker := &wsConnTracker{limit: &maxGlobalWSConns}

	cleanGAID := validGAMeasurementID(gaMeasurementID)
	cleanGADomain := validGACookieDomain(gaCookieDomain)
	assetStore := buildStaticAssetStore(renderIndexHTML(cleanGAID, cleanGADomain), web.Assets)
	indexHandler := assetStore.handleIndex()
	mux.HandleFunc("GET /{$}", indexHandler)
	mux.HandleFunc("GET /index.html", indexHandler)
	mux.HandleFunc("GET /host", indexHandler)
	mux.HandleFunc("GET /host/", handleHostTrailingSlashRedirect)
	mux.Handle("GET /api/auth/me", rateLimitMiddleware(authMeLimiter, handleAuthMe(iapVerifier, googleOAuth, pickerCfg, hostBaseURL)))
	if googleOAuth != nil {
		mux.Handle("GET /api/oauth/google/start", rateLimitMiddleware(oauthLimiter, googleOAuth.HandleStart(iapVerifier)))
		mux.Handle("GET /api/oauth/google/callback", rateLimitMiddleware(oauthLimiter, googleOAuth.HandleCallback(iapVerifier)))
		mux.Handle("/api/oauth/google/disconnect", requireHTTPMethod(http.MethodPost, csrfOriginGuard(wsOrigins, rateLimitMiddleware(oauthLimiter, googleOAuth.HandleDisconnect()))))
	}
	if voiceService != nil {
		mux.Handle("GET /api/voice/status", rateLimitMiddleware(authMeLimiter, http.HandlerFunc(voiceService.HandleStatus)))
		mux.Handle("GET /ws/voice", rateLimitMiddleware(wsLimiter, voiceService.HandleWS(hub, signer)))
	}
	mux.Handle("/api/rooms", requireHTTPMethod(http.MethodPost, csrfOriginGuard(wsOrigins, rateLimitMiddleware(createLimiter, globalRateLimitMiddleware(globalCreateLimiter, handleCreateRoom(hub, signer, iapVerifier, googleOAuth, pickerCfg, publicBaseURL))))))
	mux.Handle("GET /api/rooms/{code}", rateLimitMiddleware(roomInfoLimiter, handleGetRoom(hub)))
	mux.Handle("GET /api/rooms/{code}/session", rateLimitMiddleware(roomInfoLimiter, handleGetPlayerSession(hub, signer)))
	mux.Handle("GET /api/rooms/{code}/qr", rateLimitMiddleware(qrLimiter, globalRateLimitMiddleware(globalQRLimiter, qr.Handler(hub, publicBaseURL))))
	mux.Handle("GET /api/rooms/{code}/export.csv", rateLimitMiddleware(exportLimiter, globalRateLimitMiddleware(globalExportLimiter, handleExportRoomCSV(hub, signer))))
	mux.Handle("/api/rooms/{code}/join", requireHTTPMethod(http.MethodPost, csrfOriginGuard(wsOrigins, rateLimitMiddleware(joinLimiter, handleJoinRoom(hub, signer)))))
	mux.Handle("GET /ws", rateLimitMiddleware(wsLimiter, handleWS(hub, signer, wsOrigins, wsTracker)))
	mux.HandleFunc("GET /.well-known/security.txt", handleSecurityTxt)
	mux.HandleFunc("GET /robots.txt", handleRobotsTxt)
	mux.Handle("/", requireStaticMethod(assetStore.handleFS(web.Assets)))

	allowInsecureWS := isLocalHTTPMode(publicBaseURL, hostBaseURL)
	return securityHeadersMiddleware(buildContentSecurityPolicy(cleanGAID != "", pickerCfg.Enabled(), allowInsecureWS), cacheControlMiddleware(gzipMiddleware(mux)))
}

func handleHostTrailingSlashRedirect(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/host/")
	up := 1 + strings.Count(rest, "/")
	target := strings.Repeat("../", up) + "host"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusMovedPermanently)
}

func buildHostProxyHandler(mux *http.ServeMux, targetURL *url.URL, iapVerifier *auth.IAPVerifier, proxySecret []byte, csp string) http.Handler {
	mux.HandleFunc("GET /.well-known/security.txt", handleSecurityTxt)
	mux.Handle("/", newHostProxyHandler(targetURL, iapVerifier, proxySecret))
	return securityHeadersMiddleware(csp, mux)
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

const sheetquizSecurityTxt = "Contact: mailto:security@netdev.be\n" +
	"Contact: https://github.com/jpaquay/sheetquiz/security/advisories/new\n" +
	"Expires: 2027-12-25T00:00:00Z\n" +
	"Preferred-Languages: en, fr, nl\n" +
	"Canonical: https://quiz.netdev.be/.well-known/security.txt\n" +
	"Policy: https://github.com/jpaquay/sheetquiz/blob/main/SECURITY.md\n"

const sheetquizRobotsTxt = "User-agent: *\nAllow: /\nDisallow: /api/\nDisallow: /ws\n"

func handleSecurityTxt(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, sheetquizSecurityTxt)
}

func handleRobotsTxt(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, sheetquizRobotsTxt)
}

func handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

const analyticsPlaceholder = "<!-- __SQ_ANALYTICS__ -->"

var (
	assetHashes      = computeAssetHashes(web.Assets)
	localAssetAttrRe = regexp.MustCompile(`((?:src|href)="\./)([^"?#]+)(")`)
)

func computeAssetHashes(assets fs.FS) map[string]string {
	hashes := make(map[string]string)
	if assets == nil {
		return hashes
	}
	_ = fs.WalkDir(assets, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || name == "index.html" {
			return nil
		}
		data, err := fs.ReadFile(assets, name)
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(data)
		hashes[name] = hex.EncodeToString(sum[:6])
		return nil
	})
	return hashes
}

func rewriteAssetURLs(html string, hashes map[string]string) string {
	return localAssetAttrRe.ReplaceAllStringFunc(html, func(match string) string {
		parts := localAssetAttrRe.FindStringSubmatch(match)
		if len(parts) != 4 {
			return match
		}
		if h, ok := hashes[parts[2]]; ok && h != "" {
			return parts[1] + parts[2] + "?v=" + h + parts[3]
		}
		return match
	})
}

func renderIndexHTML(gaID, gaCookieDomain string) []byte {
	raw, err := fs.ReadFile(web.Assets, "index.html")
	if err != nil {
		log.Fatalf("read embedded index.html: %v", err)
	}
	html := string(raw)
	if strings.Contains(html, analyticsPlaceholder) {
		cleanID := validGAMeasurementID(gaID)
		if cleanID == "" {
			html = strings.ReplaceAll(html, analyticsPlaceholder, "")
		} else {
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
			html = strings.ReplaceAll(html, analyticsPlaceholder, snippet.String())
		}
	}
	return []byte(rewriteAssetURLs(html, assetHashes))
}

type staticAssetEntry struct {
	raw         []byte
	gz          []byte
	contentType string
	etag        string
}

type staticAssetStore struct {
	index *staticAssetEntry
	files map[string]*staticAssetEntry
}

func isCompressibleContentType(ct string) bool {
	lower := strings.ToLower(ct)
	return strings.HasPrefix(lower, "text/") ||
		strings.Contains(lower, "application/json") ||
		strings.Contains(lower, "javascript") ||
		strings.Contains(lower, "image/svg+xml") ||
		strings.Contains(lower, "image/x-icon") ||
		strings.Contains(lower, "vnd.microsoft.icon")
}

func contentTypeForPath(name string, raw []byte) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".ico":
		return "image/x-icon"
	}
	if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
		return ct
	}
	return http.DetectContentType(raw)
}

func newStaticAssetEntry(name string, raw []byte) *staticAssetEntry {
	ct := contentTypeForPath(name, raw)
	sum := sha256.Sum256(raw)
	etag := `"` + hex.EncodeToString(sum[:12]) + `"`

	var gzBytes []byte
	if isCompressibleContentType(ct) && len(raw) >= 128 {
		var buf bytes.Buffer
		if gw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression); err == nil {
			if _, err := gw.Write(raw); err == nil {
				if err := gw.Close(); err == nil && buf.Len() < len(raw) {
					gzBytes = buf.Bytes()
				}
			}
		}
	}

	return &staticAssetEntry{
		raw:         raw,
		gz:          gzBytes,
		contentType: ct,
		etag:        etag,
	}
}

func buildStaticAssetStore(indexHTML []byte, assets fs.FS) *staticAssetStore {
	store := &staticAssetStore{
		index: newStaticAssetEntry("index.html", indexHTML),
		files: make(map[string]*staticAssetEntry),
	}
	if assets == nil {
		return store
	}
	_ = fs.WalkDir(assets, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || name == "index.html" {
			return nil
		}
		data, err := fs.ReadFile(assets, name)
		if err != nil {
			return nil
		}
		store.files[name] = newStaticAssetEntry(name, data)
		return nil
	})
	return store
}

func ifNoneMatchMatches(headerVal, etag string) bool {
	raw := strings.TrimSpace(headerVal)
	if raw == "" || etag == "" {
		return false
	}
	if raw == "*" {
		return true
	}
	for _, part := range strings.Split(raw, ",") {
		cand := strings.TrimSpace(part)
		cand = strings.TrimPrefix(cand, "W/")
		if cand == etag {
			return true
		}
	}
	return false
}

func ifNoneMatchHeaderMatches(vals []string, etag string) bool {
	if etag == "" {
		return false
	}
	for _, v := range vals {
		if ifNoneMatchMatches(v, etag) {
			return true
		}
	}
	return false
}

func serveStaticEntry(w http.ResponseWriter, r *http.Request, name string, entry *staticAssetEntry) {
	if entry == nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", entry.contentType)
	h.Set("ETag", entry.etag)
	if len(entry.gz) > 0 {
		addVaryToken(h, "Accept-Encoding")
	}
	if ifNoneMatchHeaderMatches(r.Header.Values("If-None-Match"), entry.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if rangeVal := firstNonEmptyHeader(r.Header.Values("Range")); rangeVal != "" {
		req := r
		if strings.TrimSpace(r.Header.Get("Range")) == "" {
			req = r.Clone(r.Context())
			req.Header.Set("Range", rangeVal)
		}
		http.ServeContent(w, req, name, time.Time{}, bytes.NewReader(entry.raw))
		return
	}
	payload := entry.raw
	if len(entry.gz) > 0 && acceptsGzip(strings.Join(r.Header.Values("Accept-Encoding"), ",")) {
		h.Set("Content-Encoding", "gzip")
		payload = entry.gz
	}
	h.Set("Content-Length", strconv.Itoa(len(payload)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(payload)
	}
}

func (s *staticAssetStore) handleIndex() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s == nil || s.index == nil {
			http.NotFound(w, r)
			return
		}
		serveStaticEntry(w, r, "index.html", s.index)
	}
}

func (s *staticAssetStore) handleFS(assets fs.FS) http.HandlerFunc {
	var fallback http.Handler = http.NotFoundHandler()
	if assets != nil {
		fallback = http.FileServerFS(assets)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if s == nil {
			http.NotFound(w, r)
			return
		}
		clean := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if clean == "" || clean == "." || clean == "index.html" {
			serveStaticEntry(w, r, "index.html", s.index)
			return
		}
		if entry, ok := s.files[clean]; ok {
			serveStaticEntry(w, r, clean, entry)
			return
		}
		fallback.ServeHTTP(w, r)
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
			pr.SetXForwarded()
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
					delete(pr.Out.Header, k)
				}
			}
			if iapVals := pr.In.Header.Values(auth.IAPAssertionHeader); len(iapVals) == 1 && len(proxySecret) > 0 {
				if rawJWT := strings.TrimSpace(iapVals[0]); rawJWT != "" {
					if sig := auth.SignProxyAssertion(proxySecret, rawJWT, time.Now().UTC()); sig != "" {
						pr.Out.Header.Set(auth.ProxyIAPAssertionHeader, rawJWT)
						pr.Out.Header.Set(auth.ProxyAuthHeader, sig)
					}
				}
			}
		},
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-sheetquiz-") {
				delete(r.Header, k)
			}
		}
		if iap != nil && iap.Required() {
			if _, err := iap.VerifyRequest(r.Context(), r); err != nil {
				status := http.StatusUnauthorized
				if errors.Is(err, auth.ErrIAPUnauthorized) {
					status = http.StatusForbidden
				}
				writeError(w, status, safeIAPErrorMessage(err))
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

		if iap == nil || !iap.Required() {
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

const (
	maxCreateRoomBodyBytes  = sheets.MaxCSVBytes + (256 << 10)
	maxSheetURLLen          = 2048
	maxGoogleAccessTokenLen = 4096
	maxLangLen              = 32
	handlerReadBodyTimeout  = 15 * time.Second
	sheetFetchTimeout       = 25 * time.Second
)

func hasUnsafeHeaderValueChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] >= 0x7f {
			return true
		}
	}
	return false
}

type createRoomRequest struct {
	SheetURL          string `json:"sheet_url"`
	Demo              bool   `json:"demo"`
	Lang              string `json:"lang"`
	GoogleAccessToken string `json:"google_access_token"`
	QuestionsCSV      string `json:"questions_csv"`
	CSV               string `json:"csv"`
	MetaCSV           string `json:"meta_csv"`
	Title             string `json:"title"`
	ScoringMode       string `json:"scoring_mode"`
	DefaultTimeSec    int    `json:"default_time_sec"`
	WaitForRead       *bool  `json:"wait_for_read,omitempty"`
	PracticeCount     int    `json:"practice_count,omitempty"`
}

func parseCreateRoomMultipart(w http.ResponseWriter, r *http.Request) (createRoomRequest, int, error) {
	var req createRoomRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxCreateRoomBodyBytes)
	if err := r.ParseMultipartForm(sheets.MaxCSVBytes); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return req, http.StatusRequestEntityTooLarge, errors.New("uploaded CSV exceeds 2 MiB size limit")
		}
		return req, http.StatusBadRequest, errors.New("invalid multipart form body")
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	readPart := func(names ...string) (string, int, error) {
		for _, name := range names {
			f, _, err := r.FormFile(name)
			if err == nil {
				defer f.Close()
				data, rerr := io.ReadAll(io.LimitReader(f, sheets.MaxCSVBytes+1))
				if rerr != nil {
					return "", http.StatusBadRequest, errors.New("failed to read uploaded CSV file")
				}
				if int64(len(data)) > sheets.MaxCSVBytes {
					return "", http.StatusRequestEntityTooLarge, sheets.ErrCSVTooLarge
				}
				return string(data), 0, nil
			}
			if !errors.Is(err, http.ErrMissingFile) {
				return "", http.StatusBadRequest, errors.New("invalid uploaded file field")
			}
		}
		for _, name := range names {
			if val := r.FormValue(name); strings.TrimSpace(val) != "" {
				if int64(len(val)) > sheets.MaxCSVBytes {
					return "", http.StatusRequestEntityTooLarge, sheets.ErrCSVTooLarge
				}
				return val, 0, nil
			}
		}
		return "", 0, nil
	}

	qCSV, status, err := readPart("questions", "questions_csv", "file", "csv")
	if err != nil {
		return req, status, err
	}
	mCSV, status, err := readPart("meta", "meta_csv")
	if err != nil {
		return req, status, err
	}

	req.QuestionsCSV = qCSV
	req.MetaCSV = mCSV
	req.Title = strings.TrimSpace(r.FormValue("title"))
	req.ScoringMode = strings.TrimSpace(r.FormValue("scoring_mode"))
	if rawTime := strings.TrimSpace(r.FormValue("default_time_sec")); rawTime != "" {
		v, err := strconv.Atoi(rawTime)
		if err != nil {
			return req, http.StatusUnprocessableEntity, fmt.Errorf("Meta default_time_sec %q must be an integer between 5 and 300", rawTime)
		}
		req.DefaultTimeSec = v
	}
	req.SheetURL = strings.TrimSpace(r.FormValue("sheet_url"))
	req.Lang = strings.TrimSpace(r.FormValue("lang"))
	req.GoogleAccessToken = strings.TrimSpace(r.FormValue("google_access_token"))
	req.Demo, _ = strconv.ParseBool(strings.TrimSpace(r.FormValue("demo")))
	if rawWFR := strings.TrimSpace(r.FormValue("wait_for_read")); rawWFR != "" {
		if b, err := strconv.ParseBool(rawWFR); err == nil {
			req.WaitForRead = &b
		}
	}
	if rawPC := strings.TrimSpace(r.FormValue("practice_count")); rawPC != "" {
		if pc, err := strconv.Atoi(rawPC); err == nil {
			req.PracticeCount = pc
		}
	}
	return req, 0, nil
}

func synthesizeMetaCSV(title, scoringMode string, defaultTimeSec int) (string, error) {
	if strings.TrimSpace(title) == "" && strings.TrimSpace(scoringMode) == "" && defaultTimeSec == 0 {
		return "", nil
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	headers := []string{"title", "default_time_sec", "scoring_mode"}
	timeStr := ""
	if defaultTimeSec != 0 {
		timeStr = strconv.Itoa(defaultTimeSec)
	}
	row := []string{strings.TrimSpace(title), timeStr, strings.TrimSpace(scoringMode)}
	if err := w.Write(headers); err != nil {
		return "", err
	}
	if err := w.Write(row); err != nil {
		return "", err
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func requireHTTPMethod(method string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			w.Header().Set("Allow", method)
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func requireStaticMethod(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func parseRequestMediaType(r *http.Request) (string, bool) {
	raw := strings.TrimSpace(r.Header.Get("Content-Type"))
	if raw == "" {
		return "", true
	}
	mt, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return "", false
	}
	return strings.ToLower(strings.TrimSpace(mt)), true
}

func privateSheetAuthMessage(pickerEnabled, oauthConfigured bool) string {
	switch {
	case pickerEnabled && oauthConfigured:
		return "Sheet is private; use 'Browse Google Drive' or 'Connect Google Sheets', or share it publicly."
	case pickerEnabled:
		return "Sheet is private; click 'Browse Google Drive' to pick it with one-file access, or share it publicly."
	case oauthConfigured:
		return "Sheet is private; click 'Connect Google Sheets' to read it with your Google account, or share it publicly."
	default:
		return ""
	}
}

func handleCreateRoom(hub *game.Hub, signer *auth.Signer, iap *auth.IAPVerifier, googleOAuth *auth.GoogleOAuth, picker pickerConfig, publicBaseURL string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if iap != nil && iap.Required() {
			if _, err := iap.VerifyRequest(r.Context(), r); err != nil {
				status := http.StatusUnauthorized
				if errors.Is(err, auth.ErrIAPUnauthorized) {
					status = http.StatusForbidden
				}
				writeError(w, status, safeIAPErrorMessage(err))
				return
			}
		}

		mediaType, ok := parseRequestMediaType(r)
		if !ok || (mediaType != "" && mediaType != "application/json" && mediaType != "multipart/form-data") {
			writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json or multipart/form-data")
			return
		}

		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Now().Add(handlerReadBodyTimeout))
		readDeadlineActive := true
		defer func() {
			if readDeadlineActive {
				_ = rc.SetReadDeadline(time.Time{})
			}
		}()

		var req createRoomRequest
		if mediaType == "multipart/form-data" {
			parsed, status, err := parseCreateRoomMultipart(w, r)
			if err != nil {
				writeError(w, status, err.Error())
				return
			}
			req = parsed
		} else {
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCreateRoomBodyBytes)).Decode(&req); err != nil {
				var maxErr *http.MaxBytesError
				if errors.As(err, &maxErr) {
					writeError(w, http.StatusRequestEntityTooLarge, "request body exceeds size limit")
					return
				}
				writeError(w, http.StatusBadRequest, "invalid JSON request body")
				return
			}
			if req.QuestionsCSV == "" && req.CSV != "" {
				req.QuestionsCSV = req.CSV
			}
		}
		_ = rc.SetReadDeadline(time.Time{})
		readDeadlineActive = false

		if len(strings.TrimSpace(req.Lang)) > maxLangLen {
			req.Lang = ""
		}
		if len(strings.TrimSpace(req.SheetURL)) > maxSheetURLLen {
			writeError(w, http.StatusBadRequest, "sheet_url exceeds maximum length")
			return
		}
		if pickerTok := strings.TrimSpace(req.GoogleAccessToken); pickerTok != "" && (len(pickerTok) > maxGoogleAccessTokenLen || hasUnsafeHeaderValueChar(pickerTok)) {
			writeError(w, http.StatusUnauthorized, "google_picker_token_expired")
			return
		}

		var (
			spec *sheets.QuizSpec
			err  error
		)
		if req.Demo {
			spec = sheets.DemoQuizForLang(req.Lang)
		} else if strings.TrimSpace(req.QuestionsCSV) != "" {
			metaCSV := req.MetaCSV
			if strings.TrimSpace(metaCSV) == "" {
				metaCSV, err = synthesizeMetaCSV(req.Title, req.ScoringMode, req.DefaultTimeSec)
				if err != nil {
					writeError(w, http.StatusInternalServerError, "failed to prepare quiz metadata")
					return
				}
			}
			spec, err = sheets.ParseCSV("local-csv", strings.NewReader(metaCSV), strings.NewReader(req.QuestionsCSV))
			if err != nil {
				status := http.StatusUnprocessableEntity
				if errors.Is(err, sheets.ErrCSVTooLarge) {
					status = http.StatusRequestEntityTooLarge
				}
				writeError(w, status, err.Error())
				return
			}
		} else {
			if strings.TrimSpace(req.SheetURL) == "" {
				writeError(w, http.StatusBadRequest, "sheet_url or questions_csv is required")
				return
			}
			sheetCtx, cancelSheet := context.WithTimeout(r.Context(), sheetFetchTimeout)
			defer cancelSheet()
			if pickerTok := strings.TrimSpace(req.GoogleAccessToken); pickerTok != "" {
				spec, err = sheets.LoadFromURLWithOAuth(sheetCtx, req.SheetURL, pickerTok)
				if errors.Is(err, sheets.ErrOAuthTokenExpired) {
					writeError(w, http.StatusUnauthorized, "google_picker_token_expired")
					return
				}
			} else if googleOAuth != nil {
				if oauthSess, ok := googleOAuth.ReadSession(r); ok {
					spec, err = sheets.LoadFromURLWithOAuth(sheetCtx, req.SheetURL, oauthSess.AccessToken)
					if errors.Is(err, sheets.ErrOAuthTokenExpired) {
						googleOAuth.ClearSession(w, r)
						writeError(w, http.StatusUnauthorized, "google_oauth_expired")
						return
					}
				}
			}
			if spec == nil && err == nil {
				spec, err = sheets.LoadFromURL(sheetCtx, req.SheetURL)
				if errors.Is(err, sheets.ErrPublicSheetAuthGate) {
					if msg := privateSheetAuthMessage(picker.Enabled(), googleOAuth != nil && googleOAuth.Configured()); msg != "" {
						writeError(w, http.StatusUnprocessableEntity, msg)
						return
					}
				}
			}
			if err != nil {
				status, msg := classifySheetLoadError(err)
				writeError(w, status, msg)
				return
			}
		}

		room, err := hub.CreateRoom(spec)
		if err != nil {
			if errors.Is(err, game.ErrTooManyRooms) {
				w.Header().Set("Retry-After", "10")
				writeError(w, http.StatusServiceUnavailable, err.Error())
				return
			}
			writeError(w, http.StatusInternalServerError, "failed to create room")
			return
		}

		var practicePtr *int
		if req.PracticeCount > 0 {
			pc := req.PracticeCount
			if pc > 2 {
				pc = 2
			}
			practicePtr = &pc
		}
		if req.WaitForRead != nil || practicePtr != nil {
			_ = room.ConfigureRoom(r.Context(), req.WaitForRead, practicePtr, req.Lang)
		}

		questionCount := len(spec.Questions)
		if info, err := room.Info(r.Context()); err == nil {
			questionCount = info.QuestionCount
		}

		hostToken := signer.SignHost(room.Code)
		auth.SetHostCookie(w, r, hostToken)

		writeJSON(w, http.StatusCreated, map[string]any{
			"room_code":      room.Code,
			"host_token":     hostToken,
			"title":          spec.Title,
			"question_count": questionCount,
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

func authenticateHostRequest(r *http.Request, signer *auth.Signer, roomCode string) (int, bool) {
	sawPlayer := false
	checkToken := func(tok string) bool {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			return false
		}
		role, _, ok := signer.Verify(tok, roomCode)
		if !ok {
			return false
		}
		if role == auth.RoleHost {
			return true
		}
		sawPlayer = true
		return false
	}

	if authz := strings.TrimSpace(r.Header.Get("Authorization")); len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
		if checkToken(authz[7:]) {
			return http.StatusOK, true
		}
	}
	if c, err := r.Cookie(auth.HostCookieName); err == nil {
		if checkToken(c.Value) {
			return http.StatusOK, true
		}
	}
	if c, err := r.Cookie(auth.PlayerCookieName); err == nil {
		checkToken(c.Value)
	}
	if sawPlayer {
		return http.StatusForbidden, false
	}
	return http.StatusUnauthorized, false
}

func sanitizeCSVCell(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '|', '\t', '\r', '\n', '\v', '\f':
		return "'" + s
	}
	trimmed := strings.TrimLeftFunc(s, func(r rune) bool {
		if r == '\t' || r == '\r' || r == '\n' || r == '\v' || r == '\f' {
			return false
		}
		return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) || unicode.IsControl(r)
	})
	if trimmed != "" {
		r, _ := utf8.DecodeRuneInString(trimmed)
		switch r {
		case '=', '+', '-', '@', '|', '\t', '\r', '\n', '\v', '\f',
			'\u2212', '\uff1d', '\uff0b', '\uff0d', '\uff20', '\uff5c',
			'\ufe62', '\ufe63', '\ufe66':
			return "'" + s
		}
	}
	return s
}

func sanitizeFilenameCode(code string) string {
	const maxFilenameCodeLen = 32
	var b strings.Builder
	for i := 0; i < len(code) && b.Len() < maxFilenameCodeLen; i++ {
		ch := code[i]
		if (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			b.WriteByte(ch)
		}
	}
	if b.Len() == 0 {
		return "ROOM"
	}
	return b.String()
}

func handleExportRoomCSV(hub *game.Hub, signer *auth.Signer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		code := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
		if status, ok := authenticateHostRequest(r, signer, code); !ok {
			msg := "host authentication required"
			if status == http.StatusForbidden {
				msg = "host role required"
			}
			writeError(w, status, msg)
			return
		}

		room, ok := hub.GetRoom(code)
		if !ok {
			writeError(w, http.StatusNotFound, "room not found")
			return
		}

		standings, err := room.Standings(r.Context())
		if err != nil {
			if errors.Is(err, game.ErrRoomClosed) {
				writeError(w, http.StatusGone, "room unavailable")
				return
			}
			writeError(w, http.StatusServiceUnavailable, "failed to snapshot room results")
			return
		}

		var buf bytes.Buffer
		cw := csv.NewWriter(&buf)
		_ = cw.Write([]string{"rank", "name", "score", "streak", "connected"})
		for i, p := range standings {
			_ = cw.Write([]string{
				strconv.Itoa(i + 1),
				sanitizeCSVCell(p.Name),
				strconv.Itoa(p.Score),
				strconv.Itoa(p.Streak),
				strconv.FormatBool(p.Connected),
			})
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to generate CSV")
			return
		}

		filename := "sheetquiz-" + sanitizeFilenameCode(room.Code) + "-results.csv"
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(buf.Bytes())
	}
}

func handleGetPlayerSession(hub *game.Hub, signer *auth.Signer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		code := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
		room, ok := hub.GetRoom(code)
		if !ok {
			writeError(w, http.StatusNotFound, "room not found")
			return
		}

		cookie, err := r.Cookie(auth.PlayerCookieName)
		if err != nil || strings.TrimSpace(cookie.Value) == "" {
			writeJSON(w, http.StatusOK, map[string]any{"active": false})
			return
		}
		role, playerID, ok := signer.Verify(cookie.Value, room.Code)
		if !ok || role != auth.RolePlayer || playerID == "" {
			writeJSON(w, http.StatusOK, map[string]any{"active": false})
			return
		}

		player, exists, err := room.PlayerSession(r.Context(), playerID)
		if err != nil || !exists {
			writeJSON(w, http.StatusOK, map[string]any{"active": false})
			return
		}

		playerToken := signer.SignPlayer(room.Code, player.ID)
		auth.SetPlayerCookie(w, r, playerToken)
		writeJSON(w, http.StatusOK, map[string]any{
			"active":       true,
			"room_code":    room.Code,
			"player_id":    player.ID,
			"name":         player.Name,
			"score":        player.Score,
			"connected":    player.Connected,
			"player_token": playerToken,
		})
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

		mediaType, ok := parseRequestMediaType(r)
		if !ok || (mediaType != "" && mediaType != "application/json") {
			writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
			return
		}

		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Now().Add(handlerReadBodyTimeout))
		readDeadlineActive := true
		defer func() {
			if readDeadlineActive {
				_ = rc.SetReadDeadline(time.Time{})
			}
		}()
		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeError(w, http.StatusRequestEntityTooLarge, "request body exceeds size limit")
				return
			}
			writeError(w, http.StatusBadRequest, "invalid JSON request body")
			return
		}
		_ = rc.SetReadDeadline(time.Time{})
		readDeadlineActive = false

		var cookiePlayerID string
		if c, err := r.Cookie(auth.PlayerCookieName); err == nil {
			if role, pid, ok := signer.Verify(c.Value, room.Code); ok && role == auth.RolePlayer {
				cookiePlayerID = pid
			}
		}

		player, reclaimed, err := room.JoinOrReclaimPlayer(r.Context(), req.Name, cookiePlayerID)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, game.ErrRoomEnded) || errors.Is(err, game.ErrRoomClosed) || errors.Is(err, game.ErrRoomFull) || errors.Is(err, game.ErrRoomLocked) {
				status = http.StatusConflict
			}
			writeError(w, status, err.Error())
			return
		}

		playerToken := signer.SignPlayer(room.Code, player.ID)
		auth.SetPlayerCookie(w, r, playerToken)

		status := http.StatusCreated
		if reclaimed {
			status = http.StatusOK
		}
		writeJSON(w, status, map[string]any{
			"room_code":    room.Code,
			"player_id":    player.ID,
			"name":         player.Name,
			"player_token": playerToken,
			"reclaimed":    reclaimed,
		})
	}
}

const (
	wsReadLimitBytes      = 4096
	defaultWSWriteTimeout = 5 * time.Second
)

var (
	wsPingInterval         = 20 * time.Second
	wsPingTimeout          = 8 * time.Second
	maxGlobalWSConns int32 = 1000
)

type wsConnTracker struct {
	limit  *int32
	active atomic.Int32
}

func (t *wsConnTracker) acquire() bool {
	if t == nil || t.limit == nil {
		return true
	}
	max := atomic.LoadInt32(t.limit)
	if max <= 0 {
		return true
	}
	for {
		cur := t.active.Load()
		if cur >= max {
			return false
		}
		if t.active.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

func (t *wsConnTracker) release() {
	if t == nil {
		return
	}
	for {
		cur := t.active.Load()
		if cur <= 0 {
			return
		}
		if t.active.CompareAndSwap(cur, cur-1) {
			return
		}
	}
}

func parseOrigin(origin string) (scheme, host string, ok bool) {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", "", false
	}
	if u.User != nil || u.Opaque != "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", "", false
	}
	return strings.ToLower(u.Scheme), strings.ToLower(u.Host), true
}

func parseOriginHost(origin string) (string, bool) {
	_, host, ok := parseOrigin(origin)
	return host, ok
}

func isAllowedWSOrigin(r *http.Request, originPatterns []string) bool {
	if r == nil {
		return false
	}
	originVals := r.Header.Values("Origin")
	if len(originVals) > 1 {
		return false
	}
	var origin string
	if len(originVals) == 1 {
		origin = strings.TrimSpace(originVals[0])
	}
	if origin == "" {
		return true
	}
	originScheme, originHost, ok := parseOrigin(origin)
	if !ok {
		return false
	}
	if auth.IsHTTPS(r) && originScheme != "https" {
		return false
	}
	if reqHost := strings.ToLower(strings.TrimSpace(r.Host)); reqHost != "" && originHost == reqHost {
		return true
	}
	for _, p := range originPatterns {
		pattern := strings.ToLower(strings.TrimSpace(p))
		if pattern == "" || pattern == "*" {
			continue
		}
		if originHost == pattern {
			return true
		}
		if ok, err := path.Match(pattern, originHost); err == nil && ok {
			return true
		}
	}
	return false
}

type wsMsgRateLimiter struct {
	burst    float64
	ratePerS float64
	tokens   float64
	lastSeen time.Time
	nowFn    func() time.Time
}

func newWSMsgRateLimiter(isHost bool) *wsMsgRateLimiter {
	burst := 30.0
	rate := 15.0
	if isHost {
		burst = 120.0
		rate = 60.0
	}
	return &wsMsgRateLimiter{
		burst:    burst,
		ratePerS: rate,
		tokens:   burst,
		lastSeen: time.Now(),
		nowFn:    time.Now,
	}
}

func (l *wsMsgRateLimiter) allow() bool {
	nowFn := l.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	if elapsed := now.Sub(l.lastSeen).Seconds(); elapsed > 0 {
		l.tokens += elapsed * l.ratePerS
		if l.tokens > l.burst {
			l.tokens = l.burst
		}
		l.lastSeen = now
	}
	if l.tokens < 1 {
		return false
	}
	l.tokens -= 1
	return true
}

type inboundWSWire struct {
	game.InboundMsg
	QuestionIndex *int `json:"question_index"`
	Choice        *int `json:"choice"`
}

func decodeWSInbound(data []byte) (game.InboundMsg, bool) {
	var wire inboundWSWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return game.InboundMsg{}, false
	}
	msg := wire.InboundMsg
	if msg.Type == "PLAYER_ANSWER" {
		if wire.QuestionIndex == nil {
			return game.InboundMsg{}, false
		}
		msg.QuestionIndex = *wire.QuestionIndex
		if wire.Choice != nil {
			msg.Choice = *wire.Choice
		} else {
			// Distinguish omitted/null choice from option index 0 so MCQ rejects it.
			msg.Choice = -1
		}
	} else {
		if wire.QuestionIndex != nil {
			msg.QuestionIndex = *wire.QuestionIndex
		}
		if wire.Choice != nil {
			msg.Choice = *wire.Choice
		}
	}
	return msg, true
}

func handleWS(hub *game.Hub, signer *auth.Signer, originPatterns []string, tracker *wsConnTracker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isAllowedWSOrigin(r, originPatterns) {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}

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

		if tracker != nil && !tracker.acquire() {
			http.Error(w, "service busy, too many active connections", http.StatusServiceUnavailable)
			return
		}
		if tracker != nil {
			defer tracker.release()
		}

		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			OriginPatterns:  originPatterns,
			CompressionMode: websocket.CompressionDisabled,
		})
		if err != nil {
			return
		}
		conn.SetReadLimit(wsReadLimitBytes)

		sendBufSize := 64
		if role == auth.RoleHost {
			sendBufSize = 128
		}
		client := &game.ClientConn{
			ID:     playerID,
			IsHost: role == auth.RoleHost,
			Conn:   conn,
			SendCh: make(chan []byte, sendBufSize),
		}

		if !room.Register(client) {
			reason := "room busy"
			select {
			case <-room.Done():
				reason = "room closed"
			default:
			}
			_ = conn.Close(websocket.StatusGoingAway, reason)
			return
		}

		wsCtx, wsCancel := context.WithCancel(r.Context())
		defer wsCancel()

		pingInterval := wsPingInterval
		pingTimeout := wsPingTimeout
		if pingInterval <= 0 {
			pingInterval = 30 * time.Second
		}
		if pingTimeout <= 0 {
			pingTimeout = 10 * time.Second
		}

		// Dedicated outbound writer + ping keepalive goroutine keeps room actor non-blocking.
		writeDone := make(chan struct{})
		go func() {
			defer close(writeDone)
			defer wsCancel()
			ticker := time.NewTicker(pingInterval)
			defer ticker.Stop()

			for {
				select {
				case data, open := <-client.SendCh:
					if !open {
						_ = conn.Close(websocket.StatusGoingAway, "disconnected")
						return
					}
					writeCtx, cancel := context.WithTimeout(wsCtx, defaultWSWriteTimeout)
					err := conn.Write(writeCtx, websocket.MessageText, data)
					cancel()
					if err != nil {
						_ = conn.CloseNow()
						return
					}
				case <-ticker.C:
					pingCtx, cancel := context.WithTimeout(wsCtx, pingTimeout)
					err := conn.Ping(pingCtx)
					cancel()
					if err != nil {
						_ = conn.CloseNow()
						return
					}
				case <-room.Done():
					_ = conn.Close(websocket.StatusGoingAway, "room closed")
					return
				case <-wsCtx.Done():
					return
				}
			}
		}()

		inLimiter := newWSMsgRateLimiter(client.IsHost)
	readLoop:
		for {
			msgType, data, err := conn.Read(wsCtx)
			if err != nil {
				break
			}
			if !inLimiter.allow() {
				continue
			}
			if msgType != websocket.MessageText {
				continue
			}
			msg, ok := decodeWSInbound(data)
			if !ok {
				continue
			}
			msg.IsHost = client.IsHost
			msg.PlayerID = client.ID
			if !room.SendInbound(msg) {
				select {
				case <-room.Done():
					break readLoop
				default:
				}
			}
		}

		wsCancel()
		room.Unregister(client)
		<-writeDone
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}
}

func authenticateWS(r *http.Request, signer *auth.Signer, roomCode string) (auth.Role, string, bool) {
	roleHint := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("role")))
	matchesHint := func(role auth.Role) bool {
		switch roleHint {
		case "":
			return true
		case "host":
			return role == auth.RoleHost
		case "player":
			return role == auth.RolePlayer
		default:
			return false
		}
	}

	if tok := strings.TrimSpace(r.URL.Query().Get("token")); tok != "" {
		if role, pid, ok := signer.Verify(tok, roomCode); ok && matchesHint(role) {
			return role, pid, true
		}
		// Fail closed when an explicit token query parameter is invalid, expired,
		// wrong-room, or mismatched with role rather than silently falling back to cookies.
		return "", "", false
	}
	if roleHint != "player" {
		if c, err := r.Cookie(auth.HostCookieName); err == nil {
			if role, pid, ok := signer.Verify(c.Value, roomCode); ok && matchesHint(role) {
				return role, pid, true
			}
		}
	}
	if roleHint != "host" {
		if c, err := r.Cookie(auth.PlayerCookieName); err == nil {
			if role, pid, ok := signer.Verify(c.Value, roomCode); ok && matchesHint(role) {
				return role, pid, true
			}
		}
	}
	return "", "", false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func safeIAPErrorMessage(err error) string {
	switch {
	case errors.Is(err, auth.ErrIAPMissingHeader):
		return auth.ErrIAPMissingHeader.Error()
	case errors.Is(err, auth.ErrIAPUnauthorized):
		return auth.ErrIAPUnauthorized.Error()
	case errors.Is(err, auth.ErrIAPInvalidToken):
		return auth.ErrIAPInvalidToken.Error()
	case errors.Is(err, auth.ErrIAPUnknownKey):
		return auth.ErrIAPUnknownKey.Error()
	case errors.Is(err, auth.ErrIAPInvalidAudience):
		return auth.ErrIAPInvalidAudience.Error()
	case errors.Is(err, auth.ErrIAPInvalidProxyAuth):
		return auth.ErrIAPInvalidProxyAuth.Error()
	default:
		log.Printf("WARN: IAP verification error: %v", err)
		return "IAP verification unavailable"
	}
}

func classifySheetLoadError(err error) (int, string) {
	switch {
	case errors.Is(err, sheets.ErrCSVTooLarge):
		return http.StatusRequestEntityTooLarge, sheets.ErrCSVTooLarge.Error()
	case errors.Is(err, sheets.ErrOAuthTokenExpired):
		return http.StatusUnauthorized, sheets.ErrOAuthTokenExpired.Error()
	case errors.Is(err, sheets.ErrSheetForbidden):
		return http.StatusUnprocessableEntity, sheets.ErrSheetForbidden.Error()
	case errors.Is(err, sheets.ErrPublicSheetAuthGate):
		return http.StatusUnprocessableEntity, sheets.ErrPublicSheetAuthGate.Error()
	}
	var urlErr *url.Error
	var netErr net.Error
	if errors.As(err, &urlErr) || errors.As(err, &netErr) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		log.Printf("WARN: sheet fetch failed: %v", err)
		return http.StatusBadGateway, "failed to fetch Google Sheet; verify the URL and sharing settings"
	}
	return http.StatusUnprocessableEntity, err.Error()
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func csrfOriginGuard(allowedHosts []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originVals := r.Header.Values("Origin")
		if len(originVals) > 1 {
			writeError(w, http.StatusForbidden, "cross-origin request blocked")
			return
		}
		var origin string
		if len(originVals) == 1 {
			origin = strings.TrimSpace(originVals[0])
		}

		if origin != "" {
			if !isTrustedOriginHost(r, origin, allowedHosts) {
				writeError(w, http.StatusForbidden, "cross-origin request blocked")
				return
			}
		} else if headerContainsToken(r.Header.Values("Sec-Fetch-Site"), "cross-site") {
			writeError(w, http.StatusForbidden, "cross-site request blocked")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isTrustedOriginHost(r *http.Request, origin string, allowedHosts []string) bool {
	if r == nil {
		return false
	}
	originScheme, originHost, ok := parseOrigin(origin)
	if !ok {
		return false
	}
	if auth.IsHTTPS(r) && originScheme != "https" {
		return false
	}
	if reqHost := strings.ToLower(strings.TrimSpace(r.Host)); reqHost != "" && originHost == reqHost {
		return true
	}
	if isTrustedProxyAddr(r.RemoteAddr) {
		if vals := r.Header.Values("X-Forwarded-Host"); len(vals) == 1 {
			if fwdHost := strings.TrimSpace(vals[0]); fwdHost != "" && !strings.Contains(fwdHost, ",") {
				if originHost == strings.ToLower(fwdHost) {
					return true
				}
			}
		}
	}
	for _, allowed := range allowedHosts {
		if strings.EqualFold(originHost, strings.TrimSpace(allowed)) {
			return true
		}
	}
	return false
}

func buildContentSecurityPolicy(analyticsEnabled, pickerEnabled bool, allowInsecureWS ...bool) string {
	insecureWS := false
	if len(allowInsecureWS) > 0 {
		insecureWS = allowInsecureWS[0]
	}

	scriptSrc := "'self'"
	if analyticsEnabled {
		scriptSrc += " https://www.googletagmanager.com https://*.googletagmanager.com"
	}
	if pickerEnabled {
		scriptSrc += " https://apis.google.com https://accounts.google.com"
	}

	styleSrcElem := "'self' https://fonts.googleapis.com"
	if pickerEnabled {
		styleSrcElem += " https://accounts.google.com"
	}

	imgSrc := "'self' https:"
	if pickerEnabled {
		imgSrc += " data:"
	}

	connectSrc := "'self' wss:"
	if insecureWS {
		connectSrc += " ws:"
	}
	if analyticsEnabled {
		connectSrc += " https://*.google-analytics.com https://*.analytics.google.com https://*.googletagmanager.com"
	}
	if pickerEnabled {
		connectSrc += " https://apis.google.com https://accounts.google.com https://docs.google.com https://www.googleapis.com https://content.googleapis.com"
	}

	formAction := "'self'"
	if pickerEnabled {
		formAction += " https://docs.google.com"
	}

	csp := "default-src 'self'; script-src " + scriptSrc +
		"; style-src-elem " + styleSrcElem +
		"; style-src-attr 'unsafe-inline'" +
		"; img-src " + imgSrc +
		"; media-src 'self' blob:; connect-src " + connectSrc +
		"; font-src 'self' data:"
	if pickerEnabled {
		csp += "; frame-src 'self' https://docs.google.com https://accounts.google.com https://content.googleapis.com https://apis.google.com"
	}
	csp += "; object-src 'none'; base-uri 'self'; form-action " + formAction + "; frame-ancestors 'none'; upgrade-insecure-requests"
	return csp
}

type securityHeadersResponseWriter struct {
	http.ResponseWriter
	csp     string
	isHTTPS bool
	applied bool
}

func setHeaderOnce(h http.Header, key, fallback string) {
	vals := h.Values(key)
	var chosen string
	for i := len(vals) - 1; i >= 0; i-- {
		if v := strings.TrimSpace(vals[i]); v != "" {
			chosen = v
			break
		}
	}
	if chosen == "" {
		if fallback != "" {
			h.Set(key, fallback)
		} else if len(vals) > 0 {
			h.Del(key)
		}
		return
	}
	if len(vals) != 1 || vals[0] != chosen {
		h.Set(key, chosen)
	}
}

func (sw *securityHeadersResponseWriter) applyHeaders() {
	if sw.applied {
		return
	}
	sw.applied = true
	h := sw.ResponseWriter.Header()
	setHeaderOnce(h, "X-Content-Type-Options", "nosniff")
	setHeaderOnce(h, "X-Frame-Options", "DENY")
	setHeaderOnce(h, "Referrer-Policy", "strict-origin-when-cross-origin")
	setHeaderOnce(h, "Cross-Origin-Opener-Policy", "same-origin-allow-popups")
	setHeaderOnce(h, "Cross-Origin-Resource-Policy", "same-origin")
	setHeaderOnce(h, "Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=(), browsing-topics=()")
	setHeaderOnce(h, "Content-Security-Policy", sw.csp)
	if sw.isHTTPS {
		setHeaderOnce(h, "Strict-Transport-Security", "max-age=31536000; includeSubDomains; preload")
	} else {
		h.Del("Strict-Transport-Security")
	}
}

func (sw *securityHeadersResponseWriter) WriteHeader(status int) {
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		sw.ResponseWriter.WriteHeader(status)
		return
	}
	sw.applyHeaders()
	sw.ResponseWriter.WriteHeader(status)
}

func (sw *securityHeadersResponseWriter) Write(p []byte) (int, error) {
	sw.applyHeaders()
	return sw.ResponseWriter.Write(p)
}

func (sw *securityHeadersResponseWriter) Flush() {
	sw.applyHeaders()
	if f, ok := sw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (sw *securityHeadersResponseWriter) Unwrap() http.ResponseWriter {
	return sw.ResponseWriter
}

type wsSecurityHeadersWriter struct {
	*securityHeadersResponseWriter
}

func (ws *wsSecurityHeadersWriter) applyRejectedWSHeaders() {
	if !ws.applied {
		setHeaderOnce(ws.ResponseWriter.Header(), "Cache-Control", "no-store")
	}
	ws.applyHeaders()
}

func (ws *wsSecurityHeadersWriter) WriteHeader(status int) {
	if (status >= 100 && status < 200) || status == http.StatusSwitchingProtocols {
		ws.ResponseWriter.WriteHeader(status)
		return
	}
	ws.applyRejectedWSHeaders()
	ws.ResponseWriter.WriteHeader(status)
}

func (ws *wsSecurityHeadersWriter) Write(p []byte) (int, error) {
	ws.applyRejectedWSHeaders()
	return ws.ResponseWriter.Write(p)
}

type wsHijackSecurityHeadersWriter struct {
	*wsSecurityHeadersWriter
	hijacker http.Hijacker
}

func (ws *wsHijackSecurityHeadersWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return ws.hijacker.Hijack()
}

func securityHeadersMiddleware(csp string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &securityHeadersResponseWriter{
			ResponseWriter: w,
			csp:            csp,
			isHTTPS:        auth.IsHTTPS(r),
		}
		if isWebSocketRequest(r) {
			ws := &wsSecurityHeadersWriter{securityHeadersResponseWriter: sw}
			if hj, ok := w.(http.Hijacker); ok {
				next.ServeHTTP(&wsHijackSecurityHeadersWriter{wsSecurityHeadersWriter: ws, hijacker: hj}, r)
				return
			}
			next.ServeHTTP(ws, r)
			return
		}
		defer sw.applyHeaders()
		next.ServeHTTP(sw, r)
	})
}

func headerContainsToken(vals []string, want string) bool {
	for _, v := range vals {
		for _, tok := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), want) {
				return true
			}
		}
	}
	return false
}

func firstNonEmptyHeader(vals []string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func hasNonEmptyHeader(vals []string) bool {
	return firstNonEmptyHeader(vals) != ""
}

func isWebSocketRequest(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	if r.URL.Path != "/ws" && r.URL.Path != "/ws/voice" {
		return false
	}
	if r.Method == http.MethodConnect && strings.EqualFold(strings.TrimSpace(r.Proto), "websocket") {
		return true
	}
	return r.Method == http.MethodGet &&
		headerContainsToken(r.Header.Values("Upgrade"), "websocket") &&
		headerContainsToken(r.Header.Values("Connection"), "upgrade")
}

func cacheControlMiddleware(next http.Handler) http.Handler {
	return cacheControlMiddlewareWithHashes(assetHashes, next)
}

type cacheStatusWriter struct {
	http.ResponseWriter
	publicVal string
	applied   bool
}

func (cw *cacheStatusWriter) WriteHeader(status int) {
	// Do not lock Cache-Control on interim 1xx informational responses.
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		cw.ResponseWriter.WriteHeader(status)
		return
	}
	if !cw.applied {
		cw.applied = true
		if status >= 400 || (status >= 300 && status < 400 && status != http.StatusNotModified) {
			cw.ResponseWriter.Header().Set("Cache-Control", "no-store")
		} else if cw.ResponseWriter.Header().Get("Cache-Control") == "" {
			cw.ResponseWriter.Header().Set("Cache-Control", cw.publicVal)
		}
	}
	cw.ResponseWriter.WriteHeader(status)
}

func (cw *cacheStatusWriter) Write(p []byte) (int, error) {
	if !cw.applied {
		cw.WriteHeader(http.StatusOK)
	}
	return cw.ResponseWriter.Write(p)
}

func (cw *cacheStatusWriter) Unwrap() http.ResponseWriter {
	return cw.ResponseWriter
}

func addVaryToken(h http.Header, token string) {
	if !headerContainsToken(h.Values("Vary"), token) {
		h.Add("Vary", token)
	}
}

func cacheControlMiddlewareWithHashes(hashes map[string]string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isWebSocketRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		p := r.URL.Path
		cleaned := path.Clean(p)
		switch {
		case p == "/" || p == "/index.html" || p == "/host" || p == "/host/" || strings.HasPrefix(p, "/host/") ||
			strings.HasPrefix(p, "/api/") || cleaned == "/" || cleaned == "/index.html" ||
			cleaned == "/host" || strings.HasPrefix(cleaned, "/host/") ||
			cleaned == "/api" || strings.HasPrefix(cleaned, "/api/") ||
			cleaned == "/ws" || cleaned == "/ws/voice":
			w.Header().Set("Cache-Control", "no-store")
		default:
			switch strings.ToLower(path.Ext(cleaned)) {
			case ".js", ".mjs", ".css", ".svg", ".png", ".jpg", ".jpeg", ".webp", ".ico", ".woff2", ".webmanifest":
				name := strings.TrimPrefix(cleaned, "/")
				publicVal := "public, max-age=300, stale-while-revalidate=600"
				if expected, ok := hashes[name]; ok && expected != "" && r.URL.Query().Get("v") == expected {
					publicVal = "public, max-age=31536000, immutable"
				}
				cw := &cacheStatusWriter{ResponseWriter: w, publicVal: publicVal}
				next.ServeHTTP(cw, r)
				return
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

func acceptsGzip(headerVal string) bool {
	if headerVal == "" {
		return false
	}
	for _, item := range strings.Split(strings.ToLower(headerVal), ",") {
		parts := strings.Split(strings.TrimSpace(item), ";")
		enc := strings.TrimSpace(parts[0])
		if enc != "gzip" {
			continue
		}
		acceptable := true
		for _, p := range parts[1:] {
			kv := strings.SplitN(strings.TrimSpace(p), "=", 2)
			if len(kv) == 2 && strings.TrimSpace(kv[0]) == "q" {
				q, err := strconv.ParseFloat(strings.TrimSpace(kv[1]), 64)
				if err != nil || math.IsNaN(q) || q <= 0 || q > 1 {
					acceptable = false
					break
				}
			}
		}
		if acceptable {
			return true
		}
	}
	return false
}

func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Never wrap WebSocket upgrade routes so http.Hijacker remains directly available.
		if isWebSocketRequest(r) || r.Method == http.MethodHead || hasNonEmptyHeader(r.Header.Values("Range")) {
			next.ServeHTTP(w, r)
			return
		}
		if !acceptsGzip(strings.Join(r.Header.Values("Accept-Encoding"), ",")) {
			next.ServeHTTP(w, r)
			return
		}
		switch r.URL.Path {
		case "/healthz", "/api/healthz", "/readyz":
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
		addVaryToken(h, "Accept-Encoding")
		gz := gzipWriterPool.Get().(*gzip.Writer)
		gz.Reset(g.ResponseWriter)
		g.gz = gz
	}
}

func (g *gzipResponseWriter) WriteHeader(status int) {
	// Pass through interim 1xx informational responses without finalizing headers or compression.
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		g.ResponseWriter.WriteHeader(status)
		return
	}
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

const (
	defaultMaxRateLimitBuckets = 4096
	defaultRateLimitStaleTTL   = 10 * time.Minute
)

type tokenBucket struct {
	ip       string
	tokens   float64
	lastSeen time.Time
	elem     *list.Element
}

type ipRateLimiter struct {
	mu         sync.Mutex
	buckets    map[string]*tokenBucket
	lru        *list.List
	maxBuckets int
	staleTTL   time.Duration
	burst      float64
	ratePerS   float64
	nowFn      func() time.Time
}

func newIPRateLimiter(burst int, window time.Duration) *ipRateLimiter {
	return newIPRateLimiterWithCap(burst, window, defaultMaxRateLimitBuckets)
}

func newIPRateLimiterWithCap(burst int, window time.Duration, maxBuckets int) *ipRateLimiter {
	if burst <= 0 {
		burst = 1
	}
	if window <= 0 {
		window = time.Minute
	}
	if maxBuckets <= 0 {
		maxBuckets = defaultMaxRateLimitBuckets
	}
	return &ipRateLimiter{
		buckets:    make(map[string]*tokenBucket),
		lru:        list.New(),
		maxBuckets: maxBuckets,
		staleTTL:   defaultRateLimitStaleTTL,
		burst:      float64(burst),
		ratePerS:   float64(burst) / window.Seconds(),
		nowFn:      time.Now,
	}
}

func (l *ipRateLimiter) evictLocked(now time.Time) {
	cutoff := now.Add(-l.staleTTL)
	// Evict stale entries from the oldest tail in O(1) amortized time.
	for pruned := 0; pruned < 64; pruned++ {
		tail := l.lru.Back()
		if tail == nil {
			break
		}
		b := tail.Value.(*tokenBucket)
		if !b.lastSeen.Before(cutoff) {
			break
		}
		l.lru.Remove(tail)
		delete(l.buckets, b.ip)
	}
	// Enforce hard memory cap by evicting the least-recently-seen entry.
	for len(l.buckets) >= l.maxBuckets {
		tail := l.lru.Back()
		if tail == nil {
			break
		}
		b := tail.Value.(*tokenBucket)
		l.lru.Remove(tail)
		delete(l.buckets, b.ip)
	}
}

func (l *ipRateLimiter) Allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.nowFn()

	b, ok := l.buckets[ip]
	if !ok {
		l.evictLocked(now)
		b = &tokenBucket{
			ip:       ip,
			tokens:   l.burst - 1,
			lastSeen: now,
		}
		b.elem = l.lru.PushFront(b)
		l.buckets[ip] = b
		return true
	}

	elapsed := now.Sub(b.lastSeen).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * l.ratePerS
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
		b.lastSeen = now
	}
	l.lru.MoveToFront(b.elem)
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

func globalRateLimitMiddleware(limiter *ipRateLimiter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !limiter.Allow("_global") {
			w.Header().Set("Retry-After", "5")
			writeError(w, http.StatusTooManyRequests, "service busy, please retry shortly")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isTrustedProxyAddr(remoteAddr string) bool {
	return auth.IsTrustedProxyAddr(remoteAddr)
}

func normalizeRateLimitIP(ip net.IP) string {
	if ip == nil {
		return "unknown"
	}
	if ip4 := ip.To4(); ip4 != nil {
		return ip4.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String()
}

var _, cgnatCIDR, _ = net.ParseCIDR("100.64.0.0/10")

func isInternalProxyIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() ||
		cgnatCIDR.Contains(ip)
}

func clientIP(r *http.Request) string {
	if r == nil {
		return "unknown"
	}
	if isTrustedProxyAddr(r.RemoteAddr) {
		vals := r.Header.Values("X-Forwarded-For")
		for v := len(vals) - 1; v >= 0; v-- {
			xff := strings.TrimSpace(vals[v])
			if xff == "" {
				continue
			}
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				raw := strings.TrimSpace(parts[i])
				ip := net.ParseIP(raw)
				if ip == nil {
					continue
				}
				if !isInternalProxyIP(ip) {
					return normalizeRateLimitIP(ip)
				}
			}
		}
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		if ip := net.ParseIP(host); ip != nil {
			return normalizeRateLimitIP(ip)
		}
		return host
	}
	if trimmed := strings.TrimSpace(r.RemoteAddr); trimmed != "" {
		if ip := net.ParseIP(trimmed); ip != nil {
			return normalizeRateLimitIP(ip)
		}
		return trimmed
	}
	return "unknown"
}
