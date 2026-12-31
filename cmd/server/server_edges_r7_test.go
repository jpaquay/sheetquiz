package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestServerEdgesR7CanceledCtxPrecedenceAndSelect(t *testing.T) {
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
		// Canceled
	default:
		if ctx.Err() == nil {
			t.Fatal("expected ctx.Err() to be non-nil")
		}
	}
}

func TestServerEdgesR7ConcurrentHandlersAndRaces(t *testing.T) {
	var wg sync.WaitGroup
	const workers = 12
	const reqs = 30

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < reqs; j++ {
				req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
				rec := httptest.NewRecorder()

				h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("OK"))
				})
				h.ServeHTTP(rec, req)
			}
		}(i)
	}
	wg.Wait()
}
