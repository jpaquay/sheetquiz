package auth

import (
	"bytes"
	"crypto/sha256"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAuthHardenR75DeriveSubkeyAndNewSigner(t *testing.T) {
	master := []byte("dummy-master-key-r75")
	masterCopy := append([]byte(nil), master...)

	k1 := DeriveSubkey(master, subkeyLabelSessionHMAC)
	k2 := DeriveSubkey(master, subkeyLabelSessionHMAC)
	if len(k1) != sha256.Size {
		t.Fatalf("DeriveSubkey len = %d, want %d", len(k1), sha256.Size)
	}
	if !bytes.Equal(k1, k2) {
		t.Fatal("DeriveSubkey is not deterministic")
	}
	if !bytes.Equal(master, masterCopy) {
		t.Fatal("DeriveSubkey mutated caller master slice")
	}

	labels := []string{
		subkeyLabelSessionHMAC,
		subkeyLabelProxyHMAC,
		subkeyLabelOAuthAESGCM,
		subkeyLabelKeyMaterial,
		"",
	}
	derived := make([][]byte, len(labels))
	for i, lbl := range labels {
		derived[i] = DeriveSubkey(master, lbl)
		if len(derived[i]) != sha256.Size {
			t.Fatalf("label %q len = %d, want %d", lbl, len(derived[i]), sha256.Size)
		}
		for j := 0; j < i; j++ {
			if bytes.Equal(derived[i], derived[j]) {
				t.Fatalf("domain collision between labels %q and %q", labels[i], labels[j])
			}
		}
	}

	if bytes.Equal(DeriveSubkey(nil, subkeyLabelSessionHMAC), DeriveSubkey([]byte{0}, subkeyLabelSessionHMAC)) {
		t.Fatal("nil master and 0x00 master collided")
	}

	sEmpty1, err := NewSigner("")
	if err != nil {
		t.Fatalf("NewSigner empty 1: %v", err)
	}
	sEmpty2, err := NewSigner("")
	if err != nil {
		t.Fatalf("NewSigner empty 2: %v", err)
	}
	if bytes.Equal(sEmpty1.KeyMaterial(), sEmpty2.KeyMaterial()) {
		t.Fatal("ephemeral NewSigner(\"\") produced identical key material")
	}
	if sEmpty1.ttl != DefaultSessionTTL || sEmpty1.now == nil {
		t.Fatalf("unexpected ephemeral signer defaults: ttl=%v nowNil=%v", sEmpty1.ttl, sEmpty1.now == nil)
	}

	sDet1, err := NewSigner("dummy-fixed-secret-r75")
	if err != nil {
		t.Fatalf("NewSigner fixed 1: %v", err)
	}
	sDet2, err := NewSigner("dummy-fixed-secret-r75")
	if err != nil {
		t.Fatalf("NewSigner fixed 2: %v", err)
	}
	if !bytes.Equal(sDet1.KeyMaterial(), sDet2.KeyMaterial()) {
		t.Fatal("identical secrets produced different KeyMaterial")
	}
	if bytes.Equal(sDet1.sessionKey, sDet1.KeyMaterial()) {
		t.Fatal("sessionKey must be domain-separated from KeyMaterial")
	}
	var nilSigner *Signer
	if nilSigner.KeyMaterial() != nil {
		t.Fatal("nil Signer KeyMaterial must be nil")
	}
	if (&Signer{}).KeyMaterial() != nil {
		t.Fatal("empty Signer KeyMaterial must be nil")
	}
}

func TestAuthHardenR75SignHostAndPlayerBoundaries(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	s, err := NewSigner("dummy-session-secret-r75")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	s.now = func() time.Time { return base }

	t.Run("nil_and_empty_signers", func(t *testing.T) {
		var nilS *Signer
		if nilS.SignHost("ROOM75") != "" || nilS.SignHostWithTTL("ROOM75", time.Minute) != "" {
			t.Fatal("nil Signer must return empty host tokens")
		}
		if nilS.SignPlayer("ROOM75", "p1") != "" || nilS.SignPlayerWithTTL("ROOM75", "p1", time.Minute) != "" {
			t.Fatal("nil Signer must return empty player tokens")
		}
		emptyS := &Signer{}
		if emptyS.SignHost("ROOM75") != "" || emptyS.SignHostWithTTL("ROOM75", time.Minute) != "" {
			t.Fatal("empty Signer must return empty host tokens")
		}
		if emptyS.SignPlayer("ROOM75", "p1") != "" || emptyS.SignPlayerWithTTL("ROOM75", "p1", time.Minute) != "" {
			t.Fatal("empty Signer must return empty player tokens")
		}
	})

	t.Run("nil_now_fallback", func(t *testing.T) {
		sNilNow, err := NewSigner("dummy-nil-now-r75")
		if err != nil {
			t.Fatalf("NewSigner: %v", err)
		}
		sNilNow.now = nil
		hTok := sNilNow.SignHost("ROOM75")
		pTok := sNilNow.SignPlayer("ROOM75", "player-1")
		if role, pid, ok := sNilNow.Verify(hTok, "room75"); !ok || role != RoleHost || pid != "" {
			t.Fatalf("Verify host with nil now failed: (%q, %q, %v)", role, pid, ok)
		}
		if role, pid, ok := sNilNow.Verify(pTok, "room75"); !ok || role != RolePlayer || pid != "player-1" {
			t.Fatalf("Verify player with nil now failed: (%q, %q, %v)", role, pid, ok)
		}
	})

	t.Run("sign_host_table", func(t *testing.T) {
		expStr := strconv.FormatInt(base.Add(DefaultSessionTTL).Unix(), 10)
		// "h|" + room + "|" + exp + "|" + 64 hex mac
		hostOverhead := len("h|||"+expStr) + sha256.Size*2
		exactHostRoom := strings.Repeat("R", maxSessionTokenLen-hostOverhead)

		cases := []struct {
			name     string
			room     string
			ttl      time.Duration
			now      time.Time
			wantOK   bool
			wantRoom string
			wantTTL  time.Duration
		}{
			{"valid_lowercased_trimmed", "  rm75  ", 2 * time.Minute, base, true, "RM75", 2 * time.Minute},
			{"zero_ttl_uses_default", "RM75", 0, base, true, "RM75", DefaultSessionTTL},
			{"negative_ttl_uses_default", "RM75", -5 * time.Minute, base, true, "RM75", DefaultSessionTTL},
			{"exact_max_token_len", exactHostRoom, 0, base, true, exactHostRoom, DefaultSessionTTL},
			{"over_max_token_len", exactHostRoom + "X", 0, base, false, "", 0},
			{"empty_room", "   ", time.Minute, base, false, "", 0},
			{"pipe_in_room", "RM|75", time.Minute, base, false, "", 0},
			{"space_in_room", "RM 75", time.Minute, base, false, "", 0},
			{"control_in_room", "RM\x0075", time.Minute, base, false, "", 0},
			{"del_in_room", "RM\x7f75", time.Minute, base, false, "", 0},
			{"epoch_zero_exp_rejected", "RM75", 10 * time.Second, time.Unix(-10, 0).UTC(), false, "", 0},
			{"negative_exp_rejected", "RM75", 5 * time.Second, time.Unix(-10, 0).UTC(), false, "", 0},
			{"epoch_exp_1_accepted", "RM75", time.Second, time.Unix(0, 0).UTC(), true, "RM75", time.Second},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				s.now = func() time.Time { return tc.now }
				tok := s.SignHostWithTTL(tc.room, tc.ttl)
				if (tok != "") != tc.wantOK {
					t.Fatalf("SignHostWithTTL(%q, %v) len=%d, wantOK=%v", tc.room, tc.ttl, len(tok), tc.wantOK)
				}
				if !tc.wantOK {
					return
				}
				if len(tok) > maxSessionTokenLen {
					t.Fatalf("token len %d exceeds maxSessionTokenLen %d", len(tok), maxSessionTokenLen)
				}
				expTime := tc.now.Add(tc.wantTTL)
				if role, pid, ok := s.VerifyAt(tok, tc.wantRoom, expTime.Add(-time.Second)); !ok || role != RoleHost || pid != "" {
					t.Fatalf("VerifyAt(exp-1s) = (%q, %q, %v), want host/ok", role, pid, ok)
				}
				if _, _, ok := s.VerifyAt(tok, tc.wantRoom, expTime); ok {
					t.Fatalf("VerifyAt(exp) succeeded; expected expiry rejection")
				}
			})
		}
		s.now = func() time.Time { return base }
	})

	t.Run("sign_player_table", func(t *testing.T) {
		expStr := strconv.FormatInt(base.Add(DefaultSessionTTL).Unix(), 10)
		// "p|RM75|" + playerID + "|" + exp + "|" + 64 hex mac
		playerOverhead := len("p|RM75||"+expStr+"|") + sha256.Size*2
		exactPlayerID := strings.Repeat("p", maxSessionTokenLen-playerOverhead)

		cases := []struct {
			name    string
			room    string
			pid     string
			ttl     time.Duration
			now     time.Time
			wantOK  bool
			wantTTL time.Duration
		}{
			{"valid_preserves_player_case", "  rm75  ", "Player-Alpha_1", 5 * time.Minute, base, true, 5 * time.Minute},
			{"zero_ttl_uses_default", "RM75", "p1", 0, base, true, DefaultSessionTTL},
			{"negative_ttl_uses_default", "RM75", "p1", -1 * time.Second, base, true, DefaultSessionTTL},
			{"exact_max_token_len", "RM75", exactPlayerID, 0, base, true, DefaultSessionTTL},
			{"over_max_token_len", "RM75", exactPlayerID + "x", 0, base, false, 0},
			{"empty_player_id", "RM75", "", time.Minute, base, false, 0},
			{"leading_space_player_id_rejected", "RM75", " p1", time.Minute, base, false, 0},
			{"trailing_space_player_id_rejected", "RM75", "p1 ", time.Minute, base, false, 0},
			{"pipe_in_player_id_rejected", "RM75", "p|1", time.Minute, base, false, 0},
			{"empty_room_rejected", "", "p1", time.Minute, base, false, 0},
			{"negative_exp_rejected", "RM75", "p1", 2 * time.Second, time.Unix(-5, 0).UTC(), false, 0},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				s.now = func() time.Time { return tc.now }
				tok := s.SignPlayerWithTTL(tc.room, tc.pid, tc.ttl)
				if (tok != "") != tc.wantOK {
					t.Fatalf("SignPlayerWithTTL(%q, %q, %v) len=%d, wantOK=%v", tc.room, tc.pid, tc.ttl, len(tok), tc.wantOK)
				}
				if !tc.wantOK {
					return
				}
				expTime := tc.now.Add(tc.wantTTL)
				role, pid, ok := s.VerifyAt(tok, strings.TrimSpace(tc.room), expTime.Add(-time.Second))
				if !ok || role != RolePlayer || pid != tc.pid {
					t.Fatalf("VerifyAt(exp-1s) = (%q, %q, %v), want (%q, %q, true)", role, pid, ok, RolePlayer, tc.pid)
				}
				if _, _, ok := s.VerifyAt(tok, strings.TrimSpace(tc.room), expTime); ok {
					t.Fatal("VerifyAt(exp) succeeded; expected expiry rejection")
				}
			})
		}
		s.now = func() time.Time { return base }
	})

	t.Run("sign_host_and_player_default_ttl_methods", func(t *testing.T) {
		hTok := s.SignHost("rm75")
		pTok := s.SignPlayer("rm75", "player-default")
		if role, _, ok := s.VerifyAt(hTok, "RM75", base.Add(DefaultSessionTTL-time.Second)); !ok || role != RoleHost {
			t.Fatalf("SignHost default TTL verify failed: (%q, %v)", role, ok)
		}
		if _, _, ok := s.VerifyAt(hTok, "RM75", base.Add(DefaultSessionTTL)); ok {
			t.Fatal("SignHost default TTL should expire at DefaultSessionTTL")
		}
		if role, pid, ok := s.VerifyAt(pTok, "RM75", base.Add(DefaultSessionTTL-time.Second)); !ok || role != RolePlayer || pid != "player-default" {
			t.Fatalf("SignPlayer default TTL verify failed: (%q, %q, %v)", role, pid, ok)
		}
		if _, _, ok := s.VerifyAt(pTok, "RM75", base.Add(DefaultSessionTTL)); ok {
			t.Fatal("SignPlayer default TTL should expire at DefaultSessionTTL")
		}
	})

	t.Run("verify_rejects_malformed_mac_and_exp_variants", func(t *testing.T) {
		tok := s.SignHostWithTTL("RM75", time.Minute)
		parts := strings.Split(tok, "|")
		if len(parts) != 4 {
			t.Fatalf("unexpected token parts: %d", len(parts))
		}
		// Uppercase hex MAC must be rejected.
		upperMAC := parts[0] + "|" + parts[1] + "|" + parts[2] + "|" + strings.ToUpper(parts[3])
		if _, _, ok := s.VerifyAt(upperMAC, "RM75", base.Add(time.Second)); ok {
			t.Fatal("VerifyAt accepted uppercase hex MAC")
		}
		// Leading zero in exp must be rejected even if re-signed.
		badExpPayload := "h|RM75|0" + parts[2]
		if _, _, ok := s.VerifyAt(badExpPayload+"|"+s.macHex(badExpPayload), "RM75", base.Add(time.Second)); ok {
			t.Fatal("VerifyAt accepted leading-zero exp")
		}
	})
}

func TestAuthHardenR75ConcurrentRace(t *testing.T) {
	s, err := NewSigner("dummy-race-r75")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	master := []byte("dummy-master-race-r75")

	var wg sync.WaitGroup
	for g := range 24 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				sub := DeriveSubkey(master, subkeyLabelSessionHMAC)
				if len(sub) != sha256.Size {
					t.Errorf("bad subkey len: %d", len(sub))
				}
				room := "RM" + strconv.Itoa(id)
				pid := "p-" + strconv.Itoa(id) + "-" + strconv.Itoa(i)
				hTok := s.SignHost(room)
				pTok := s.SignPlayer(room, pid)
				if role, _, ok := s.Verify(hTok, strings.ToLower(room)); !ok || role != RoleHost {
					t.Errorf("Verify host failed for %s", room)
				}
				if role, gotPID, ok := s.Verify(pTok, strings.ToLower(room)); !ok || role != RolePlayer || gotPID != pid {
					t.Errorf("Verify player failed for %s/%s", room, pid)
				}
			}
		}(g)
	}
	wg.Wait()
}
