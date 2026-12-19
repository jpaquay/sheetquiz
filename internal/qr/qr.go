package qr

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/skip2/go-qrcode"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
)

func sanitizeHost(raw string) string {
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

func sanitizePrefix(raw string) string {
	clean := strings.TrimSpace(raw)
	if idx := strings.Index(clean, ","); idx != -1 {
		clean = strings.TrimSpace(clean[:idx])
	}
	clean = strings.TrimRight(clean, "/")
	if clean == "" {
		return ""
	}
	if !strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "//") ||
		strings.Contains(clean, "..") || strings.ContainsAny(clean, " \t\r\n\\?#@") {
		return ""
	}
	return clean
}

// JoinURL derives the public player join URL for a room, respecting validated reverse-proxy headers.
func JoinURL(r *http.Request, publicBaseURL, roomCode string) string {
	code := strings.ToUpper(strings.TrimSpace(roomCode))
	if publicBaseURL != "" {
		return strings.TrimRight(publicBaseURL, "/") + "/?room=" + url.QueryEscape(code)
	}

	rawScheme := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if idx := strings.Index(rawScheme, ","); idx != -1 {
		rawScheme = strings.TrimSpace(rawScheme[:idx])
	}
	scheme := strings.ToLower(rawScheme)
	if scheme != "http" && scheme != "https" {
		if auth.IsHTTPS(r) {
			scheme = "https"
		} else {
			scheme = "http"
		}
	}

	host := sanitizeHost(r.Header.Get("X-Forwarded-Host"))
	if host == "" {
		host = sanitizeHost(r.Host)
	}
	if host == "" {
		host = "localhost"
	}

	prefix := sanitizePrefix(r.Header.Get("X-Forwarded-Prefix"))

	return scheme + "://" + host + prefix + "/?room=" + url.QueryEscape(code)
}

// Handler returns an HTTP handler that serves a 320x320 PNG QR code for GET /api/rooms/{code}/qr.
func Handler(hub *game.Hub, publicBaseURL string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		code := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
		if _, ok := hub.GetRoom(code); !ok {
			http.Error(w, "room not found", http.StatusNotFound)
			return
		}

		joinURL := JoinURL(r, publicBaseURL, code)
		pngBytes, err := qrcode.Encode(joinURL, qrcode.Medium, 320)
		if err != nil {
			http.Error(w, "failed to generate QR code", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("Vary", "Host, X-Forwarded-Host, X-Forwarded-Proto, X-Forwarded-Prefix")
		_, _ = w.Write(pngBytes)
	}
}
