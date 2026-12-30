package security

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"strconv"
	"time"
)

const SecurityIDWindow = 48 * time.Hour

// GenerateSecurityID returns the rotating security contact identifier for now.
// An empty secret is rejected and produces an empty identifier.
func GenerateSecurityID(installationSecret []byte, now time.Time) string {
	if len(installationSecret) == 0 {
		return ""
	}
	return securityIDForWindow(installationSecret, securityIDWindow(now))
}

// ValidateSecurityID accepts only the current or previous 48-hour identifier.
// It returns the matched window index so callers can persist id_window.
func ValidateSecurityID(installationSecret []byte, candidate string, now time.Time) (int64, bool) {
	if len(installationSecret) == 0 || !validSecurityIDShape(candidate) {
		return 0, false
	}
	current := securityIDWindow(now)
	currentMatch := subtle.ConstantTimeCompare([]byte(candidate), []byte(securityIDForWindow(installationSecret, current)))
	previousMatch := subtle.ConstantTimeCompare([]byte(candidate), []byte(securityIDForWindow(installationSecret, current-1)))
	valid := currentMatch | previousMatch
	if valid != 1 {
		return 0, false
	}
	if currentMatch == 1 {
		return current, true
	}
	return current - 1, true
}

func securityIDForWindow(installationSecret []byte, window int64) string {
	mac := hmac.New(sha256.New, installationSecret)
	_, _ = mac.Write([]byte(strconv.FormatInt(window, 10)))
	return hex.EncodeToString(mac.Sum(nil))[:16]
}

func securityIDWindow(now time.Time) int64 {
	seconds := now.Unix()
	window := int64(SecurityIDWindow / time.Second)
	quotient := seconds / window
	if seconds < 0 && seconds%window != 0 {
		quotient--
	}
	return quotient
}

func validSecurityIDShape(candidate string) bool {
	if len(candidate) != 16 {
		return false
	}
	for index := 0; index < len(candidate); index++ {
		character := candidate[index]
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}
