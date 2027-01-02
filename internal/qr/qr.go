package qr

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/skip2/go-qrcode"
)

func hasUnsafeRuneExceptInvalidUTF8(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return true
		}
	}
	return false
}

func hasUnsafeURLControl(s string) bool {
	return !utf8.ValidString(s) || hasUnsafeRuneExceptInvalidUTF8(s)
}

func sanitizeHost(raw string) string {
	clean := strings.TrimSpace(raw)
	if idx := strings.Index(clean, ","); idx != -1 {
		clean = strings.TrimSpace(clean[:idx])
	}
	if clean == "" || len(clean) > 253 || hasUnsafeURLControl(clean) || strings.HasSuffix(clean, ":") || strings.ContainsAny(clean, " \t\r\n/@\\?#%;") {
		return ""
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
	return strings.ToLower(clean)
}

func sanitizePrefix(raw string) string {
	clean := strings.TrimSpace(raw)
	if idx := strings.Index(clean, ","); idx != -1 {
		clean = strings.TrimSpace(clean[:idx])
	}
	clean = strings.TrimRight(clean, "/")
	// Leave invalid UTF-8 to Handler's !utf8.ValidString(joinURL) check so malformed
	// X-Forwarded-Prefix values fail closed with 400 rather than silently dropping the prefix.
	if clean == "" || len(clean) > 128 || hasUnsafeRuneExceptInvalidUTF8(clean) {
		return ""
	}
	lower := strings.ToLower(clean)
	if !strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "//") ||
		strings.Contains(clean, "..") || strings.Contains(clean, "/./") || strings.HasSuffix(clean, "/.") ||
		strings.Contains(lower, "%2e") || strings.Contains(lower, "%2f") ||
		strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") ||
		strings.Contains(lower, "%0a") || strings.Contains(lower, "%0d") ||
		strings.Contains(lower, "%25") ||
		strings.ContainsAny(clean, " \t\r\n\\?#@;") {
		return ""
	}
	return clean
}

const (
	maxQRCacheEntries   = 256
	maxQRCacheBytes     = 4 << 20
	maxPublicBaseURLLen = 512
	maxQRPayloadBytes   = 512
	maxQRRoomCodeLen    = 32
	maxIfNoneMatchLen   = 4096
	maxIfNoneMatchTags  = 32
)

func sanitizePublicBaseURL(raw string) string {
	clean := strings.TrimRight(strings.TrimSpace(raw), "/")
	if clean == "" || len(clean) > maxPublicBaseURLLen || hasUnsafeURLControl(clean) || strings.ContainsAny(clean, "\\?#") {
		return ""
	}
	u, err := url.Parse(clean)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	canonHost := sanitizeHost(u.Host)
	if canonHost == "" || canonHost != strings.ToLower(u.Host) {
		return ""
	}
	// Canonicalize scheme and host to lowercase so equivalent base URLs share cache keys and ETags.
	if schemeSep := strings.Index(clean, "://"); schemeSep != -1 {
		rest := clean[schemeSep+3:]
		pathPart := ""
		if slash := strings.IndexByte(rest, '/'); slash != -1 {
			pathPart = rest[slash:]
		}
		clean = u.Scheme + "://" + canonHost + pathPart
	}
	if u.Path != "" {
		if hasUnsafeURLControl(u.Path) {
			return ""
		}
		lowerRaw := strings.ToLower(clean)
		if strings.Contains(u.Path, "..") || strings.Contains(u.Path, "/./") || strings.HasSuffix(u.Path, "/.") ||
			strings.ContainsAny(u.Path, "\\;") ||
			strings.Contains(lowerRaw, "%2e") || strings.Contains(lowerRaw, "%2f") ||
			strings.Contains(lowerRaw, "%5c") || strings.Contains(lowerRaw, "%00") ||
			strings.Contains(lowerRaw, "%0a") || strings.Contains(lowerRaw, "%0d") ||
			strings.Contains(lowerRaw, "%25") {
			return ""
		}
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
	if r != nil && r.TLS != nil {
		scheme = "https"
	} else if trustedProxy {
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
	if raw == "" || etag == "" || len(raw) > maxIfNoneMatchLen {
		return false
	}
	if raw == "*" {
		return true
	}
	rest := raw
	for checked := 0; checked < maxIfNoneMatchTags; checked++ {
		part, after, hasMore := strings.Cut(rest, ",")
		candidate := strings.TrimSpace(part)
		candidate = strings.TrimPrefix(candidate, "W/")
		if candidate == etag {
			return true
		}
		if !hasMore {
			break
		}
		rest = after
	}
	return false
}

type qrCacheEntry struct {
	key string
	png []byte
}

type pngLRUCache struct {
	mu       sync.Mutex
	maxSize  int
	maxBytes int
	curBytes int
	entries  map[string]*list.Element
	order    *list.List
}

func newPNGLRUCache(maxSize int) *pngLRUCache {
	return newPNGLRUCacheWithByteLimit(maxSize, maxQRCacheBytes)
}

func newPNGLRUCacheWithByteLimit(maxSize, maxBytes int) *pngLRUCache {
	if maxSize <= 0 {
		maxSize = maxQRCacheEntries
	}
	if maxBytes <= 0 {
		maxBytes = maxQRCacheBytes
	}
	return &pngLRUCache{
		maxSize:  maxSize,
		maxBytes: maxBytes,
		entries:  make(map[string]*list.Element, maxSize),
		order:    list.New(),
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
	if len(png) == 0 || len(png) > c.maxBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.entries[key]; ok {
		entry := elem.Value.(*qrCacheEntry)
		c.curBytes -= len(entry.png)
		entry.png = png
		c.curBytes += len(png)
		c.order.MoveToFront(elem)
		c.evictLocked()
		return
	}
	elem := c.order.PushFront(&qrCacheEntry{key: key, png: png})
	c.entries[key] = elem
	c.curBytes += len(png)
	c.evictLocked()
}

func (c *pngLRUCache) evictLocked() {
	for len(c.entries) > c.maxSize || c.curBytes > c.maxBytes {
		tail := c.order.Back()
		if tail == nil {
			break
		}
		entry := tail.Value.(*qrCacheEntry)
		c.order.Remove(tail)
		delete(c.entries, entry.key)
		c.curBytes -= len(entry.png)
	}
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
		if hub == nil {
			http.Error(w, "service unavailable", http.StatusServiceUnavailable)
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
		if len(joinURL) == 0 || len(joinURL) > maxQRPayloadBytes || !utf8.ValidString(joinURL) {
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
			if r.Context().Err() != nil {
				return
			}
			var err error
			pngBytes, err = qrcode.Encode(joinURL, qrcode.Medium, 320)
			if err != nil || len(pngBytes) == 0 {
				http.Error(w, "failed to generate QR code", http.StatusInternalServerError)
				return
			}
			cache.put(joinURL, pngBytes)
		}

		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Length", strconv.Itoa(len(pngBytes)))
		_, _ = w.Write(pngBytes)
	}
}
