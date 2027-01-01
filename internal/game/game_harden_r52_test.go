package game

import (
	"bytes"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
)

type r52RoundTripFunc func(*http.Request) (*http.Response, error)

func (f r52RoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestPostWebhookSummaryEdgeGuardsR52(t *testing.T) {
	r := NewRoom("R52WHK", hardenR4Quiz("standard"))
	standings := []PlayerState{
		{ID: "internal-id-1", PublicID: "p1", Name: "Alice", Score: 1000, Streak: 1},
	}

	// Blank/whitespace URLs must return early without invoking the transport or panicking.
	r.postWebhookSummary("", r.Code, r.Quiz.Title, standings)
	r.postWebhookSummary("   \t\n  ", r.Code, r.Quiz.Title, standings)

	var called atomic.Int32
	noCallClient := &http.Client{
		Transport: r52RoundTripFunc(func(*http.Request) (*http.Response, error) {
			called.Add(1)
			return nil, nil
		}),
	}
	r.postWebhookSummaryWithClient(noCallClient, "", r.Code, r.Quiz.Title, standings)
	r.postWebhookSummaryWithClient(noCallClient, "   ", r.Code, r.Quiz.Title, standings)
	if got := called.Load(); got != 0 {
		t.Fatalf("expected transport not to be called for blank URLs, got %d calls", got)
	}

	// Surrounding whitespace is trimmed before constructing the request.
	var seenURL atomic.Value
	trimClient := &http.Client{
		Transport: r52RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			seenURL.Store(req.URL.String())
			return &http.Response{
				StatusCode: http.StatusNoContent,
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewReader(nil)),
			}, nil
		}),
	}
	r.postWebhookSummaryWithClient(trimClient, "  https://webhook.example.test/r52  ", r.Code, r.Quiz.Title, standings)
	if got, _ := seenURL.Load().(string); got != "https://webhook.example.test/r52" {
		t.Fatalf("trimmed request URL = %q, want %q", got, "https://webhook.example.test/r52")
	}

	// Nil response and nil response body returned by a custom RoundTripper must not panic.
	nilRespClient := &http.Client{
		Transport: r52RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, nil
		}),
	}
	nilBodyOKClient := &http.Client{
		Transport: r52RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       nil,
			}, nil
		}),
	}
	nilBodyErrClient := &http.Client{
		Transport: r52RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Header:     make(http.Header),
				Body:       nil,
			}, nil
		}),
	}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			switch idx % 3 {
			case 0:
				r.postWebhookSummaryWithClient(nilRespClient, "https://webhook.example.test/nil-resp", r.Code, r.Quiz.Title, standings)
			case 1:
				r.postWebhookSummaryWithClient(nilBodyOKClient, "https://webhook.example.test/nil-body-ok", r.Code, r.Quiz.Title, standings)
			default:
				r.postWebhookSummaryWithClient(nilBodyErrClient, "https://webhook.example.test/nil-body-err", r.Code, r.Quiz.Title, standings)
			}
		}(i)
	}
	wg.Wait()
}
