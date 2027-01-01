package server

import (
	"net/http"
	"net/url"
	"strings"
)

const permissionsPolicy = "accelerometer=(), autoplay=(self), camera=(), display-capture=(), encrypted-media=(self), fullscreen=(self), geolocation=(), gyroscope=(), hid=(), idle-detection=(), magnetometer=(), microphone=(), midi=(), payment=(self), picture-in-picture=(self), publickey-credentials-get=(self), screen-wake-lock=(), serial=(), storage-access=(self), usb=(), xr-spatial-tracking=()"

func securityHeadersFor(request *http.Request, publicURLs func(*http.Request) []string, values map[string]any) http.Header {
	headers := make(http.Header)
	headers.Set("X-Content-Type-Options", "nosniff")
	headers.Set("X-Frame-Options", "SAMEORIGIN")
	headers.Set("X-XSS-Protection", "1; mode=block")
	headers.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	crossDomainPolicies := allowedHeaderValue(stringValueAtPath(values, "web.headers.cross_domain_policies", "none"), "none", "master-only", "by-content-type", "all")
	headers.Set("X-Permitted-Cross-Domain-Policies", crossDomainPolicies)
	headers.Set("Permissions-Policy", permissionsPolicy)
	if boolValueAtPath(values, "web.headers.origin_agent_cluster", true) {
		headers.Set("Origin-Agent-Cluster", "?1")
	}
	coop := allowedHeaderValue(stringValueAtPath(values, "web.headers.coop", "unsafe-none"), "unsafe-none", "same-origin", "same-origin-allow-popups")
	coep := allowedHeaderValue(stringValueAtPath(values, "web.headers.coep", "unsafe-none"), "unsafe-none", "require-corp", "credentialless")
	corp := allowedHeaderValue(stringValueAtPath(values, "web.headers.corp", "cross-origin"), "cross-origin", "same-site", "same-origin")
	headers.Set("Cross-Origin-Opener-Policy", coop)
	headers.Set("Cross-Origin-Embedder-Policy", coep)
	headers.Set("Cross-Origin-Resource-Policy", corp)
	if dnsPrefetch := strings.TrimSpace(stringValueAtPath(values, "web.headers.dns_prefetch_control", "")); dnsPrefetch != "" {
		if dnsPrefetch == "off" || dnsPrefetch == "on" {
			headers.Set("X-DNS-Prefetch-Control", dnsPrefetch)
		}
	}
	if !strings.EqualFold(stringValueAtPath(values, "web.csp.mode", "enforce"), "off") {
		policy := contentSecurityPolicy(request, publicURLs, values)
		name := "Content-Security-Policy"
		if strings.EqualFold(stringValueAtPath(values, "web.csp.mode", "enforce"), "report-only") {
			name = "Content-Security-Policy-Report-Only"
		}
		headers.Set(name, policy)
	}
	return headers
}

func contentSecurityPolicy(request *http.Request, publicURLs func(*http.Request) []string, values map[string]any) string {
	sources := []string{"'self'"}
	scriptSources := []string{"'self'"}
	frameSources := []string{"'self'"}
	connectSources := append([]string(nil), sources...)
	https := request != nil && request.TLS != nil
	if publicURLs != nil {
		for _, candidate := range publicURLs(request) {
			origin, err := url.Parse(candidate)
			if err != nil || origin.Host == "" || origin.User != nil || (origin.Scheme != "https" && origin.Scheme != "http") {
				continue
			}
			if normalized, ok := canonicalCORSOrigin(origin.Scheme + "://" + origin.Host); ok {
				connectSources = append(connectSources, normalized)
			}
			if origin.Scheme == "https" {
				https = true
			}
		}
	}
	connectSources = append(connectSources, sharedCORSOrigins()...)
	if request != nil && request.URL != nil && request.URL.Path == "/server/contact" {
		provider := strings.ToLower(strings.TrimSpace(stringValueAtPath(values, "page.contact.captcha.provider", "simple")))
		siteKey := strings.TrimSpace(stringValueAtPath(values, "page.contact.captcha.site_key", ""))
		secretKey := strings.TrimSpace(stringValueAtPath(values, "page.contact.captcha.secret_key", ""))
		if siteKey != "" && secretKey != "" {
			switch provider {
			case "recaptcha":
				providerSources := []string{"https://www.google.com/recaptcha/", "https://www.gstatic.com/recaptcha/"}
				scriptSources = append(scriptSources, providerSources...)
				frameSources = append(frameSources, providerSources...)
				connectSources = append(connectSources, providerSources...)
			case "hcaptcha":
				providerSources := []string{"https://hcaptcha.com", "https://*.hcaptcha.com"}
				scriptSources = append(scriptSources, providerSources...)
				frameSources = append(frameSources, providerSources...)
				connectSources = append(connectSources, providerSources...)
			}
		}
	}
	policy := []string{
		"default-src 'self'",
		"script-src " + strings.Join(uniqueStrings(scriptSources), " "),
		"style-src 'self' 'unsafe-inline'",
		"img-src 'self' data: blob: https:",
		"font-src 'self' data: https:",
		"connect-src " + strings.Join(uniqueStrings(connectSources), " "),
		"media-src 'self' blob:",
		"worker-src 'self' blob:",
		"manifest-src 'self'",
		"frame-src " + strings.Join(uniqueStrings(frameSources), " "),
		"frame-ancestors " + strings.Join(uniqueStrings(sources), " "),
		"base-uri 'self'",
		"form-action " + strings.Join(uniqueStrings(sources), " "),
		"object-src 'none'",
	}
	if https {
		policy = append(policy, "upgrade-insecure-requests")
	}
	if boolValueAtPath(values, "web.csp.reports_enabled", true) {
		policy = append(policy, "report-to default", "report-uri /api/v1/server/reports/csp")
	}
	return strings.Join(policy, "; ")
}

func allowedHeaderValue(value, fallback string, allowed ...string) string {
	for _, candidate := range allowed {
		if value == candidate {
			return value
		}
	}
	return fallback
}

func uniqueStrings(values []string) []string {
	result := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}
