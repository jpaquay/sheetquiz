package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	GoogleOAuthCookieName  = "sq_google_oauth"
	oauthStateCookieName   = "sq_oauth_state"
	oauthStateTTL          = 10 * time.Minute
	oauthAADState          = "sq_oauth_state"
	oauthAADSession        = "sq_google_oauth"
	maxOAuthSessionTTL     = 24 * 3600
	maxOAuthCookieLen      = 8192
	maxOAuthStateLen       = 256
	maxOAuthCodeLen        = 2048
	maxOAuthAccessTokenLen = 4096
	maxOAuthIDTokenLen     = 8192
	maxOAuthEmailLen       = 254
	oauthRevokeTimeout     = 3 * time.Second
	DefaultGoogleAuthURL   = "https://accounts.google.com/o/oauth2/v2/auth"
	DefaultGoogleTokenURL  = "https://oauth2.googleapis.com/token"
	DefaultGoogleUserURL   = "https://openidconnect.googleapis.com/v1/userinfo"
	DefaultGoogleRevokeURL = "https://oauth2.googleapis.com/revoke"
	GoogleSheetsScope      = "openid email https://www.googleapis.com/auth/spreadsheets.readonly"
)

// GoogleOAuthConfig configures OAuth 2.0 authorization code flow for reading a host's Google Sheets.
type GoogleOAuthConfig struct {
	ClientID      string
	ClientSecret  string
	RedirectURL   string
	PublicBaseURL string
	AuthURL       string
	TokenURL      string
	UserInfoURL   string
	RevokeURL     string
	CookieKey     []byte
}

// GoogleOAuthSession holds the authenticated user's short-lived Google OAuth access token.
type GoogleOAuthSession struct {
	Email       string `json:"email"`
	AccessToken string `json:"access_token"`
	ExpiresAt   int64  `json:"expires_at"`
}

type oauthStatePayload struct {
	State         string `json:"state"`
	Nonce         string `json:"nonce,omitempty"`
	CodeVerifier  string `json:"code_verifier"`
	ExpectedEmail string `json:"expected_email,omitempty"`
	ReturnTo      string `json:"return_to"`
	ExpiresAt     int64  `json:"expires_at"`
}

// GoogleOAuth handles per-host Google OAuth login and AES-GCM encrypted cookie storage.
type GoogleOAuth struct {
	cfg        GoogleOAuthConfig
	aead       cipher.AEAD
	httpClient *http.Client
	now        func() time.Time
}

var (
	oauthIDTokenCanonicalKeys  = []string{"nonce"}
	oauthUserInfoCanonicalKeys = []string{"email", "email_verified"}
	oauthTokenCanonicalKeys    = []string{"access_token", "expires_in", "token_type", "id_token"}
)

// NewGoogleOAuth constructs a GoogleOAuth manager.
func NewGoogleOAuth(cfg GoogleOAuthConfig) (*GoogleOAuth, error) {
	cfg.AuthURL = strings.TrimSpace(cfg.AuthURL)
	if cfg.AuthURL == "" {
		cfg.AuthURL = DefaultGoogleAuthURL
	}
	cfg.TokenURL = strings.TrimSpace(cfg.TokenURL)
	if cfg.TokenURL == "" {
		cfg.TokenURL = DefaultGoogleTokenURL
	}
	cfg.UserInfoURL = strings.TrimSpace(cfg.UserInfoURL)
	if cfg.UserInfoURL == "" {
		cfg.UserInfoURL = DefaultGoogleUserURL
	}
	cfg.RevokeURL = strings.TrimSpace(cfg.RevokeURL)
	if cfg.RevokeURL == "" {
		cfg.RevokeURL = DefaultGoogleRevokeURL
	}
	var key []byte
	if len(cfg.CookieKey) > 0 {
		key = DeriveSubkey(cfg.CookieKey, subkeyLabelOAuthAESGCM)
	} else {
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, fmt.Errorf("generate oauth cookie key: %w", err)
		}
	}
	cfg.CookieKey = nil
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &GoogleOAuth{
		cfg:  cfg,
		aead: aead,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		now: time.Now,
	}, nil
}

// Configured reports whether OAuth client credentials are set.
func (g *GoogleOAuth) Configured() bool {
	if g == nil {
		return false
	}
	return strings.TrimSpace(g.cfg.ClientID) != "" && strings.TrimSpace(g.cfg.ClientSecret) != ""
}

// ReadSession decrypts and validates the user's Google OAuth cookie.
func (g *GoogleOAuth) ReadSession(r *http.Request) (*GoogleOAuthSession, bool) {
	if g == nil || r == nil {
		return nil, false
	}
	c, err := r.Cookie(GoogleOAuthCookieName)
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return nil, false
	}
	var sess GoogleOAuthSession
	if err := g.openJSONWithAAD(c.Value, &sess, oauthAADSession); err != nil {
		return nil, false
	}
	unixNow := g.nowTime().UTC().Unix()
	if strings.TrimSpace(sess.AccessToken) == "" || len(sess.AccessToken) > maxOAuthAccessTokenLen || hasUnsafeOAuthTokenChar(sess.AccessToken) ||
		!isValidOAuthEmail(sess.Email) ||
		unixNow > math.MaxInt64-30 || sess.ExpiresAt <= unixNow+30 {
		return nil, false
	}
	return &sess, true
}

func (g *GoogleOAuth) nowTime() time.Time {
	if g != nil && g.now != nil {
		return g.now()
	}
	return time.Now()
}

func isValidOAuthEmail(email string) bool {
	if email == "" || len(email) > maxOAuthEmailLen || strings.TrimSpace(email) != email || hasUnsafeOAuthTokenChar(email) {
		return false
	}
	at := strings.IndexByte(email, '@')
	return at > 0 && at < len(email)-1 && strings.IndexByte(email[at+1:], '@') == -1
}

// ClearSession removes the Google OAuth cookie.
func (g *GoogleOAuth) ClearSession(w http.ResponseWriter, r *http.Request) {
	if w == nil {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     GoogleOAuthCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   IsHTTPS(r),
	})
}

// HandleStart begins the Google OAuth 2.0 flow for the logged-in host.
func (g *GoogleOAuth) HandleStart(iap *IAPVerifier) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if !g.Configured() {
			http.Error(w, "Google OAuth is not configured", http.StatusServiceUnavailable)
			return
		}

		expectedEmail := ""
		if iap != nil && iap.Required() {
			ident, err := iap.VerifyRequest(r.Context(), r)
			if err != nil {
				status := http.StatusUnauthorized
				if errors.Is(err, ErrIAPUnauthorized) {
					status = http.StatusForbidden
				}
				http.Error(w, safeIAPError(err), status)
				return
			}
			expectedEmail = ident.Email
		}

		u, err := url.Parse(g.cfg.AuthURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			http.Error(w, "invalid oauth auth url", http.StatusInternalServerError)
			return
		}

		stateTok, err := randomURLToken(24)
		if err != nil {
			http.Error(w, "failed to generate state", http.StatusInternalServerError)
			return
		}
		nonceTok, err := randomURLToken(24)
		if err != nil {
			http.Error(w, "failed to generate nonce", http.StatusInternalServerError)
			return
		}
		codeVerifier, err := randomURLToken(32)
		if err != nil {
			http.Error(w, "failed to generate pkce verifier", http.StatusInternalServerError)
			return
		}
		challengeSum := sha256.Sum256([]byte(codeVerifier))
		codeChallenge := base64.RawURLEncoding.EncodeToString(challengeSum[:])

		returnTo := sanitizeReturnTo(r.URL.Query().Get("return_to"))
		sealedState, err := g.sealJSONWithAAD(oauthStatePayload{
			State:         stateTok,
			Nonce:         nonceTok,
			CodeVerifier:  codeVerifier,
			ExpectedEmail: expectedEmail,
			ReturnTo:      returnTo,
			ExpiresAt:     g.nowTime().UTC().Add(oauthStateTTL).Unix(),
		}, oauthAADState)
		if err != nil {
			http.Error(w, "failed to seal state", http.StatusInternalServerError)
			return
		}

		http.SetCookie(w, &http.Cookie{
			Name:     oauthStateCookieName,
			Value:    sealedState,
			Path:     "/",
			MaxAge:   int(oauthStateTTL.Seconds()),
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   IsHTTPS(r),
		})
		q := u.Query()
		q.Set("client_id", strings.TrimSpace(g.cfg.ClientID))
		q.Set("redirect_uri", g.redirectURL(r))
		q.Set("response_type", "code")
		q.Set("scope", GoogleSheetsScope)
		q.Set("state", stateTok)
		q.Set("nonce", nonceTok)
		q.Set("code_challenge", codeChallenge)
		q.Set("code_challenge_method", "S256")
		q.Set("include_granted_scopes", "true")
		if expectedEmail != "" {
			q.Set("login_hint", expectedEmail)
		} else {
			q.Set("prompt", "select_account")
		}
		u.RawQuery = q.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
	}
}

// HandleCallback exchanges the Google OAuth authorization code and stores the encrypted access token cookie.
func (g *GoogleOAuth) HandleCallback(iap *IAPVerifier) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if !g.Configured() {
			http.Error(w, "Google OAuth is not configured", http.StatusServiceUnavailable)
			return
		}

		stateCookie, err := r.Cookie(oauthStateCookieName)
		http.SetCookie(w, &http.Cookie{
			Name:     oauthStateCookieName,
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   IsHTTPS(r),
		})
		if err != nil {
			http.Redirect(w, r, "/?oauth_error=missing_state", http.StatusFound)
			return
		}
		var savedState oauthStatePayload
		if err := g.openJSONWithAAD(stateCookie.Value, &savedState, oauthAADState); err != nil {
			http.Redirect(w, r, "/?oauth_error=invalid_state", http.StatusFound)
			return
		}
		returnTo := sanitizeReturnTo(savedState.ReturnTo)
		if savedState.ExpiresAt <= g.nowTime().UTC().Unix() {
			http.Redirect(w, r, returnTo+"?oauth_error=state_expired", http.StatusFound)
			return
		}
		if strings.TrimSpace(savedState.State) == "" || strings.TrimSpace(savedState.CodeVerifier) == "" {
			http.Redirect(w, r, returnTo+"?oauth_error=invalid_state", http.StatusFound)
			return
		}

		q := r.URL.Query()
		if len(q["state"]) > 1 {
			http.Redirect(w, r, returnTo+"?oauth_error=state_mismatch", http.StatusFound)
			return
		}
		gotState := strings.TrimSpace(q.Get("state"))
		if gotState == "" || len(gotState) > maxOAuthStateLen || subtle.ConstantTimeCompare([]byte(gotState), []byte(savedState.State)) != 1 {
			http.Redirect(w, r, returnTo+"?oauth_error=state_mismatch", http.StatusFound)
			return
		}

		if len(q["error"]) > 1 {
			http.Redirect(w, r, returnTo+"?oauth_error=oauth_error", http.StatusFound)
			return
		}
		if errParam := strings.TrimSpace(q.Get("error")); errParam != "" {
			http.Redirect(w, r, returnTo+"?oauth_error="+url.QueryEscape(sanitizeOAuthError(errParam)), http.StatusFound)
			return
		}

		var iapIdent *IAPIdentity
		if iap != nil && iap.Required() {
			ident, err := iap.VerifyRequest(r.Context(), r)
			if err != nil {
				status := http.StatusUnauthorized
				if errors.Is(err, ErrIAPUnauthorized) {
					status = http.StatusForbidden
				}
				http.Error(w, safeIAPError(err), status)
				return
			}
			iapIdent = ident
			if savedState.ExpectedEmail == "" || !constantTimeEqualFold(savedState.ExpectedEmail, iapIdent.Email) {
				http.Redirect(w, r, returnTo+"?oauth_error=unauthorized_email", http.StatusFound)
				return
			}
		}

		if len(q["code"]) > 1 {
			http.Redirect(w, r, returnTo+"?oauth_error=invalid_code", http.StatusFound)
			return
		}
		code := strings.TrimSpace(q.Get("code"))
		if code == "" {
			http.Redirect(w, r, returnTo+"?oauth_error=missing_code", http.StatusFound)
			return
		}
		if len(code) > maxOAuthCodeLen {
			http.Redirect(w, r, returnTo+"?oauth_error=invalid_code", http.StatusFound)
			return
		}

		tok, err := g.exchangeCode(r.Context(), code, g.redirectURL(r), savedState.CodeVerifier)
		if err != nil {
			http.Redirect(w, r, returnTo+"?oauth_error=token_exchange_failed", http.StatusFound)
			return
		}

		if tok.IDToken != "" && savedState.Nonce != "" {
			if err := verifyIDTokenNonce(tok.IDToken, savedState.Nonce); err != nil {
				g.revokeTokenBestEffort(r.Context(), tok.AccessToken)
				http.Redirect(w, r, returnTo+"?oauth_error=nonce_mismatch", http.StatusFound)
				return
			}
		}

		email, err := g.fetchUserEmail(r.Context(), tok.AccessToken)
		if err != nil || email == "" {
			g.revokeTokenBestEffort(r.Context(), tok.AccessToken)
			http.Redirect(w, r, returnTo+"?oauth_error=userinfo_failed", http.StatusFound)
			return
		}

		if iap != nil && iap.Required() {
			if !iap.IsAllowedEmail(email) && (iapIdent == nil || !constantTimeEqualFold(email, iapIdent.Email)) {
				g.revokeTokenBestEffort(r.Context(), tok.AccessToken)
				http.Redirect(w, r, returnTo+"?oauth_error=unauthorized_email", http.StatusFound)
				return
			}
		}

		ttl := tok.ExpiresIn
		if ttl <= 60 {
			ttl = 3600
		} else if ttl > maxOAuthSessionTTL {
			ttl = maxOAuthSessionTTL
		}
		expiresAt := g.nowTime().UTC().Add(time.Duration(ttl) * time.Second).Unix()
		sealedSess, err := g.sealJSONWithAAD(GoogleOAuthSession{
			Email:       email,
			AccessToken: tok.AccessToken,
			ExpiresAt:   expiresAt,
		}, oauthAADSession)
		if err != nil {
			g.revokeTokenBestEffort(r.Context(), tok.AccessToken)
			http.Redirect(w, r, returnTo+"?oauth_error=session_encrypt_failed", http.StatusFound)
			return
		}

		http.SetCookie(w, &http.Cookie{
			Name:     GoogleOAuthCookieName,
			Value:    sealedSess,
			Path:     "/",
			MaxAge:   ttl,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   IsHTTPS(r),
		})
		http.Redirect(w, r, returnTo+"?oauth=connected", http.StatusFound)
	}
}

// HandleDisconnect revokes the Google OAuth access token (best-effort) and clears the session cookie.
func (g *GoogleOAuth) HandleDisconnect() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var accessToken string
		if c, err := r.Cookie(GoogleOAuthCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
			var sess GoogleOAuthSession
			if err := g.openJSONWithAAD(c.Value, &sess, oauthAADSession); err == nil &&
				strings.TrimSpace(sess.AccessToken) != "" &&
				len(sess.AccessToken) <= maxOAuthAccessTokenLen &&
				!hasUnsafeOAuthTokenChar(sess.AccessToken) {
				accessToken = sess.AccessToken
			}
		}
		g.ClearSession(w, r)
		g.revokeTokenBestEffort(r.Context(), accessToken)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"connected": false})
	}
}

func (g *GoogleOAuth) revokeToken(ctx context.Context, token string) error {
	if g == nil || g.httpClient == nil {
		return errors.New("oauth http client unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(token) == "" || strings.TrimSpace(g.cfg.RevokeURL) == "" {
		return nil
	}
	form := url.Values{}
	form.Set("token", token)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.cfg.RevokeURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := g.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("oauth revoke status %d", resp.StatusCode)
	}
	return nil
}

func (g *GoogleOAuth) revokeTokenBestEffort(ctx context.Context, token string) {
	if g == nil || strings.TrimSpace(token) == "" || len(token) > maxOAuthAccessTokenLen || hasUnsafeOAuthTokenChar(token) {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oauthRevokeTimeout)
	defer cancel()
	_ = g.revokeToken(revokeCtx, token)
}

func hasUnsafeOAuthTokenChar(tok string) bool {
	if !utf8.ValidString(tok) {
		return true
	}
	for _, r := range tok {
		if r <= 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

func verifyIDTokenNonce(idToken, expectedNonce string) error {
	if expectedNonce == "" || len(idToken) == 0 || len(idToken) > maxOAuthIDTokenLen || hasUnsafeOAuthTokenChar(idToken) {
		return errors.New("invalid id_token")
	}
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return errors.New("malformed id_token")
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(parts[1])
	if err != nil {
		return errors.New("invalid id_token payload")
	}
	var claims struct {
		Nonce string `json:"nonce"`
	}
	if err := decodeStrictJSONObject(payload, oauthIDTokenCanonicalKeys, &claims); err != nil {
		return errors.New("invalid id_token claims")
	}
	if claims.Nonce == "" || len(claims.Nonce) > maxOAuthStateLen || hasUnsafeOAuthTokenChar(claims.Nonce) ||
		subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(expectedNonce)) != 1 {
		return errors.New("id_token nonce mismatch")
	}
	return nil
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
	TokenType   string `json:"token_type"`
	IDToken     string `json:"id_token"`
}

func (g *GoogleOAuth) exchangeCode(ctx context.Context, code, redirectURI, codeVerifier string) (tokenResponse, error) {
	if g == nil || g.httpClient == nil {
		return tokenResponse{}, errors.New("oauth http client unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	form := url.Values{}
	form.Set("code", code)
	form.Set("client_id", strings.TrimSpace(g.cfg.ClientID))
	form.Set("client_secret", strings.TrimSpace(g.cfg.ClientSecret))
	form.Set("redirect_uri", redirectURI)
	form.Set("grant_type", "authorization_code")
	form.Set("code_verifier", codeVerifier)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.cfg.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return tokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return tokenResponse{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return tokenResponse{}, fmt.Errorf("oauth token status %d", resp.StatusCode)
	}
	const maxOAuthTokenBodyBytes = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthTokenBodyBytes+1))
	if err != nil {
		return tokenResponse{}, err
	}
	if len(body) > maxOAuthTokenBodyBytes {
		return tokenResponse{}, errors.New("oauth token response too large")
	}
	var out tokenResponse
	if err := decodeStrictJSONObject(body, oauthTokenCanonicalKeys, &out); err != nil {
		return tokenResponse{}, err
	}
	if out.AccessToken == "" {
		return tokenResponse{}, errors.New("empty access token")
	}
	if len(out.AccessToken) > maxOAuthAccessTokenLen || hasUnsafeOAuthTokenChar(out.AccessToken) {
		return tokenResponse{}, errors.New("invalid access token")
	}
	if tt := strings.TrimSpace(out.TokenType); tt != "" && !strings.EqualFold(tt, "Bearer") {
		return tokenResponse{}, errors.New("unsupported token type")
	}
	if len(out.IDToken) > maxOAuthIDTokenLen {
		return tokenResponse{}, errors.New("id_token too large")
	}
	return out, nil
}

func (g *GoogleOAuth) fetchUserEmail(ctx context.Context, accessToken string) (string, error) {
	if g == nil || g.httpClient == nil {
		return "", errors.New("oauth http client unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.cfg.UserInfoURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("userinfo status %d", resp.StatusCode)
	}
	const maxOAuthUserInfoBodyBytes = 256 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthUserInfoBodyBytes+1))
	if err != nil {
		return "", err
	}
	if len(body) > maxOAuthUserInfoBodyBytes {
		return "", errors.New("userinfo response too large")
	}
	var info struct {
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
	}
	if err := decodeStrictJSONObject(body, oauthUserInfoCanonicalKeys, &info); err != nil {
		return "", err
	}
	if !info.EmailVerified {
		return "", errors.New("google account email is not verified")
	}
	email := asciiToLower(strings.TrimSpace(info.Email))
	if !isValidOAuthEmail(email) {
		return "", errors.New("invalid google account email")
	}
	return email, nil
}

func sanitizeHostHeader(raw string) string {
	clean := strings.TrimSpace(raw)
	if idx := strings.Index(clean, ","); idx != -1 {
		clean = strings.TrimSpace(clean[:idx])
	}
	if clean == "" || len(clean) > 253 || !utf8.ValidString(clean) || strings.HasSuffix(clean, ":") || strings.ContainsAny(clean, " \t\r\n/@\\?#%;") {
		return ""
	}
	for _, r := range clean {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) {
			return ""
		}
	}
	u, err := url.Parse("https://" + clean)
	if err != nil || u.Host != clean || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	if port := u.Port(); port != "" {
		p, err := strconv.Atoi(port)
		if err != nil || p < 1 || p > 65535 || strconv.Itoa(p) != port {
			return ""
		}
	}
	return clean
}

func (g *GoogleOAuth) redirectURL(r *http.Request) string {
	if explicit := strings.TrimSpace(g.cfg.RedirectURL); explicit != "" {
		return explicit
	}
	if base := strings.TrimRight(strings.TrimSpace(g.cfg.PublicBaseURL), "/"); base != "" {
		return base + "/api/oauth/google/callback"
	}
	scheme := "http"
	if IsHTTPS(r) {
		scheme = "https"
	}
	var host string
	if r != nil {
		host = sanitizeHostHeader(r.Host)
		if r.RemoteAddr == "" || IsTrustedProxyAddr(r.RemoteAddr) {
			if rawFwd, ok := singleHeaderValue(r.Header, "X-Forwarded-Host"); ok {
				if fwd := sanitizeHostHeader(rawFwd); fwd != "" {
					host = fwd
				}
			}
		}
	}
	if host == "" {
		host = "localhost"
	}
	return scheme + "://" + host + "/api/oauth/google/callback"
}

func sanitizeOAuthError(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 64 {
		return "oauth_error"
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.') {
			return "oauth_error"
		}
	}
	return trimmed
}

func safeIAPError(err error) string {
	switch {
	case errors.Is(err, ErrIAPMissingHeader):
		return ErrIAPMissingHeader.Error()
	case errors.Is(err, ErrIAPUnauthorized):
		return ErrIAPUnauthorized.Error()
	case errors.Is(err, ErrIAPInvalidToken):
		return ErrIAPInvalidToken.Error()
	case errors.Is(err, ErrIAPUnknownKey):
		return ErrIAPUnknownKey.Error()
	case errors.Is(err, ErrIAPInvalidAudience):
		return ErrIAPInvalidAudience.Error()
	case errors.Is(err, ErrIAPInvalidProxyAuth):
		return ErrIAPInvalidProxyAuth.Error()
	default:
		return "IAP verification unavailable"
	}
}

func constantTimeEqualFold(a, b string) bool {
	la := asciiToLower(strings.TrimSpace(a))
	lb := asciiToLower(strings.TrimSpace(b))
	if la == "" || lb == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(la), []byte(lb)) == 1
}

func sanitizeReturnTo(raw string) string {
	clean := strings.TrimSpace(raw)
	if clean == "/host" {
		return "/host"
	}
	return "/"
}

func randomURLToken(n int) (string, error) {
	if n <= 0 {
		return "", fmt.Errorf("invalid token length %d", n)
	}
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (g *GoogleOAuth) sealJSON(v any) (string, error) {
	return g.sealJSONWithAAD(v, "")
}

func (g *GoogleOAuth) sealJSONWithAAD(v any, aad string) (string, error) {
	if g == nil || g.aead == nil {
		return "", errors.New("oauth cipher unavailable")
	}
	plain, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, g.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	var aadBytes []byte
	if aad != "" {
		aadBytes = []byte(aad)
	}
	sealed := g.aead.Seal(nonce, nonce, plain, aadBytes)
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (g *GoogleOAuth) openJSON(encoded string, dst any) error {
	return g.openJSONWithAAD(encoded, dst, "")
}

func (g *GoogleOAuth) openJSONWithAAD(encoded string, dst any, aad string) error {
	if g == nil || g.aead == nil {
		return errors.New("oauth cipher unavailable")
	}
	if len(encoded) == 0 || len(encoded) > maxOAuthCookieLen || strings.ContainsAny(encoded, " \t\r\n") {
		return errors.New("invalid ciphertext")
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return err
	}
	ns := g.aead.NonceSize()
	if len(raw) < ns+g.aead.Overhead() {
		return errors.New("ciphertext too short")
	}
	var aadBytes []byte
	if aad != "" {
		aadBytes = []byte(aad)
	}
	plain, err := g.aead.Open(nil, raw[:ns], raw[ns:], aadBytes)
	if err != nil {
		return err
	}
	return json.Unmarshal(plain, dst)
}
