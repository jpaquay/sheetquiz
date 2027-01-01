package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/game"
)

func TestSanitizeCSVCellUnicodeAndControlEdgeCases(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"plain", "Alice", "Alice"},
		{"unicode name", "Élodie 日本語", "Élodie 日本語"},
		{"benign leading space", "  Alice", "  Alice"},
		{"vertical tab leading", "\vhello", "'\vhello"},
		{"form feed leading", "\fhello", "'\fhello"},
		{"nbsp formula", "\u00a0=1+1", "'\u00a0=1+1"},
		{"ideographic space formula", "\u3000+CMD", "'\u3000+CMD"},
		{"bom formula", "\ufeff=SUM(A1:A2)", "'\ufeff=SUM(A1:A2)"},
		{"zwsp formula", "\u200b-10", "'\u200b-10"},
		{"mixed cf and space trigger", "\u200b\u00a0\t@evil", "'\u200b\u00a0\t@evil"},
		{"carriage return trigger", "\r=1+1", "'\r=1+1"},
		{"newline trigger", "\n+1", "'\n+1"},
		{"embedded comma and quotes untouched", `Alice, "The Ace"`, `Alice, "The Ace"`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeCSVCell(tc.in); got != tc.want {
				t.Fatalf("sanitizeCSVCell(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestExportCSVConcurrentScoreUpdatesAndEscaping(t *testing.T) {
	srv, signer, hub, room := setupTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Mount handleExportRoomCSV directly for the high-frequency concurrent race loop so
	// test load never trips the production 20/min per-IP export limiter (429), while still
	// exercising the full buildAppHandler route with bounded pre-/post-round checks below.
	directMux := http.NewServeMux()
	directMux.Handle("GET /api/rooms/{code}/export.csv", handleExportRoomCSV(hub, signer))
	directSrv := httptest.NewServer(directMux)
	defer directSrv.Close()

	hostConn := &game.ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 256)}
	if !room.Register(hostConn) {
		t.Fatal("failed to register host")
	}
	var drainWG sync.WaitGroup
	drainWG.Add(1)
	go func() {
		defer drainWG.Done()
		for range hostConn.SendCh {
		}
	}()

	// Join players covering CSV quoting, formula injection, Unicode whitespace/BOM, and plain Unicode.
	rawNames := []string{
		`Alice, "The Ace"`,
		`=SUM(A1:A2)`,
		"\u00a0=1+1",
		"\ufeff+2",
		`Élodie`,
	}
	players := make([]game.PlayerState, len(rawNames))
	for i, name := range rawNames {
		p, err := room.JoinPlayer(ctx, name)
		if err != nil {
			t.Fatalf("JoinPlayer %q: %v", name, err)
		}
		players[i] = p
		pc := &game.ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
		if !room.Register(pc) {
			t.Fatalf("Register %q failed", name)
		}
		drainWG.Add(1)
		go func(ch <-chan []byte) {
			defer drainWG.Done()
			for range ch {
			}
		}(pc.SendCh)
	}

	hostToken := signer.SignHost(room.Code)
	appExportURL := srv.URL + "/api/rooms/" + room.Code + "/export.csv"
	directExportURL := directSrv.URL + "/api/rooms/" + room.Code + "/export.csv"

	var exportErrs atomic.Int32
	fetchAndValidate := func(url string) bool {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			exportErrs.Add(1)
			t.Errorf("NewRequest: %v", err)
			return false
		}
		req.Header.Set("Authorization", "Bearer "+hostToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			exportErrs.Add(1)
			t.Errorf("GET export.csv: %v", err)
			return false
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			exportErrs.Add(1)
			t.Errorf("export status = %d, want 200 (body=%q)", resp.StatusCode, string(body))
			return false
		}
		if ct := resp.Header.Get("Content-Type"); ct != "text/csv; charset=utf-8" {
			exportErrs.Add(1)
			t.Errorf("Content-Type = %q, want text/csv; charset=utf-8", ct)
		}
		if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
			exportErrs.Add(1)
			t.Errorf("Cache-Control = %q, want no-store", cc)
		}
		cd := resp.Header.Get("Content-Disposition")
		if !strings.Contains(cd, "sheetquiz-"+room.Code+"-results.csv") {
			exportErrs.Add(1)
			t.Errorf("unexpected Content-Disposition: %q", cd)
		}

		rows, err := csv.NewReader(bytes.NewReader(body)).ReadAll()
		if err != nil {
			exportErrs.Add(1)
			t.Errorf("csv parse error: %v (raw=%q)", err, string(body))
			return false
		}
		if len(rows) != len(rawNames)+1 {
			exportErrs.Add(1)
			t.Errorf("csv row count = %d, want %d", len(rows), len(rawNames)+1)
			return false
		}
		if strings.Join(rows[0], ",") != "rank,name,score,streak,connected" {
			exportErrs.Add(1)
			t.Errorf("unexpected csv header: %v", rows[0])
		}

		sawQuoted := false
		sawFormula := false
		sawNBSPFormula := false
		sawBOMFormula := false
		sawUnicode := false
		for _, row := range rows[1:] {
			if len(row) != 5 {
				exportErrs.Add(1)
				t.Errorf("expected 5 columns, got %d: %v", len(row), row)
				continue
			}
			if _, err := strconv.Atoi(row[0]); err != nil {
				exportErrs.Add(1)
				t.Errorf("invalid rank %q: %v", row[0], err)
			}
			if _, err := strconv.Atoi(row[2]); err != nil {
				exportErrs.Add(1)
				t.Errorf("invalid score %q: %v", row[2], err)
			}
			if _, err := strconv.Atoi(row[3]); err != nil {
				exportErrs.Add(1)
				t.Errorf("invalid streak %q: %v", row[3], err)
			}
			if _, err := strconv.ParseBool(row[4]); err != nil {
				exportErrs.Add(1)
				t.Errorf("invalid connected flag %q: %v", row[4], err)
			}
			switch row[1] {
			case `Alice, "The Ace"`:
				sawQuoted = true
			case `'=SUM(A1:A2)`:
				sawFormula = true
			case `'=1+1`, "'\u00a0=1+1":
				sawNBSPFormula = true
			case `'+2`, "'\ufeff+2":
				sawBOMFormula = true
			case `Élodie`:
				sawUnicode = true
			}
			for _, badPrefix := range []string{"=", "+", "-", "@", "\t", "\r", "\n", "\u00a0=", "\ufeff+"} {
				if strings.HasPrefix(row[1], badPrefix) {
					exportErrs.Add(1)
					t.Errorf("unneutralized formula cell in export: %q", row[1])
				}
			}
		}
		if !sawQuoted || !sawFormula || !sawNBSPFormula || !sawBOMFormula || !sawUnicode {
			exportErrs.Add(1)
			t.Errorf("missing expected escaped/formula rows (quoted=%v formula=%v nbsp=%v bom=%v unicode=%v rows=%v)", sawQuoted, sawFormula, sawNBSPFormula, sawBOMFormula, sawUnicode, rows)
		}
		return true
	}

	// Pre-round check through the full production middleware stack (1/20 per-IP budget).
	if !fetchAndValidate(appExportURL) {
		t.Fatal("pre-round export through app handler failed")
	}

	// Spawn concurrent CSV exporters racing against live question start, answers, and reveal.
	stopExports := make(chan struct{})
	var exportWG sync.WaitGroup
	var exportCount atomic.Int32

	for w := 0; w < 4; w++ {
		exportWG.Add(1)
		go func() {
			defer exportWG.Done()
			for {
				select {
				case <-stopExports:
					return
				default:
				}
				if !fetchAndValidate(directExportURL) {
					return
				}
				exportCount.Add(1)
			}
		}()
	}

	// Drive a question round while exporters run concurrently.
	room.SendInbound(game.InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if snap, err := room.QuestionSnapshot(ctx, 0); err == nil && snap.Status == game.QuestionActive {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	for i, p := range players {
		choice := 0
		if i%2 == 1 {
			choice = 1
		}
		room.SendInbound(game.InboundMsg{
			PlayerID:      p.ID,
			Type:          "PLAYER_ANSWER",
			QuestionIndex: 0,
			Choice:        choice,
		})
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if snap, err := room.QuestionSnapshot(ctx, 0); err == nil && snap.Revealed {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	close(stopExports)
	exportWG.Wait()

	// Post-reveal check through the full production middleware stack (2/20 per-IP budget).
	if !fetchAndValidate(appExportURL) {
		t.Fatal("post-reveal export through app handler failed")
	}

	if exportErrs.Load() > 0 {
		t.Fatalf("encountered %d CSV export errors under concurrency", exportErrs.Load())
	}
	if exportCount.Load() == 0 {
		t.Fatal("expected at least one successful concurrent CSV export")
	}

	room.Stop()
	drainWG.Wait()
}
