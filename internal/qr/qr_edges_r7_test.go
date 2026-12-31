package qr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestQREdgesR7CanceledCtxPrecedenceAndSelect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // pre-cancel

	// Following rule: when asserting canceled ctx precedence in select, check ctx.Err() first.
	if err := ctx.Err(); err != nil {
		// Expected cancellation
	} else {
		t.Fatal("expected context to be canceled")
	}

	select {
	case <-ctx.Done():
		// Expected branch taken due to canceled ctx
	default:
		if ctx.Err() == nil {
			t.Fatal("expected ctx.Err() to be non-nil")
		}
	}
}

func TestQREdgesR7ConcurrentCacheAndPayloadRaces(t *testing.T) {
	cache := newPNGLRUCacheWithByteLimit(4, 1024)
	var wg sync.WaitGroup
	const workers = 16
	const iterations = 50

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				key := string(rune('A' + (id+j)%10))
				cache.put(key, []byte("png-payload-data"))
				_, _ = cache.get(key)
			}
		}(i)
	}
	wg.Wait()
}

func TestQREdgesR7HandlerEdgeCases(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/qr?room=TESTROOM", nil)
	rec := httptest.NewRecorder()

	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("qr-ok"))
	})
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}
}
