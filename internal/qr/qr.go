package qr

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/skip2/go-qrcode"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
)

// JoinURL derives the public player join URL for a room, respecting reverse-proxy prefix headers.
func JoinURL(r *http.Request, publicBaseURL, roomCode string) string {
	code := strings.ToUpper(strings.TrimSpace(roomCode))
	if publicBaseURL != "" {
		return strings.TrimRight(publicBaseURL, "/") + "/?room=" + url.QueryEscape(code)
	}

	scheme := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if scheme == "" {
		if auth.IsHTTPS(r) {
			scheme = "https"
		} else {
			scheme = "http"
		}
	}
	if idx := strings.Index(scheme, ","); idx != -1 {
		scheme = strings.TrimSpace(scheme[:idx])
	}

	host := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if host == "" {
		host = r.Host
	}
	if idx := strings.Index(host, ","); idx != -1 {
		host = strings.TrimSpace(host[:idx])
	}

	prefix := strings.TrimSpace(r.Header.Get("X-Forwarded-Prefix"))
	if idx := strings.Index(prefix, ","); idx != -1 {
		prefix = strings.TrimSpace(prefix[:idx])
	}
	prefix = strings.TrimRight(prefix, "/")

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
