package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestURLNormalizeMiddlewareRedirectsTrailingSlashAndPreservesQuery(t *testing.T) {
	called := false
	handler := URLNormalizeMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		called = true
	}))
	request := httptest.NewRequest(http.MethodPost, "http://example.test/api///v1/items/?page=2", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusPermanentRedirect || response.Header().Get("Location") != "/api/v1/items?page=2" {
		t.Fatalf("response = %d Location %q, want 308 to canonical path", response.Code, response.Header().Get("Location"))
	}
	if called {
		t.Fatal("next handler was called for a noncanonical trailing slash")
	}
}

func TestURLNormalizeMiddlewareCollapsesSlashesWithoutRedirect(t *testing.T) {
	var gotPath string
	handler := URLNormalizeMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		gotPath = request.URL.Path
	}))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://example.test///api////v1/items", nil))
	if response.Code != http.StatusOK || gotPath != "/api/v1/items" {
		t.Fatalf("normalized response = %d path %q", response.Code, gotPath)
	}
}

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

func TestPathSecurityMiddlewareLocalizesBadRequest(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "http://example.test/a/../secret", nil)
	request.Header.Set("Accept-Language", "fr")
	response := httptest.NewRecorder()
	PathSecurityMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "Requête invalide.") {
		t.Fatalf("response = %d %q", response.Code, response.Body.String())
	}
}
