package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestServerHardenR202OfflineRaceAndEdges(t *testing.T) {
	signer, err := auth.NewSigner("r202-server-secret-key-material-32b")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()

	quiz := sheets.DemoQuiz()
	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	pickerCfg := pickerConfig{}
	origins := allowedOriginPatterns("https://quiz.example.com", "", "")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealth)
	mux.HandleFunc("GET /api/healthz", handleHealth)

	appHandler := buildAppHandler(mux, hub, signer, iap, nil, nil, "https://quiz.example.com", "", origins, "", "", pickerCfg)
	srv := httptest.NewServer(appHandler)
	defer srv.Close()

	hostToken := signer.SignHost(room.Code)
	playerToken := signer.SignPlayer(room.Code, "player-r202")

	var wg sync.WaitGroup
	const workers = 20
	const iterations = 40

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			client := srv.Client()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			for j := 0; j < iterations; j++ {
				// Health request
				reqH, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/healthz", nil)
				reqH.Header.Set("X-Forwarded-Proto", "https")
				if resp, err := client.Do(reqH); err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}

				// Export CSV request with host token
				reqE, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/rooms/"+room.Code+"/export.csv", nil)
				reqE.Header.Set("Authorization", "Bearer "+hostToken)
				reqE.Header.Set("X-Forwarded-Proto", "https")
				if resp, err := client.Do(reqE); err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}

				// Session request with player token
				reqS, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/rooms/"+room.Code+"/session", nil)
				reqS.Header.Set("Authorization", "Bearer "+playerToken)
				reqS.Header.Set("X-Forwarded-Proto", "https")
				if resp, err := client.Do(reqS); err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
			}
		}(i)
	}
	wg.Wait()
}
