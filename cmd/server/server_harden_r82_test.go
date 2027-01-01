package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestServerHardenR82ConcurrencyAndRateLimiterEdgeCases(t *testing.T) {
	signer, err := auth.NewSigner("test-session-secret-r82-0123456789abcdef")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()

	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	limit := int32(32)
	tracker := &wsConnTracker{limit: &limit}
	mux := http.NewServeMux()
	mux.Handle("GET /ws", handleWS(hub, signer, nil, tracker))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")
	hostTok := signer.SignHost(room.Code)

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			client := dialWSTestClient(t, ctx, wsBase+"/ws?room="+url.QueryEscape(room.Code)+"&token="+url.QueryEscape(hostTok), nil)
			if client != nil {
				time.Sleep(10 * time.Millisecond)
				client.close()
			}
		}()
	}
	wg.Wait()
	waitWSActiveZero(t, tracker, 3*time.Second)
}

func TestServerHardenR82ConfigAndPickerHelpers(t *testing.T) {
	if parseGAMeasurementID("  G-1234567890  ") != "G-1234567890" {
		t.Fatal("parseGAMeasurementID failed")
	}
	if parseGAMeasurementID("invalid-id") != "" {
		t.Fatal("parseGAMeasurementID should reject invalid ID")
	}

	if parseGACookieDomain("  example.invalid  ") != "example.invalid" {
		t.Fatal("parseGACookieDomain failed")
	}
	if parseGACookieDomain("http://example.invalid") != "" {
		t.Fatal("parseGACookieDomain should reject URL scheme")
	}
}
