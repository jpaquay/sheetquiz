package sheets

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	QuestionTypeMCQ    = "mcq"
	QuestionTypeText   = "text"
	QuestionTypeNumber = "number"
)

var (
	sheetIDRegex = regexp.MustCompile(`/spreadsheets/d/([a-zA-Z0-9-_]+)`)
	rawIDRegex   = regexp.MustCompile(`^[a-zA-Z0-9-_]{20,}$`)

	ErrOAuthTokenExpired   = errors.New("Google OAuth access token expired or revoked")
	ErrSheetForbidden      = errors.New("logged-in Google account does not have read access to this spreadsheet")
	ErrPublicSheetAuthGate = errors.New("Google returned an HTML sign-in page; ensure the Sheet is shared as 'Anyone with the link can view' and the tab name exists")
)

// QuizSpec represents a validated, immutable quiz loaded from Google Sheets or demo data.
type QuizSpec struct {
	SheetID        string
	Title          string
	DefaultTimeSec int
	ScoringMode    string // "speed" or "standard"
	WebhookURL     string
	Questions      []QuestionSpec
}

// QuestionSpec represents a single quiz question (MCQ or open-ended text/number).
// Answer keys are marked json:"-" and never serialized directly to players.
type QuestionSpec struct {
	Index           int      `json:"index"`
	Type            string   `json:"type"` // "mcq", "text", or "number"
	Prompt          string   `json:"prompt"`
	Options         []string `json:"options,omitempty"` // 2 to 4 options when Type == "mcq"
	CorrectIndex    int      `json:"-"`                 // NEVER serialized to players during active round
	AcceptedAnswers []string `json:"-"`                 // NEVER serialized to players during active round
	CorrectAnswer   string   `json:"-"`                 // Display answer revealed after round ends
	Tolerance       float64  `json:"tolerance,omitempty"`
	TimeSec         int      `json:"time_sec"`
	ImageURL        string   `json:"image_url,omitempty"`
}

// ExtractSheetID extracts a Google Spreadsheet ID from a full URL or raw ID string.
func ExtractSheetID(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if m := sheetIDRegex.FindStringSubmatch(raw); len(m) == 2 {
		return m[1], nil
	}
	if rawIDRegex.MatchString(raw) {
		return raw, nil
	}
	return "", errors.New("invalid Google Sheet URL or ID")
}

// LoadFromURL fetches the Meta and Questions tabs from a public Google Sheet via gviz CSV.
func LoadFromURL(ctx context.Context, rawURL string) (*QuizSpec, error) {
	return LoadFromURLWithBase(ctx, rawURL, "https://docs.google.com")
}

// LoadFromURLWithBase fetches the Meta and Questions tabs using a configurable base URL (for testing).
func LoadFromURLWithBase(ctx context.Context, rawURL, baseURL string) (*QuizSpec, error) {
	sheetID, err := ExtractSheetID(rawURL)
	if err != nil {
		return nil, err
	}

	client := &http.Client{Timeout: 10 * time.Second}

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
	return LoadFromURLWithOAuthAndBase(ctx, rawURL, accessToken, "https://sheets.googleapis.com")
}

// LoadFromURLWithOAuthAndBase fetches Meta and Questions tabs via Sheets API v4 using a configurable base URL (for testing).
func LoadFromURLWithOAuthAndBase(ctx context.Context, rawURL, accessToken, apiBaseURL string) (*QuizSpec, error) {
	sheetID, err := ExtractSheetID(rawURL)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(accessToken) == "" {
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

	client := &http.Client{Timeout: 10 * time.Second}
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
		return nil, errors.New("Google Sheets API rejected request; ensure 'Meta' and 'Questions' tabs exist")
	default:
		return nil, fmt.Errorf("Google Sheets API error (status %d)", resp.StatusCode)
	}

	var body struct {
		ValueRanges []struct {
			Range  string  `json:"range"`
			Values [][]any `json:"values"`
		} `json:"valueRanges"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode Google Sheets API response: %w", err)
	}
	if len(body.ValueRanges) < 2 {
		return nil, errors.New("Google Sheets API response missing Meta or Questions range")
	}

	metaRows := anyMatrixToStrings(body.ValueRanges[0].Values)
	qRows := anyMatrixToStrings(body.ValueRanges[1].Values)
	return ParseRows(sheetID, metaRows, qRows)
}

func anyMatrixToStrings(in [][]any) [][]string {
	out := make([][]string, len(in))
	for i, row := range in {
		srow := make([]string, len(row))
		for j, cell := range row {
			switch v := cell.(type) {
			case nil:
				srow[j] = ""
			case string:
				srow[j] = v
			default:
				srow[j] = fmt.Sprint(v)
			}
		}
		out[i] = srow
	}
	return out
}

// ParseCSV parses Meta and Questions CSV streams into a validated QuizSpec.
func ParseCSV(sheetID string, metaCSV, questionsCSV io.Reader) (*QuizSpec, error) {
	mr := csv.NewReader(metaCSV)
	mr.FieldsPerRecord = -1
	metaRows, err := mr.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parse Meta CSV: %w", err)
	}

	qr := csv.NewReader(questionsCSV)
	qr.FieldsPerRecord = -1
	qRows, err := qr.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parse Questions CSV: %w", err)
	}

	return ParseRows(sheetID, metaRows, qRows)
}

// ParseRows validates parsed Meta and Questions cell matrices into a QuizSpec.
func ParseRows(sheetID string, metaRows, qRows [][]string) (*QuizSpec, error) {

	spec := &QuizSpec{
		SheetID:        sheetID,
		Title:          "Untitled Quiz",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
	}

	if len(metaRows) >= 2 {
		headers := indexHeaders(metaRows[0])
		row := metaRows[1]
		if v := cell(row, headers, "title"); v != "" {
			spec.Title = v
		}
		if rawTime := cell(row, headers, "default_time_sec"); rawTime != "" {
			v, err := strconv.Atoi(rawTime)
			if err != nil || v < 5 || v > 300 {
				return nil, fmt.Errorf("Meta default_time_sec %q must be an integer between 5 and 300", rawTime)
			}
			spec.DefaultTimeSec = v
		}
		if v := strings.ToLower(cell(row, headers, "scoring_mode")); v != "" {
			if v != "standard" && v != "speed" {
				return nil, fmt.Errorf("Meta scoring_mode %q must be 'speed' or 'standard'", v)
			}
			spec.ScoringMode = v
		}
		if wh := cell(row, headers, "webhook_url"); wh != "" {
			if err := validateHTTPSURL(wh, true); err != nil {
				return nil, fmt.Errorf("Meta webhook_url: %w", err)
			}
			spec.WebhookURL = wh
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

	for i, row := range qRows[1:] {
		prompt := cell(row, qHeaders, "question")
		if prompt == "" {
			continue
		}
		var opts []string
		for _, col := range []string{"option_a", "option_b", "option_c", "option_d"} {
			if val := cell(row, qHeaders, col); val != "" {
				opts = append(opts, val)
			}
		}

		rawType := strings.ToLower(cell(row, qHeaders, "type"))
		if rawType == "open" {
			rawType = QuestionTypeText
		}
		if rawType == "" {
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
				return nil, fmt.Errorf("row %d: time_sec %q must be between 5 and 300", i+2, rawTime)
			}
			tSec = v
		}

		imgURL := cell(row, qHeaders, "image_url")
		if imgURL != "" {
			if err := validateHTTPSURL(imgURL, false); err != nil {
				return nil, fmt.Errorf("row %d: image_url: %w", i+2, err)
			}
		}

		switch rawType {
		case QuestionTypeMCQ:
			if len(opts) < 2 {
				return nil, fmt.Errorf("row %d: need at least option_a and option_b", i+2)
			}
			ansLetter := strings.ToUpper(cell(row, qHeaders, "correct_option"))
			if len(ansLetter) != 1 {
				return nil, fmt.Errorf("row %d: invalid correct_option %q (expected A..D)", i+2, ansLetter)
			}
			correctIdx := int(ansLetter[0] - 'A')
			if correctIdx < 0 || correctIdx >= len(opts) {
				return nil, fmt.Errorf("row %d: correct_option %q out of range for %d options", i+2, ansLetter, len(opts))
			}
			spec.Questions = append(spec.Questions, QuestionSpec{
				Index:        len(spec.Questions),
				Type:         QuestionTypeMCQ,
				Prompt:       prompt,
				Options:      opts,
				CorrectIndex: correctIdx,
				TimeSec:      tSec,
				ImageURL:     imgURL,
			})

		case QuestionTypeText, QuestionTypeNumber:
			rawAns := cell(row, qHeaders, "correct_answer")
			if rawAns == "" {
				rawAns = cell(row, qHeaders, "correct_option")
			}
			if rawAns == "" || strings.HasPrefix(strings.ToUpper(rawAns), "TODO") {
				return nil, fmt.Errorf("row %d: open question missing correct_answer", i+2)
			}
			var accepted []string
			for _, part := range strings.Split(rawAns, "|") {
				trimmed := strings.TrimSpace(part)
				if trimmed != "" {
					accepted = append(accepted, trimmed)
				}
			}
			if len(accepted) == 0 {
				return nil, fmt.Errorf("row %d: open question missing correct_answer", i+2)
			}

			var tol float64
			if rawType == QuestionTypeNumber {
				if _, err := ParseFlexibleFloat(accepted[0]); err != nil {
					return nil, fmt.Errorf("row %d: number question correct_answer %q is not numeric", i+2, accepted[0])
				}
				if rawTol := cell(row, qHeaders, "tolerance"); rawTol != "" {
					v, err := ParseFlexibleFloat(rawTol)
					if err != nil || v < 0 {
						return nil, fmt.Errorf("row %d: invalid tolerance %q", i+2, rawTol)
					}
					tol = v
				}
			}

			spec.Questions = append(spec.Questions, QuestionSpec{
				Index:           len(spec.Questions),
				Type:            rawType,
				Prompt:          prompt,
				CorrectIndex:    -1,
				AcceptedAnswers: accepted,
				CorrectAnswer:   accepted[0],
				Tolerance:       tol,
				TimeSec:         tSec,
				ImageURL:        imgURL,
			})

		default:
			return nil, fmt.Errorf("row %d: unsupported question type %q", i+2, rawType)
		}
	}

	if len(spec.Questions) == 0 {
		return nil, errors.New("no valid questions parsed")
	}
	return spec, nil
}

// ParseFlexibleFloat parses decimal numbers accepting either "." or "," as separator.
func ParseFlexibleFloat(raw string) (float64, error) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(raw), ",", ".")
	cleaned = strings.ReplaceAll(cleaned, " ", "")
	return strconv.ParseFloat(cleaned, 64)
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

	// Limit read to 2 MiB to guard against oversized responses.
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	trimmed := strings.ToLower(strings.TrimSpace(string(data)))
	if strings.Contains(ct, "text/html") || strings.HasPrefix(trimmed, "<!doctype html") || strings.HasPrefix(trimmed, "<html") {
		return nil, ErrPublicSheetAuthGate
	}
	return data, nil
}

var (
	_, cgnatNet, _      = net.ParseCIDR("100.64.0.0/10")
	_, thisNet, _       = net.ParseCIDR("0.0.0.0/8")
	_, linkLocal4, _    = net.ParseCIDR("169.254.0.0/16")
	_, benchmark4Net, _ = net.ParseCIDR("198.18.0.0/15")
	_, reserved4Net, _  = net.ParseCIDR("240.0.0.0/4")
	_, ula6Net, _       = net.ParseCIDR("fc00::/7")
	_, nat64Net, _      = net.ParseCIDR("64:ff9b::/96")
)

// IsBlockedIP reports whether ip belongs to loopback, private (RFC1918 / fc00::/7),
// link-local (169.254.0.0/16 / fe80::/10), CGNAT, NAT64, reserved, multicast, or unspecified ranges.
func IsBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if linkLocal4.Contains(ip) || cgnatNet.Contains(ip) || thisNet.Contains(ip) ||
		benchmark4Net.Contains(ip) || reserved4Net.Contains(ip) ||
		ula6Net.Contains(ip) || nat64Net.Contains(ip) {
		return true
	}
	return false
}

// SafeDialContext resolves addr and refuses to dial any loopback, private, or link-local IP.
func SafeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if isBlockedHostname(host) {
		return nil, fmt.Errorf("blocked destination host %q", host)
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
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
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
}

// NewSafeHTTPClient returns an HTTP client whose transport blocks SSRF destinations on dial.
func NewSafeHTTPClient(timeout time.Duration) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = SafeDialContext
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
	}
}

func isBlockedHostname(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "" || h == "localhost" || h == "ip6-localhost" {
		return true
	}
	for _, suffix := range []string{".localhost", ".local", ".internal"} {
		if strings.HasSuffix(h, suffix) {
			return true
		}
	}
	return false
}

func isObfuscatedNumericHost(host string) bool {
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

func validateHTTPSURL(raw string, requireHTTPS bool) error {
	u, err := url.Parse(strings.TrimSpace(raw))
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

	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if isBlockedHostname(host) {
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
	m := make(map[string]int, len(row))
	for i, h := range row {
		clean := strings.TrimPrefix(strings.TrimSpace(h), "\ufeff")
		m[strings.ToLower(clean)] = i
	}
	return m
}

func cell(row []string, headers map[string]int, key string) string {
	idx, ok := headers[key]
	if !ok || idx >= len(row) {
		return ""
	}
	return strings.TrimSpace(row[idx])
}
