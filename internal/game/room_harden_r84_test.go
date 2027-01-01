package game

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestRoomHardenR84NicknameAndPlayerHelpers(t *testing.T) {
	if got := sanitizeNickname("  Alpha 123  "); got != "Alpha 123" {
		t.Fatalf("sanitizeNickname = %q, want %q", got, "Alpha 123")
	}
	if got := sanitizeNickname(""); got != "" {
		t.Fatalf("sanitizeNickname empty = %q, want %q", got, "")
	}

	if got := normalizeNicknameKey("  ALPHA  "); got != "alpha" {
		t.Fatalf("normalizeNicknameKey = %q, want %q", got, "alpha")
	}

	p1 := PlayerState{ID: "p1", Name: "UserA", Score: 100, Connected: false}
	p2 := PlayerState{ID: "p2", Name: "UserA", Score: 200, Connected: true}

	if !isBetterOfflineReclaim(&p2, &p1) {
		t.Fatal("p2 is connected, should be better reclaim candidate than p1")
	}

	cloned := clonePlayerState(&p1)
	if cloned.ID != p1.ID || cloned.Score != p1.Score {
		t.Fatal("clonePlayerState failed copy")
	}

	if got := clampAnswerText("   hello world   "); got != "hello world" {
		t.Fatalf("clampAnswerText = %q", got)
	}
}

func TestRoomHardenR84WebhookSummary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	quiz := &sheets.QuizSpec{
		SheetID:   "sheet-r84",
		Title:     "Webhook Quiz R84",
		Questions: []sheets.QuestionSpec{{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q", Options: []string{"A", "B"}, TimeSec: 10}},
	}
	r := NewRoom("R84RM1", quiz)

	standings := []PlayerState{
		{ID: "p1", Name: "Contestant1", Score: 1500},
		{ID: "p2", Name: "Contestant2", Score: 1200},
	}

	// Should not panic or error
	r.postWebhookSummaryWithClient(srv.Client(), srv.URL, "R84RM1", "Webhook Quiz R84", standings)
}
