package server

import (
	"net/http"
	"path"
	"strings"
)

// PathSecurityMiddleware rejects traversal attempts and collapses repeated
// slashes before passing a request to routing.
func PathSecurityMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		original := request.URL.Path
		rawPath := request.URL.RawPath
		if rawPath == "" {
			rawPath = original
		}
		if strings.Contains(original, "..") || strings.Contains(rawPath, "..") || strings.Contains(strings.ToLower(rawPath), "%2e") {
			http.Error(writer, "bad request", http.StatusBadRequest)
			return
		}

		cleaned := path.Clean(original)
		if !strings.HasPrefix(cleaned, "/") {
			cleaned = "/" + cleaned
		}
		if original != "/" && strings.HasSuffix(original, "/") && !strings.HasSuffix(cleaned, "/") {
			cleaned += "/"
		}
		request.URL.Path = cleaned
		request.URL.RawPath = ""
		next.ServeHTTP(writer, request)
	})
}
