package auth

import (
	"testing"
)

func TestCSRF(t *testing.T) {
	csrf, err := NewCSRF()
	if err != nil {
		t.Fatalf("NewCSRF: %v", err)
	}

	token := csrf.TokenFor("session-abc")
	if !csrf.Valid("session-abc", token) {
		t.Fatal("token generated for a session should validate against it")
	}
	if csrf.Valid("session-xyz", token) {
		t.Fatal("token for one session should not validate against a different session")
	}
	if csrf.Valid("session-abc", "garbage") {
		t.Fatal("garbage token should not validate")
	}
}

func TestCSRFRefusesAnEmptyToken(t *testing.T) {
	csrf, _ := NewCSRF()
	if csrf.Valid("", "") || csrf.Valid("session", "") {
		t.Error("an empty token passed")
	}
}
