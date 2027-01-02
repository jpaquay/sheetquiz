package sheets

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	QuestionTypeMCQ    = "mcq"
	QuestionTypeText   = "text"
	QuestionTypeNumber = "number"

	MaxQuestions        = 200
	MaxCSVBytes         = 2 << 20 // 2 MiB
	MaxPromptRunes      = 500
	MaxOptionRunes      = 200
	MaxAnswerRunes      = 200
	MaxAnswerAliases    = 20
	MaxExplanationRunes = 1000
	MaxImageAltRunes    = 300
	MaxTitleRunes       = 200
	MaxURLLength        = 2048
)

var (
	sheetIDRegex       = regexp.MustCompile(`^/spreadsheets/(?:u/\d+/)?d/([a-zA-Z0-9-_]+)(?:/|$)`)
	rawIDRegex         = regexp.MustCompile(`^[a-zA-Z0-9-_]{20,}$`)
	driveFilePathRegex = regexp.MustCompile(`^/file/(?:u/\d+/)?d/([a-zA-Z0-9_-]{10,})(?:/|$)`)
	driveFileIDRegex   = regexp.MustCompile(`^[a-zA-Z0-9_-]{10,}$`)
	imageFormulaRegex  = regexp.MustCompile(`(?is)^=\s*image\s*\(\s*("([^"]+)"|'([^']+)')\s*(?:,.*)?\)$`)

	ErrOAuthTokenExpired   = errors.New("Google OAuth access token expired or revoked")
	ErrSheetForbidden      = errors.New("logged-in Google account does not have read access to this spreadsheet")
	ErrPublicSheetAuthGate = errors.New("Google returned an HTML sign-in page; ensure the Sheet is shared as 'Anyone with the link can view' and the tab name exists")
	ErrCSVTooLarge         = errors.New("spreadsheet response exceeds 2 MiB size limit")
	ErrTooManyCSVRows      = errors.New("spreadsheet CSV exceeds maximum allowed row count")
	ErrTooManyCSVColumns   = errors.New("spreadsheet CSV exceeds maximum allowed column count")
	ErrCSVRowTooLarge      = errors.New("spreadsheet CSV row exceeds maximum allowed byte size")

	maxMetaCSVRows      = 100
	maxQuestionsCSVRows = 2000
	maxCSVColumns       = 256
	maxCSVRowBytes      = 256 << 10
	maxSheetIDLen       = 128
	maxFloatInputBytes  = 128
	maxErrValueRunes    = 64
)

// QuizSpec represents a validated, immutable quiz loaded from Google Sheets or demo data.
type QuizSpec struct {
	SheetID        string
	Title          string
	Lang           string // "", "fr", or "en"
	DefaultTimeSec int
	ScoringMode    string // "speed" or "standard"
	WebhookURL     string
	Questions      []QuestionSpec
}

// QuestionSpec represents a single quiz question (MCQ or open-ended text/number).
// Answer keys are marked json:"-" and never serialized directly to players.
type QuestionSpec struct {
	Index            int      `json:"index"`
	Type             string   `json:"type"` // "mcq", "text", or "number"
	Practice         bool     `json:"practice,omitempty"`
	Prompt           string   `json:"prompt"`
	Options          []string `json:"options,omitempty"` // 2 to 4 options when Type == "mcq"
	CorrectIndex     int      `json:"-"`                 // NEVER serialized to players during active round
	AcceptedAnswers  []string `json:"-"`                 // NEVER serialized to players during active round
	CorrectAnswer    string   `json:"-"`                 // Display answer revealed after round ends
	Explanation      string   `json:"-"`                 // Revealed after round ends
	PointsMultiplier float64  `json:"points_multiplier,omitempty"`
	Tolerance        float64  `json:"tolerance,omitempty"`
	TimeSec          int      `json:"time_sec"`
	ImageURL         string   `json:"image_url,omitempty"`
	ImageAlt         string   `json:"image_alt,omitempty"`
}

// NormalizeQuizLang normalizes an optional Meta lang value to "fr", "en", or "".
func NormalizeQuizLang(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return "", nil
	}
	if v == "fr" || strings.HasPrefix(v, "fr-") || strings.HasPrefix(v, "fr_") || v == "french" || v == "français" || v == "francais" {
		return "fr", nil
	}
	if v == "en" || strings.HasPrefix(v, "en-") || strings.HasPrefix(v, "en_") || v == "english" || v == "anglais" {
		return "en", nil
	}
	return "", fmt.Errorf("Meta lang %q must be 'fr' or 'en'", truncateForErr(raw, maxErrValueRunes))
}

func parsePracticeFlag(raw string) (bool, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", "false", "0", "no", "non", "n", "faux", "onwaar", "nee":
		return false, nil
	case "true", "1", "yes", "oui", "y", "o", "vrai", "waar", "ja":
		return true, nil
	default:
		return false, fmt.Errorf("invalid practice flag %q (expected true/false)", truncateForErr(raw, maxErrValueRunes))
	}
}

func isAllowedSheetsHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	return h == "docs.google.com" || h == "sheets.google.com"
}

// ExtractSheetID extracts a Google Spreadsheet ID from a full https:// Google Sheets URL or raw ID string.
func ExtractSheetID(raw string) (string, error) {
	if len(raw) > MaxURLLength {
		return "", errors.New("invalid Google Sheet URL or ID")
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || !utf8.ValidString(raw) {
		return "", errors.New("invalid Google Sheet URL or ID")
	}
	for _, r := range raw {
		if unicode.IsControl(r) || isUnsafeFormatRune(r) {
			return "", errors.New("invalid Google Sheet URL or ID")
		}
	}
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil || !isAllowedSheetsHost(u.Hostname()) {
			return "", errors.New("invalid Google Sheet URL or ID")
		}
		if port := u.Port(); port != "" && port != "443" {
			return "", errors.New("invalid Google Sheet URL or ID")
		}
		if m := sheetIDRegex.FindStringSubmatch(u.Path); len(m) == 2 && len(m[1]) <= maxSheetIDLen {
			return m[1], nil
		}
		return "", errors.New("invalid Google Sheet URL or ID")
	}
	if len(raw) <= maxSheetIDLen && rawIDRegex.MatchString(raw) {
		return raw, nil
	}
	return "", errors.New("invalid Google Sheet URL or ID")
}

// LoadFromURL fetches the Meta and Questions tabs from a public Google Sheet via gviz CSV.
func LoadFromURL(ctx context.Context, rawURL string) (*QuizSpec, error) {
	return loadFromURLWithClient(ctx, rawURL, "https://docs.google.com", defaultSafePublicClient)
}

// LoadFromURLWithBase fetches the Meta and Questions tabs using a configurable base URL (for testing).
func LoadFromURLWithBase(ctx context.Context, rawURL, baseURL string) (*QuizSpec, error) {
	return loadFromURLWithClient(ctx, rawURL, baseURL, &http.Client{Timeout: 10 * time.Second})
}

func loadFromURLWithClient(ctx context.Context, rawURL, baseURL string, client *http.Client) (*QuizSpec, error) {
	sheetID, err := ExtractSheetID(rawURL)
	if err != nil {
		return nil, err
	}

	metaBody, err := fetchTabCSVBytes(ctx, client, baseURL, sheetID, "Meta")
	if err != nil {
		return nil, fmt.Errorf("fetch Meta tab: %w", err)
	}
	qBody, err := fetchTabCSVBytes(ctx, client, baseURL, sheetID, "Questions")
	if err != nil {
		return nil, fmt.Errorf("fetch Questions tab: %w", err)
	}

	return ParseCSV(sheetID, bytes.NewReader(metaBody), bytes.NewReader(qBody))
}

// LoadFromURLWithOAuth fetches Meta and Questions tabs via the Google Sheets API v4 using a user OAuth token.
func LoadFromURLWithOAuth(ctx context.Context, rawURL, accessToken string) (*QuizSpec, error) {
	return loadFromURLWithOAuthClient(ctx, rawURL, accessToken, "https://sheets.googleapis.com", defaultSafeOAuthClient)
}

// LoadFromURLWithOAuthAndBase fetches Meta and Questions tabs via Sheets API v4 using a configurable base URL (for testing).
func LoadFromURLWithOAuthAndBase(ctx context.Context, rawURL, accessToken, apiBaseURL string) (*QuizSpec, error) {
	return loadFromURLWithOAuthClient(ctx, rawURL, accessToken, apiBaseURL, &http.Client{Timeout: 10 * time.Second})
}

func loadFromURLWithOAuthClient(ctx context.Context, rawURL, accessToken, apiBaseURL string, client *http.Client) (*QuizSpec, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if client == nil {
		client = defaultSafeOAuthClient
	}
	sheetID, err := ExtractSheetID(rawURL)
	if err != nil {
		return nil, err
	}
	accessToken = strings.TrimSpace(accessToken)
	if !isValidBearerToken(accessToken) {
		return nil, ErrOAuthTokenExpired
	}

	endpoint := fmt.Sprintf(
		"%s/v4/spreadsheets/%s/values:batchGet?ranges=Meta&ranges=Questions&valueRenderOption=FORMATTED_VALUE",
		strings.TrimRight(apiBaseURL, "/"),
		url.PathEscape(sheetID),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("User-Agent", "SheetQuiz/1.0")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, ErrOAuthTokenExpired
	case http.StatusForbidden:
		return nil, ErrSheetForbidden
	case http.StatusNotFound:
		return nil, errors.New("Google Sheet not found (verify URL/ID)")
	case http.StatusBadRequest:
		errBody, _ := readBounded(resp.Body, 64<<10)
		lowerErr := strings.ToLower(string(errBody))
		if strings.Contains(lowerErr, "not supported for this document") || strings.Contains(lowerErr, "failed_precondition") {
			return nil, errors.New("selected Drive file is not a native Google Sheet (e.g. .xlsx) — open it in Google Sheets and choose File → Save as Google Sheets")
		}
		return resolveOAuthTabsAndFetch(ctx, client, apiBaseURL, sheetID, accessToken)
	default:
		return nil, fmt.Errorf("Google Sheets API error (status %d)", resp.StatusCode)
	}

	rawBody, err := readBounded(resp.Body, MaxCSVBytes)
	if err != nil {
		return nil, fmt.Errorf("read Google Sheets API response: %w", err)
	}
	var body struct {
		ValueRanges []struct {
			Range  string  `json:"range"`
			Values [][]any `json:"values"`
		} `json:"valueRanges"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil {
		return nil, fmt.Errorf("decode Google Sheets API response: %w", err)
	}
	if len(body.ValueRanges) < 2 {
		return nil, errors.New("Google Sheets API response missing Meta or Questions range")
	}

	if err := checkMatrixBounds(body.ValueRanges[0].Values, maxMetaCSVRows, maxCSVColumns); err != nil {
		return nil, fmt.Errorf("parse Meta CSV: %w", err)
	}
	if err := checkMatrixBounds(body.ValueRanges[1].Values, maxQuestionsCSVRows, maxCSVColumns); err != nil {
		return nil, fmt.Errorf("parse Questions CSV: %w", err)
	}
	metaRows, err := anyMatrixToStringsBounded(body.ValueRanges[0].Values, maxCSVRowBytes)
	if err != nil {
		return nil, fmt.Errorf("parse Meta CSV: %w", err)
	}
	qRows, err := anyMatrixToStringsBounded(body.ValueRanges[1].Values, maxCSVRowBytes)
	if err != nil {
		return nil, fmt.Errorf("parse Questions CSV: %w", err)
	}
	return ParseRows(sheetID, metaRows, qRows)
}

func quoteSheetRange(tabName string) string {
	return "'" + strings.ReplaceAll(tabName, "'", "''") + "'"
}

func resolveOAuthTabsAndFetch(ctx context.Context, client *http.Client, apiBaseURL, sheetID, accessToken string) (*QuizSpec, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if client == nil {
		client = defaultSafeOAuthClient
	}
	base := strings.TrimRight(apiBaseURL, "/")
	metaEndpoint := fmt.Sprintf(
		"%s/v4/spreadsheets/%s?fields=properties.title,sheets.properties.title",
		base,
		url.PathEscape(sheetID),
	)
	metaReq, err := http.NewRequestWithContext(ctx, http.MethodGet, metaEndpoint, nil)
	if err != nil {
		return nil, err
	}
	metaReq.Header.Set("Authorization", "Bearer "+accessToken)
	metaReq.Header.Set("User-Agent", "SheetQuiz/1.0")

	metaResp, err := client.Do(metaReq)
	if err != nil {
		return nil, err
	}
	defer metaResp.Body.Close()

	if metaResp.StatusCode == http.StatusUnauthorized {
		return nil, ErrOAuthTokenExpired
	}
	if metaResp.StatusCode == http.StatusForbidden {
		return nil, ErrSheetForbidden
	}
	if metaResp.StatusCode != http.StatusOK {
		return nil, errors.New("Google Sheets API rejected request; ensure 'Meta' and 'Questions' tabs exist")
	}

	rawMeta, err := readBounded(metaResp.Body, MaxCSVBytes)
	if err != nil {
		return nil, fmt.Errorf("read spreadsheet metadata: %w", err)
	}
	var ssMeta struct {
		Properties struct {
			Title string `json:"title"`
		} `json:"properties"`
		Sheets []struct {
			Properties struct {
				Title string `json:"title"`
			} `json:"properties"`
		} `json:"sheets"`
	}
	if err := json.Unmarshal(rawMeta, &ssMeta); err != nil {
		return nil, fmt.Errorf("decode spreadsheet metadata: %w", err)
	}

	var metaTab, qTab, firstNonMeta string
	for _, sh := range ssMeta.Sheets {
		tName := strings.TrimSpace(sh.Properties.Title)
		if tName == "" {
			continue
		}
		switch strings.ToLower(tName) {
		case "meta":
			if metaTab == "" {
				metaTab = sh.Properties.Title
			}
		case "questions", "question":
			if qTab == "" {
				qTab = sh.Properties.Title
			}
		default:
			if firstNonMeta == "" {
				firstNonMeta = sh.Properties.Title
			}
		}
	}
	if qTab == "" {
		qTab = firstNonMeta
	}
	if qTab == "" {
		return nil, errors.New("Google Sheets API rejected request; ensure a 'Questions' tab exists")
	}

	vals := url.Values{}
	if metaTab != "" {
		vals.Add("ranges", quoteSheetRange(metaTab))
	}
	vals.Add("ranges", quoteSheetRange(qTab))
	vals.Set("valueRenderOption", "FORMATTED_VALUE")

	batchEndpoint := fmt.Sprintf("%s/v4/spreadsheets/%s/values:batchGet?%s", base, url.PathEscape(sheetID), vals.Encode())
	batchReq, err := http.NewRequestWithContext(ctx, http.MethodGet, batchEndpoint, nil)
	if err != nil {
		return nil, err
	}
	batchReq.Header.Set("Authorization", "Bearer "+accessToken)
	batchReq.Header.Set("User-Agent", "SheetQuiz/1.0")

	batchResp, err := client.Do(batchReq)
	if err != nil {
		return nil, err
	}
	defer batchResp.Body.Close()

	if batchResp.StatusCode == http.StatusUnauthorized {
		return nil, ErrOAuthTokenExpired
	}
	if batchResp.StatusCode == http.StatusForbidden {
		return nil, ErrSheetForbidden
	}
	if batchResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Google Sheets API error (status %d)", batchResp.StatusCode)
	}

	rawBatch, err := readBounded(batchResp.Body, MaxCSVBytes)
	if err != nil {
		return nil, fmt.Errorf("read Google Sheets API response: %w", err)
	}
	var body struct {
		ValueRanges []struct {
			Values [][]any `json:"values"`
		} `json:"valueRanges"`
	}
	if err := json.Unmarshal(rawBatch, &body); err != nil {
		return nil, fmt.Errorf("decode Google Sheets API response: %w", err)
	}

	var metaRows, qRows [][]string
	if metaTab != "" {
		if len(body.ValueRanges) < 2 {
			return nil, errors.New("Google Sheets API response missing Meta or Questions range")
		}
		if err := checkMatrixBounds(body.ValueRanges[0].Values, maxMetaCSVRows, maxCSVColumns); err != nil {
			return nil, fmt.Errorf("parse Meta CSV: %w", err)
		}
		if err := checkMatrixBounds(body.ValueRanges[1].Values, maxQuestionsCSVRows, maxCSVColumns); err != nil {
			return nil, fmt.Errorf("parse Questions CSV: %w", err)
		}
		metaRows, err = anyMatrixToStringsBounded(body.ValueRanges[0].Values, maxCSVRowBytes)
		if err != nil {
			return nil, fmt.Errorf("parse Meta CSV: %w", err)
		}
		qRows, err = anyMatrixToStringsBounded(body.ValueRanges[1].Values, maxCSVRowBytes)
		if err != nil {
			return nil, fmt.Errorf("parse Questions CSV: %w", err)
		}
	} else {
		if len(body.ValueRanges) < 1 {
			return nil, errors.New("Google Sheets API response missing Questions range")
		}
		if err := checkMatrixBounds(body.ValueRanges[0].Values, maxQuestionsCSVRows, maxCSVColumns); err != nil {
			return nil, fmt.Errorf("parse Questions CSV: %w", err)
		}
		title := strings.TrimSpace(ssMeta.Properties.Title)
		if title != "" {
			metaRows = [][]string{{"title"}, {title}}
		}
		qRows, err = anyMatrixToStringsBounded(body.ValueRanges[0].Values, maxCSVRowBytes)
		if err != nil {
			return nil, fmt.Errorf("parse Questions CSV: %w", err)
		}
	}
	return ParseRows(sheetID, metaRows, qRows)
}

func checkMatrixBounds[T any](in [][]T, maxRows, maxCols int) error {
	if maxRows > 0 && len(in) > maxRows {
		return ErrTooManyCSVRows
	}
	if maxCols > 0 {
		for _, row := range in {
			if len(row) > maxCols {
				return ErrTooManyCSVColumns
			}
		}
	}
	return nil
}

func anyMatrixToStrings(in [][]any) [][]string {
	out, _ := anyMatrixToStringsBounded(in, 0)
	return out
}

func anyMatrixToStringsBounded(in [][]any, maxRowBytes int) ([][]string, error) {
	out := make([][]string, len(in))
	for i, row := range in {
		srow := make([]string, len(row))
		rowBytes := 0
		for j, cell := range row {
			var s string
			switch v := cell.(type) {
			case nil:
				s = ""
			case string:
				s = v
			case float64:
				s = strconv.FormatFloat(v, 'f', -1, 64)
			case bool:
				s = strconv.FormatBool(v)
			default:
				s = fmt.Sprint(v)
			}
			if maxRowBytes > 0 {
				rowBytes += len(s)
				if rowBytes > maxRowBytes {
					return nil, ErrCSVRowTooLarge
				}
			}
			srow[j] = s
		}
		out[i] = srow
	}
	return out, nil
}

func isValidBearerToken(tok string) bool {
	if tok == "" {
		return false
	}
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		if c < 0x21 || c > 0x7e {
			return false
		}
	}
	return true
}

func readCSVRecords(data []byte, maxRows int) ([][]string, error) {
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = -1
	var rows [][]string
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return rows, nil
		}
		if err != nil {
			return nil, err
		}
		if maxRows > 0 && len(rows) >= maxRows {
			return nil, ErrTooManyCSVRows
		}
		if len(rec) > maxCSVColumns {
			return nil, ErrTooManyCSVColumns
		}
		rowBytes := 0
		for _, field := range rec {
			rowBytes += len(field)
			if rowBytes > maxCSVRowBytes {
				return nil, ErrCSVRowTooLarge
			}
		}
		rows = append(rows, rec)
	}
}

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	if r == nil {
		return nil, errors.New("nil reader")
	}
	if limit < 0 || limit >= math.MaxInt64 {
		return nil, errors.New("invalid read limit")
	}
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrCSVTooLarge
	}
	return data, nil
}

// ParseCSV parses Meta and Questions CSV streams into a validated QuizSpec.
func ParseCSV(sheetID string, metaCSV, questionsCSV io.Reader) (*QuizSpec, error) {
	metaBytes, err := readBounded(metaCSV, MaxCSVBytes)
	if err != nil {
		return nil, fmt.Errorf("read Meta CSV: %w", err)
	}
	qBytes, err := readBounded(questionsCSV, MaxCSVBytes)
	if err != nil {
		return nil, fmt.Errorf("read Questions CSV: %w", err)
	}

	metaRows, err := readCSVRecords(metaBytes, maxMetaCSVRows)
	if err != nil {
		return nil, fmt.Errorf("parse Meta CSV: %w", err)
	}

	qRows, err := readCSVRecords(qBytes, maxQuestionsCSVRows)
	if err != nil {
		return nil, fmt.Errorf("parse Questions CSV: %w", err)
	}

	return ParseRows(sheetID, metaRows, qRows)
}

type indexedOpt struct {
	letter byte
	text   string
}

func resolveMCQCorrectIndex(raw string, indexedOpts []indexedOpt) int {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(indexedOpts) == 0 {
		return -1
	}
	orig := trimmed
	lower := strings.ToLower(trimmed)
	for _, prefix := range []string{"option ", "choix ", "choice "} {
		if strings.HasPrefix(lower, prefix) {
			trimmed = strings.TrimSpace(trimmed[len(prefix):])
			break
		}
	}
	cleaned := strings.TrimSpace(strings.TrimRight(trimmed, ".:)"))
	upper := strings.ToUpper(cleaned)
	if len(upper) == 1 && upper[0] >= 'A' && upper[0] <= 'D' {
		for idx, o := range indexedOpts {
			if o.letter == upper[0] {
				return idx
			}
		}
	}
	if len(cleaned) == 1 && cleaned[0] >= '1' && cleaned[0] <= '4' {
		pos := int(cleaned[0] - '1')
		if pos >= 0 && pos < len(indexedOpts) {
			return pos
		}
	}
	for idx, o := range indexedOpts {
		if strings.EqualFold(strings.TrimSpace(o.text), orig) {
			return idx
		}
	}
	if trimmed != orig {
		for idx, o := range indexedOpts {
			if strings.EqualFold(strings.TrimSpace(o.text), trimmed) {
				return idx
			}
		}
	}
	return -1
}

// ParseRows validates parsed Meta and Questions cell matrices into a validated QuizSpec.
func ParseRows(sheetID string, metaRows, qRows [][]string) (*QuizSpec, error) {
	if err := checkMatrixBounds(metaRows, maxMetaCSVRows, maxCSVColumns); err != nil {
		return nil, fmt.Errorf("parse Meta CSV: %w", err)
	}
	if err := checkMatrixBounds(qRows, maxQuestionsCSVRows, maxCSVColumns); err != nil {
		return nil, fmt.Errorf("parse Questions CSV: %w", err)
	}

	spec := &QuizSpec{
		SheetID:        sheetID,
		Title:          "Untitled Quiz",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
	}

	if len(metaRows) >= 2 {
		headers := indexHeaders(metaRows[0])
		row := metaRows[1]
		if v := sanitizeSheetText(cell(row, headers, "title")); v != "" {
			if utf8.RuneCountInString(v) > MaxTitleRunes {
				return nil, fmt.Errorf("Meta title exceeds %d characters", MaxTitleRunes)
			}
			spec.Title = v
		}
		if rawTime := cell(row, headers, "default_time_sec"); rawTime != "" {
			v, err := strconv.Atoi(rawTime)
			if err != nil || v < 5 || v > 300 {
				return nil, fmt.Errorf("Meta default_time_sec %q must be an integer between 5 and 300", truncateForErr(rawTime, maxErrValueRunes))
			}
			spec.DefaultTimeSec = v
		}
		if v := strings.ToLower(cell(row, headers, "scoring_mode")); v != "" {
			if v == "vitesse" {
				v = "speed"
			}
			if v != "standard" && v != "speed" {
				return nil, fmt.Errorf("Meta scoring_mode %q must be 'speed' or 'standard'", truncateForErr(v, maxErrValueRunes))
			}
			spec.ScoringMode = v
		}
		if wh := cell(row, headers, "webhook_url"); wh != "" {
			if err := validateHTTPSURL(wh, true); err != nil {
				return nil, fmt.Errorf("Meta webhook_url: %w", err)
			}
			spec.WebhookURL = wh
		}
		rawLang := cell(row, headers, "lang")
		if rawLang == "" {
			rawLang = cell(row, headers, "language")
		}
		if rawLang != "" {
			normLang, err := NormalizeQuizLang(rawLang)
			if err != nil {
				return nil, err
			}
			spec.Lang = normLang
		}
	}

	if len(qRows) < 2 {
		return nil, errors.New("Questions tab must contain at least one question row")
	}

	qHeaders := indexHeaders(qRows[0])
	if _, ok := qHeaders["question"]; !ok {
		return nil, errors.New("Questions tab is missing required 'question' column")
	}
	_, hasCorrectOpt := qHeaders["correct_option"]
	_, hasCorrectAns := qHeaders["correct_answer"]
	if !hasCorrectOpt && !hasCorrectAns {
		return nil, errors.New("Questions tab requires 'correct_option' or 'correct_answer' column")
	}

	optCols := []struct {
		name   string
		letter byte
	}{
		{"option_a", 'A'},
		{"option_b", 'B'},
		{"option_c", 'C'},
		{"option_d", 'D'},
	}

	for i, row := range qRows[1:] {
		prompt := sanitizeSheetText(cell(row, qHeaders, "question"))
		if prompt == "" {
			continue
		}
		if len(spec.Questions) >= MaxQuestions {
			return nil, fmt.Errorf("quiz exceeds maximum of %d questions", MaxQuestions)
		}
		if utf8.RuneCountInString(prompt) > MaxPromptRunes {
			return nil, fmt.Errorf("row %d: question prompt exceeds %d characters", i+2, MaxPromptRunes)
		}

		var indexedOpts []indexedOpt
		var opts []string
		for _, col := range optCols {
			if val := sanitizeSheetText(cell(row, qHeaders, col.name)); val != "" {
				if utf8.RuneCountInString(val) > MaxOptionRunes {
					return nil, fmt.Errorf("row %d: %s exceeds %d characters", i+2, col.name, MaxOptionRunes)
				}
				indexedOpts = append(indexedOpts, indexedOpt{letter: col.letter, text: val})
				opts = append(opts, val)
			}
		}

		rawType := strings.ToLower(cell(row, qHeaders, "type"))
		switch rawType {
		case "open", "texte", "short_text":
			rawType = QuestionTypeText
		case "qcm", "multiple_choice", "choice", "tf", "vf", "true_false", "vrai_faux":
			rawType = QuestionTypeMCQ
		case "nombre", "num", "numeric", "chiffre":
			rawType = QuestionTypeNumber
		case "":
			if len(opts) > 0 {
				rawType = QuestionTypeMCQ
			} else {
				rawType = QuestionTypeText
			}
		}

		tSec := spec.DefaultTimeSec
		if rawTime := cell(row, qHeaders, "time_sec"); rawTime != "" {
			v, err := strconv.Atoi(rawTime)
			if err != nil || v < 5 || v > 300 {
				return nil, fmt.Errorf("row %d: time_sec %q must be between 5 and 300", i+2, truncateForErr(rawTime, maxErrValueRunes))
			}
			tSec = v
		}

		rawImgURL := cell(row, qHeaders, "image_url")
		if rawImgURL != "" {
			if hasUnsafeURLRune(rawImgURL) {
				return nil, fmt.Errorf("row %d: image_url: URL contains invalid control or format characters", i+2)
			}
		}
		imgURL := NormalizeImageURL(rawImgURL)
		if imgURL != "" {
			if err := validateHTTPSURL(imgURL, true); err != nil {
				return nil, fmt.Errorf("row %d: image_url: %w", i+2, err)
			}
		}

		imgAlt := sanitizeSheetText(cell(row, qHeaders, "image_alt"))
		if utf8.RuneCountInString(imgAlt) > MaxImageAltRunes {
			return nil, fmt.Errorf("row %d: image_alt exceeds %d characters", i+2, MaxImageAltRunes)
		}

		explanation := sanitizeSheetText(cell(row, qHeaders, "explanation"))
		if utf8.RuneCountInString(explanation) > MaxExplanationRunes {
			return nil, fmt.Errorf("row %d: explanation exceeds %d characters", i+2, MaxExplanationRunes)
		}

		var pointsMult float64
		if rawMult := cell(row, qHeaders, "points_multiplier"); rawMult != "" {
			v, err := ParseFlexibleFloat(rawMult)
			if err != nil || v <= 0 || v > 10 {
				return nil, fmt.Errorf("row %d: invalid points_multiplier %q (must be > 0 and <= 10)", i+2, truncateForErr(rawMult, maxErrValueRunes))
			}
			pointsMult = v
		}

		rawPractice := cell(row, qHeaders, "practice")
		if rawPractice == "" {
			rawPractice = cell(row, qHeaders, "dry_run")
		}
		if rawPractice == "" {
			rawPractice = cell(row, qHeaders, "warmup")
		}
		if rawPractice == "" {
			rawPractice = cell(row, qHeaders, "essai")
		}
		isPractice, err := parsePracticeFlag(rawPractice)
		if err != nil {
			return nil, fmt.Errorf("row %d: %w", i+2, err)
		}

		switch rawType {
		case QuestionTypeMCQ:
			if len(indexedOpts) < 2 {
				return nil, fmt.Errorf("row %d: need at least 2 options", i+2)
			}
			rawOpt := sanitizeSheetText(cell(row, qHeaders, "correct_option"))
			if rawOpt == "" {
				rawOpt = sanitizeSheetText(cell(row, qHeaders, "correct_answer"))
			}
			correctIdx := resolveMCQCorrectIndex(rawOpt, indexedOpts)
			if correctIdx < 0 {
				return nil, fmt.Errorf("row %d: invalid correct_option %q (expected A..D matching non-empty options)", i+2, truncateForErr(rawOpt, maxErrValueRunes))
			}
			spec.Questions = append(spec.Questions, QuestionSpec{
				Index:            len(spec.Questions),
				Type:             QuestionTypeMCQ,
				Practice:         isPractice,
				Prompt:           prompt,
				Options:          opts,
				CorrectIndex:     correctIdx,
				Explanation:      explanation,
				PointsMultiplier: pointsMult,
				TimeSec:          tSec,
				ImageURL:         imgURL,
				ImageAlt:         imgAlt,
			})

		case QuestionTypeText, QuestionTypeNumber:
			rawAns := cell(row, qHeaders, "correct_answer")
			if rawAns == "" {
				rawAns = cell(row, qHeaders, "correct_option")
			}
			sanitizedRawAns := sanitizeSheetText(rawAns)
			if sanitizedRawAns == "" || strings.HasPrefix(strings.ToUpper(sanitizedRawAns), "TODO") {
				return nil, fmt.Errorf("row %d: open question missing correct_answer", i+2)
			}
			var accepted []string
			rest := rawAns
			for {
				part, after, hasMore := strings.Cut(rest, "|")
				trimmed := sanitizeSheetText(part)
				if trimmed != "" {
					if utf8.RuneCountInString(trimmed) > MaxAnswerRunes {
						return nil, fmt.Errorf("row %d: correct_answer alias exceeds %d characters", i+2, MaxAnswerRunes)
					}
					if len(accepted) >= MaxAnswerAliases {
						return nil, fmt.Errorf("row %d: correct_answer exceeds maximum of %d aliases", i+2, MaxAnswerAliases)
					}
					accepted = append(accepted, trimmed)
				}
				if !hasMore {
					break
				}
				rest = after
			}
			if len(accepted) == 0 {
				return nil, fmt.Errorf("row %d: open question missing correct_answer", i+2)
			}

			var tol float64
			if rawType == QuestionTypeNumber {
				for _, ans := range accepted {
					if _, err := ParseFlexibleFloat(ans); err != nil {
						return nil, fmt.Errorf("row %d: number question correct_answer %q is not numeric", i+2, truncateForErr(ans, maxErrValueRunes))
					}
				}
				if rawTol := cell(row, qHeaders, "tolerance"); rawTol != "" {
					v, err := ParseFlexibleFloat(rawTol)
					if err != nil || v < 0 {
						return nil, fmt.Errorf("row %d: invalid tolerance %q", i+2, truncateForErr(rawTol, maxErrValueRunes))
					}
					if v == 0 {
						v = 0 // normalize -0.0
					}
					tol = v
				}
			}

			spec.Questions = append(spec.Questions, QuestionSpec{
				Index:            len(spec.Questions),
				Type:             rawType,
				Practice:         isPractice,
				Prompt:           prompt,
				CorrectIndex:     -1,
				AcceptedAnswers:  accepted,
				CorrectAnswer:    accepted[0],
				Explanation:      explanation,
				PointsMultiplier: pointsMult,
				Tolerance:        tol,
				TimeSec:          tSec,
				ImageURL:         imgURL,
				ImageAlt:         imgAlt,
			})

		default:
			return nil, fmt.Errorf("row %d: unsupported question type %q", i+2, truncateForErr(rawType, maxErrValueRunes))
		}
	}

	if len(spec.Questions) == 0 {
		return nil, errors.New("no valid questions parsed")
	}
	return spec, nil
}

func truncateForErr(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var count int
	for idx := range s {
		if count == maxRunes {
			return s[:idx] + "…"
		}
		count++
	}
	return s
}

// ParseFlexibleFloat parses numbers supporting US/EU decimal and thousands separators
// (e.g. "1,000" -> 1000, "1,234.56" -> 1234.56, "1.234,56" -> 1234.56, "3,14" -> 3.14).
func ParseFlexibleFloat(raw string) (float64, error) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" || len(cleaned) > maxFloatInputBytes {
		return 0, strconv.ErrSyntax
	}
	cleaned = strings.ReplaceAll(cleaned, " ", "")
	cleaned = strings.ReplaceAll(cleaned, "\u00a0", "")
	cleaned = strings.ReplaceAll(cleaned, "\u202f", "")
	cleaned = strings.ReplaceAll(cleaned, "\u2212", "-")
	if cleaned == "" {
		return 0, strconv.ErrSyntax
	}
	// Reject Go-specific underscore separators and hexadecimal float literals.
	if strings.ContainsAny(cleaned, "_xX") {
		return 0, strconv.ErrSyntax
	}

	sign := ""
	body := cleaned
	if body[0] == '+' || body[0] == '-' {
		sign = body[:1]
		body = body[1:]
	}

	hasComma := strings.Contains(body, ",")
	hasDot := strings.Contains(body, ".")

	switch {
	case hasComma && hasDot:
		if strings.LastIndex(body, ",") > strings.LastIndex(body, ".") {
			// European format: 1.234,56
			body = strings.ReplaceAll(body, ".", "")
			body = strings.ReplaceAll(body, ",", ".")
		} else {
			// US/UK format: 1,234.56
			body = strings.ReplaceAll(body, ",", "")
		}
	case hasComma:
		parts := strings.Split(body, ",")
		if isThousandsGrouping(parts) {
			body = strings.ReplaceAll(body, ",", "")
		} else if len(parts) == 2 {
			body = parts[0] + "." + parts[1]
		}
	case hasDot && strings.Count(body, ".") > 1:
		parts := strings.Split(body, ".")
		if isThousandsGrouping(parts) {
			body = strings.ReplaceAll(body, ".", "")
		}
	}

	v, err := strconv.ParseFloat(sign+body, 64)
	if err != nil {
		return 0, err
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, strconv.ErrSyntax
	}
	return v, nil
}

func isThousandsGrouping(parts []string) bool {
	if len(parts) < 2 {
		return false
	}
	// Leading group must be 1..3 ASCII digits and not "0" (so "0,123" is decimal 0.123).
	if len(parts[0]) < 1 || len(parts[0]) > 3 || parts[0] == "0" || !allASCIIDigits(parts[0]) {
		return false
	}
	for _, p := range parts[1:] {
		if len(p) != 3 || !allASCIIDigits(p) {
			return false
		}
	}
	return true
}

func allASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// PracticeQuestionsForLang builds 0..2 unscored warm-up questions for players to test the UI.
func PracticeQuestionsForLang(lang string, count int, hasOpenQuestions bool) []QuestionSpec {
	if count <= 0 {
		return nil
	}
	if count > 2 {
		count = 2
	}
	isFR := strings.EqualFold(strings.TrimSpace(lang), "fr")

	var out []QuestionSpec
	if isFR {
		out = append(out, QuestionSpec{
			Type:         QuestionTypeMCQ,
			Practice:     true,
			Prompt:       "Échauffement (hors points) : Testez votre téléphone ! Appuyez sur « Vert ».",
			Options:      []string{"Rouge", "Bleu", "Orange", "Vert"},
			CorrectIndex: 3,
			Explanation:  "Parfait ! Votre buzzer fonctionne — préparez-vous pour la vraie partie.",
			TimeSec:      20,
		})
	} else {
		out = append(out, QuestionSpec{
			Type:         QuestionTypeMCQ,
			Practice:     true,
			Prompt:       "Warm-up (unscored): Test your buzzer! Tap \"Green\".",
			Options:      []string{"Red", "Blue", "Orange", "Green"},
			CorrectIndex: 3,
			Explanation:  "Great! Your buzzer works — get ready for the real quiz.",
			TimeSec:      20,
		})
	}

	if count == 2 {
		if hasOpenQuestions {
			if isFR {
				out = append(out, QuestionSpec{
					Type:            QuestionTypeNumber,
					Practice:        true,
					Prompt:          "Échauffement (hors points) : Testez le clavier ! Combien font 1 + 1 ?",
					CorrectIndex:    -1,
					AcceptedAnswers: []string{"2"},
					CorrectAnswer:   "2",
					Tolerance:       0,
					Explanation:     "Super ! Vous maîtrisez aussi les questions ouvertes.",
					TimeSec:         25,
				})
			} else {
				out = append(out, QuestionSpec{
					Type:            QuestionTypeNumber,
					Practice:        true,
					Prompt:          "Warm-up (unscored): Try typing an answer! What is 1 + 1?",
					CorrectIndex:    -1,
					AcceptedAnswers: []string{"2"},
					CorrectAnswer:   "2",
					Tolerance:       0,
					Explanation:     "Awesome! You are all set for open-ended questions too.",
					TimeSec:         25,
				})
			}
		} else {
			if isFR {
				out = append(out, QuestionSpec{
					Type:         QuestionTypeMCQ,
					Practice:     true,
					Prompt:       "Échauffement (hors points) : Vrai ou Faux — Cette question compte-t-elle pour le classement final ?",
					Options:      []string{"Vrai", "Faux"},
					CorrectIndex: 1,
					Explanation:  "Exact ! Les questions d'essai ne comptent jamais de points.",
					TimeSec:      20,
				})
			} else {
				out = append(out, QuestionSpec{
					Type:         QuestionTypeMCQ,
					Practice:     true,
					Prompt:       "Warm-up (unscored): True or False — Do warm-up questions count toward the final podium?",
					Options:      []string{"True", "False"},
					CorrectIndex: 1,
					Explanation:  "Exactly! Practice warm-ups never affect the leaderboard.",
					TimeSec:      20,
				})
			}
		}
	}

	return out
}

// WithPracticeQuestions returns a cloned QuizSpec with up to 2 unscored dry-run questions prepended.
func WithPracticeQuestions(spec *QuizSpec, count int, lang string) *QuizSpec {
	if spec == nil {
		return nil
	}
	if count < 0 {
		count = 0
	}
	if count > 2 {
		count = 2
	}
	effectiveLang := strings.TrimSpace(lang)
	if effectiveLang == "" {
		effectiveLang = spec.Lang
	}
	if effectiveLang == "" {
		effectiveLang = "en"
	}

	hasOpen := false
	for _, q := range spec.Questions {
		if q.Type == QuestionTypeText || q.Type == QuestionTypeNumber {
			hasOpen = true
			break
		}
	}

	practice := PracticeQuestionsForLang(effectiveLang, count, hasOpen)
	combined := make([]QuestionSpec, 0, len(practice)+len(spec.Questions))
	combined = append(combined, practice...)
	combined = append(combined, spec.Questions...)
	for i := range combined {
		combined[i].Index = i
	}

	cloned := *spec
	cloned.Questions = combined
	return &cloned
}

// DemoQuiz returns a built-in quiz for immediate local and cluster testing.
func DemoQuiz() *QuizSpec {
	return DemoQuizForLang("en")
}

// DemoQuizForLang returns a built-in general knowledge demo quiz in "fr" or "en" (including open-ended).
func DemoQuizForLang(lang string) *QuizSpec {
	if strings.EqualFold(strings.TrimSpace(lang), "fr") {
		return &QuizSpec{
			SheetID:        "demo-fr",
			Title:          "Quizz de culture générale (Démo)",
			Lang:           "fr",
			DefaultTimeSec: 15,
			ScoringMode:    "speed",
			Questions: []QuestionSpec{
				{
					Index:        0,
					Type:         QuestionTypeMCQ,
					Prompt:       "Quelle planète du système solaire est surnommée la planète rouge ?",
					Options:      []string{"Vénus", "Mars", "Jupiter", "Saturne"},
					CorrectIndex: 1,
					TimeSec:      15,
				},
				{
					Index:        1,
					Type:         QuestionTypeMCQ,
					Prompt:       "Vrai ou Faux : Le son voyage plus vite dans l'eau que dans l'air.",
					Options:      []string{"Vrai", "Faux"},
					CorrectIndex: 0,
					TimeSec:      12,
				},
				{
					Index:        2,
					Type:         QuestionTypeMCQ,
					Prompt:       "Quel élément chimique a pour symbole Au dans le tableau périodique ?",
					Options:      []string{"L'argent", "L'or", "L'argon", "L'aluminium"},
					CorrectIndex: 1,
					TimeSec:      15,
				},
				{
					Index:           3,
					Type:            QuestionTypeNumber,
					Prompt:          "Question ouverte : Combien de côtés possède un dodécagone ?",
					CorrectIndex:    -1,
					AcceptedAnswers: []string{"12"},
					CorrectAnswer:   "12",
					Tolerance:       0,
					TimeSec:         20,
				},
				{
					Index:        4,
					Type:         QuestionTypeMCQ,
					Prompt:       "En mode vitesse, plus vous répondez vite et juste, plus vous marquez de points ! Prêts pour la vraie partie ?",
					Options:      []string{"Oui, c'est parti !", "Encore un café !"},
					CorrectIndex: 0,
					TimeSec:      12,
				},
			},
		}
	}

	return &QuizSpec{
		SheetID:        "demo-en",
		Title:          "General Knowledge Quiz (Demo)",
		Lang:           "en",
		DefaultTimeSec: 15,
		ScoringMode:    "speed",
		Questions: []QuestionSpec{
			{
				Index:        0,
				Type:         QuestionTypeMCQ,
				Prompt:       "Which planet in our solar system is known as the Red Planet?",
				Options:      []string{"Venus", "Mars", "Jupiter", "Saturn"},
				CorrectIndex: 1,
				TimeSec:      15,
			},
			{
				Index:        1,
				Type:         QuestionTypeMCQ,
				Prompt:       "True or False: Sound travels faster in water than in air.",
				Options:      []string{"True", "False"},
				CorrectIndex: 0,
				TimeSec:      12,
			},
			{
				Index:        2,
				Type:         QuestionTypeMCQ,
				Prompt:       "Which chemical element has the symbol Au on the periodic table?",
				Options:      []string{"Silver", "Gold", "Argon", "Aluminum"},
				CorrectIndex: 1,
				TimeSec:      15,
			},
			{
				Index:           3,
				Type:            QuestionTypeNumber,
				Prompt:          "Open question: How many sides does a dodecagon have?",
				CorrectIndex:    -1,
				AcceptedAnswers: []string{"12"},
				CorrectAnswer:   "12",
				Tolerance:       0,
				TimeSec:         20,
			},
			{
				Index:        4,
				Type:         QuestionTypeMCQ,
				Prompt:       "In speed mode, faster correct answers and streaks earn bonus points! Ready for the real quiz?",
				Options:      []string{"Yes, let's play!", "One more coffee first!"},
				CorrectIndex: 0,
				TimeSec:      12,
			},
		},
	}
}

func fetchTabCSVBytes(ctx context.Context, client *http.Client, baseURL, sheetID, tab string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if client == nil {
		client = defaultSafePublicClient
	}
	endpoint := fmt.Sprintf(
		"%s/spreadsheets/d/%s/gviz/tq?tqx=out:csv&sheet=%s",
		strings.TrimRight(baseURL, "/"),
		url.PathEscape(sheetID),
		url.QueryEscape(tab),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "SheetQuiz/1.0")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status %d (ensure sheet is shared publicly)", resp.StatusCode)
	}

	// Reject responses exceeding MaxCSVBytes (2 MiB) rather than silently truncating.
	data, err := readBounded(resp.Body, MaxCSVBytes)
	if err != nil {
		return nil, err
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	prefix := data
	if len(prefix) > 512 {
		prefix = prefix[:512]
	}
	trimmed := prefix
	for {
		next := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(trimmed), []byte("\xef\xbb\xbf")))
		if len(next) == len(trimmed) {
			break
		}
		trimmed = next
	}
	trimmed = bytes.ToLower(trimmed)
	if strings.Contains(ct, "text/html") || bytes.HasPrefix(trimmed, []byte("<!doctype html")) || bytes.HasPrefix(trimmed, []byte("<html")) {
		return nil, ErrPublicSheetAuthGate
	}
	return data, nil
}

var (
	_, cgnatNet, _      = net.ParseCIDR("100.64.0.0/10")
	_, thisNet, _       = net.ParseCIDR("0.0.0.0/8")
	_, linkLocal4, _    = net.ParseCIDR("169.254.0.0/16")
	_, ietfProto4, _    = net.ParseCIDR("192.0.0.0/24")
	_, testNet1, _      = net.ParseCIDR("192.0.2.0/24")
	_, benchmark4Net, _ = net.ParseCIDR("198.18.0.0/15")
	_, testNet2, _      = net.ParseCIDR("198.51.100.0/24")
	_, testNet3, _      = net.ParseCIDR("203.0.113.0/24")
	_, reserved4Net, _  = net.ParseCIDR("240.0.0.0/4")
	_, ula6Net, _       = net.ParseCIDR("fc00::/7")
	_, siteLocal6Net, _ = net.ParseCIDR("fec0::/10")
	_, nat64Net, _      = net.ParseCIDR("64:ff9b::/96")
	_, nat64LocalNet, _ = net.ParseCIDR("64:ff9b:1::/48")
	_, v4Compat6Net, _  = net.ParseCIDR("::/96")
	_, siitNet, _       = net.ParseCIDR("::ffff:0:0:0/96")
	_, discard6Net, _   = net.ParseCIDR("100::/64")
	_, doc6Net, _       = net.ParseCIDR("2001:db8::/32")
	_, bmwg6Net, _      = net.ParseCIDR("2001:2::/48")
	_, sixToFourNet, _  = net.ParseCIDR("2002::/16")
	_, teredoNet, _     = net.ParseCIDR("2001::/32")
)

// IsBlockedIP reports whether ip belongs to loopback, private (RFC1918 / fc00::/7),
// link-local (169.254.0.0/16 / fe80::/10), CGNAT, NAT64, SIIT, 6to4, Teredo, benchmark, reserved, test-net, multicast, or unspecified ranges.
func IsBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	} else if ip16 := ip.To16(); ip16 != nil && siitNet.Contains(ip16) {
		// Check embedded IPv4 inside ::ffff:0:0:0/96 (SIIT IPv4-translated).
		return IsBlockedIP(net.IP(ip16[12:16]))
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if linkLocal4.Contains(ip) || cgnatNet.Contains(ip) || thisNet.Contains(ip) ||
		ietfProto4.Contains(ip) || testNet1.Contains(ip) || testNet2.Contains(ip) || testNet3.Contains(ip) ||
		benchmark4Net.Contains(ip) || reserved4Net.Contains(ip) ||
		ula6Net.Contains(ip) || siteLocal6Net.Contains(ip) ||
		nat64Net.Contains(ip) || nat64LocalNet.Contains(ip) || v4Compat6Net.Contains(ip) ||
		discard6Net.Contains(ip) || doc6Net.Contains(ip) || bmwg6Net.Contains(ip) ||
		sixToFourNet.Contains(ip) || teredoNet.Contains(ip) {
		return true
	}
	return false
}

// SafeDialContext resolves addr and refuses to dial any loopback, private, or link-local IP.
// When multiple safe IPs are resolved, it falls back across them in order.
func SafeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return safeDialWithDeps(ctx, network, addr, net.DefaultResolver.LookupIPAddr, dialer.DialContext)
}

func safeDialWithDeps(
	ctx context.Context,
	network, addr string,
	lookup func(context.Context, string) ([]net.IPAddr, error),
	dial func(context.Context, string, string) (net.Conn, error),
) (net.Conn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if strings.Contains(host, "%") || isBlockedHostname(host) {
		return nil, fmt.Errorf("blocked destination host %q", host)
	}
	if ip := net.ParseIP(host); ip != nil && IsBlockedIP(ip) {
		return nil, fmt.Errorf("blocked destination IP %s", ip.String())
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ips, err := lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no IP addresses resolved for %q", host)
	}
	for _, resolved := range ips {
		if IsBlockedIP(resolved.IP) {
			return nil, fmt.Errorf("blocked destination IP %s", resolved.IP.String())
		}
	}
	var lastErr error
	for _, resolved := range ips {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		conn, dialErr := dial(ctx, network, net.JoinHostPort(resolved.IP.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

var (
	safeHTTPTransport = func() *http.Transport {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.DialContext = SafeDialContext
		tr.MaxIdleConns = 32
		tr.MaxIdleConnsPerHost = 8
		tr.IdleConnTimeout = 90 * time.Second
		tr.TLSHandshakeTimeout = 5 * time.Second
		return tr
	}()
	defaultSafePublicClient = NewSafeHTTPClient(10 * time.Second)
	defaultSafeOAuthClient  = newSafeOAuthHTTPClient(10 * time.Second)
)

func effectiveURLPort(u *url.URL) string {
	if u == nil {
		return ""
	}
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	default:
		return ""
	}
}

// NewSafeHTTPClient returns an HTTP client whose transport blocks SSRF destinations on dial,
// restricts redirects to safe https:// destinations, and strips sensitive auth headers across hosts.
func NewSafeHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: safeHTTPTransport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("stopped after 5 redirects")
			}
			if err := validateHTTPSURL(req.URL.String(), true); err != nil {
				return fmt.Errorf("blocked redirect destination: %w", err)
			}
			if len(via) > 0 && (!strings.EqualFold(req.URL.Hostname(), via[0].URL.Hostname()) || effectiveURLPort(req.URL) != effectiveURLPort(via[0].URL)) {
				req.Header.Del("Authorization")
				req.Header.Del("Proxy-Authorization")
				req.Header.Del("Cookie")
			}
			return nil
		},
	}
}

func newSafeOAuthHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: safeHTTPTransport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("stopped after 5 redirects")
			}
			if err := validateHTTPSURL(req.URL.String(), true); err != nil {
				return fmt.Errorf("blocked redirect destination: %w", err)
			}
			if !strings.EqualFold(req.URL.Hostname(), "sheets.googleapis.com") || effectiveURLPort(req.URL) != "443" {
				return errors.New("blocked OAuth redirect off sheets.googleapis.com")
			}
			return nil
		},
	}
}

func isBlockedHostname(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	switch h {
	case "", "localhost", "ip6-localhost", "metadata", "metadata.goog", "instance-data":
		return true
	}
	for _, suffix := range []string{".localhost", ".local", ".internal", ".svc"} {
		if strings.HasSuffix(h, suffix) {
			return true
		}
	}
	return false
}

func isObfuscatedNumericHost(host string) bool {
	host = strings.TrimSuffix(strings.TrimSpace(host), ".")
	if host == "" {
		return false
	}
	labels := strings.Split(host, ".")
	for _, lbl := range labels {
		if lbl == "" {
			return false
		}
		if _, err := strconv.ParseUint(lbl, 0, 64); err != nil {
			return false
		}
	}
	return true
}

// NormalizeImageURL rewrites common cloud-share image URLs (Google Drive, GCS console,
// gs://, Dropbox, =IMAGE("...")) into direct HTTPS image URLs while leaving signed
// storage.googleapis.com URLs completely untouched byte-for-byte.
func NormalizeImageURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if len(s) >= 2 {
		if (s[0] == '<' && s[len(s)-1] == '>') ||
			(s[0] == '"' && s[len(s)-1] == '"') ||
			(s[0] == '\'' && s[len(s)-1] == '\'') {
			s = strings.TrimSpace(s[1 : len(s)-1])
		}
	}
	if len(s) <= MaxURLLength+256 {
		if m := imageFormulaRegex.FindStringSubmatch(s); len(m) == 4 {
			if m[2] != "" {
				s = strings.TrimSpace(m[2])
			} else if m[3] != "" {
				s = strings.TrimSpace(m[3])
			}
		}
	}
	if strings.HasPrefix(strings.ToLower(s), "gs://") {
		rest := s[len("gs://"):]
		slash := strings.IndexByte(rest, '/')
		if slash > 0 && slash < len(rest)-1 {
			bucket := rest[:slash]
			object := rest[slash+1:]
			return "https://storage.googleapis.com/" + bucket + "/" + object
		}
		return s
	}

	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return s
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")

	switch host {
	case "storage.googleapis.com":
		// Preserve public and V4/V2 signed GCS URLs byte-for-byte.
		return s

	case "storage.cloud.google.com":
		if u.User != nil || (u.Port() != "" && u.Port() != "443") {
			return s
		}
		q := u.Query()
		for k := range q {
			if strings.EqualFold(k, "X-Goog-Signature") || strings.EqualFold(k, "Signature") {
				return s
			}
		}
		q.Del("authuser")
		out := *u
		out.Scheme = "https"
		out.Host = "storage.googleapis.com"
		out.RawQuery = q.Encode()
		return out.String()

	case "drive.google.com", "www.drive.google.com", "drive.usercontent.google.com":
		if u.User != nil || (u.Port() != "" && u.Port() != "443") {
			return s
		}
		var id string
		if m := driveFilePathRegex.FindStringSubmatch(u.Path); len(m) == 2 {
			id = m[1]
		} else {
			q := u.Query()
			switch strings.ToLower(u.Path) {
			case "/open", "/uc", "/download", "/thumbnail":
				if cand := strings.TrimSpace(q.Get("id")); driveFileIDRegex.MatchString(cand) {
					id = cand
				}
			}
		}
		if id == "" {
			return s
		}
		srcQ := u.Query()
		sz := "w1600"
		if strings.EqualFold(u.Path, "/thumbnail") {
			if existing := strings.TrimSpace(srcQ.Get("sz")); existing != "" {
				sz = existing
			}
		}
		outQ := url.Values{}
		outQ.Set("id", id)
		outQ.Set("sz", sz)
		if rk := strings.TrimSpace(srcQ.Get("resourcekey")); rk != "" {
			outQ.Set("resourcekey", rk)
		}
		return "https://drive.google.com/thumbnail?" + outQ.Encode()

	case "dropbox.com", "www.dropbox.com":
		if u.User != nil || (u.Port() != "" && u.Port() != "443") {
			return s
		}
		if strings.HasPrefix(u.Path, "/s/") || strings.HasPrefix(u.Path, "/scl/fi/") {
			q := u.Query()
			q.Del("dl")
			q.Set("raw", "1")
			out := *u
			out.Scheme = "https"
			out.RawQuery = q.Encode()
			return out.String()
		}
	}

	return s
}

func hasUnsafeURLRune(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if unicode.IsControl(r) || isUnsafeFormatRune(r) {
			return true
		}
	}
	return false
}

func validateHTTPSURL(raw string, requireHTTPS bool) error {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) > MaxURLLength {
		return fmt.Errorf("URL exceeds %d characters", MaxURLLength)
	}
	if hasUnsafeURLRune(trimmed) {
		return errors.New("URL contains invalid control or format characters")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.User != nil {
		return errors.New("must be a valid URL without userinfo")
	}
	scheme := strings.ToLower(u.Scheme)
	if requireHTTPS {
		if scheme != "https" {
			return errors.New("must use https:// scheme")
		}
	} else if scheme != "https" && scheme != "http" {
		return errors.New("must use http:// or https:// scheme")
	}

	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if strings.Contains(host, "%") || isBlockedHostname(host) {
		return errors.New("internal or localhost URLs are not allowed")
	}
	if ip := net.ParseIP(host); ip != nil {
		if IsBlockedIP(ip) {
			return errors.New("private, loopback, or link-local IP addresses are not allowed")
		}
		return nil
	}
	if isObfuscatedNumericHost(host) {
		return errors.New("numeric IP hostnames are not allowed")
	}
	return nil
}

func indexHeaders(row []string) map[string]int {
	limit := len(row)
	if limit > maxCSVColumns {
		limit = maxCSVColumns
	}
	m := make(map[string]int, limit)
	for i := 0; i < limit; i++ {
		clean := strings.ToLower(sanitizeSheetText(row[i]))
		if clean == "" {
			continue
		}
		if _, exists := m[clean]; !exists {
			m[clean] = i
		}
	}
	return m
}

func isUnsafeFormatRune(r rune) bool {
	if r >= '\U000e0000' && r <= '\U000e007f' {
		// Unicode Tags block (invisible ASCII smuggling / prompt injection).
		return true
	}
	switch r {
	case '\u00ad', // soft hyphen
		'\u061c',           // Arabic letter mark
		'\u180e',           // Mongolian vowel separator
		'\u200b',           // zero-width space
		'\u200e', '\u200f', // LRM / RLM
		'\u2028', '\u2029', // line / paragraph separators
		'\u202a', '\u202b', '\u202c', '\u202d', // bidi embeddings/overrides
		'\u202e',
		'\u2060', '\u2061', '\u2062', '\u2063', '\u2064', // word joiner & invisible math operators
		'\u2066', '\u2067', '\u2068', '\u2069', // bidi isolates
		'\u206a', '\u206b', '\u206c', '\u206d', '\u206e', '\u206f', // deprecated format controls
		'\ufeff',                     // BOM / ZWNBSP
		'\ufff9', '\ufffa', '\ufffb': // interlinear annotation controls
		return true
	}
	return false
}

// sanitizeSheetText strips non-whitespace control characters and unsafe bidi/zero-width
// format runes from quiz display text while preserving valid ZWJ/ZWNJ sequences.
func sanitizeSheetText(raw string) string {
	if raw == "" {
		return ""
	}
	needsClean := false
	for _, r := range raw {
		if (unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r') || isUnsafeFormatRune(r) || r == utf8.RuneError {
			needsClean = true
			break
		}
	}
	if !needsClean {
		return strings.TrimSpace(raw)
	}
	var b strings.Builder
	b.Grow(len(raw))
	for len(raw) > 0 {
		r, size := utf8.DecodeRuneInString(raw)
		raw = raw[size:]
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if (unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r') || isUnsafeFormatRune(r) {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func cell(row []string, headers map[string]int, key string) string {
	idx, ok := headers[key]
	if !ok || idx >= len(row) {
		return ""
	}
	return strings.TrimSpace(row[idx])
}
