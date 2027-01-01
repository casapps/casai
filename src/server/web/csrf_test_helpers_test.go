package web

import (
	"bytes"
	"testing"
)

var csrfTestSecret = bytes.Repeat([]byte{0x42}, 32)

var csrfTestToken = func() string {
	token, err := newCSRFToken(csrfTestSecret)
	if err != nil {
		panic(err)
	}
	return token
}()

func csrfTestSecretFor() ([]byte, error) {
	return append([]byte(nil), csrfTestSecret...), nil
}

func mustCSRFTestToken(t *testing.T) string {
	t.Helper()
	token, err := newCSRFToken(csrfTestSecret)
	if err != nil {
		t.Fatalf("create CSRF test token: %v", err)
	}
	return token
}
