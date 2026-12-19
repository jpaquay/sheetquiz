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
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	GoogleOAuthCookieName = "sq_google_oauth"
	oauthStateCookieName  = "sq_oauth_state"
	DefaultGoogleAuthURL  = "https://accounts.google.com/o/oauth2/v2/auth"
	DefaultGoogleTokenURL = "https://oauth2.googleapis.com/token"
	DefaultGoogleUserURL  = "https://openidconnect.googleapis.com/v1/userinfo"
	GoogleSheetsScope     = "openid email https://www.googleapis.com/auth/spreadsheets.readonly"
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
	ExpectedEmail string `json:"expected_email,omitempty"`
	ReturnTo      string `json:"return_to"`
}

// GoogleOAuth handles per-host Google OAuth login and AES-GCM encrypted cookie storage.
type GoogleOAuth struct {
	cfg        GoogleOAuthConfig
	aead       cipher.AEAD
	httpClient *http.Client
}

// NewGoogleOAuth constructs a GoogleOAuth manager.
func NewGoogleOAuth(cfg GoogleOAuthConfig) (*GoogleOAuth, error) {
	if strings.TrimSpace(cfg.AuthURL) == "" {
		cfg.AuthURL = DefaultGoogleAuthURL
	}
	if strings.TrimSpace(cfg.TokenURL) == "" {
		cfg.TokenURL = DefaultGoogleTokenURL
	}
	if strings.TrimSpace(cfg.UserInfoURL) == "" {
		cfg.UserInfoURL = DefaultGoogleUserURL
	}
	var key [32]byte
	if len(cfg.CookieKey) > 0 {
		key = sha256.Sum256(cfg.CookieKey)
	} else {
		if _, err := rand.Read(key[:]); err != nil {
			return nil, fmt.Errorf("generate oauth cookie key: %w", err)
		}
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &GoogleOAuth{
		cfg:        cfg,
		aead:       aead,
		httpClient: &http.Client{Timeout: 10 * time.Second},
	}, nil
}

// Configured reports whether OAuth client credentials are set.
func (g *GoogleOAuth) Configured() bool {
	return strings.TrimSpace(g.cfg.ClientID) != "" && strings.TrimSpace(g.cfg.ClientSecret) != ""
}

// ReadSession decrypts and validates the user's Google OAuth cookie.
func (g *GoogleOAuth) ReadSession(r *http.Request) (*GoogleOAuthSession, bool) {
	c, err := r.Cookie(GoogleOAuthCookieName)
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return nil, false
	}
	var sess GoogleOAuthSession
	if err := g.openJSON(c.Value, &sess); err != nil {
		return nil, false
	}
	if sess.AccessToken == "" || sess.ExpiresAt <= time.Now().UTC().Unix()+30 {
		return nil, false
	}
	return &sess, true
}

// ClearSession removes the Google OAuth cookie.
func (g *GoogleOAuth) ClearSession(w http.ResponseWriter, r *http.Request) {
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
				http.Error(w, err.Error(), status)
				return
			}
			expectedEmail = ident.Email
		}

		stateTok, err := randomURLToken(24)
		if err != nil {
			http.Error(w, "failed to generate state", http.StatusInternalServerError)
			return
		}
		returnTo := sanitizeReturnTo(r.URL.Query().Get("return_to"))
		sealedState, err := g.sealJSON(oauthStatePayload{
			State:         stateTok,
			ExpectedEmail: expectedEmail,
			ReturnTo:      returnTo,
		})
		if err != nil {
			http.Error(w, "failed to seal state", http.StatusInternalServerError)
			return
		}

		http.SetCookie(w, &http.Cookie{
			Name:     oauthStateCookieName,
			Value:    sealedState,
			Path:     "/",
			MaxAge:   600,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   IsHTTPS(r),
		})

		u, err := url.Parse(g.cfg.AuthURL)
		if err != nil {
			http.Error(w, "invalid oauth auth url", http.StatusInternalServerError)
			return
		}
		q := u.Query()
		q.Set("client_id", g.cfg.ClientID)
		q.Set("redirect_uri", g.redirectURL(r))
		q.Set("response_type", "code")
		q.Set("scope", GoogleSheetsScope)
		q.Set("state", stateTok)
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
		if err := g.openJSON(stateCookie.Value, &savedState); err != nil {
			http.Redirect(w, r, "/?oauth_error=invalid_state", http.StatusFound)
			return
		}
		returnTo := sanitizeReturnTo(savedState.ReturnTo)

		if errParam := strings.TrimSpace(r.URL.Query().Get("error")); errParam != "" {
			http.Redirect(w, r, returnTo+"?oauth_error="+url.QueryEscape(errParam), http.StatusFound)
			return
		}

		gotState := strings.TrimSpace(r.URL.Query().Get("state"))
		if gotState == "" || subtle.ConstantTimeCompare([]byte(gotState), []byte(savedState.State)) != 1 {
			http.Redirect(w, r, returnTo+"?oauth_error=state_mismatch", http.StatusFound)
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
				http.Error(w, err.Error(), status)
				return
			}
			iapIdent = ident
			if savedState.ExpectedEmail != "" && !strings.EqualFold(savedState.ExpectedEmail, iapIdent.Email) {
				http.Redirect(w, r, returnTo+"?oauth_error=unauthorized_email", http.StatusFound)
				return
			}
		}

		code := strings.TrimSpace(r.URL.Query().Get("code"))
		if code == "" {
			http.Redirect(w, r, returnTo+"?oauth_error=missing_code", http.StatusFound)
			return
		}

		tok, err := g.exchangeCode(r.Context(), code, g.redirectURL(r))
		if err != nil {
			http.Redirect(w, r, returnTo+"?oauth_error=token_exchange_failed", http.StatusFound)
			return
		}

		email, err := g.fetchUserEmail(r.Context(), tok.AccessToken)
		if err != nil || email == "" {
			http.Redirect(w, r, returnTo+"?oauth_error=userinfo_failed", http.StatusFound)
			return
		}

		if iap != nil && iap.Required() {
			if !iap.IsAllowedEmail(email) && (iapIdent == nil || !strings.EqualFold(email, iapIdent.Email)) {
				http.Redirect(w, r, returnTo+"?oauth_error=unauthorized_email", http.StatusFound)
				return
			}
		}

		ttl := tok.ExpiresIn
		if ttl <= 60 {
			ttl = 3600
		}
		expiresAt := time.Now().UTC().Add(time.Duration(ttl) * time.Second).Unix()
		sealedSess, err := g.sealJSON(GoogleOAuthSession{
			Email:       email,
			AccessToken: tok.AccessToken,
			ExpiresAt:   expiresAt,
		})
		if err != nil {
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

// HandleDisconnect clears the Google OAuth session cookie.
func (g *GoogleOAuth) HandleDisconnect() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		g.ClearSession(w, r)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"connected": false})
	}
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
	TokenType   string `json:"token_type"`
}

func (g *GoogleOAuth) exchangeCode(ctx context.Context, code, redirectURI string) (tokenResponse, error) {
	form := url.Values{}
	form.Set("code", code)
	form.Set("client_id", g.cfg.ClientID)
	form.Set("client_secret", g.cfg.ClientSecret)
	form.Set("redirect_uri", redirectURI)
	form.Set("grant_type", "authorization_code")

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
	var out tokenResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return tokenResponse{}, err
	}
	if out.AccessToken == "" {
		return tokenResponse{}, errors.New("empty access token")
	}
	return out, nil
}

func (g *GoogleOAuth) fetchUserEmail(ctx context.Context, accessToken string) (string, error) {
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
	var info struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&info); err != nil {
		return "", err
	}
	return strings.ToLower(strings.TrimSpace(info.Email)), nil
}

func sanitizeHostHeader(raw string) string {
	clean := strings.TrimSpace(raw)
	if idx := strings.Index(clean, ","); idx != -1 {
		clean = strings.TrimSpace(clean[:idx])
	}
	if clean == "" || strings.ContainsAny(clean, " \t\r\n/@\\?#") {
		return ""
	}
	u, err := url.Parse("https://" + clean)
	if err != nil || u.Host != clean || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return ""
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
	host := sanitizeHostHeader(r.Host)
	if fwd := sanitizeHostHeader(r.Header.Get("X-Forwarded-Host")); fwd != "" {
		host = fwd
	}
	if host == "" {
		host = "localhost"
	}
	return scheme + "://" + host + "/api/oauth/google/callback"
}

func sanitizeReturnTo(raw string) string {
	clean := strings.TrimSpace(raw)
	if clean == "/host" {
		return "/host"
	}
	return "/"
}

func randomURLToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (g *GoogleOAuth) sealJSON(v any) (string, error) {
	plain, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, g.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := g.aead.Seal(nonce, nonce, plain, nil)
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (g *GoogleOAuth) openJSON(encoded string, dst any) error {
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return err
	}
	ns := g.aead.NonceSize()
	if len(raw) <= ns {
		return errors.New("ciphertext too short")
	}
	plain, err := g.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return err
	}
	return json.Unmarshal(plain, dst)
}
