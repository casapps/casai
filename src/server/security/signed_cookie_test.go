package security

import (
	"encoding/base64"
	"testing"
	"time"
)

func TestCookieKeySetSignsAndVerifiesCurrentValue(t *testing.T) {
	keys := CookieKeySet{Current: []byte("0123456789abcdef0123456789abcdef")}
	value, err := keys.Sign([]byte("opaque-handle"))
	if err != nil {
		t.Fatal(err)
	}
	payload, ok := keys.Verify(value)
	if !ok || string(payload) != "opaque-handle" {
		t.Fatalf("Verify() = %q, %t", payload, ok)
	}
	parts := splitCookieValue(t, value)
	if parts[0] != base64.RawURLEncoding.EncodeToString([]byte("opaque-handle")) {
		t.Fatal("cookie payload is not base64url encoded")
	}
}

func TestCookieKeySetVerifiesPreviousOnlyDuringGrace(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	oldKey := []byte("0123456789abcdef0123456789abcdef")
	newKey := []byte("abcdef0123456789abcdef0123456789")
	old, err := (CookieKeySet{Current: oldKey}).Sign([]byte("handle"))
	if err != nil {
		t.Fatal(err)
	}
	keys := CookieKeySet{Current: newKey, Previous: oldKey, PreviousUntil: now.Add(time.Hour), Now: func() time.Time { return now }}
	if _, ok := keys.Verify(old); !ok {
		t.Fatal("previous key did not verify during grace")
	}
	keys.Now = func() time.Time { return now.Add(time.Hour) }
	if _, ok := keys.Verify(old); ok {
		t.Fatal("previous key verified at the end of grace")
	}
}

func TestCookieKeySetRejectsMalformedUnsignedAndTamperedValues(t *testing.T) {
	keys := CookieKeySet{Current: []byte("0123456789abcdef0123456789abcdef")}
	for _, value := range []string{"", "legacy", "a.b.c", ".sig", "!!!!.sig"} {
		if _, ok := keys.Verify(value); ok {
			t.Errorf("Verify(%q) accepted malformed value", value)
		}
	}
	value, err := keys.Sign([]byte("handle"))
	if err != nil {
		t.Fatal(err)
	}
	parts := splitCookieValue(t, value)
	first := byte('A')
	if parts[1][0] == first {
		first = 'B'
	}
	value = parts[0] + "." + string(first) + parts[1][1:]
	if _, ok := keys.Verify(value); ok {
		t.Fatal("Verify() accepted tampered signature")
	}
}

func splitCookieValue(t *testing.T, value string) []string {
	t.Helper()
	for i := range value {
		if value[i] == '.' {
			return []string{value[:i], value[i+1:]}
		}
	}
	t.Fatal("signed value has no separator")
	return nil
}
