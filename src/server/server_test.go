package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNewHandlerHealthRoutes(t *testing.T) {
	for _, route := range []string{"/healthz", "/server/healthz", "/api/v1/server/healthz"} {
		t.Run(route, func(t *testing.T) {
			response := httptest.NewRecorder()
			NewHandler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, route, nil))
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
			}
			if got := response.Body.String(); got != "{\"status\":\"ok\"}\n" {
				t.Fatalf("body = %q, want health JSON", got)
			}
		})
	}
}

func TestHealthRouteRejectsUnsupportedMethod(t *testing.T) {
	response := httptest.NewRecorder()
	NewHandler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/healthz", nil))
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusMethodNotAllowed)
	}
	if got := response.Header().Get("Allow"); got != "GET, HEAD" {
		t.Fatalf("Allow = %q, want %q", got, "GET, HEAD")
	}
}
