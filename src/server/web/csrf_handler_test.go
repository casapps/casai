package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCSRFTokenGenerationFailureReturnsLocalizedJSONError(t *testing.T) {
	handler := NewHandler(Options{
		DefaultLanguage: "en",
		CSRFSecretFor: func() ([]byte, error) {
			return make([]byte, 32), nil
		},
	}).(*Handler)
	handler.csrfTokenGenerator = func([]byte) (string, error) {
		return "", errors.New("random source unavailable")
	}

	request := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	request.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("CSRF generation failure returned %d, want 503", response.Code)
	}
	if response.Header().Get("Set-Cookie") != "" {
		t.Fatalf("CSRF generation failure set a cookie: %q", response.Header().Get("Set-Cookie"))
	}
	var body struct {
		OK       bool   `json:"ok"`
		Error    string `json:"error"`
		Message  string `json:"message"`
		Language string `json:"language"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode unavailable response: %v", err)
	}
	if body.OK || body.Error != "SERVICE_UNAVAILABLE" || body.Message != "This information has not been configured by the operator." || body.Language != "en" {
		t.Fatalf("unavailable response fields = %+v", body)
	}
}
