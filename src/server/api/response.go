package api

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"strconv"
	"strings"
)

// Envelope is the canonical JSON success response.
type Envelope struct {
	OK         bool `json:"ok"`
	Data       any  `json:"data"`
	Pagination any  `json:"pagination,omitempty"`
}

// ErrorEnvelope is the canonical public error response.
type ErrorEnvelope struct {
	OK      bool           `json:"ok"`
	Error   string         `json:"error"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
	Debug   any            `json:"_debug,omitempty" dev_only:"true"`
}

// Format identifies the negotiated representation for a native API response.
type Format string

const (
	FormatJSON   Format = "json"
	FormatText   Format = "text"
	FormatBinary Format = "binary"
)

// AcceptsExplicit reports whether Accept names exactly mediaType with q > 0.
// Wildcards and malformed ranges are not explicit choices.
func AcceptsExplicit(accept, mediaType string) bool {
	for _, item := range strings.Split(accept, ",") {
		parsed, params, err := mime.ParseMediaType(strings.TrimSpace(item))
		if err != nil || !strings.EqualFold(parsed, mediaType) {
			continue
		}
		if raw, ok := params["q"]; ok {
			q, err := strconv.ParseFloat(raw, 64)
			if err != nil || q <= 0 {
				continue
			}
		}
		return true
	}
	return false
}

// Negotiate selects native API output. Binary successes never negotiate.
func Negotiate(r *http.Request, binary bool) Format {
	if binary {
		return FormatBinary
	}
	if strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), ".txt") {
		return FormatText
	}
	accept := r.Header.Get("Accept")
	if AcceptsExplicit(accept, "application/json") {
		return FormatJSON
	}
	if AcceptsExplicit(accept, "text/plain") {
		return FormatText
	}
	if IsTextBrowser(r) || IsHTTPTool(r) {
		return FormatText
	}
	return FormatJSON
}

// IsTextBrowser detects interactive text-mode browsers.
func IsTextBrowser(r *http.Request) bool {
	ua := strings.ToLower(r.UserAgent())
	for _, marker := range []string{"lynx/", "w3m/", "links ", "links/", "elinks/", "browsh/", "carbonyl/", "netsurf"} {
		if strings.Contains(ua, marker) {
			return true
		}
	}
	return false
}

// IsHTTPTool detects known non-interactive HTTP clients. Unknown and empty
// User-Agent values follow the graphical browser default.
func IsHTTPTool(r *http.Request) bool {
	ua := strings.ToLower(r.UserAgent())
	for _, marker := range []string{
		"curl/", "wget/", "httpie/", "xh/", "hurl/", "libcurl/", "python-requests/", "python-urllib/", "python-httpx/", "aiohttp/", "urllib3/", "go-http-client/", "go-resty/", "fasthttp", "reqwest/", "ureq/", "hyper/", "axios/", "node-fetch/", "undici", "superagent/", "deno/", "bun/", "okhttp/", "apache-httpclient/", "java/", "guzzlehttp/", "libwww-perl/", "lwp-trivial/", "faraday", "dart/", "windowspowershell/", "postmanruntime/", "insomnia/", "bruno-runtime/", "k6/",
	} {
		if strings.Contains(ua, marker) {
			return true
		}
	}
	return false
}

// WriteJSON writes indented JSON followed by exactly one newline.
func WriteJSON(w http.ResponseWriter, status int, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, err = fmt.Fprintf(w, "%s\n", data)
	return err
}

// WriteSuccess wraps a payload in the standard success envelope.
func WriteSuccess(w http.ResponseWriter, status int, data any) error {
	return WriteJSON(w, status, Envelope{OK: true, Data: data})
}

// WriteError emits the canonical public error shape. Details are omitted when
// empty; callers must pass already-sanitized, non-sensitive values.
func WriteError(w http.ResponseWriter, status int, code, message string, details map[string]any) error {
	return WriteJSON(w, status, ErrorEnvelope{OK: false, Error: code, Message: message, Details: details})
}

// WriteText writes text with UTF-8 content type and exactly one final newline.
func WriteText(w http.ResponseWriter, status int, text string) error {
	text = strings.TrimRight(text, "\n")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, err := fmt.Fprintf(w, "%s\n", text)
	return err
}

// WriteNegotiatedError keeps errors in the canonical envelope even when a
// caller requested text output, as required for native API error responses.
func WriteNegotiatedError(w http.ResponseWriter, r *http.Request, status int, code, message string, details map[string]any) error {
	return WriteError(w, status, code, message, details)
}
