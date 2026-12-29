package store

import (
	"strings"
	"testing"
)

func TestAppPINValidationHashAndVerify(t *testing.T) {
	invalid := []string{"", "123", "1234567890123", "12a4", " 1234", "1234 ", "一二三四"}
	for _, pin := range invalid {
		if err := ValidateAppPIN(pin); err == nil {
			t.Errorf("expected ValidateAppPIN(%q) to fail", pin)
		}
		if _, err := HashAppPIN(pin); err == nil {
			t.Errorf("expected HashAppPIN(%q) to fail", pin)
		}
	}

	for _, pin := range []string{"0000", "2580", "123456", "987654321012"} {
		h1, err := HashAppPIN(pin)
		if err != nil {
			t.Fatalf("HashAppPIN(%q): %v", pin, err)
		}
		h2, err := HashAppPIN(pin)
		if err != nil {
			t.Fatalf("HashAppPIN second(%q): %v", pin, err)
		}
		if h1 == h2 {
			t.Fatalf("expected distinct random salts for identical PIN %q", pin)
		}
		if strings.Contains(h1, pin) && len(pin) >= 6 {
			t.Fatalf("hash unexpectedly contains plaintext PIN")
		}
		if !VerifyAppPIN(h1, pin) {
			t.Fatalf("VerifyAppPIN(%q) failed for valid PIN", pin)
		}
		if VerifyAppPIN(h1, "9999") {
			t.Fatalf("VerifyAppPIN accepted wrong PIN")
		}
		if VerifyAppPIN(h1, "") {
			t.Fatalf("VerifyAppPIN accepted empty PIN")
		}
	}

	if VerifyAppPIN("not-a-valid-hash", "1234") {
		t.Fatal("VerifyAppPIN accepted malformed hash")
	}
	if VerifyAppPIN("scrypt$16$8$1$00$00", "1234") {
		t.Fatal("VerifyAppPIN accepted weak/malformed parameters")
	}
}
