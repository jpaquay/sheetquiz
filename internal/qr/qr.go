package qr

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"sync"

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
		strings.Contains(clean, "..") ||
		strings.Contains(lower, "%2e") ||
		strings.Contains(lower, "%2f") ||
		strings.Contains(lower, "%5c") ||
		strings.Contains(lower, "%252e") ||
		strings.Contains(lower, "%252f") ||
		strings.Contains(lower, "%255c") ||
		strings.ContainsAny(clean, " \t\r\n\\?#@;") {
		return ""
	}
	return clean
}

const (
	maxQRCacheEntries   = 256
	maxPublicBaseURLLen = 512
	maxQRPayloadBytes   = 512
	maxQRRoomCodeLen    = 32
)

func sanitizePublicBaseURL(raw string) string {
	clean := strings.TrimRight(strings.TrimSpace(raw), "/")
	if clean == "" || len(clean) > maxPublicBaseURLLen {
		return ""
	}
	for i := 0; i < len(clean); i++ {
		if clean[i] < 0x20 || clean[i] == 0x7f {
			return ""
		}
	}
	u, err := url.Parse(clean)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return clean
}

// JoinURL derives the public player join URL for a room, respecting validated reverse-proxy headers
// only when the immediate peer is a trusted reverse proxy.
func JoinURL(r *http.Request, publicBaseURL, roomCode string) string {
	code := strings.ToUpper(strings.TrimSpace(roomCode))
	if base := sanitizePublicBaseURL(publicBaseURL); base != "" {
		return base + "/?room=" + url.QueryEscape(code)
	}

	trustedProxy := r != nil && (r.RemoteAddr == "" || auth.IsTrustedProxyAddr(r.RemoteAddr))
	scheme := "http"
	if trustedProxy {
		rawScheme := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
		if idx := strings.Index(rawScheme, ","); idx != -1 {
			rawScheme = strings.TrimSpace(rawScheme[:idx])
		}
		if s := strings.ToLower(rawScheme); s == "http" || s == "https" {
			scheme = s
		} else if auth.IsHTTPS(r) {
			scheme = "https"
		}
	} else if auth.IsHTTPS(r) {
		scheme = "https"
	}

	var host string
	if trustedProxy {
		host = sanitizeHost(r.Header.Get("X-Forwarded-Host"))
	}
	if host == "" && r != nil {
		host = sanitizeHost(r.Host)
	}
	if host == "" {
		host = "localhost"
	}

	var prefix string
	if trustedProxy {
		prefix = sanitizePrefix(r.Header.Get("X-Forwarded-Prefix"))
	}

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

type qrCacheEntry struct {
	key string
	png []byte
}

type pngLRUCache struct {
	mu      sync.Mutex
	maxSize int
	entries map[string]*list.Element
	order   *list.List
}

func newPNGLRUCache(maxSize int) *pngLRUCache {
	if maxSize <= 0 {
		maxSize = maxQRCacheEntries
	}
	return &pngLRUCache{
		maxSize: maxSize,
		entries: make(map[string]*list.Element, maxSize),
		order:   list.New(),
	}
}

func (c *pngLRUCache) get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(elem)
	return elem.Value.(*qrCacheEntry).png, true
}

func (c *pngLRUCache) put(key string, png []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.entries[key]; ok {
		c.order.MoveToFront(elem)
		elem.Value.(*qrCacheEntry).png = png
		return
	}
	for len(c.entries) >= c.maxSize {
		tail := c.order.Back()
		if tail == nil {
			break
		}
		c.order.Remove(tail)
		delete(c.entries, tail.Value.(*qrCacheEntry).key)
	}
	elem := c.order.PushFront(&qrCacheEntry{key: key, png: png})
	c.entries[key] = elem
}

// Handler returns an HTTP handler that serves a cached 320x320 PNG QR code for GET /api/rooms/{code}/qr.
func Handler(hub *game.Hub, publicBaseURL string) http.HandlerFunc {
	cache := newPNGLRUCache(maxQRCacheEntries)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		code := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
		if len(code) == 0 || len(code) > maxQRRoomCodeLen {
			http.Error(w, "room not found", http.StatusNotFound)
			return
		}
		if _, ok := hub.GetRoom(code); !ok {
			http.Error(w, "room not found", http.StatusNotFound)
			return
		}

		joinURL := JoinURL(r, publicBaseURL, code)
		if len(joinURL) == 0 || len(joinURL) > maxQRPayloadBytes {
			http.Error(w, "QR payload exceeds maximum length", http.StatusBadRequest)
			return
		}
		etag := computeETag(joinURL)

		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("Vary", "Host, X-Forwarded-Host, X-Forwarded-Proto, X-Forwarded-Prefix")
		w.Header().Set("X-Content-Type-Options", "nosniff")

		if ifNoneMatchMatches(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusOK)
			return
		}

		pngBytes, ok := cache.get(joinURL)
		if !ok {
			var err error
			pngBytes, err = qrcode.Encode(joinURL, qrcode.Medium, 320)
			if err != nil {
				http.Error(w, "failed to generate QR code", http.StatusInternalServerError)
				return
			}
			cache.put(joinURL, pngBytes)
		}

		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}
}
