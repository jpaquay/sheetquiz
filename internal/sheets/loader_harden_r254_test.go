package sheets

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestSheetsHardenR254UnicodeMinusFlexibleFloatAndParseRows(t *testing.T) {
	cases := []struct {
		in   string
		want float64
	}{
		{"\u221212,5", -12.5},
		{"\u22121\u202f234,50", -1234.5},
		{"\u22121,234.5", -1234.5},
		{"1e\u22123", 0.001},
		{"\u22120,0", 0},
	}
	for _, tc := range cases {
		got, err := ParseFlexibleFloat(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseFlexibleFloat(%q) = (%v, %v), want (%v, nil)", tc.in, got, err, tc.want)
		}
	}

	for _, bad := range []string{"\u2212", "1\u22122", "\u2212\u22121", "\u2212\u202f", "1e999"} {
		if got, err := ParseFlexibleFloat(bad); err == nil {
			t.Errorf("ParseFlexibleFloat(%q) = %v, want error", bad, got)
		}
	}

	// ParseRows accepts Unicode minus in number correct_answer and normalizes -0.0 tolerance.
	meta := [][]string{{"title", "lang"}, {"R254 Quiz", "fr"}}
	questions := [][]string{
		{"question", "type", "correct_answer", "tolerance", "points_multiplier"},
		{"Temperature?", "number", "\u221212,5|\u221210", "\u22120,0", "1,5"},
	}
	spec, err := ParseRows("sheet-r254", meta, questions)
	if err != nil {
		t.Fatalf("ParseRows Unicode minus number question failed: %v", err)
	}
	if len(spec.Questions) != 1 || spec.Questions[0].Type != QuestionTypeNumber {
		t.Fatalf("unexpected questions: %+v", spec.Questions)
	}
	if spec.Questions[0].Tolerance != 0 || spec.Questions[0].PointsMultiplier != 1.5 {
		t.Fatalf("unexpected tolerance/multiplier: %+v", spec.Questions[0])
	}

	// Negative Unicode minus must still be rejected for tolerance and points_multiplier.
	badTol := [][]string{
		{"question", "type", "correct_answer", "tolerance"},
		{"Bad tol?", "number", "5", "\u22120.5"},
	}
	if _, err := ParseRows("sheet-r254", meta, badTol); err == nil || !strings.Contains(err.Error(), "invalid tolerance") {
		t.Fatalf("badTol err = %v, want invalid tolerance", err)
	}
	badMult := [][]string{
		{"question", "type", "correct_answer", "points_multiplier"},
		{"Bad mult?", "number", "5", "\u22122"},
	}
	if _, err := ParseRows("sheet-r254", meta, badMult); err == nil || !strings.Contains(err.Error(), "invalid points_multiplier") {
		t.Fatalf("badMult err = %v, want invalid points_multiplier", err)
	}
}

func TestSheetsHardenR254OAuthTabResolutionBoundsAndErrorEdges(t *testing.T) {
	t.Run("missing Meta uses trimmed title and escapes single quotes in tab name", func(t *testing.T) {
		var sawRange string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get("Authorization"); got != "Bearer dummy-token-r254" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if strings.Contains(r.URL.Path, "values:batchGet") {
				sawRange = r.URL.Query().Get("ranges")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"valueRanges": []map[string]any{
						{
							"values": [][]any{
								{"question", "option_a", "option_b", "correct_option"},
								{"Pick A?", "Alpha", "Beta", "A"},
							},
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"properties": map[string]any{"title": "  Quoted Tab Quiz  "},
				"sheets": []map[string]any{
					{"properties": map[string]any{"title": "Q's & A's"}},
				},
			})
		}))
		defer srv.Close()

		spec, err := resolveOAuthTabsAndFetch(nil, srv.Client(), srv.URL, "sheet-r254", "dummy-token-r254")
		if err != nil {
			t.Fatalf("resolveOAuthTabsAndFetch: %v", err)
		}
		if spec.Title != "Quoted Tab Quiz" {
			t.Fatalf("spec.Title = %q, want %q", spec.Title, "Quoted Tab Quiz")
		}
		if sawRange != "'Q''s & A''s'" {
			t.Fatalf("batchGet range = %q, want escaped tab range", sawRange)
		}
	})

	t.Run("error statuses and missing valueRanges", func(t *testing.T) {
		cases := []struct {
			name        string
			metaStatus  int
			batchStatus int
			batchBody   string
			wantErr     error
			wantSubstr  string
		}{
			{"meta 401", http.StatusUnauthorized, 0, "", ErrOAuthTokenExpired, ""},
			{"meta 403", http.StatusForbidden, 0, "", ErrSheetForbidden, ""},
			{"meta 500", http.StatusInternalServerError, 0, "", nil, "rejected request"},
			{"batch 401", http.StatusOK, http.StatusUnauthorized, "", ErrOAuthTokenExpired, ""},
			{"batch 403", http.StatusOK, http.StatusForbidden, "", ErrSheetForbidden, ""},
			{"batch 502", http.StatusOK, http.StatusBadGateway, "", nil, "status 502"},
			{"batch missing ranges", http.StatusOK, http.StatusOK, `{"valueRanges":[]}`, nil, "missing Questions range"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.Contains(r.URL.Path, "values:batchGet") {
						w.WriteHeader(tc.batchStatus)
						if tc.batchBody != "" {
							_, _ = w.Write([]byte(tc.batchBody))
						}
						return
					}
					w.WriteHeader(tc.metaStatus)
					if tc.metaStatus == http.StatusOK {
						_ = json.NewEncoder(w).Encode(map[string]any{
							"properties": map[string]any{"title": "T"},
							"sheets":     []map[string]any{{"properties": map[string]any{"title": "Questions"}}},
						})
					}
				}))
				defer srv.Close()

				_, err := resolveOAuthTabsAndFetch(context.Background(), srv.Client(), srv.URL, "sheet-r254", "dummy-token-r254")
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if tc.wantSubstr != "" && !strings.Contains(err.Error(), tc.wantSubstr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantSubstr)
				}
			})
		}
	})

	t.Run("matrix bounds and anyMatrixToStringsBounded", func(t *testing.T) {
		if err := checkMatrixBounds([][]string{{"a"}, {"b"}}, 1, 5); !errors.Is(err, ErrTooManyCSVRows) {
			t.Fatalf("row bound err = %v, want ErrTooManyCSVRows", err)
		}
		if err := checkMatrixBounds([][]string{{"a", "b", "c"}}, 5, 2); !errors.Is(err, ErrTooManyCSVColumns) {
			t.Fatalf("col bound err = %v, want ErrTooManyCSVColumns", err)
		}
		rows, err := anyMatrixToStringsBounded([][]any{{nil, true, float64(42), "ok"}}, 64)
		if err != nil {
			t.Fatalf("anyMatrixToStringsBounded: %v", err)
		}
		if got := strings.Join(rows[0], "|"); got != "|true|42|ok" {
			t.Fatalf("got %q, want |true|42|ok", got)
		}
		if _, err := anyMatrixToStringsBounded([][]any{{"abcdefghij"}}, 5); err == nil {
			t.Fatal("expected row byte limit error")
		}
	})
}

func TestSheetsHardenR254ConcurrentParseAndFetchRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "values:batchGet") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"valueRanges": []map[string]any{
					{"values": [][]any{{"question", "type", "correct_answer"}, {"Neg?", "number", "\u22127,5"}}},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"properties": map[string]any{"title": "Race Quiz"},
			"sheets":     []map[string]any{{"properties": map[string]any{"title": "Questions"}}},
		})
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 15; j++ {
				if v, err := ParseFlexibleFloat("\u22121\u202f000,5"); err != nil || v != -1000.5 {
					t.Errorf("g%d ParseFlexibleFloat: (%v, %v)", id, v, err)
				}
				if _, err := resolveOAuthTabsAndFetch(context.Background(), srv.Client(), srv.URL, "sheet-"+strconv.Itoa(id), "dummy-token-r254"); err != nil {
					t.Errorf("g%d resolveOAuthTabsAndFetch: %v", id, err)
				}
				if _, err := NormalizeQuizLang("fr"); err != nil {
					t.Errorf("g%d NormalizeQuizLang: %v", id, err)
				}
				_ = NormalizeImageURL("https://images.example.test/pic.png")
			}
		}(i)
	}
	wg.Wait()
}
