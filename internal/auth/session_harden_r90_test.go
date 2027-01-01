package auth

import (
	"strconv"
	"testing"
	"time"
)

func TestSessionHardenR90ClockSkewTokenAndRoomEdges(t *testing.T) {
	base := time.Unix(1_880_000_000, 0).UTC()
	s, err := NewSigner("dummy-secret-r90-material")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	s.now = func() time.Time { return base }

	t.Run("verify_host_clock_skew_expiration_boundaries", func(t *testing.T) {
		// Valid token expiring 1 hour from now
		tok := s.SignHostWithTTL("ROOM90", time.Hour)
		if role, pid, ok := s.Verify(tok, "ROOM90"); !ok || role != RoleHost || pid != "" {
			t.Fatalf("expected valid host token to verify successfully, got ok=%v", ok)
		}

		// Expired token (exp in the past)
		expiredExp := base.Add(-10 * time.Second).Unix()
		expiredPayload := "h|ROOM90|" + strconv.FormatInt(expiredExp, 10)
		expiredTok := expiredPayload + "|" + s.macHex(expiredPayload)
		if _, _, ok := s.Verify(expiredTok, "ROOM90"); ok {
			t.Fatal("expected Verify to reject expired token")
		}
	})

	t.Run("verify_token_timestamp_overflow_and_malformed", func(t *testing.T) {
		// Timestamp overflow / out of range
		overflowPayload := "h|ROOM90|99999999999999999999"
		overflowTok := overflowPayload + "|" + s.macHex(overflowPayload)
		if _, _, ok := s.Verify(overflowTok, "ROOM90"); ok {
			t.Fatal("expected Verify to reject timestamp overflow token")
		}

		// Non-numeric timestamp
		nonNumPayload := "h|ROOM90|not-a-number"
		nonNumTok := nonNumPayload + "|" + s.macHex(nonNumPayload)
		if _, _, ok := s.Verify(nonNumTok, "ROOM90"); ok {
			t.Fatal("expected Verify to reject non-numeric timestamp token")
		}
	})

	t.Run("room_code_special_chars_and_control_bytes", func(t *testing.T) {
		badRooms := []string{
			"ROOM\x0090",
			"ROOM\n90",
			"ROOM|90",
			"ROOM\x7f90",
			"   ",
			"",
		}
		for _, room := range badRooms {
			if tok := s.SignHost(room); tok != "" {
				t.Errorf("SignHost(%q) should return empty string for invalid room code", room)
			}
			if tok := s.SignPlayer(room, "player1"); tok != "" {
				t.Errorf("SignPlayer(%q) should return empty string for invalid room code", room)
			}
		}
	})

	t.Run("player_id_special_chars_and_control_bytes", func(t *testing.T) {
		badPlayers := []string{
			"player\x001",
			"player\n1",
			"player|1",
			"player\x7f1",
			"",
		}
		for _, pid := range badPlayers {
			if tok := s.SignPlayer("ROOM90", pid); tok != "" {
				t.Errorf("SignPlayer with invalid player ID %q should return empty string", pid)
			}
		}
	})
}
