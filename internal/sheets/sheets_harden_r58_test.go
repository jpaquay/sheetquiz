package sheets

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestSheetsHardenR58Edges(t *testing.T) {
	if _, err := NormalizeQuizLang("français"); err != nil {
		t.Fatalf("NormalizeQuizLang failed: %v", err)
	}
	if _, err := parsePracticeFlag("oui"); err != nil {
		t.Fatalf("parsePracticeFlag failed: %v", err)
	}
	if !isAllowedSheetsHost("docs.google.com") {
		t.Fatal("isAllowedSheetsHost failed")
	}
	if id, err := ExtractSheetID("1a2b3c4d5e6f7g8h9i0j-r58"); err != nil || id != "1a2b3c4d5e6f7g8h9i0j-r58" {
		t.Fatalf("ExtractSheetID failed: %v", err)
	}

	metaCSV := "title,default_time_sec,scoring_mode\nTest Quiz R58,15,speed"
	qCSV := "question,correct_option,option_a,option_b\nWhat is 2+2?,B,3,4"
	spec, err := ParseCSV("sheet-r58", bytes.NewReader([]byte(metaCSV)), bytes.NewReader([]byte(qCSV)))
	if err != nil {
		t.Fatalf("ParseCSV failed: %v", err)
	}
	if spec.Title != "Test Quiz R58" {
		t.Fatalf("ParseCSV title = %q", spec.Title)
	}

	if f, err := ParseFlexibleFloat("1.234,56"); err != nil || f != 1234.56 {
		t.Fatalf("ParseFlexibleFloat = (%v, %v)", f, err)
	}

	demo := DemoQuizForLang("fr")
	if demo.Lang != "fr" {
		t.Fatal("DemoQuizForLang fr failed")
	}

	withPrac := WithPracticeQuestions(demo, 2, "fr")
	if len(withPrac.Questions) <= len(demo.Questions) {
		t.Fatal("WithPracticeQuestions did not add practice questions")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("question,correct_option,option_a,option_b\nQ1?,A,OptA,OptB"))
	}))
	defer srv.Close()

	_, _ = LoadFromURLWithBase(context.Background(), "1a2b3c4d5e6f7g8h9i0j-r58", srv.URL)
}

func TestSheetsHardenR58ConcurrencyRace(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 10; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				_, _ = NormalizeQuizLang("en")
				_, _ = parsePracticeFlag("false")
				_ = isAllowedSheetsHost("sheets.google.com")
				_, _ = ExtractSheetID("1a2b3c4d5e6f7g8h9i0j-r58")
				_, _ = ParseFlexibleFloat("1,000.50")
				_ = DemoQuiz()
			}
		}()
	}
	wg.Wait()
}
