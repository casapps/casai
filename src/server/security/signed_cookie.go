package security

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strings"
	"time"
)

var ErrSignedCookie = errors.New("invalid signed cookie")

// CookieKeySet verifies browser values against the current key and its
// unexpired predecessor while always issuing values with the current key.
type CookieKeySet struct {
	Current       []byte
	Previous      []byte
	PreviousUntil time.Time
	Now           func() time.Time
}

func (keys CookieKeySet) Sign(payload []byte) (string, error) {
	if len(keys.Current) < 32 || len(payload) == 0 {
		return "", ErrSignedCookie
	}
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	return encoded + "." + cookieMAC(keys.Current, payload), nil
}

func (keys CookieKeySet) Verify(value string) ([]byte, bool) {
	parts := strings.Split(value, ".")
	if len(parts) != 2 || parts[0] == "" || len(parts[1]) != base64.RawURLEncoding.EncodedLen(sha256.Size) {
		return nil, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || len(payload) == 0 || len(keys.Current) < 32 || base64.RawURLEncoding.EncodeToString(payload) != parts[0] {
		return nil, false
	}
	if cookieMACMatches(keys.Current, payload, parts[1]) {
		return payload, true
	}
	now := time.Now
	if keys.Now != nil {
		now = keys.Now
	}
	if len(keys.Previous) > 0 && now().Before(keys.PreviousUntil) && cookieMACMatches(keys.Previous, payload, parts[1]) {
		return payload, true
	}
	return nil, false
}

func cookieMAC(key, payload []byte) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("v1."))
	_, _ = mac.Write(payload)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func cookieMACMatches(key, payload []byte, provided string) bool {
	if len(key) == 0 {
		return false
	}
	expected := cookieMAC(key, payload)
	return subtle.ConstantTimeCompare([]byte(expected), []byte(provided)) == 1
}
