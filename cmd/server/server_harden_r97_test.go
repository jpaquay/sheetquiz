package main

import (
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

func TestServerHardenR97LifecycleExportAndShutdownRace(t *testing.T) {
	signer, err := auth.NewSigner("r97-server-secret")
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

	var wg sync.WaitGroup
	const workers = 8
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			client := srv.Client()

			req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/rooms/"+room.Code+"/export.csv", nil)
			req.Header.Set("Authorization", "Bearer "+hostToken)
			req.Header.Set("X-Forwarded-Proto", "https")
			resp, err := client.Do(req)
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}

			reqH, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/healthz", nil)
			reqH.Header.Set("X-Forwarded-Proto", "https")
			respH, errH := client.Do(reqH)
			if errH == nil {
				_, _ = io.Copy(io.Discard, respH.Body)
				_ = respH.Body.Close()
			}
		}(i)
	}
	wg.Wait()

	hub.Close()
}
