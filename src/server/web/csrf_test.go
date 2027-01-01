package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCSRFUsesSecretBackedDoubleSubmitToken(t *testing.T) {
	token := mustCSRFTestToken(t)
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(""))
	request.AddCookie(&http.Cookie{Name: csrfTokenCookieName, Value: token})
	request.Header.Set("X-CSRF-Token", token)
	if !validCSRF(request, csrfTestSecret) {
		t.Fatal("valid secret-backed CSRF header was rejected")
	}

	request.Header.Set("X-CSRF-Token", token+"x")
	if validCSRF(request, csrfTestSecret) {
		t.Fatal("mismatched CSRF header was accepted")
	}
	request.Header.Set("X-CSRF-Token", token)
	wrongSecret := append([]byte(nil), csrfTestSecret...)
	wrongSecret[0] ^= 0xff
	if validCSRF(request, wrongSecret) {
		t.Fatal("CSRF token signed with another secret was accepted")
	}
}

func TestCSRFTokenHasFixedDecodedSizeAndCookiePosture(t *testing.T) {
	token := mustCSRFTestToken(t)
	if len(token) != 43 {
		t.Fatalf("CSRF token length = %d, want 43 base64url characters", len(token))
	}
	writer := httptest.NewRecorder()
	set := setCSRFTokenCookie(writer, csrfTestSecret, false)
	if set == "" {
		t.Fatal("CSRF cookie token was not generated")
	}
	cookies := writer.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != csrfTokenCookieName || cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("CSRF cookie posture = %+v", cookies)
	}
	secureWriter := httptest.NewRecorder()
	setCSRFTokenCookie(secureWriter, csrfTestSecret, true)
	if secureCookies := secureWriter.Result().Cookies(); len(secureCookies) != 1 || !secureCookies[0].Secure {
		t.Fatalf("secure CSRF cookie setting = %+v", secureCookies)
	}
}
