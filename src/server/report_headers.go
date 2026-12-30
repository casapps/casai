package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

func reportingHeadersFor(request *http.Request, publicURLs func(*http.Request) []string, values map[string]any) http.Header {
	headers := make(http.Header)
	if publicURLs == nil {
		return headers
	}
	origins := publicURLs(request)
	if len(origins) == 0 {
		return headers
	}
	origin, err := url.Parse(strings.TrimRight(origins[0], "/"))
	if err != nil || origin.Host == "" || origin.User != nil || (origin.Scheme != "http" && origin.Scheme != "https") {
		return headers
	}
	base := origin.Scheme + "://" + origin.Host + "/api/v1/server/reports/"
	defaultURL, err := url.Parse(base + "default")
	if err != nil {
		return headers
	}
	nelURL, err := url.Parse(base + "nel")
	if err != nil {
		return headers
	}
	headers.Set("Reporting-Endpoints", `default="`+defaultURL.String()+`", nel="`+nelURL.String()+`"`)
	defaultGroup, err := json.Marshal(map[string]any{"group": "default", "max_age": 10886400, "endpoints": []map[string]string{{"url": defaultURL.String()}}})
	if err != nil {
		return make(http.Header)
	}
	nelGroup, err := json.Marshal(map[string]any{"group": "nel", "max_age": 10886400, "endpoints": []map[string]string{{"url": nelURL.String()}}})
	if err != nil {
		return make(http.Header)
	}
	headers.Set("Report-To", string(defaultGroup)+", "+string(nelGroup))
	if !boolValueAtPath(values, "web.headers.nel_enabled", true) {
		return headers
	}
	maxAge := integerValueAtPath(values, "web.headers.nel_max_age_seconds", 2592000)
	if maxAge < 0 {
		maxAge = 2592000
	}
	includeSubdomains := boolValueAtPath(values, "web.headers.nel_include_subdomains", true)
	sampleRate := floatValueAtPath(values, "web.headers.nel_sample_rate", 1)
	rate := strconv.FormatFloat(sampleRate, 'f', -1, 64)
	if !strings.Contains(rate, ".") {
		rate += ".0"
	}
	headers.Set("NEL", `{"report_to":"nel","max_age":`+strconv.Itoa(maxAge)+`,"include_subdomains":`+strconv.FormatBool(includeSubdomains)+`,"failure_fraction":`+rate+`}`)
	return headers
}

func floatValueAtPath(values map[string]any, dotted string, fallback float64) float64 {
	switch value := valueAtPath(values, dotted).(type) {
	case float64:
		if value >= 0 && value <= 1 {
			return value
		}
	case int:
		if value >= 0 && value <= 1 {
			return float64(value)
		}
	case string:
		parsed, err := strconv.ParseFloat(value, 64)
		if err == nil && parsed >= 0 && parsed <= 1 {
			return parsed
		}
	}
	return fallback
}
