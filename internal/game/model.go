package game

import (
	"math"
	"strings"
	"time"
	"unicode"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

type Phase string

const (
	PhaseLobby          Phase = "LOBBY"
	PhaseQuestionActive Phase = "QUESTION_ACTIVE"
	PhaseQuestionReveal Phase = "QUESTION_REVEAL"
	PhaseLeaderboard    Phase = "LEADERBOARD"
	PhasePodium         Phase = "PODIUM"
)

type QuestionStatus string

const (
	QuestionUnplayed QuestionStatus = "unplayed"
	QuestionActive   QuestionStatus = "active"
	QuestionRevealed QuestionStatus = "revealed"
)

// InboundMsg represents a WebSocket command received from a host or player connection.
type InboundMsg struct {
	PlayerID              string `json:"-"`
	IsHost                bool   `json:"-"`
	Type                  string `json:"type"`
	QuestionIndex         int    `json:"question_index"`
	ExpectedQuestionIndex *int   `json:"expected_question_index,omitempty"`
	Choice                int    `json:"choice"`
	Text                  string `json:"text"`
	Phase                 Phase  `json:"phase"`
	TargetPlayerID        string `json:"target_player_id,omitempty"`
	SourcePlayerID        string `json:"source_player_id,omitempty"`
	Locked                *bool  `json:"locked,omitempty"`
	Seconds               int    `json:"seconds,omitempty"`
	Correct               *bool  `json:"correct,omitempty"`
	WaitForRead           *bool  `json:"wait_for_read,omitempty"`
	PracticeCount         *int   `json:"practice_count,omitempty"`
	Lang                  string `json:"lang,omitempty"`
}

// RoundAnswer stores a player's immutable submission and earned points for one question.
type RoundAnswer struct {
	Choice     int       `json:"-"`
	Text       string    `json:"-"`
	Correct    bool      `json:"-"`
	Points     int       `json:"-"`
	ResponseMs int64     `json:"-"`
	AnsweredAt time.Time `json:"-"`
}

// QuestionNavItem is a host-only navigation summary for the right-side question drawer.
type QuestionNavItem struct {
	Index         int            `json:"index"`
	Type          string         `json:"type"`
	Practice      bool           `json:"practice,omitempty"`
	Prompt        string         `json:"prompt"`
	Status        QuestionStatus `json:"status"`
	AnsweredCount int            `json:"answered_count"`
	OptionCount   int            `json:"option_count,omitempty"`
	ImageURL      string         `json:"image_url,omitempty"`
	ImageAlt      string         `json:"image_alt,omitempty"`
}

// FastestResponder summarizes the fastest correct player for a revealed question.
type FastestResponder struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ResponseMs int64  `json:"response_ms"`
}

// QuestionStats summarizes per-round accuracy and response speed on QUESTION_REVEAL.
type QuestionStats struct {
	AnsweredCount  int               `json:"answered_count"`
	CorrectCount   int               `json:"correct_count"`
	AccuracyPct    int               `json:"accuracy_pct"`
	AvgResponseMs  int64             `json:"avg_response_ms"`
	FastestCorrect *FastestResponder `json:"fastest_correct,omitempty"`
}

// FastestPlayerStat identifies the player with the lowest average response time on PODIUM.
type FastestPlayerStat struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	AvgResponseMs int64  `json:"avg_response_ms"`
}

// StreakPlayerStat identifies the player with the longest correct streak on PODIUM.
type StreakPlayerStat struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Streak int    `json:"streak"`
}

// PodiumStats summarizes overall quiz accuracy and standout awards on PODIUM.
type PodiumStats struct {
	TotalQuestionsPlayed int                `json:"total_questions_played"`
	AvgAccuracyPct       int                `json:"avg_accuracy_pct"`
	FastestPlayer        *FastestPlayerStat `json:"fastest_player,omitempty"`
	LongestStreakPlayer  *StreakPlayerStat  `json:"longest_streak_player,omitempty"`
}

// QuestionSnapshot provides an actor-synchronized view of a question for the voice service.
type QuestionSnapshot struct {
	Index         int
	Total         int
	Type          string
	Practice      bool
	Prompt        string
	Options       []string
	Tolerance     float64
	Status        QuestionStatus
	Revealed      bool
	CorrectIndex  int
	CorrectAnswer string
}

// PlayerState holds the server-authoritative state for a joined player.
// When serialized in peer-visible lists, ID is replaced with the non-secret PublicID.
type PlayerState struct {
	ID               string              `json:"id"`
	PublicID         string              `json:"-"`
	Name             string              `json:"name"`
	Score            int                 `json:"score"`
	Streak           int                 `json:"streak"`
	Connected        bool                `json:"connected"`
	HasEverConnected bool                `json:"-"`
	LastDelta        int                 `json:"last_delta"`
	RankDelta        int                 `json:"rank_delta,omitempty"`
	AnsweredRound    int                 `json:"-"`
	LastChoice       int                 `json:"-"`
	LastText         string              `json:"-"`
	LastCorrect      bool                `json:"-"`
	Answers          map[int]RoundAnswer `json:"-"`
}

// OpenAnswerEntry represents a player's submitted open-ended answer shown during reveal.
type OpenAnswerEntry struct {
	PlayerID   string `json:"player_id"`
	PlayerName string `json:"player_name"`
	Text       string `json:"text"`
	Correct    bool   `json:"correct"`
}

// PublicQuestion is the sanitized question payload sent over WebSockets.
// Answer keys and explanations are only populated during QUESTION_REVEAL and LEADERBOARD.
type PublicQuestion struct {
	Index            int      `json:"index"`
	Type             string   `json:"type"`
	Practice         bool     `json:"practice,omitempty"`
	Prompt           string   `json:"prompt"`
	Options          []string `json:"options,omitempty"`
	Tolerance        float64  `json:"tolerance,omitempty"`
	TimeSec          int      `json:"time_sec"`
	ImageURL         string   `json:"image_url,omitempty"`
	ImageAlt         string   `json:"image_alt,omitempty"`
	PointsMultiplier float64  `json:"points_multiplier,omitempty"`
	Explanation      string   `json:"explanation,omitempty"`
	CorrectIndex     *int     `json:"correct_index,omitempty"`
	CorrectAnswer    string   `json:"correct_answer,omitempty"`
}

// PlayerSelfView communicates personalized round feedback and reconnect state to a player.
type PlayerSelfView struct {
	ID          string `json:"id"`
	PublicID    string `json:"public_id,omitempty"`
	Name        string `json:"name"`
	Score       int    `json:"score"`
	Streak      int    `json:"streak"`
	LastDelta   int    `json:"last_delta"`
	LastCorrect bool   `json:"last_correct,omitempty"`
	Rank        int    `json:"rank"`
	RankDelta   int    `json:"rank_delta,omitempty"`
	HasAnswered bool   `json:"has_answered"`
	LastChoice  int    `json:"last_choice"`
	LastText    string `json:"last_text,omitempty"`
}

// StateSyncMsg synchronizes full room state on connect, reconnect, or phase transition.
type StateSyncMsg struct {
	Type            string            `json:"type"`
	RoomCode        string            `json:"room_code"`
	QuizTitle       string            `json:"quiz_title"`
	QuizLang        string            `json:"quiz_lang,omitempty"`
	ScoringMode     string            `json:"scoring_mode"`
	Phase           Phase             `json:"phase"`
	IsHost          bool              `json:"is_host"`
	Locked          bool              `json:"locked,omitempty"`
	Paused          bool              `json:"paused,omitempty"`
	Reading         bool              `json:"reading,omitempty"`
	WaitForRead     bool              `json:"wait_for_read,omitempty"`
	PracticeCount   int               `json:"practice_count,omitempty"`
	RemainingMs     int64             `json:"remaining_ms,omitempty"`
	QuestionIndex   int               `json:"question_index"`
	TotalQuestions  int               `json:"total_questions"`
	CompletedCount  int               `json:"completed_count"`
	ScoredTotal     int               `json:"scored_total,omitempty"`
	ScoredCompleted int               `json:"scored_completed,omitempty"`
	QuestionStatus  QuestionStatus    `json:"question_status,omitempty"`
	Questions       []QuestionNavItem `json:"questions,omitempty"`
	ServerNowUnixMs int64             `json:"server_now_unix_ms"`
	EndsAtUnixMs    int64             `json:"ends_at_unix_ms,omitempty"`
	Players         []PlayerState     `json:"players"`
	Leaderboard     []PlayerState     `json:"leaderboard,omitempty"`
	Question        *PublicQuestion   `json:"question,omitempty"`
	Counts          []int             `json:"counts,omitempty"`
	OpenAnswers     []OpenAnswerEntry `json:"open_answers,omitempty"`
	Answered        int               `json:"answered"`
	TotalConnected  int               `json:"total_connected"`
	Self            *PlayerSelfView   `json:"self,omitempty"`
	QuestionStats   *QuestionStats    `json:"question_stats,omitempty"`
	PodiumStats     *PodiumStats      `json:"podium_stats,omitempty"`
}

// LobbyUpdateMsg notifies connected clients of roster/connection changes.
type LobbyUpdateMsg struct {
	Type    string        `json:"type"`
	Players []PlayerState `json:"players"`
}

// AnswerCountMsg broadcasts live submission progress during QUESTION_ACTIVE.
type AnswerCountMsg struct {
	Type     string `json:"type"`
	Answered int    `json:"answered"`
	Total    int    `json:"total"`
}

// RevealMsg carries the round outcome, answer distribution, and updated leaderboard.
type RevealMsg struct {
	Type          string            `json:"type"`
	CorrectIndex  int               `json:"correct_index"`
	CorrectAnswer string            `json:"correct_answer,omitempty"`
	Explanation   string            `json:"explanation,omitempty"`
	Counts        []int             `json:"counts,omitempty"`
	OpenAnswers   []OpenAnswerEntry `json:"open_answers,omitempty"`
	Leaderboard   []PlayerState     `json:"leaderboard"`
	QuestionStats *QuestionStats    `json:"question_stats,omitempty"`
}

// AnswerAckMsg confirms receipt (or rejection) of a player's answer for the active question.
type AnswerAckMsg struct {
	Type          string `json:"type"`
	Accepted      bool   `json:"accepted"`
	QuestionIndex int    `json:"question_index"`
	Choice        int    `json:"choice"`
	Text          string `json:"text,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

// RoomInfo provides a read-only summary for HTTP metadata inspection.
type RoomInfo struct {
	RoomCode      string `json:"room_code"`
	QuizTitle     string `json:"quiz_title"`
	ScoringMode   string `json:"scoring_mode"`
	QuestionCount int    `json:"question_count"`
	Phase         Phase  `json:"phase"`
	PlayerCount   int    `json:"player_count"`
	Locked        bool   `json:"locked,omitempty"`
}

// CalculateScore computes the server-authoritative points awarded for a correct answer.
func CalculateScore(scoringMode string, elapsed, duration time.Duration, newStreak int) int {
	pts := 1000
	if scoringMode == "speed" && duration > 0 {
		if elapsed < 0 {
			elapsed = 0
		}
		ratio := 1.0 - (elapsed.Seconds() / (2.0 * duration.Seconds()))
		clamped := math.Max(0.5, math.Min(1.0, ratio))
		pts = int(math.Round(1000.0 * clamped))
	}
	streakBonus := 0
	if newStreak >= 6 {
		streakBonus = 500
	} else if newStreak > 1 {
		streakBonus = (newStreak - 1) * 100
	}
	return pts + streakBonus
}

// IsOpenAnswerCorrect evaluates an open-ended text or numeric answer against QuestionSpec.
func IsOpenAnswerCorrect(q sheets.QuestionSpec, raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(q.AcceptedAnswers) == 0 {
		return false
	}

	if q.Type == sheets.QuestionTypeNumber {
		numInput := strings.ReplaceAll(trimmed, "\u2212", "-")
		guess, err := sheets.ParseFlexibleFloat(numInput)
		if err != nil {
			return false
		}
		tol := q.Tolerance
		if math.IsNaN(tol) || math.IsInf(tol, 0) || tol < 0 {
			tol = 0
		}
		for _, ans := range q.AcceptedAnswers {
			target, err := sheets.ParseFlexibleFloat(strings.ReplaceAll(ans, "\u2212", "-"))
			if err != nil {
				continue
			}
			if math.Abs(guess-target) <= tol+1e-9 {
				return true
			}
		}
		return false
	}

	normGuess := normalizeAnswerText(trimmed)
	if normGuess == "" {
		return false
	}
	for _, ans := range q.AcceptedAnswers {
		if strings.TrimSpace(ans) == "*" {
			return true
		}
		if normalizeAnswerText(ans) == normGuess {
			return true
		}
	}
	return false
}

func normalizeAnswerText(s string) string {
	var b strings.Builder
	prevSpace := true
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Cf, r) {
			// Skip NFD combining diacritical marks and invisible format characters without introducing a space.
			continue
		}
		switch r {
		case 'œ':
			b.WriteString("oe")
			prevSpace = false
			continue
		case 'æ':
			b.WriteString("ae")
			prevSpace = false
			continue
		case 'ß':
			b.WriteString("ss")
			prevSpace = false
			continue
		}
		r = foldAccent(r)
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			prevSpace = false
		} else if !prevSpace {
			b.WriteByte(' ')
			prevSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

func foldAccent(r rune) rune {
	switch r {
	case 'à', 'á', 'â', 'ä', 'ã', 'å', 'ā', 'ă', 'ą':
		return 'a'
	case 'ç', 'ć', 'ĉ', 'ċ', 'č':
		return 'c'
	case 'ď', 'đ':
		return 'd'
	case 'è', 'é', 'ê', 'ë', 'ē', 'ĕ', 'ė', 'ę', 'ě':
		return 'e'
	case 'ğ', 'ĝ', 'ġ', 'ģ':
		return 'g'
	case 'ì', 'í', 'î', 'ï', 'ĩ', 'ī', 'ĭ', 'į', 'ı':
		return 'i'
	case 'ł':
		return 'l'
	case 'ñ', 'ń', 'ņ', 'ň':
		return 'n'
	case 'ò', 'ó', 'ô', 'ö', 'õ', 'ø', 'ō', 'ŏ', 'ő':
		return 'o'
	case 'ŕ', 'ŗ', 'ř':
		return 'r'
	case 'ś', 'ŝ', 'ş', 'š':
		return 's'
	case 'ţ', 'ť', 'ŧ':
		return 't'
	case 'ù', 'ú', 'û', 'ü', 'ũ', 'ū', 'ŭ', 'ů', 'ű', 'ų':
		return 'u'
	case 'ý', 'ÿ', 'ŷ':
		return 'y'
	case 'ź', 'ż', 'ž':
		return 'z'
	default:
		return r
	}
}
