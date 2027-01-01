package game

import (
	"testing"
)

func TestGameEdgesR44HubAndCodeGenHelpers(t *testing.T) {
	t.Run("invalid_hub_params_and_codegen", func(t *testing.T) {
		h := NewHubWithMaxRooms(-1, -1, -5)
		defer h.Close()

		if h == nil {
			t.Fatal("expected non-nil hub")
		}

		_, err := h.CreateRoom(nil)
		if err == nil {
			t.Error("expected error creating room with nil quiz")
		}
	})

	t.Run("room_code_validation_helpers", func(t *testing.T) {
		if NormalizeRoomCode("  abc123xyz  ") != "ABC123XYZ" {
			t.Errorf("unexpected normalization: %q", NormalizeRoomCode("  abc123xyz  "))
		}

		if IsValidRoomCode("ABCDEF") != true {
			t.Errorf("expected valid room code ABCDEF")
		}
		if IsValidRoomCode("ABC0EF") != false {
			t.Errorf("expected invalid room code ABC0EF due to zero")
		}
		if IsValidRoomCode("ABCDEFGH") != false {
			t.Errorf("expected invalid room code due to length")
		}

		if !isSafeLookupCode("ABC123XYZ") {
			t.Errorf("expected safe lookup code")
		}
		if isSafeLookupCode("ABC/123") {
			t.Errorf("expected unsafe lookup code with slash")
		}
		if isSafeLookupCode("") {
			t.Errorf("expected empty lookup code to be unsafe")
		}
	})
}
