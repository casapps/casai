package security

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"testing"
	"time"
)

func TestGenerateSecurityIDMatchesSpecification(t *testing.T) {
	secret := []byte("test installation secret")
	now := time.Unix(345600+17, 0)
	want := expectedSecurityID(secret, "2")
	if got := GenerateSecurityID(secret, now); got != want {
		t.Fatalf("GenerateSecurityID() = %q, want %q", got, want)
	}
}

func TestValidateSecurityIDAcceptsCurrentAndPreviousWindow(t *testing.T) {
	secret := []byte("test installation secret")
	window := int64(25)
	now := time.Unix(window*int64(SecurityIDWindow/time.Second)+3, 0)

	for _, test := range []struct {
		name       string
		idWindow   int64
		wantWindow int64
	}{
		{name: "current", idWindow: window, wantWindow: window},
		{name: "previous", idWindow: window - 1, wantWindow: window - 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := expectedSecurityID(secret, strconv.FormatInt(test.idWindow, 10))
			gotWindow, valid := ValidateSecurityID(secret, candidate, now)
			if !valid || gotWindow != test.wantWindow {
				t.Fatalf("ValidateSecurityID() = (%d, %t), want (%d, true)", gotWindow, valid, test.wantWindow)
			}
		})
	}
}

func TestValidateSecurityIDRejectsExpiredAndMalformedCandidates(t *testing.T) {
	secret := []byte("test installation secret")
	window := int64(25)
	now := time.Unix(window*int64(SecurityIDWindow/time.Second)+3, 0)
	expired := expectedSecurityID(secret, strconv.FormatInt(window-2, 10))
	for _, candidate := range []string{
		expired,
		"0123456789ABCDEf",
		"0123456789abcde",
		"0123456789abcdef0",
		"0123456789abcdeg",
		"0123456789abcde\n",
	} {
		if gotWindow, valid := ValidateSecurityID(secret, candidate, now); valid {
			t.Errorf("ValidateSecurityID(%q) = (%d, true), want invalid", candidate, gotWindow)
		}
	}
}

func TestSecurityIDWindowUsesFloorBeforeUnixEpoch(t *testing.T) {
	if got := securityIDWindow(time.Unix(-1, 0)); got != -1 {
		t.Fatalf("securityIDWindow(-1) = %d, want -1", got)
	}
	if got := securityIDWindow(time.Unix(-int64(SecurityIDWindow/time.Second), 0)); got != -1 {
		t.Fatalf("securityIDWindow(-48h) = %d, want -1", got)
	}
}

func TestSecurityIDRejectsEmptySecret(t *testing.T) {
	now := time.Unix(0, 0)
	if got := GenerateSecurityID(nil, now); got != "" {
		t.Fatalf("GenerateSecurityID(nil) = %q, want empty", got)
	}
	if _, valid := ValidateSecurityID(nil, "0123456789abcdef", now); valid {
		t.Fatal("ValidateSecurityID(nil) unexpectedly accepted a candidate")
	}
}

func expectedSecurityID(secret []byte, window string) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(window))
	return hex.EncodeToString(mac.Sum(nil))[:16]
}
