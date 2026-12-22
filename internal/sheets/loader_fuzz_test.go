package sheets

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"unicode/utf8"
)

func FuzzParseCSV(f *testing.F) {
	validMeta := "title,default_time_sec,scoring_mode,webhook_url\nFuzz Quiz,20,speed,https://example.com/hook\n"
	validMCQ := "question,option_a,option_b,option_c,option_d,correct_option,time_sec,explanation\n" +
		"\"What is 2+2?\",3,4,5,6,B,15,\"Basic math\"\n"
	validOpen := "type,question,correct_answer,tolerance,points_multiplier\n" +
		"text,\"Capital of France?\",Paris|Ville Lumière,,1.5\n" +
		"number,\"Pi approx\",3.14,0.02,2\n"
	formulaCSV := "question,option_a,option_b,correct_option\n" +
		"\"=CMD|' /C calc'!A0\",\"+1+1\",\"-2+3\",A\n" +
		"\"@SUM(A1:A10)\",\"=HYPERLINK(\"\"https://evil.test\"\")\",\"Normal\",B\n"
	malformedQuotes := "question,option_a,option_b,correct_option\n\"unterminated quote,A,B,A\n"
	unicodeAndBOM := "\ufeffquestion,option_a,option_b,correct_option\n\"🎯 Éléphant 日本語\",\"Oui ✅\",\"Non ❌\",A\n"

	f.Add([]byte(validMeta), []byte(validMCQ))
	f.Add([]byte(""), []byte(validOpen))
	f.Add([]byte(validMeta), []byte(formulaCSV))
	f.Add([]byte(validMeta), []byte(malformedQuotes))
	f.Add([]byte("\ufefftitle\n\"Café ☕\""), []byte(unicodeAndBOM))
	f.Add([]byte("title\n"+strings.Repeat("A", MaxTitleRunes+50)), []byte(validMCQ))
	f.Add([]byte("title,webhook_url\nTest,http://169.254.169.254/latest/meta-data/"), []byte(validMCQ))
	f.Add([]byte{}, []byte{})

	f.Fuzz(func(t *testing.T, metaBytes, qBytes []byte) {
		spec, err := ParseCSV("fuzz-id", bytes.NewReader(metaBytes), bytes.NewReader(qBytes))
		if err != nil {
			return
		}
		if spec == nil {
			t.Fatalf("ParseCSV returned nil spec with nil error")
		}
		if len(spec.Questions) == 0 || len(spec.Questions) > MaxQuestions {
			t.Fatalf("question count %d out of bounds [1..%d]", len(spec.Questions), MaxQuestions)
		}
		if utf8.RuneCountInString(spec.Title) > MaxTitleRunes {
			t.Fatalf("title exceeded MaxTitleRunes: %d", utf8.RuneCountInString(spec.Title))
		}
		if spec.DefaultTimeSec < 5 || spec.DefaultTimeSec > 300 {
			t.Fatalf("DefaultTimeSec %d out of bounds [5..300]", spec.DefaultTimeSec)
		}
		if spec.ScoringMode != "speed" && spec.ScoringMode != "standard" {
			t.Fatalf("invalid ScoringMode %q", spec.ScoringMode)
		}
		if spec.WebhookURL != "" {
			if err := validateHTTPSURL(spec.WebhookURL, true); err != nil {
				t.Fatalf("WebhookURL %q bypassed HTTPS/SSRF validation: %v", spec.WebhookURL, err)
			}
		}

		for idx, q := range spec.Questions {
			if q.Index != idx {
				t.Fatalf("question %d has mismatched Index %d", idx, q.Index)
			}
			if utf8.RuneCountInString(q.Prompt) == 0 || utf8.RuneCountInString(q.Prompt) > MaxPromptRunes {
				t.Fatalf("q[%d] prompt length %d out of bounds", idx, utf8.RuneCountInString(q.Prompt))
			}
			if utf8.RuneCountInString(q.Explanation) > MaxExplanationRunes {
				t.Fatalf("q[%d] explanation exceeded limit: %d", idx, utf8.RuneCountInString(q.Explanation))
			}
			if utf8.RuneCountInString(q.ImageAlt) > MaxImageAltRunes {
				t.Fatalf("q[%d] image_alt exceeded limit: %d", idx, utf8.RuneCountInString(q.ImageAlt))
			}
			if q.TimeSec < 5 || q.TimeSec > 300 {
				t.Fatalf("q[%d] TimeSec %d out of bounds", idx, q.TimeSec)
			}
			if q.ImageURL != "" {
				if err := validateHTTPSURL(q.ImageURL, true); err != nil {
					t.Fatalf("q[%d] ImageURL %q bypassed HTTPS/SSRF validation: %v", idx, q.ImageURL, err)
				}
			}
			if q.PointsMultiplier < 0 || q.PointsMultiplier > 10 || math.IsNaN(q.PointsMultiplier) || math.IsInf(q.PointsMultiplier, 0) {
				t.Fatalf("q[%d] invalid PointsMultiplier %v", idx, q.PointsMultiplier)
			}

			switch q.Type {
			case QuestionTypeMCQ:
				if len(q.Options) < 2 || len(q.Options) > 4 {
					t.Fatalf("q[%d] MCQ options count %d out of bounds", idx, len(q.Options))
				}
				if q.CorrectIndex < 0 || q.CorrectIndex >= len(q.Options) {
					t.Fatalf("q[%d] MCQ CorrectIndex %d out of bounds for %d options", idx, q.CorrectIndex, len(q.Options))
				}
				for _, opt := range q.Options {
					if utf8.RuneCountInString(opt) == 0 || utf8.RuneCountInString(opt) > MaxOptionRunes {
						t.Fatalf("q[%d] option length %d out of bounds", idx, utf8.RuneCountInString(opt))
					}
				}
			case QuestionTypeText, QuestionTypeNumber:
				if len(q.AcceptedAnswers) == 0 {
					t.Fatalf("q[%d] open question has no AcceptedAnswers", idx)
				}
				if q.CorrectAnswer != q.AcceptedAnswers[0] {
					t.Fatalf("q[%d] CorrectAnswer %q != AcceptedAnswers[0] %q", idx, q.CorrectAnswer, q.AcceptedAnswers[0])
				}
				for _, ans := range q.AcceptedAnswers {
					if utf8.RuneCountInString(ans) == 0 || utf8.RuneCountInString(ans) > MaxAnswerRunes {
						t.Fatalf("q[%d] accepted answer length %d out of bounds", idx, utf8.RuneCountInString(ans))
					}
					if q.Type == QuestionTypeNumber {
						v, err := ParseFlexibleFloat(ans)
						if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
							t.Fatalf("q[%d] numeric answer %q invalid: %v (%v)", idx, ans, v, err)
						}
					}
				}
				if q.Tolerance < 0 || math.IsNaN(q.Tolerance) || math.IsInf(q.Tolerance, 0) {
					t.Fatalf("q[%d] invalid tolerance %v", idx, q.Tolerance)
				}
			default:
				t.Fatalf("q[%d] unexpected question type %q", idx, q.Type)
			}

			// Verify JSON serialization never leaks answer key fields (marked json:"-").
			encoded, err := json.Marshal(q)
			if err != nil {
				t.Fatalf("marshal QuestionSpec: %v", err)
			}
			var rawMap map[string]any
			if err := json.Unmarshal(encoded, &rawMap); err != nil {
				t.Fatalf("unmarshal QuestionSpec map: %v", err)
			}
			for _, secretKey := range []string{"CorrectIndex", "correct_index", "AcceptedAnswers", "accepted_answers", "CorrectAnswer", "correct_answer", "Explanation", "explanation"} {
				if _, exists := rawMap[secretKey]; exists {
					t.Fatalf("QuestionSpec JSON leaked secret field %q", secretKey)
				}
			}
		}
	})
}

func FuzzParseFlexibleFloat(f *testing.F) {
	seeds := []string{
		"",
		"0",
		"-42.5",
		"+3,14",
		"1,234.56",
		"1.234,56",
		"1 000 000",
		"1\u00a0234\u202f567",
		"NaN",
		"Inf",
		"-Inf",
		"1e309",
		"=1+1",
		".,.,.,",
		strings.Repeat("9", 500),
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, raw string) {
		v, err := ParseFlexibleFloat(raw)
		if err != nil {
			return
		}
		if math.IsNaN(v) || math.IsInf(v, 0) {
			t.Fatalf("ParseFlexibleFloat(%q) returned non-finite %v with nil error", raw, v)
		}
	})
}

func FuzzExtractSheetID(f *testing.F) {
	seeds := []string{
		"",
		"https://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit#gid=0",
		"1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms",
		"javascript:alert(1)",
		"http://169.254.169.254/latest/meta-data/",
		strings.Repeat("a", 500),
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, raw string) {
		id, err := ExtractSheetID(raw)
		if err != nil {
			return
		}
		if id == "" {
			t.Fatalf("ExtractSheetID(%q) returned empty ID with nil error", raw)
		}
	})
}

func TestParseCSVEdgeCasesAndSanitization(t *testing.T) {
	t.Run("rejects malformed quotes cleanly", func(t *testing.T) {
		badCSV := "question,option_a,option_b,correct_option\n\"unclosed quote,A,B,A\n"
		if _, err := ParseCSV("bad-quotes", strings.NewReader(""), strings.NewReader(badCSV)); err == nil {
			t.Fatal("expected error for malformed quotes, got nil")
		}
	})

	t.Run("rejects oversized CSV exceeding MaxCSVBytes", func(t *testing.T) {
		oversized := strings.Repeat("a", MaxCSVBytes+16)
		_, err := ParseCSV("huge", strings.NewReader(""), strings.NewReader(oversized))
		if !errors.Is(err, ErrCSVTooLarge) {
			t.Fatalf("expected ErrCSVTooLarge, got %v", err)
		}
	})

	t.Run("rejects oversized prompt exceeding MaxPromptRunes", func(t *testing.T) {
		qCSV := "question,option_a,option_b,correct_option\n" +
			strings.Repeat("é", MaxPromptRunes+1) + ",A,B,A\n"
		if _, err := ParseCSV("long-prompt", strings.NewReader(""), strings.NewReader(qCSV)); err == nil {
			t.Fatal("expected error for prompt exceeding MaxPromptRunes")
		}
	})

	t.Run("handles formula prefixes as inert text without panic or SSRF bypass", func(t *testing.T) {
		qCSV := "question,option_a,option_b,correct_option,image_url\n" +
			"\"=CMD|' /C calc'!A0\",\"+1+1\",\"-2+3\",A,\n" +
			"\"@SUM(A1:A5)\",\"Normal A\",\"Normal B\",B,\n"
		spec, err := ParseCSV("formulas", strings.NewReader(""), strings.NewReader(qCSV))
		if err != nil {
			t.Fatalf("unexpected error parsing formula-prefixed text cells: %v", err)
		}
		if len(spec.Questions) != 2 {
			t.Fatalf("expected 2 questions, got %d", len(spec.Questions))
		}
	})

	t.Run("blocks SSRF image_url and webhook_url even with unicode or obfuscated IP", func(t *testing.T) {
		metaSSRF := "title,webhook_url\nTest,https://2130706433/hook\n"
		validQ := "question,option_a,option_b,correct_option\nQ1,A,B,A\n"
		if _, err := ParseCSV("ssrf-meta", strings.NewReader(metaSSRF), strings.NewReader(validQ)); err == nil {
			t.Fatal("expected error for obfuscated numeric IP webhook_url")
		}

		qSSRF := "question,option_a,option_b,correct_option,image_url\nQ1,A,B,A,https://169.254.169.254/latest\n"
		if _, err := ParseCSV("ssrf-img", strings.NewReader(""), strings.NewReader(qSSRF)); err == nil {
			t.Fatal("expected error for link-local metadata image_url")
		}
	})
}
