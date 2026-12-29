package store

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/scrypt"
)

const (
	// MinAppPINLength is the shortest allowed numeric App Lock PIN.
	MinAppPINLength = 4
	// MaxAppPINLength is the longest allowed numeric App Lock PIN.
	MaxAppPINLength = 12

	pinScryptN      = 1 << 15 // 32768
	pinScryptR      = 8
	pinScryptP      = 1
	pinScryptKeyLen = 32
	pinSaltBytes    = 16
)

// ErrInvalidAppPIN is returned when a candidate PIN is not 4-12 ASCII digits.
var ErrInvalidAppPIN = errors.New("PIN must be 4 to 12 digits")

// ValidateAppPIN verifies that pin contains only ASCII digits ('0'-'9') and has
// an allowed length.
func ValidateAppPIN(pin string) error {
	if len(pin) < MinAppPINLength || len(pin) > MaxAppPINLength {
		return ErrInvalidAppPIN
	}
	for i := 0; i < len(pin); i++ {
		if pin[i] < '0' || pin[i] > '9' {
			return ErrInvalidAppPIN
		}
	}
	return nil
}

// HashAppPIN derives a salted scrypt hash suitable for persistence in state.json.
func HashAppPIN(pin string) (string, error) {
	if err := ValidateAppPIN(pin); err != nil {
		return "", err
	}
	salt := make([]byte, pinSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate PIN salt: %w", err)
	}
	dk, err := scrypt.Key([]byte(pin), salt, pinScryptN, pinScryptR, pinScryptP, pinScryptKeyLen)
	if err != nil {
		return "", fmt.Errorf("derive PIN hash: %w", err)
	}
	return fmt.Sprintf("scrypt$%d$%d$%d$%s$%s",
		pinScryptN, pinScryptR, pinScryptP,
		hex.EncodeToString(salt),
		hex.EncodeToString(dk),
	), nil
}

// VerifyAppPIN checks candidate pin against an encoded hash produced by HashAppPIN
// using constant-time comparison.
func VerifyAppPIN(encodedHash, pin string) bool {
	if encodedHash == "" || pin == "" {
		return false
	}
	parts := strings.Split(encodedHash, "$")
	if len(parts) != 6 || parts[0] != "scrypt" {
		return false
	}
	n, err := strconv.Atoi(parts[1])
	if err != nil || n < (1<<10) || n > (1<<20) || (n&(n-1)) != 0 {
		return false
	}
	r, err := strconv.Atoi(parts[2])
	if err != nil || r < 1 || r > 32 {
		return false
	}
	p, err := strconv.Atoi(parts[3])
	if err != nil || p < 1 || p > 8 {
		return false
	}
	salt, err := hex.DecodeString(parts[4])
	if err != nil || len(salt) < 8 {
		return false
	}
	expected, err := hex.DecodeString(parts[5])
	if err != nil || len(expected) < 16 || len(expected) > 64 {
		return false
	}
	dk, err := scrypt.Key([]byte(pin), salt, n, r, p, len(expected))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(dk, expected) == 1
}
