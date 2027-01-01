package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
)

const csrfTokenCookieName = "csrf_token"

var ErrCSRFSecret = errors.New("invalid CSRF secret")

const csrfTokenSize = 32

func newCSRFToken(secret []byte) (string, error) {
	if len(secret) != 32 {
		return "", ErrCSRFSecret
	}
	payload := make([]byte, 16)
	if _, err := rand.Read(payload); err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte("casai/csrf/v1\x00"))
	_, _ = mac.Write(payload)
	token := append(payload, mac.Sum(nil)[:16]...)
	return base64.RawURLEncoding.EncodeToString(token), nil
}

func setCSRFTokenCookie(writer http.ResponseWriter, secret []byte, secure bool) string {
	token, _ := setCSRFTokenCookieWithGenerator(writer, secret, secure, newCSRFToken)
	return token
}

func setCSRFTokenCookieWithGenerator(writer http.ResponseWriter, secret []byte, secure bool, generate func([]byte) (string, error)) (string, error) {
	if generate == nil {
		return "", ErrCSRFSecret
	}
	token, err := generate(secret)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", ErrCSRFSecret
	}
	http.SetCookie(writer, &http.Cookie{
		Name:     csrfTokenCookieName,
		Value:    token,
		Path:     "/",
		SameSite: http.SameSiteStrictMode,
		Secure:   secure,
		HttpOnly: false,
	})
	return token, nil
}

func validCSRF(request *http.Request, secret []byte) bool {
	if len(secret) != 32 {
		return false
	}
	cookie, err := request.Cookie(csrfTokenCookieName)
	if err != nil || len(cookie.Value) != base64.RawURLEncoding.EncodedLen(csrfTokenSize) {
		return false
	}
	provided := request.Header.Get("X-CSRF-Token")
	if provided == "" && request.Form != nil {
		provided = request.Form.Get(csrfTokenCookieName)
	}
	if len(provided) != len(cookie.Value) || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(provided)) != 1 {
		return false
	}
	token, err := base64.RawURLEncoding.DecodeString(cookie.Value)
	if err != nil || len(token) != csrfTokenSize {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte("casai/csrf/v1\x00"))
	_, _ = mac.Write(token[:16])
	return subtle.ConstantTimeCompare(token[16:], mac.Sum(nil)[:16]) == 1
}

func randomCSRFSecret() ([]byte, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	return secret, nil
}
