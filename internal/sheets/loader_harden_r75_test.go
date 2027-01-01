package sheets

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestSheetsHardenR75NormalizeQuizLangAndPracticeFlag(t *testing.T) {
	langCases := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"empty", "", "", false},
		{"whitespace_only", "  \t\n ", "", false},
		{"fr_exact", "fr", "fr", false},
		{"fr_upper_padded", "  FR  ", "fr", false},
		{"fr_bcp47_dash", "fr-CA", "fr", false},
		{"fr_locale_underscore", "fr_BE", "fr", false},
		{"fr_word_french", "French", "fr", false},
		{"fr_word_accented", "français", "fr", false},
		{"fr_word_ascii", "francais", "fr", false},
		{"en_exact", "en", "en", false},
		{"en_upper_padded", "  EN  ", "en", false},
		{"en_bcp47_dash", "en-GB", "en", false},
		{"en_locale_underscore", "en_US", "en", false},
		{"en_word_english", "english", "en", false},
		{"en_word_anglais", "ANGLAIS", "en", false},
		{"invalid_de", "de", "", true},
		{"invalid_frx", "frx", "", true},
		{"invalid_enx", "enx", "", true},
		{"invalid_fra", "fra", "", true},
		{"invalid_eng", "eng", "", true},
		{"invalid_nfd_francais", "franc\u0327ais", "", true},
		{"invalid_long_truncated", strings.Repeat("x", maxErrValueRunes+10), "", true},
	}

	for _, tc := range langCases {
		t.Run("lang_"+tc.name, func(t *testing.T) {
			got, err := NormalizeQuizLang(tc.in)
			if (err != nil) != tc.wantErr {
				t.Fatalf("NormalizeQuizLang(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("NormalizeQuizLang(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if tc.wantErr && len(tc.in) > maxErrValueRunes && !strings.Contains(err.Error(), "…") {
				t.Fatalf("expected truncated error value with ellipsis, got %q", err.Error())
			}
		})
	}

	practiceCases := []struct {
		name    string
		in      string
		want    bool
		wantErr bool
	}{
		{"empty", "", false, false},
		{"false", "false", false, false},
		{"zero", "0", false, false},
		{"no", "NO", false, false},
		{"non", " non ", false, false},
		{"n", "n", false, false},
		{"faux", "Faux", false, false},
		{"onwaar", "ONWAAR", false, false},
		{"nee", "nee", false, false},
		{"true", "true", true, false},
		{"one", "1", true, false},
		{"yes", "YES", true, false},
		{"oui", " oui ", true, false},
		{"y", "y", true, false},
		{"o", "o", true, false},
		{"vrai", "Vrai", true, false},
		{"waar", "WAAR", true, false},
		{"ja", "ja", true, false},
		{"invalid_maybe", "maybe", false, true},
		{"invalid_two", "2", false, true},
		{"invalid_neg_one", "-1", false, true},
		{"invalid_truee", "truee", false, true},
		{"invalid_long_truncated", strings.Repeat("y", maxErrValueRunes+10), false, true},
	}

	for _, tc := range practiceCases {
		t.Run("practice_"+tc.name, func(t *testing.T) {
			got, err := parsePracticeFlag(tc.in)
			if (err != nil) != tc.wantErr {
				t.Fatalf("parsePracticeFlag(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("parsePracticeFlag(%q) = %v, want %v", tc.in, got, tc.want)
			}
			if tc.wantErr && len(tc.in) > maxErrValueRunes && !strings.Contains(err.Error(), "…") {
				t.Fatalf("expected truncated error value with ellipsis, got %q", err.Error())
			}
		})
	}
}

func TestSheetsHardenR75AllowedHostAndExtractSheetID(t *testing.T) {
	hostCases := []struct {
		name string
		host string
		want bool
	}{
		{"docs_google", "docs.google.com", true},
		{"docs_google_upper_fqdn", "  DOCS.GOOGLE.COM.  ", true},
		{"sheets_google", "sheets.google.com", true},
		{"sheets_google_fqdn", "sheets.google.com.", true},
		{"double_trailing_dot", "docs.google.com..", false},
		{"subdomain_spoof", "evil.docs.google.com", false},
		{"suffix_spoof", "docs.google.com.example.test", false},
		{"googleapis_rejected", "sheets.googleapis.com", false},
		{"empty", "", false},
	}
	for _, tc := range hostCases {
		t.Run("host_"+tc.name, func(t *testing.T) {
			if got := isAllowedSheetsHost(tc.host); got != tc.want {
				t.Fatalf("isAllowedSheetsHost(%q) = %v, want %v", tc.host, got, tc.want)
			}
		})
	}

	valid20 := strings.Repeat("a", 20)
	valid128 := strings.Repeat("B", maxSheetIDLen)
	tooShort19 := strings.Repeat("a", 19)
	tooLong129 := strings.Repeat("C", maxSheetIDLen+1)

	idCases := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"raw_min_20", valid20, valid20, false},
		{"raw_max_128", valid128, valid128, false},
		{"raw_short_19", tooShort19, "", true},
		{"raw_long_129", tooLong129, "", true},
		{"raw_padded_exceeds_max_url_len", strings.Repeat(" ", MaxURLLength-5) + valid20, "", true},
		{"url_multi_account_u0", "https://docs.google.com/spreadsheets/u/0/d/abcDEF_123-xyz456/edit", "abcDEF_123-xyz456", false},
		{"url_multi_account_u12", "https://sheets.google.com/spreadsheets/u/12/d/abcDEF_123-xyz456", "abcDEF_123-xyz456", false},
		{"url_explicit_443_upper_fqdn", "HTTPS://DOCS.GOOGLE.COM.:443/spreadsheets/d/abcDEF_123-xyz456/edit#gid=0", "abcDEF_123-xyz456", false},
		{"url_id_max_128", "https://docs.google.com/spreadsheets/d/" + valid128 + "/edit", valid128, false},
		{"url_id_long_129", "https://docs.google.com/spreadsheets/d/" + tooLong129 + "/edit", "", true},
		{"url_port_8443_rejected", "https://docs.google.com:8443/spreadsheets/d/" + valid20 + "/edit", "", true},
		{"url_port_80_rejected", "https://docs.google.com:80/spreadsheets/d/" + valid20 + "/edit", "", true},
		{"url_http_rejected", "http://docs.google.com/spreadsheets/d/" + valid20 + "/edit", "", true},
		{"url_userinfo_rejected", "https://user@docs.google.com/spreadsheets/d/" + valid20 + "/edit", "", true},
		{"url_non_numeric_account_rejected", "https://docs.google.com/spreadsheets/u/abc/d/" + valid20 + "/edit", "", true},
		{"url_empty_id_rejected", "https://docs.google.com/spreadsheets/d//edit", "", true},
		{"url_wrong_host_rejected", "https://example.test/spreadsheets/d/" + valid20 + "/edit", "", true},
		{"url_control_char_rejected", "https://docs.google.com/spreadsheets/d/" + valid20 + "\n/edit", "", true},
		{"url_format_char_rejected", "https://docs.google.com/spreadsheets/d/" + valid20 + "\u200b/edit", "", true},
		{"url_total_len_over_max", "https://docs.google.com/spreadsheets/d/" + valid20 + "/edit?q=" + strings.Repeat("a", MaxURLLength), "", true},
	}
	for _, tc := range idCases {
		t.Run("extract_"+tc.name, func(t *testing.T) {
			got, err := ExtractSheetID(tc.in)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ExtractSheetID(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("ExtractSheetID(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSheetsHardenR75LoadFromURLOfflineBoundaries(t *testing.T) {
	const testSheetID = "1TestSheet_ID-0123456789"
	const metaCSV = "title,default_time_sec,scoring_mode,lang\nSample Quiz,25,standard,fr\n"
	const qCSV = "question,option_a,option_b,correct_option,practice\nPrompt 1,A,B,B,oui\n"

	t.Run("LoadFromURL_rejects_invalid_offline", func(t *testing.T) {
		if _, err := LoadFromURL(context.Background(), "http://docs.google.com/spreadsheets/d/"+testSheetID+"/edit"); err == nil {
			t.Fatal("expected error for non-HTTPS URL")
		}
		if _, err := LoadFromURL(context.Background(), "short-id"); err == nil {
			t.Fatal("expected error for invalid raw ID")
		}
	})

	cases := []struct {
		name           string
		useNilCtx      bool
		cancelCtx      bool
		trailingSlash  bool
		metaStatus     int
		metaCT         string
		metaBody       string
		qStatus        int
		qCT            string
		qBody          string
		wantErr        bool
		wantErrIs      error
		wantErrContain string
	}{
		{
			name:          "happy_path_with_trailing_slash",
			trailingSlash: true,
			metaStatus:    http.StatusOK,
			metaCT:        "text/csv",
			metaBody:      metaCSV,
			qStatus:       http.StatusOK,
			qCT:           "text/csv",
			qBody:         qCSV,
		},
		{
			name:       "happy_path_nil_context",
			useNilCtx:  true,
			metaStatus: http.StatusOK,
			metaCT:     "text/csv",
			metaBody:   metaCSV,
			qStatus:    http.StatusOK,
			qCT:        "text/csv",
			qBody:      qCSV,
		},
		{
			name:           "meta_non_200",
			metaStatus:     http.StatusForbidden,
			metaBody:       "denied",
			qStatus:        http.StatusOK,
			qBody:          qCSV,
			wantErr:        true,
			wantErrContain: "fetch Meta tab",
		},
		{
			name:           "questions_non_200",
			metaStatus:     http.StatusOK,
			metaBody:       metaCSV,
			qStatus:        http.StatusNotFound,
			qBody:          "missing",
			wantErr:        true,
			wantErrContain: "fetch Questions tab",
		},
		{
			name:       "meta_html_content_type_auth_gate",
			metaStatus: http.StatusOK,
			metaCT:     "text/html; charset=utf-8",
			metaBody:   "sign in",
			qStatus:    http.StatusOK,
			qBody:      qCSV,
			wantErr:    true,
			wantErrIs:  ErrPublicSheetAuthGate,
		},
		{
			name:       "questions_bom_doctype_html_auth_gate",
			metaStatus: http.StatusOK,
			metaCT:     "text/csv",
			metaBody:   metaCSV,
			qStatus:    http.StatusOK,
			qCT:        "text/plain",
			qBody:      "\xef\xbb\xbf  \n\xef\xbb\xbf<!DOCTYPE HTML><html><body>login</body></html>",
			wantErr:    true,
			wantErrIs:  ErrPublicSheetAuthGate,
		},
		{
			name:       "meta_html_tag_auth_gate",
			metaStatus: http.StatusOK,
			metaCT:     "application/octet-stream",
			metaBody:   "   <html><body>gate</body></html>",
			qStatus:    http.StatusOK,
			qBody:      qCSV,
			wantErr:    true,
			wantErrIs:  ErrPublicSheetAuthGate,
		},
		{
			name:       "meta_exceeds_max_csv_bytes",
			metaStatus: http.StatusOK,
			metaCT:     "text/csv",
			metaBody:   strings.Repeat("a", MaxCSVBytes+1),
			qStatus:    http.StatusOK,
			qBody:      qCSV,
			wantErr:    true,
			wantErrIs:  ErrCSVTooLarge,
		},
		{
			name:       "questions_exceeds_max_csv_bytes",
			metaStatus: http.StatusOK,
			metaCT:     "text/csv",
			metaBody:   metaCSV,
			qStatus:    http.StatusOK,
			qCT:        "text/csv",
			qBody:      strings.Repeat("b", MaxCSVBytes+1),
			wantErr:    true,
			wantErrIs:  ErrCSVTooLarge,
		},
		{
			name:           "cancelled_context",
			cancelCtx:      true,
			metaStatus:     http.StatusOK,
			metaBody:       metaCSV,
			qStatus:        http.StatusOK,
			qBody:          qCSV,
			wantErr:        true,
			wantErrContain: "canceled",
		},
		{
			name:           "malformed_questions_csv",
			metaStatus:     http.StatusOK,
			metaCT:         "text/csv",
			metaBody:       metaCSV,
			qStatus:        http.StatusOK,
			qCT:            "text/csv",
			qBody:          "question,correct_option\n\"unterminated,A\n",
			wantErr:        true,
			wantErrContain: "parse Questions CSV",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var seenUA []string
			var seenPaths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seenUA = append(seenUA, r.Header.Get("User-Agent"))
				seenPaths = append(seenPaths, r.URL.RequestURI())
				mu.Unlock()

				sheet := r.URL.Query().Get("sheet")
				if sheet == "Meta" {
					if tc.metaCT != "" {
						w.Header().Set("Content-Type", tc.metaCT)
					}
					w.WriteHeader(tc.metaStatus)
					_, _ = w.Write([]byte(tc.metaBody))
					return
				}
				if tc.qCT != "" {
					w.Header().Set("Content-Type", tc.qCT)
				}
				w.WriteHeader(tc.qStatus)
				_, _ = w.Write([]byte(tc.qBody))
			}))
			defer srv.Close()

			base := srv.URL
			if tc.trailingSlash {
				base += "/"
			}
			var ctx context.Context
			if !tc.useNilCtx {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(context.Background())
				if tc.cancelCtx {
					cancel()
				} else {
					defer cancel()
				}
			}

			spec, err := LoadFromURLWithBase(ctx, testSheetID, base)
			if (err != nil) != tc.wantErr {
				t.Fatalf("LoadFromURLWithBase err=%v, wantErr=%v", err, tc.wantErr)
			}
			if tc.wantErr {
				if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
					t.Fatalf("err=%v, want errors.Is(_, %v)", err, tc.wantErrIs)
				}
				if tc.wantErrContain != "" && !strings.Contains(err.Error(), tc.wantErrContain) {
					t.Fatalf("err=%q does not contain %q", err.Error(), tc.wantErrContain)
				}
				return
			}
			if spec.SheetID != testSheetID || spec.Lang != "fr" || spec.ScoringMode != "standard" || spec.DefaultTimeSec != 25 {
				t.Fatalf("unexpected spec: %+v", spec)
			}
			if len(spec.Questions) != 1 || !spec.Questions[0].Practice || spec.Questions[0].CorrectIndex != 1 {
				t.Fatalf("unexpected questions: %+v", spec.Questions)
			}
			wantMeta := fmt.Sprintf("/spreadsheets/d/%s/gviz/tq?tqx=out:csv&sheet=Meta", testSheetID)
			wantQ := fmt.Sprintf("/spreadsheets/d/%s/gviz/tq?tqx=out:csv&sheet=Questions", testSheetID)
			if len(seenPaths) != 2 || seenPaths[0] != wantMeta || seenPaths[1] != wantQ {
				t.Fatalf("unexpected request paths: %v", seenPaths)
			}
			for _, ua := range seenUA {
				if ua != "SheetQuiz/1.0" {
					t.Fatalf("User-Agent = %q, want SheetQuiz/1.0", ua)
				}
			}
		})
	}
}

func TestSheetsHardenR75ConcurrentRace(t *testing.T) {
	const testSheetID = "1RaceSheet_ID-0123456789"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		if r.URL.Query().Get("sheet") == "Meta" {
			_, _ = w.Write([]byte("title,lang\nRace Quiz,en\n"))
			return
		}
		_, _ = w.Write([]byte("question,option_a,option_b,correct_option\nQ?,X,Y,A\n"))
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 8 {
				if lang, err := NormalizeQuizLang("fr-CA"); err != nil || lang != "fr" {
					t.Errorf("NormalizeQuizLang got (%q, %v)", lang, err)
				}
				if ok, err := parsePracticeFlag("vrai"); err != nil || !ok {
					t.Errorf("parsePracticeFlag got (%v, %v)", ok, err)
				}
				if !isAllowedSheetsHost("DOCS.GOOGLE.COM.") {
					t.Errorf("isAllowedSheetsHost returned false")
				}
				if id, err := ExtractSheetID("https://docs.google.com/spreadsheets/u/1/d/" + testSheetID + "/edit"); err != nil || id != testSheetID {
					t.Errorf("ExtractSheetID got (%q, %v)", id, err)
				}
				if spec, err := LoadFromURLWithBase(context.Background(), testSheetID, srv.URL); err != nil || len(spec.Questions) != 1 {
					t.Errorf("LoadFromURLWithBase got (%+v, %v)", spec, err)
				}
			}
		}()
	}
	wg.Wait()
}
