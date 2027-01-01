package server

import (
	"fmt"
	"net/http"
	"path"
	"strings"

	"github.com/casapps/casai/src/common/i18n"
)

// URLNormalizeMiddleware canonicalizes repeated slashes and redirects paths
// with a trailing slash before routing.
func URLNormalizeMiddleware(next http.Handler, headersFor ...func(*http.Request) http.Header) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		original := request.URL.Path
		var normalized strings.Builder
		normalized.Grow(len(original))
		previousSlash := false
		for _, character := range original {
			if character == '/' {
				if previousSlash {
					continue
				}
				previousSlash = true
			} else {
				previousSlash = false
			}
			normalized.WriteRune(character)
		}
		canonical := normalized.String()
		request.URL.Path = canonical
		if canonical == "/" || !strings.HasSuffix(canonical, "/") {
			next.ServeHTTP(writer, request)
			return
		}
		lastSegment := canonical[strings.LastIndex(canonical[:len(canonical)-1], "/")+1 : len(canonical)-1]
		if strings.Contains(lastSegment, ".") {
			next.ServeHTTP(writer, request)
			return
		}
		canonical = strings.TrimSuffix(canonical, "/")
		if request.URL.RawQuery != "" {
			canonical += "?" + request.URL.RawQuery
		}
		status := http.StatusMovedPermanently
		if request.Method != http.MethodGet && request.Method != http.MethodHead {
			status = http.StatusPermanentRedirect
		}
		applyConfiguredResponseHeaders(writer, request, headersFor)
		http.Redirect(writer, request, canonical, status)
	})
}

// PathSecurityMiddleware rejects traversal attempts and collapses repeated
// slashes before passing a request to routing.
func PathSecurityMiddleware(next http.Handler, headersFor ...func(*http.Request) http.Header) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		original := request.URL.Path
		rawPath := request.URL.RawPath
		if rawPath == "" {
			rawPath = original
		}
		if strings.Contains(original, "..") || strings.Contains(rawPath, "..") || strings.Contains(strings.ToLower(rawPath), "%2e") {
			applyConfiguredResponseHeaders(writer, request, headersFor)
			http.Error(writer, requestPathError(request), http.StatusBadRequest)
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

func requestPathError(request *http.Request) string {
	code := ""
	if values, exists := request.URL.Query()["lang"]; exists {
		if len(values) > 0 && i18n.Supported(values[0]) {
			code = strings.ToLower(values[0])
		} else {
			code = "en"
		}
	} else if cookie, err := request.Cookie("lang"); err == nil && cookie.Value != "" {
		if i18n.Supported(cookie.Value) {
			code = strings.ToLower(cookie.Value)
		} else {
			code = "en"
		}
	} else {
		code = requestAcceptLanguage(request.Header.Get("Accept-Language"))
	}
	locale, err := i18n.Load(code)
	if err != nil {
		locale, _ = i18n.Load("en")
	}
	return locale.Text("errors.bad_request")
}

func requestAcceptLanguage(raw string) string {
	best := "en"
	bestQuality := -1.0
	for _, item := range strings.Split(raw, ",") {
		parts := strings.Split(strings.TrimSpace(item), ";")
		candidate := strings.ToLower(strings.TrimSpace(parts[0]))
		quality := 1.0
		for _, parameter := range parts[1:] {
			parameter = strings.TrimSpace(parameter)
			if strings.HasPrefix(parameter, "q=") {
				if _, err := fmt.Sscanf(parameter[2:], "%f", &quality); err != nil {
					quality = 0
				}
			}
		}
		if quality <= 0 || candidate == "*" {
			continue
		}
		if !i18n.Supported(candidate) && len(candidate) > 2 {
			candidate = candidate[:2]
		}
		if i18n.Supported(candidate) && quality > bestQuality {
			best, bestQuality = candidate, quality
		}
	}
	return best
}
