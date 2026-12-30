package server

import (
	"encoding/json"
	"io"
	"math/rand/v2"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/casapps/casai/src/server/api"
	"github.com/casapps/casai/src/server/auth"
	"github.com/casapps/casai/src/server/geoip"
	"github.com/casapps/casai/src/server/web"
)

const maxBrowserReportBody = 10 << 20

type reportBucket struct {
	tokens  float64
	updated time.Time
}

type reportLimiter struct {
	mu      sync.Mutex
	buckets map[string]reportBucket
	now     func() time.Time
}

func newReportLimiter() *reportLimiter {
	return &reportLimiter{buckets: make(map[string]reportBucket), now: time.Now}
}

func (limiter *reportLimiter) allow(ip string, perMinute, burst int) (bool, int) {
	if perMinute < 1 {
		perMinute = 60
	}
	if burst < 1 {
		burst = 10
	}
	now := limiter.now()
	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	bucket, exists := limiter.buckets[ip]
	if !exists {
		bucket = reportBucket{tokens: float64(burst), updated: now}
	} else {
		bucket.tokens += now.Sub(bucket.updated).Seconds() * float64(perMinute) / 60
		if bucket.tokens > float64(burst) {
			bucket.tokens = float64(burst)
		}
		bucket.updated = now
	}
	if bucket.tokens < 1 {
		wait := int((1-bucket.tokens)*60/float64(perMinute)) + 1
		limiter.buckets[ip] = bucket
		return false, wait
	}
	bucket.tokens--
	limiter.buckets[ip] = bucket
	if len(limiter.buckets) > 4096 {
		var oldestIP string
		var oldest time.Time
		for address, candidate := range limiter.buckets {
			if now.Sub(candidate.updated) > 10*time.Minute {
				delete(limiter.buckets, address)
				continue
			}
			if oldestIP == "" || candidate.updated.Before(oldest) {
				oldestIP, oldest = address, candidate.updated
			}
		}
		if len(limiter.buckets) > 8192 && oldestIP != "" {
			delete(limiter.buckets, oldestIP)
		}
	}
	return true, 0
}

func registerIdentityAndReportRoutes(registry *api.Registry, options web.Options) error {
	version := "v1"
	identityData := api.DataSchema{Type: "object", Properties: map[string]api.DataSchema{"kind": {Type: "string", Enum: []string{"operator", "owner", "user"}}}, Required: []string{"kind"}}
	identityEnvelope := api.DataSchema{Type: "object", Properties: map[string]api.DataSchema{"ok": {Type: "boolean"}, "data": identityData}, Required: []string{"ok", "data"}}
	errorEnvelope := reportErrorEnvelopeSchema()
	identity := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		actor, ok := api.ActorFromContext(request.Context())
		if !ok {
			writer.Header().Set("WWW-Authenticate", `Bearer realm="casai", error="invalid_token"`)
			_ = api.WriteError(writer, http.StatusUnauthorized, "UNAUTHORIZED", "Invalid credentials", nil)
			return
		}
		kind := "owner"
		if actor.Kind == auth.KindOperator {
			kind = "operator"
		} else if actor.Kind == auth.KindSystem {
			kind = "user"
		} else if actor.Kind != auth.KindOwner {
			writer.Header().Set("WWW-Authenticate", `Bearer realm="casai", error="invalid_token"`)
			_ = api.WriteError(writer, http.StatusUnauthorized, "UNAUTHORIZED", "Invalid credentials", nil)
			return
		}
		_ = api.WriteSuccess(writer, http.StatusOK, map[string]string{"kind": kind})
	})
	if err := registry.Register(api.Route{
		Path: "/api/" + version + "/server/auth/check", Method: http.MethodGet,
		Handler: identity, HeadHandler: identity, Auth: api.AuthBearer,
		Description: "Validate the supplied bearer token",
		Contract: api.APIContract{
			OperationID: "checkBearerToken", Summary: "Check bearer token", Tags: []string{"server"},
			Responses: map[string]api.ResponseContract{
				"200": {Description: "Token identity", Schema: identityEnvelope},
				"401": {Description: "Invalid bearer token", Schema: errorEnvelope},
			},
		},
	}); err != nil {
		return err
	}
	limiter := newReportLimiter()
	report := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		name := strings.TrimPrefix(request.URL.Path, "/api/"+version+"/server/reports/")
		if !supportedReportName(name) {
			_ = api.WriteError(writer, http.StatusNotFound, "NOT_FOUND", "Resource not found", nil)
			return
		}
		mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
		if err != nil || !supportedReportMedia(name, mediaType) {
			_ = api.WriteError(writer, http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE", "Unsupported report media type", nil)
			return
		}
		perMinute, burst := options.ReportsRateLimitPerMinute, options.ReportsRateLimitBurst
		if options.ReportsRateLimits != nil {
			perMinute, burst = options.ReportsRateLimits()
		}
		allowed, retry := limiter.allow(geoip.ClientAddress(request).String(), perMinute, burst)
		if !allowed {
			if options.ReportLog != nil {
				options.ReportLog("security.rate_limit_exceeded", "request_id", api.RequestID(request.Context()), "ip", geoip.ClientAddress(request).String(), "endpoint", request.URL.Path, "limit", perMinute)
			}
			writer.Header().Set("Retry-After", strconv.Itoa(max(1, retry)))
			_ = api.WriteError(writer, http.StatusTooManyRequests, "RATE_LIMITED", "Too many requests", nil)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, maxBrowserReportBody))
		if err != nil {
			_ = api.WriteError(writer, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "Report is too large", nil)
			return
		}
		count := browserReportCount(body)
		logReport := name != "csp" || cspReportLoggingEnabled(options) && sampleCSPReport(options.CSPReportsSampleRate)
		if options.ReportLog != nil && logReport {
			ip := geoip.ClientAddress(request).String()
			if name == "csp" {
				blockedURI, directive := cspLogFields(body, mediaType)
				options.ReportLog("security.csp_violation", "request_id", api.RequestID(request.Context()), "ip", ip, "route", name, "media_type", mediaType, "report_count", count, "blocked_uri", blockedURI, "violated_directive", directive)
			} else {
				options.ReportLog("security.browser_report", "request_id", api.RequestID(request.Context()), "ip", ip, "route", name, "media_type", mediaType, "report_count", count)
			}
		}
		writer.WriteHeader(http.StatusNoContent)
	})
	reportBody := api.DataSchema{OneOf: []api.NamedSchema{
		{Name: "singleReport", DataSchema: api.DataSchema{Type: "object", AdditionalProperties: &api.DataSchema{}}},
		{Name: "reportBatch", DataSchema: api.DataSchema{Type: "array", Items: &api.DataSchema{}}},
	}}
	return registry.Register(api.Route{
		Path:        "/api/" + version + "/server/reports/{name}",
		Method:      http.MethodPost,
		Handler:     report,
		Description: "Receive browser-generated reports",
		Contract: api.APIContract{
			OperationID:         "submitBrowserReport",
			Summary:             "Submit browser report",
			Description:         "Content-Type depends on name: csp accepts application/csp-report or application/reports+json; error accepts application/json; other names accept application/reports+json.",
			Tags:                []string{"server"},
			Parameters:          []api.Parameter{{Name: "name", In: "path", Required: true, Schema: api.DataSchema{Type: "string", Enum: []string{"csp", "nel", "default", "deprecation", "intervention", "crash", "error"}}}},
			RequestBody:         &reportBody,
			RequestContentTypes: []string{"application/csp-report", "application/json", "application/reports+json"},
			Responses: map[string]api.ResponseContract{
				"204": {Description: "Report accepted"},
				"404": {Description: "Unknown report type", Schema: errorEnvelope},
				"413": {Description: "Report exceeds the maximum size", Schema: errorEnvelope},
				"415": {Description: "Unsupported media type", Schema: errorEnvelope},
				"429": {Description: "Per-IP report limit exceeded", Schema: errorEnvelope},
			},
		},
	})
}

func reportErrorEnvelopeSchema() api.DataSchema {
	return api.DataSchema{
		Type: "object",
		Properties: map[string]api.DataSchema{
			"ok":      {Type: "boolean"},
			"error":   {Type: "string"},
			"message": {Type: "string"},
			"details": {Type: "object", AdditionalProperties: &api.DataSchema{}},
		},
		Required: []string{"ok", "error", "message"},
	}
}

func cspReportLoggingEnabled(options web.Options) bool {
	return options.CSPReportsEnabled == nil || options.CSPReportsEnabled()
}

func sampleCSPReport(configured func() float64) bool {
	rate := 1.0
	if configured != nil {
		rate = configured()
	}
	if rate < 0 || rate > 1 {
		rate = 1
	}
	return rate >= 1 || (rate > 0 && rand.Float64() < rate)
}

func supportedReportName(name string) bool {
	switch name {
	case "csp", "nel", "default", "deprecation", "intervention", "crash", "error":
		return true
	default:
		return false
	}
}

func supportedReportMedia(name, mediaType string) bool {
	switch name {
	case "csp":
		return mediaType == "application/csp-report" || mediaType == "application/reports+json"
	case "error":
		return mediaType == "application/json"
	default:
		return mediaType == "application/reports+json"
	}
}

func browserReportCount(body []byte) int {
	var value json.RawMessage
	if json.Unmarshal(body, &value) != nil {
		return 0
	}
	trimmed := strings.TrimSpace(string(value))
	if strings.HasPrefix(trimmed, "[") {
		var reports []json.RawMessage
		if json.Unmarshal(value, &reports) != nil {
			return 0
		}
		return len(reports)
	}
	if strings.HasPrefix(trimmed, "{") {
		return 1
	}
	return 0
}

func cspLogFields(body []byte, mediaType string) (string, string) {
	var report map[string]json.RawMessage
	if mediaType == "application/reports+json" {
		var entries []struct {
			Body map[string]json.RawMessage `json:"body"`
		}
		if json.Unmarshal(body, &entries) != nil || len(entries) == 0 {
			return "", ""
		}
		report = entries[0].Body
	} else {
		if json.Unmarshal(body, &report) != nil {
			return "", ""
		}
		if nested, exists := report["csp-report"]; exists {
			_ = json.Unmarshal(nested, &report)
		}
	}
	blocked := report["blocked-uri"]
	if len(blocked) == 0 {
		blocked = report["blockedURL"]
	}
	directive := report["violated-directive"]
	if len(directive) == 0 {
		directive = report["effectiveDirective"]
	}
	return safeReportString(blocked), safeReportString(directive)
}

func safeReportString(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	if parsed, err := url.Parse(value); err == nil && parsed.IsAbs() {
		parsed.User = nil
		parsed.RawQuery = ""
		parsed.ForceQuery = false
		parsed.Fragment = ""
		value = parsed.String()
		if len(value) > 512 {
			value = value[:512]
		}
		return value
	}
	for _, character := range value {
		if unicode.IsControl(character) {
			return ""
		}
	}
	if len(value) > 512 {
		value = value[:512]
	}
	return value
}
