package sheets

import (
	"net"
	"strings"
	"sync"
	"testing"
)

func TestSheetsEdgesR39AdvancedParsingSanitizationAndRace(t *testing.T) {
	t.Run("concurrent_parse_and_helpers", func(t *testing.T) {
		var wg sync.WaitGroup
		for i := 0; i < 50; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				val, err := ParseFlexibleFloat("  1,234.56  ")
				if err != nil || val != 1234.56 {
					t.Errorf("ParseFlexibleFloat failed: val=%v err=%v", val, err)
				}

				validID := strings.Repeat("B", 25)
				url := "https://docs.google.com/spreadsheets/d/" + validID + "/edit"
				id, err := ExtractSheetID(url)
				if err != nil || id != validID {
					t.Errorf("ExtractSheetID failed: id=%v err=%v", id, err)
				}

				imgURL := NormalizeImageURL("https://lh3.googleusercontent.com/a/bcdef?s=100")
				if imgURL == "" {
					t.Error("NormalizeImageURL returned empty")
				}

				san := sanitizeSheetText("Hello \n\r\tWorld! " + strings.Repeat("abc ", idx%10))
				if san == "" {
					t.Error("sanitizeSheetText returned empty")
				}

				ip := net.ParseIP("8.8.8.8")
				if IsBlockedIP(ip) {
					t.Error("8.8.8.8 should not be blocked")
				}

				loopbackIP := net.ParseIP("127.0.0.1")
				if !IsBlockedIP(loopbackIP) {
					t.Error("127.0.0.1 should be blocked")
				}
			}(i)
		}
		wg.Wait()
	})

	t.Run("practice_questions_and_demo", func(t *testing.T) {
		dq := DemoQuizForLang("en")
		if dq == nil || len(dq.Questions) == 0 {
			t.Fatal("DemoQuizForLang failed")
		}
		withPractice := WithPracticeQuestions(dq, 3, "en")
		if withPractice == nil {
			t.Error("WithPracticeQuestions returned nil")
		}
	})
}
