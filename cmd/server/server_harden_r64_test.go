package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/web"
)

func TestWebEmbedAndIndexAssetParityR64(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join("..", "..", "web"))
	if err != nil {
		t.Fatalf("read web dir: %v", err)
	}
	diskFiles := make(map[string]bool)
	for _, e := range entries {
		if e.IsDir() || strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		diskFiles[e.Name()] = true
	}

	embeddedFiles := make(map[string]bool)
	if err := fs.WalkDir(web.Assets, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		embeddedFiles[name] = true
		return nil
	}); err != nil {
		t.Fatalf("walk web.Assets: %v", err)
	}

	for name := range diskFiles {
		if !embeddedFiles[name] {
			t.Errorf("web/%s exists on disk but is missing from web/embed.go", name)
		}
	}
	for name := range embeddedFiles {
		if !diskFiles[name] {
			t.Errorf("web.Assets contains %s which is missing on disk", name)
		}
	}

	// Verify renderIndexHTML rewrites every local ./ asset reference and handles GA meta cleanly.
	renderedNoGA := string(renderIndexHTML("invalid-ga", "bad domain"))
	if strings.Contains(renderedNoGA, analyticsPlaceholder) {
		t.Fatal("renderIndexHTML left analytics placeholder behind")
	}
	if strings.Contains(renderedNoGA, "sq-ga-id") || strings.Contains(renderedNoGA, "sq-ga-domain") {
		t.Fatal("renderIndexHTML must omit invalid GA ID/domain")
	}

	renderedGA := string(renderIndexHTML("G-R64TEST1", "quiz.example.test"))
	if !strings.Contains(renderedGA, `<meta name="sq-ga-id" content="G-R64TEST1">`) {
		t.Fatal("renderIndexHTML missing sq-ga-id meta")
	}
	if !strings.Contains(renderedGA, `<meta name="sq-ga-domain" content="quiz.example.test">`) {
		t.Fatal("renderIndexHTML missing sq-ga-domain meta")
	}
	analyticsHash := assetHashes["analytics.js"]
	if analyticsHash == "" {
		t.Fatal("assetHashes missing analytics.js")
	}
	if !strings.Contains(renderedGA, `./analytics.js?v=`+analyticsHash+`"`) {
		t.Fatalf("renderIndexHTML did not cache-bust analytics.js with ?v=%s", analyticsHash)
	}
	for _, m := range localAssetAttrRe.FindAllStringSubmatch(renderedGA, -1) {
		t.Errorf("unhashed local asset attribute left in rendered index.html: %s", m[0])
	}
}

func TestStaticRangeETagIfRangeVaryAndIndexParityR64(t *testing.T) {
	jsPayload := []byte(strings.Repeat("console.log('sheetquiz-r64');\n", 16))
	renderedIndex := []byte("<!DOCTYPE html><html><body>rendered-r64</body></html>")
	rawFS := fstest.MapFS{
		"index.html": {Data: []byte("<!DOCTYPE html><html><!-- __SQ_ANALYTICS__ -->raw</html>")},
		"app.js":     {Data: jsPayload},
	}
	store := buildStaticAssetStore(renderedIndex, rawFS)
	entry := store.files["app.js"]
	if entry == nil || entry.etag == "" {
		t.Fatal("expected app.js entry with ETag")
	}

	// Range request must include ETag and deterministic Content-Type.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	req.Header.Set("Range", "bytes=0-10")
	serveStaticEntry(rec, req, "app.js", entry)
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("Range status = %d, want 206", rec.Code)
	}
	if got := rec.Body.String(); got != string(jsPayload[:11]) {
		t.Fatalf("Range body = %q, want %q", got, string(jsPayload[:11]))
	}
	if got := rec.Header().Get("ETag"); got != entry.etag {
		t.Fatalf("Range ETag = %q, want %q", got, entry.etag)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/javascript; charset=utf-8" {
		t.Fatalf("Range Content-Type = %q, want text/javascript; charset=utf-8", got)
	}

	// Matching If-Range returns 206.
	recMatch := httptest.NewRecorder()
	reqMatch := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	reqMatch.Header.Set("Range", "bytes=0-6")
	reqMatch.Header.Set("If-Range", entry.etag)
	serveStaticEntry(recMatch, reqMatch, "app.js", entry)
	if recMatch.Code != http.StatusPartialContent {
		t.Fatalf("If-Range match status = %d, want 206", recMatch.Code)
	}

	// Stale If-Range returns 200 full body.
	recStale := httptest.NewRecorder()
	reqStale := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	reqStale.Header.Set("Range", "bytes=0-6")
	reqStale.Header.Set("If-Range", `"deadbeef"`)
	serveStaticEntry(recStale, reqStale, "app.js", entry)
	if recStale.Code != http.StatusOK || recStale.Body.Len() != len(jsPayload) {
		t.Fatalf("If-Range stale = (%d, len=%d), want (200, len=%d)", recStale.Code, recStale.Body.Len(), len(jsPayload))
	}

	// Pre-existing Vary: Accept-Encoding must not be duplicated.
	recVary := httptest.NewRecorder()
	recVary.Header().Set("Vary", "Origin, Accept-Encoding")
	reqVary := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	reqVary.Header.Set("Accept-Encoding", "gzip")
	serveStaticEntry(recVary, reqVary, "app.js", entry)
	varyCount := 0
	for _, v := range recVary.Header().Values("Vary") {
		for _, tok := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), "accept-encoding") {
				varyCount++
			}
		}
	}
	if varyCount != 1 {
		t.Fatalf("Vary Accept-Encoding count = %d, want 1 (headers=%v)", varyCount, recVary.Header().Values("Vary"))
	}

	// gzipResponseWriter must not duplicate Vary: Accept-Encoding either.
	gzRec := httptest.NewRecorder()
	gzHandler := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Add("Vary", "Accept-Encoding")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	gzReq := httptest.NewRequest(http.MethodGet, "/api/demo", nil)
	gzReq.Header.Set("Accept-Encoding", "gzip")
	gzHandler.ServeHTTP(gzRec, gzReq)
	gzVaryCount := 0
	for _, v := range gzRec.Header().Values("Vary") {
		for _, tok := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), "accept-encoding") {
				gzVaryCount++
			}
		}
	}
	if gzVaryCount != 1 {
		t.Fatalf("gzipMiddleware Vary Accept-Encoding count = %d, want 1", gzVaryCount)
	}
	gr, err := gzip.NewReader(bytes.NewReader(gzRec.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	decompressed, _ := io.ReadAll(gr)
	_ = gr.Close()
	if string(decompressed) != `{"ok":true}` {
		t.Fatalf("decompressed = %q", string(decompressed))
	}

	// handleFS must serve rendered s.index for /index.html and /./index.html instead of raw index.html.
	fsHandler := store.handleFS(rawFS)
	for _, p := range []string{"/", "/index.html", "/./index.html"} {
		w := httptest.NewRecorder()
		fsHandler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "rendered-r64") || strings.Contains(w.Body.String(), analyticsPlaceholder) {
			t.Fatalf("handleFS(%s) = (%d, %q), want rendered index", p, w.Code, w.Body.String())
		}
	}
}

func TestCacheControlAndSecurityHeadersR64(t *testing.T) {
	hashes := map[string]string{"mod.mjs": "abc123def456"}
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	cc := cacheControlMiddlewareWithHashes(hashes, okHandler)

	// .mjs parity with contentTypeForPath
	recImm := httptest.NewRecorder()
	cc.ServeHTTP(recImm, httptest.NewRequest(http.MethodGet, "/mod.mjs?v=abc123def456", nil))
	if got := recImm.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf(".mjs immutable CC = %q", got)
	}
	recShort := httptest.NewRecorder()
	cc.ServeHTTP(recShort, httptest.NewRequest(http.MethodGet, "/mod.mjs?v=stale", nil))
	if got := recShort.Header().Get("Cache-Control"); got != "public, max-age=300, stale-while-revalidate=600" {
		t.Fatalf(".mjs stale CC = %q", got)
	}

	// Non-canonical HTML/API paths still get no-store.
	for _, p := range []string{"/./index.html", "//host", "/api/../api/rooms/ABCD", "/./api/auth/me"} {
		rec := httptest.NewRecorder()
		cc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("CC(%s) = %q, want no-store", p, got)
		}
	}

	// 404 on hashed asset gets no-store.
	notFoundCC := cacheControlMiddlewareWithHashes(hashes, http.NotFoundHandler())
	rec404 := httptest.NewRecorder()
	notFoundCC.ServeHTTP(rec404, httptest.NewRequest(http.MethodGet, "/mod.mjs?v=abc123def456", nil))
	if got := rec404.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("404 asset CC = %q, want no-store", got)
	}

	// Plain HTTP strips leaked non-empty HSTS header; HTTPS sets it once.
	sec := securityHeadersMiddleware("default-src 'self'", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Strict-Transport-Security", "max-age=60")
		w.WriteHeader(http.StatusOK)
	}))
	httpRec := httptest.NewRecorder()
	sec.ServeHTTP(httpRec, httptest.NewRequest(http.MethodGet, "http://quiz.example.test/", nil))
	if got := httpRec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("plain HTTP leaked HSTS = %q, want empty", got)
	}

	// Interim 103 Early Hints must not lock sw.applied prematurely.
	hintsRec := httptest.NewRecorder()
	secHints := securityHeadersMiddleware("default-src 'self'", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Set("Strict-Transport-Security", "max-age=60")
		w.WriteHeader(http.StatusOK)
	}))
	secHints.ServeHTTP(hintsRec, httptest.NewRequest(http.MethodGet, "http://quiz.example.test/", nil))
	if got := hintsRec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("plain HTTP after 103 leaked HSTS = %q, want empty", got)
	}
	if got := hintsRec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("missing X-Content-Type-Options after 103: %q", got)
	}
}

func TestNilIAPGuardsAndWSOriginAndTrackerR64(t *testing.T) {
	// handleAuthMe and handleCreateRoom must not panic when iap == nil.
	authRec := httptest.NewRecorder()
	handleAuthMe(nil, nil, pickerConfig{}, "https://quiz.example.test/host")(authRec, httptest.NewRequest(http.MethodGet, "/api/auth/me", nil))
	if authRec.Code != http.StatusOK {
		t.Fatalf("handleAuthMe(nil iap) status = %d, want 200", authRec.Code)
	}
	var authBody map[string]any
	if err := json.Unmarshal(authRec.Body.Bytes(), &authBody); err != nil {
		t.Fatalf("decode authMe: %v", err)
	}
	if authBody["iap_required"] != false || authBody["is_admin"] != true {
		t.Fatalf("unexpected authMe body: %v", authBody)
	}

	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	signer, err := auth.NewSigner("r64-test-secret-0123456789")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	createRec := httptest.NewRecorder()
	createReq := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"demo":true,"lang":"en"}`))
	createReq.Header.Set("Content-Type", "application/json")
	handleCreateRoom(hub, signer, nil, nil, pickerConfig{}, "https://quiz.example.test")(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("handleCreateRoom(nil iap) status = %d body=%s", createRec.Code, createRec.Body.String())
	}

	// isAllowedWSOrigin nil request and bare wildcard rejection.
	if isAllowedWSOrigin(nil, []string{"quiz.example.test"}) {
		t.Fatal("isAllowedWSOrigin(nil) must return false")
	}
	evilReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/ws", nil)
	evilReq.Header.Set("Origin", "https://evil.example.test")
	if isAllowedWSOrigin(evilReq, []string{"*"}) {
		t.Fatal("bare '*' pattern must not allow untrusted origin")
	}
	subReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/ws", nil)
	subReq.Header.Set("Origin", "https://play.quiz.example.test")
	if !isAllowedWSOrigin(subReq, []string{"*.quiz.example.test"}) {
		t.Fatal("subdomain pattern *.quiz.example.test should remain allowed")
	}

	// wsConnTracker.release clamps at 0 under double/spurious release and concurrency.
	limit := int32(1)
	tr := &wsConnTracker{limit: &limit}
	tr.release()
	tr.release()
	if got := tr.active.Load(); got != 0 {
		t.Fatalf("active after spurious release = %d, want 0", got)
	}
	if !tr.acquire() {
		t.Fatal("first acquire should succeed")
	}
	if tr.acquire() {
		t.Fatal("second acquire should fail when limit=1")
	}
	tr.release()
	tr.release()
	if got := tr.active.Load(); got != 0 {
		t.Fatalf("active after double release = %d, want 0", got)
	}

	var maxSeen atomic.Int32
	capLimit := int32(4)
	conc := &wsConnTracker{limit: &capLimit}
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				if conc.acquire() {
					if cur := conc.active.Load(); cur > maxSeen.Load() {
						maxSeen.Store(cur)
					}
					conc.release()
					conc.release() // intentional extra release
				}
			}
		}()
	}
	wg.Wait()
	if maxSeen.Load() > capLimit {
		t.Fatalf("wsConnTracker exceeded limit: maxSeen=%d > %d", maxSeen.Load(), capLimit)
	}
	if conc.active.Load() < 0 {
		t.Fatalf("wsConnTracker underflowed: active=%d", conc.active.Load())
	}
}

func TestAppHandlerConcurrentParityR64(t *testing.T) {
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	signer, err := auth.NewSigner("r64-concurrent-secret-9876543210")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	mux := http.NewServeMux()
	h := buildAppHandler(mux, hub, signer, iap, nil, nil, "https://quiz.example.test", "https://host.quiz.example.test", []string{"quiz.example.test"}, "G-R64TEST1", "quiz.example.test")

	cssHash := assetHashes["styles.css"]
	paths := []string{
		"/",
		"/index.html",
		"/styles.css?v=" + cssHash,
		"/styles.css",
		"/api/auth/me",
	}

	var wg sync.WaitGroup
	for g := 0; g < 12; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				p := paths[(id+i)%len(paths)]
				req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test"+p, nil)
				req.Header.Set("X-Forwarded-Proto", "https")
				if i%2 == 0 {
					req.Header.Set("Accept-Encoding", "gzip")
				}
				if i%5 == 0 && strings.HasPrefix(p, "/styles.css") {
					req.Header.Set("Range", "bytes=0-31")
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK && rec.Code != http.StatusPartialContent {
					t.Errorf("GET %s status = %d", p, rec.Code)
				}
				if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
					t.Errorf("GET %s missing nosniff", p)
				}
				if rec.Code == http.StatusPartialContent && rec.Header().Get("ETag") == "" {
					t.Errorf("GET %s (206) missing ETag", p)
				}
			}
		}(g)
	}
	wg.Wait()
}
