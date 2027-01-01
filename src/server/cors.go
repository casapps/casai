package server

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/casapps/casai/src/server/api"
	"github.com/casapps/casai/src/server/web"
)

const corsAllowedHeaders = "Content-Type, Accept, X-Requested-With, Authorization, X-CSRF-Token, X-XSRF-Token, MCP-Protocol-Version, Mcp-Method, Mcp-Name"

func corsMiddleware(policyFor func(*http.Request) string, policy string, routes []api.Route, options web.Options, rootHealthEnabled bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			activePolicy := policy
			if policyFor != nil {
				activePolicy = policyFor(request)
			}
			activePolicy = strings.TrimSpace(activePolicy)
			if activePolicy == "" {
				next.ServeHTTP(writer, request)
				return
			}
			methods := corsRouteMethods(request.URL.Path, routes, options, rootHealthEnabled)
			if request.Method == http.MethodOptions && request.Header.Get("Origin") != "" {
				if len(methods) == 0 {
					http.NotFound(writer, request)
					return
				}
				origin := request.Header.Get("Origin")
				allowedOrigin, credentials, allowed := corsAllowedOrigin(activePolicy, origin, request)
				if !allowed {
					writer.WriteHeader(http.StatusForbidden)
					return
				}
				requestedMethod := strings.ToUpper(strings.TrimSpace(request.Header.Get("Access-Control-Request-Method")))
				allowedMethods := append(append([]string(nil), methods...), http.MethodOptions)
				if requestedMethod != "" && !containsMethod(allowedMethods, requestedMethod) {
					writer.Header().Set("Allow", strings.Join(allowedMethods, ", "))
					writer.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				setCORSHeaders(writer.Header(), allowedOrigin, credentials, activePolicy != "*")
				writer.Header().Set("Access-Control-Allow-Methods", strings.Join(allowedMethods, ", "))
				writer.Header().Set("Access-Control-Allow-Headers", corsAllowedHeaders)
				writer.Header().Set("Access-Control-Max-Age", "86400")
				addVary(writer.Header(), "Access-Control-Request-Method")
				addVary(writer.Header(), "Access-Control-Request-Headers")
				writer.WriteHeader(http.StatusNoContent)
				return
			}
			origin := request.Header.Get("Origin")
			if origin != "" {
				if activePolicy != "*" {
					addVary(writer.Header(), "Origin")
				}
				allowedOrigin, credentials, allowed := corsAllowedOrigin(activePolicy, origin, request)
				if allowed {
					setCORSHeaders(writer.Header(), allowedOrigin, credentials, activePolicy != "*")
				}
			}
			next.ServeHTTP(writer, request)
		})
	}
}

func corsAllowedOrigin(policy, requestOrigin string, request *http.Request) (string, bool, bool) {
	if policy == "*" {
		return "*", false, true
	}
	canonical, valid := canonicalCORSOrigin(requestOrigin)
	if !valid {
		return "", false, false
	}
	allowed := make(map[string]struct{})
	for _, item := range strings.Split(policy, ",") {
		candidate := strings.TrimSpace(item)
		if candidate == "" || candidate == "fqdn" || candidate == "remote" {
			continue
		}
		if normalized, ok := canonicalCORSOrigin(candidate); ok {
			allowed[normalized] = struct{}{}
		}
	}
	for _, origin := range sharedCORSOrigins() {
		allowed[origin] = struct{}{}
	}
	for _, item := range strings.Split(policy, ",") {
		if strings.TrimSpace(item) != "fqdn" {
			continue
		}
		scheme, hostname, port := GetURLVars(request)
		if hostname == "" {
			continue
		}
		host := hostname
		if port != "" {
			host = net.JoinHostPort(strings.Trim(hostname, "[]"), port)
		}
		if normalized, ok := canonicalCORSOrigin(scheme + "://" + host); ok {
			allowed[normalized] = struct{}{}
		}
	}
	_, exists := allowed[canonical]
	return canonical, exists, exists
}

func sharedCORSOrigins() []string {
	set := make(map[string]struct{})
	domains := currentDomainHosts()
	environmentDomains, _ := domainHostsForMode(os.Getenv("DOMAIN"), strings.ToLower(strings.TrimSpace(os.Getenv("MODE"))))
	domains = append(domains, environmentDomains...)
	for _, host := range domains {
		if normalized, ok := canonicalCORSOrigin("https://" + host); ok {
			set[normalized] = struct{}{}
		}
	}
	if learner := currentOriginLearner(); learner != nil {
		if origins, err := learner.Origins(context.Background()); err == nil {
			for _, item := range origins {
				if !validInputHostname(hostnameWithoutPort(item.Host), currentHostnameMode()) {
					continue
				}
				scheme := item.Scheme
				if scheme == "" {
					scheme = "https"
				}
				if normalized, ok := canonicalCORSOrigin(scheme + "://" + item.Host); ok {
					set[normalized] = struct{}{}
				}
			}
		}
	}
	result := make([]string, 0, len(set))
	for origin := range set {
		result = append(result, origin)
	}
	sort.Strings(result)
	return result
}

func canonicalCORSOrigin(raw string) (string, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil || parsed.Host == "" || parsed.User != nil || parsed.Opaque != "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" || strings.ContainsAny(raw, " \t\r\n,") {
		return "", false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	hostname := strings.ToLower(parsed.Hostname())
	if hostname == "" || strings.ContainsAny(hostname, "*/%\\?#@ \t\r\n") {
		return "", false
	}
	if net.ParseIP(hostname) == nil {
		if len(hostname) > 253 || strings.HasSuffix(hostname, ".") {
			return "", false
		}
		for _, label := range strings.Split(hostname, ".") {
			if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return "", false
			}
			for _, character := range label {
				if (character < 'a' || character > 'z') && (character < '0' || character > '9') && character != '-' {
					return "", false
				}
			}
		}
	}
	port := parsed.Port()
	if port != "" {
		value, parseErr := strconv.Atoi(port)
		if parseErr != nil || value < 1 || value > 65535 {
			return "", false
		}
		if scheme == "http" && value == 80 || scheme == "https" && value == 443 {
			port = ""
		}
	}
	host := hostname
	if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	}
	if port != "" {
		host = net.JoinHostPort(hostname, port)
	}
	return scheme + "://" + host, true
}

func corsRouteMethods(path string, routes []api.Route, options web.Options, rootHealthEnabled bool) []string {
	set := make(map[string]struct{})
	for _, route := range routes {
		if corsMatchRoute(route.Path, path) {
			set[route.Method] = struct{}{}
			if route.Method == http.MethodGet {
				set[http.MethodHead] = struct{}{}
			}
		}
	}
	for _, method := range web.PublicRouteMethods(path, options) {
		set[method] = struct{}{}
	}
	if path == "/healthz" && rootHealthEnabled {
		set[http.MethodGet] = struct{}{}
		set[http.MethodHead] = struct{}{}
	}
	methods := make([]string, 0, len(set))
	for method := range set {
		methods = append(methods, method)
	}
	sort.Slice(methods, func(i, j int) bool {
		order := map[string]int{http.MethodGet: 0, http.MethodHead: 1, http.MethodPost: 2, http.MethodPut: 3, http.MethodPatch: 4, http.MethodDelete: 5}
		return order[methods[i]] < order[methods[j]]
	})
	return methods
}

func corsMatchRoute(pattern, actual string) bool {
	left := strings.Split(strings.Trim(pattern, "/"), "/")
	right := strings.Split(strings.Trim(actual, "/"), "/")
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if strings.HasPrefix(left[index], "{") && strings.HasSuffix(left[index], "}") {
			if right[index] == "" {
				return false
			}
			continue
		}
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func containsMethod(methods []string, target string) bool {
	for _, method := range methods {
		if method == target {
			return true
		}
	}
	return false
}

func setCORSHeaders(header http.Header, origin string, credentials, varies bool) {
	header.Set("Access-Control-Allow-Origin", origin)
	if credentials {
		header.Set("Access-Control-Allow-Credentials", "true")
	}
	if varies {
		addVary(header, "Origin")
	}
}

func addVary(header http.Header, value string) {
	for _, existing := range header.Values("Vary") {
		for _, part := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(part), value) {
				return
			}
		}
	}
	header.Add("Vary", value)
}
