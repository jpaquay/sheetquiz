package qr

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/skip2/go-qrcode"
)

func sanitizeHost(raw string) string {
	clean := strings.TrimSpace(raw)
	if idx := strings.Index(clean, ","); idx != -1 {
		clean = strings.TrimSpace(clean[:idx])
	}
	if clean == "" || len(clean) > 253 || strings.ContainsAny(clean, " \t\r\n/@\\?#") {
		return ""
	}
	for i := 0; i < len(clean); i++ {
		if clean[i] < 0x20 || clean[i] == 0x7f {
			return ""
		}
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
	if clean == "" || len(clean) > 128 {
		return ""
	}
	for i := 0; i < len(clean); i++ {
		if clean[i] < 0x20 || clean[i] == 0x7f {
			return ""
		}
	}
	lower := strings.ToLower(clean)
	if !strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "//") ||
		strings.Contains(clean, "..") || strings.Contains(lower, "%2e") ||
		strings.ContainsAny(clean, " \t\r\n\\?#@;") {
		return ""
	}
	return clean
}

// JoinURL derives the public player join URL for a room, respecting validated reverse-proxy headers.
func JoinURL(r *http.Request, publicBaseURL, roomCode string) string {
	code := strings.ToUpper(strings.TrimSpace(roomCode))
	if base := strings.TrimRight(strings.TrimSpace(publicBaseURL), "/"); base != "" {
		return base + "/?room=" + url.QueryEscape(code)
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

func computeETag(joinURL string) string {
	sum := sha256.Sum256([]byte("qr-v1:" + joinURL))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

func ifNoneMatchMatches(headerVal, etag string) bool {
	raw := strings.TrimSpace(headerVal)
	if raw == "" {
		return false
	}
	if raw == "*" {
		return true
	}
	for _, part := range strings.Split(raw, ",") {
		candidate := strings.TrimSpace(part)
		candidate = strings.TrimPrefix(candidate, "W/")
		if candidate == etag {
			return true
		}
	}
	return false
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
		etag := computeETag(joinURL)

		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("Vary", "Host, X-Forwarded-Host, X-Forwarded-Proto, X-Forwarded-Prefix")

		if ifNoneMatchMatches(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusOK)
			return
		}

		pngBytes, err := qrcode.Encode(joinURL, qrcode.Medium, 320)
		if err != nil {
			http.Error(w, "failed to generate QR code", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}
}
