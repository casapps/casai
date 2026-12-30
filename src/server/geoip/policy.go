package geoip

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

type Policy struct {
	AllowCountries  []string
	DenyCountries   []string
	Allowlist       []netip.Prefix
	UnknownBehavior string
	ForbiddenText   string
}

type allowlistedKey struct{}
type clientIPKey struct{}
type originalPeerKey struct{}

func IsAllowlisted(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	value, _ := ctx.Value(allowlistedKey{}).(bool)
	return value
}

func OriginalPeer(request *http.Request) string {
	if request == nil {
		return ""
	}
	peer, _ := request.Context().Value(originalPeerKey{}).(string)
	if peer != "" {
		return peer
	}
	return request.RemoteAddr
}

func ClientIPMiddleware(trusted []netip.Prefix, selectedHeader string, next http.Handler) http.Handler {
	return ClientIPMiddlewareFor(func() []netip.Prefix { return trusted }, func() string { return selectedHeader }, next)
}

func ClientIPMiddlewareFor(trusted func() []netip.Prefix, selectedHeader func() string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		peer := request.RemoteAddr
		var prefixes []netip.Prefix
		if trusted != nil {
			prefixes = trusted()
		}
		header := "auto"
		if selectedHeader != nil {
			header = selectedHeader()
		}
		if !validHeaderName(header) {
			header = "auto"
		}
		address := ResolveClientIP(request, prefixes, header)
		ctx := context.WithValue(request.Context(), originalPeerKey{}, peer)
		if address.IsValid() {
			ctx = context.WithValue(ctx, clientIPKey{}, address)
		}
		next.ServeHTTP(writer, request.WithContext(ctx))
	})
}

func validHeaderName(name string) bool {
	if strings.EqualFold(name, "auto") || name == "" {
		return true
	}
	if len(name) > 64 {
		return false
	}
	for _, character := range name {
		if (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') || (character >= '0' && character <= '9') || strings.ContainsRune("!#$%&'*+-.^_`|~", character) {
			continue
		}
		return false
	}
	return true
}

func ResolveClientIP(request *http.Request, trusted []netip.Prefix, selectedHeader string) netip.Addr {
	if request == nil {
		return netip.Addr{}
	}
	peer := parseAddress(request.RemoteAddr)
	if !peer.IsValid() || !prefixContains(trusted, peer) {
		return peer
	}
	headers := []string{selectedHeader}
	if selectedHeader == "" || strings.EqualFold(selectedHeader, "auto") {
		headers = []string{"X-Forwarded-For", "Forwarded", "CF-Connecting-IP", "True-Client-IP", "X-Real-IP", "X-Client-IP"}
	}
	for _, header := range headers {
		if header == "" {
			continue
		}
		values := request.Header.Values(header)
		if len(values) == 0 {
			continue
		}
		chain, ok := parseProxyHeader(header, values)
		if !ok || len(chain) == 0 {
			continue
		}
		for index := len(chain) - 1; index >= 0; index-- {
			if !prefixContains(trusted, chain[index]) {
				return chain[index]
			}
		}
		return chain[0]
	}
	return peer
}

func parseProxyHeader(header string, values []string) ([]netip.Addr, bool) {
	var raw []string
	if strings.EqualFold(header, "Forwarded") {
		for _, value := range values {
			for _, element := range strings.Split(value, ",") {
				found := false
				for _, parameter := range strings.Split(element, ";") {
					key, candidate, ok := strings.Cut(strings.TrimSpace(parameter), "=")
					if ok && strings.EqualFold(key, "for") {
						raw = append(raw, strings.Trim(strings.TrimSpace(candidate), `"`))
						found = true
						break
					}
				}
				if !found {
					return nil, false
				}
			}
		}
	} else {
		for _, value := range values {
			raw = append(raw, strings.Split(value, ",")...)
		}
	}
	addresses := make([]netip.Addr, 0, len(raw))
	for _, candidate := range raw {
		address := parseAddress(strings.TrimSpace(candidate))
		if !address.IsValid() {
			return nil, false
		}
		addresses = append(addresses, address)
	}
	return addresses, len(addresses) > 0
}

func parseAddress(value string) netip.Addr {
	value = strings.TrimSpace(value)
	if value == "" || strings.EqualFold(value, "unknown") || strings.HasPrefix(value, "_") {
		return netip.Addr{}
	}
	if addressPort, err := netip.ParseAddrPort(value); err == nil {
		return addressPort.Addr().Unmap()
	}
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}
	value = strings.Trim(value, "[]")
	if zoneIndex := strings.LastIndexByte(value, '%'); zoneIndex >= 0 {
		value = value[:zoneIndex]
	}
	address, err := netip.ParseAddr(value)
	if err != nil {
		return netip.Addr{}
	}
	return address.Unmap()
}

func prefixContains(prefixes []netip.Prefix, address netip.Addr) bool {
	for _, prefix := range prefixes {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

func CompileAllowlist(entries []string) ([]netip.Prefix, []error) {
	var prefixes []netip.Prefix
	var failures []error
	for _, entry := range entries {
		candidate := strings.TrimSpace(entry)
		if candidate == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(candidate)
		if err != nil {
			address, addressErr := netip.ParseAddr(candidate)
			if addressErr != nil {
				failures = append(failures, fmt.Errorf("invalid allowlist CIDR %q", candidate))
				continue
			}
			bits := 128
			if address.Is4() {
				bits = 32
			}
			prefix = netip.PrefixFrom(address, bits)
		}
		prefix = prefix.Masked()
		if (prefix.Addr().Is4() && prefix.Bits() < 8) || (prefix.Addr().Is6() && prefix.Bits() < 16) {
			failures = append(failures, fmt.Errorf("allowlist CIDR %q is too broad", candidate))
			continue
		}
		prefixes = append(prefixes, prefix)
	}
	return prefixes, failures
}

func CompileTrustedProxies(additional []string, listenAddress netip.Addr) ([]netip.Prefix, []error) {
	defaults := []string{
		"127.0.0.0/8", "::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
		"fc00::/7", "169.254.0.0/16", "fe80::/10",
	}
	prefixes, failures := compileTrustedPrefixes(defaults)
	more, invalid := compileTrustedPrefixes(additional)
	prefixes = append(prefixes, more...)
	failures = append(failures, invalid...)
	if listenAddress.IsValid() && !listenAddress.IsUnspecified() {
		bits := 64
		if listenAddress.Is4() {
			bits = 24
		}
		prefixes = append(prefixes, netip.PrefixFrom(listenAddress.Unmap(), bits).Masked())
	}
	return prefixes, failures
}

func compileTrustedPrefixes(entries []string) ([]netip.Prefix, []error) {
	var prefixes []netip.Prefix
	var failures []error
	for _, entry := range entries {
		candidate := strings.TrimSpace(entry)
		if candidate == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(candidate)
		if err != nil {
			address, addressErr := netip.ParseAddr(candidate)
			if addressErr != nil {
				failures = append(failures, fmt.Errorf("invalid trusted proxy CIDR %q", candidate))
				continue
			}
			bits := 128
			if address.Is4() {
				bits = 32
			}
			prefix = netip.PrefixFrom(address, bits)
		}
		prefixes = append(prefixes, prefix.Masked())
	}
	return prefixes, failures
}

func AllowlistMiddleware(prefixes []netip.Prefix, next http.Handler) http.Handler {
	return AllowlistMiddlewareFor(func() []netip.Prefix { return prefixes }, next)
}

func AllowlistMiddlewareFor(prefixes func() []netip.Prefix, next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		address := requestIP(request)
		allowed := false
		if address.IsValid() {
			var configured []netip.Prefix
			if prefixes != nil {
				configured = prefixes()
			}
			for _, prefix := range configured {
				if prefix.Contains(address) {
					allowed = true
					break
				}
			}
		}
		if allowed {
			request = request.WithContext(context.WithValue(request.Context(), allowlistedKey{}, true))
		}
		next.ServeHTTP(writer, request)
	})
}

func GeoIPMiddleware(manager *Manager, policy func() Policy, next http.Handler, warnf func(string, ...any)) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if manager == nil || policy == nil {
			next.ServeHTTP(writer, request)
			return
		}
		current := policy()
		address := requestIP(request)
		if IsAllowlisted(request.Context()) || (address.IsValid() && prefixContains(current.Allowlist, address)) {
			request = request.WithContext(context.WithValue(request.Context(), allowlistedKey{}, true))
			next.ServeHTTP(writer, request)
			return
		}
		if !address.IsValid() || isPrivateOrInternal(net.IP(address.AsSlice())) {
			next.ServeHTTP(writer, request)
			return
		}
		country, found, err := manager.Country(net.IP(address.AsSlice()))
		if err != nil {
			manager.warnUnavailable(warnf)
			next.ServeHTTP(writer, request)
			return
		}
		if !found {
			if strings.EqualFold(current.UnknownBehavior, "block") {
				writeForbidden(writer, current.ForbiddenText)
				return
			}
			next.ServeHTTP(writer, request)
			return
		}
		if countryBlocked(country, current) {
			writeForbidden(writer, current.ForbiddenText)
			return
		}
		next.ServeHTTP(writer, request)
	})
}

func countryBlocked(country string, policy Policy) bool {
	country = strings.ToUpper(country)
	if len(policy.AllowCountries) > 0 {
		return !containsCountry(policy.AllowCountries, country)
	}
	return containsCountry(policy.DenyCountries, country)
}

func containsCountry(countries []string, country string) bool {
	for _, candidate := range countries {
		if strings.EqualFold(strings.TrimSpace(candidate), country) {
			return true
		}
	}
	return false
}

func requestIP(request *http.Request) netip.Addr {
	if request == nil {
		return netip.Addr{}
	}
	if address, ok := request.Context().Value(clientIPKey{}).(netip.Addr); ok {
		return address
	}
	return parseAddress(request.RemoteAddr)
}

func ClientAddress(request *http.Request) netip.Addr {
	return requestIP(request)
}

func writeForbidden(writer http.ResponseWriter, text string) {
	writer.Header().Set("Cache-Control", "no-store")
	if text == "" {
		text = "Forbidden"
	}
	http.Error(writer, text, http.StatusForbidden)
}

func ValidatePolicy(policy Policy) error {
	if policy.UnknownBehavior != "" && policy.UnknownBehavior != "allow" && policy.UnknownBehavior != "block" {
		return errors.New("geoip.unknown_behavior must be allow or block")
	}
	for _, country := range append(append([]string(nil), policy.AllowCountries...), policy.DenyCountries...) {
		if len(country) != 2 || country[0] < 'A' || country[0] > 'Z' || country[1] < 'A' || country[1] > 'Z' {
			return fmt.Errorf("invalid ISO country code %q", country)
		}
	}
	return nil
}

func ParseAllowlistValues(value any) []string {
	items := anySlice(value)
	entries := make([]string, 0, len(items))
	for _, item := range items {
		switch entry := item.(type) {
		case string:
			entries = append(entries, entry)
		case map[string]any:
			if cidr, ok := entry["cidr"].(string); ok {
				entries = append(entries, cidr)
			}
		}
	}
	return entries
}

func PolicyFromValues(values map[string]any) Policy {
	allowlist, _ := CompileAllowlist(ParseAllowlistValues(valueAtPath(values, "security.allowlist")))
	unknown, _ := valueAtPath(values, "geoip.unknown_behavior").(string)
	return Policy{
		Allowlist:       allowlist,
		AllowCountries:  ParseCountryList(valueAtPath(values, "geoip.allow_countries")),
		DenyCountries:   ParseCountryList(valueAtPath(values, "geoip.deny_countries")),
		UnknownBehavior: strings.ToLower(strings.TrimSpace(unknown)),
	}
}

func valueAtPath(values map[string]any, path string) any {
	var current any = values
	for _, key := range strings.Split(path, ".") {
		object, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = object[key]
	}
	return current
}

func anySlice(value any) []any {
	switch values := value.(type) {
	case []any:
		return values
	case []string:
		items := make([]any, len(values))
		for index := range values {
			items[index] = values[index]
		}
		return items
	default:
		return nil
	}
}

func ParseCountryList(value any) []string {
	items := anySlice(value)
	countries := make([]string, 0, len(items))
	for _, item := range items {
		if country, ok := item.(string); ok {
			countries = append(countries, strings.ToUpper(strings.TrimSpace(country)))
		}
	}
	return countries
}
