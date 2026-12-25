package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPathSecurityMiddlewareNormalizesPath(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "http://example.test/api///v1/items/", nil)
	var gotPath string
	handler := PathSecurityMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		gotPath = request.URL.Path
	}))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	if gotPath != "/api/v1/items/" {
		t.Fatalf("path = %q, want %q", gotPath, "/api/v1/items/")
	}
}

func TestPathSecurityMiddlewareRejectsTraversal(t *testing.T) {
	for _, requestURI := range []string{
		"http://example.test/static/../secret",
		"http://example.test/api/%2e%2e/secret",
		"http://example.test/static/....//secret",
	} {
		t.Run(requestURI, func(t *testing.T) {
			called := false
			handler := PathSecurityMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				called = true
			}))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, requestURI, nil))
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusBadRequest)
			}
			if called {
				t.Fatal("next handler was called for a traversal request")
			}
		})
	}
}
