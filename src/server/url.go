package server

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/net/publicsuffix"
)

type urlResolver struct {
	domainHosts   []string
	mode          string
	ownHosts      map[string]struct{}
	fallback      string
	ports         []int
	https         bool
	learnedScheme string
	learnedPort   string
	proxies       []netip.Prefix
}

var activeURLResolver struct {
	sync.RWMutex
	value *urlResolver
}

var publicAddresses struct {
	sync.RWMutex
	ipv4 string
	ipv6 string
}

var alwaysTrustedProxyPrefixes = []netip.Prefix{
	netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("fe80::/10"),
}

func setURLResolver(settings serverSettings) {
	setURLResolverContext(context.Background(), settings)
}

func setURLResolverContext(ctx context.Context, settings serverSettings) {
	if ctx == nil {
		ctx = context.Background()
	}
	mode := strings.ToLower(strings.TrimSpace(stringValueAtPath(settings.values, "server.mode", "production")))
	domains, _ := domainHostsForMode(os.Getenv("DOMAIN"), mode)
	learnedHosts, learnedScheme, learnedPort := originLearningSnapshot(ctx)
	own := make(map[string]struct{}, len(domains)+len(learnedHosts)+8)
	for _, hostname := range domains {
		own[hostname] = struct{}{}
	}
	for _, hostname := range learnedHosts {
		if normalized, _, ok := normalizeURLHost(hostname); ok && validInputHostname(normalized, mode) && !isLoopbackHostname(normalized) {
			own[normalized] = struct{}{}
		}
	}
	fallback := ""
	for _, hostname := range domains {
		if !isLoopbackHostname(hostname) {
			fallback = hostname
			break
		}
	}
	if fallback == "" {
		if hostname, err := os.Hostname(); err == nil {
			if normalized, valid := validatedSystemHostname(hostname, mode); valid && !isLoopbackHostname(normalized) {
				fallback = normalized
				own[normalized] = struct{}{}
			}
		}
		if fallback == "" {
			if hostname := strings.TrimSpace(os.Getenv("HOSTNAME")); hostname != "" {
				if normalized, valid := validatedSystemHostname(hostname, mode); valid && !isLoopbackHostname(normalized) {
					fallback = normalized
					own[normalized] = struct{}{}
				}
			}
		}
		publicIPv4, publicIPv6 := publicAddressSnapshot()
		if fallback == "" {
			fallback = publicIPv6
		}
		if addresses, err := net.InterfaceAddrs(); err == nil {
			var publicIPv6 []string
			for _, address := range addresses {
				ip, _, parseErr := net.ParseCIDR(address.String())
				if parseErr == nil && ip.IsGlobalUnicast() && !ip.IsPrivate() {
					parsed, parseErr := netip.ParseAddr(ip.String())
					if parseErr != nil || parsed.IsLoopback() || parsed.IsLinkLocalUnicast() {
						continue
					}
					host := strings.ToLower(parsed.String())
					own[host] = struct{}{}
					if parsed.Is6() {
						publicIPv6 = append(publicIPv6, host)
					}
				}
			}
			if fallback == "" && len(publicIPv6) > 0 {
				fallback = publicIPv6[0]
			}
		}
		if fallback == "" {
			fallback = publicIPv4
		}
		for _, host := range []string{publicIPv4, publicIPv6} {
			if host != "" {
				own[host] = struct{}{}
			}
		}
	}
	resolver := &urlResolver{
		domainHosts:   domains,
		mode:          mode,
		ownHosts:      own,
		fallback:      fallback,
		ports:         append([]int(nil), settings.ports...),
		https:         nestedBool(settings.values, "ssl", "enabled") || len(settings.ports) == 2,
		learnedScheme: learnedScheme,
		learnedPort:   learnedPort,
		proxies:       trustedProxyPrefixes(valueAtPath(settings.values, "proxy.trusted")),
	}
	activeURLResolver.Lock()
	activeURLResolver.value = resolver
	activeURLResolver.Unlock()
}

func currentDomainHosts() []string {
	activeURLResolver.RLock()
	resolver := activeURLResolver.value
	activeURLResolver.RUnlock()
	if resolver == nil {
		hosts, _ := domainHostsForMode(os.Getenv("DOMAIN"), strings.ToLower(strings.TrimSpace(os.Getenv("MODE"))))
		return hosts
	}
	return append([]string(nil), resolver.domainHosts...)
}

func currentHostnameMode() string {
	activeURLResolver.RLock()
	resolver := activeURLResolver.value
	activeURLResolver.RUnlock()
	if resolver != nil {
		return normalizeHostnameMode(resolver.mode)
	}
	return normalizeHostnameMode(os.Getenv("MODE"))
}

func hostnameInputWarnings(settings serverSettings) (invalid bool, unresolved bool, cleaned []string) {
	mode := strings.ToLower(strings.TrimSpace(stringValueAtPath(settings.values, "server.mode", "production")))
	_, invalid, cleaned = domainHostsForModeDetailed(os.Getenv("DOMAIN"), mode)
	if hostname, err := os.Hostname(); err == nil && strings.TrimSpace(hostname) != "" {
		if _, valid := validatedSystemHostname(hostname, mode); !valid {
			invalid = true
		}
	}
	if hostname := strings.TrimSpace(os.Getenv("HOSTNAME")); hostname != "" {
		if _, valid := validatedSystemHostname(hostname, mode); !valid {
			invalid = true
		}
	}
	activeURLResolver.RLock()
	resolver := activeURLResolver.value
	activeURLResolver.RUnlock()
	unresolved = resolver == nil || resolver.fallback == ""
	return invalid, unresolved, cleaned
}

func domainHostsForMode(raw, mode string) ([]string, bool) {
	hosts, invalid, _ := domainHostsForModeDetailed(raw, mode)
	return hosts, invalid
}

func domainHostsForModeDetailed(raw, mode string) ([]string, bool, []string) {
	mode = normalizeHostnameMode(mode)
	var hosts []string
	invalid := false
	var cleaned []string
	for _, entry := range strings.Split(raw, ",") {
		original := strings.TrimSpace(entry)
		if original == "" {
			continue
		}
		host, normalized := normalizeDomainEntry(original)
		if !normalized || !validInputHostname(host, mode) {
			invalid = true
			continue
		}
		if _, exists := findHost(hosts, host); exists {
			cleaned = append(cleaned, fmt.Sprintf("%q -> duplicate ignored", entry))
			continue
		}
		if host != original || entry != original {
			cleaned = append(cleaned, fmt.Sprintf("%q -> %q", entry, host))
		}
		hosts = append(hosts, host)
	}
	return hosts, invalid, cleaned
}

func validatedSystemHostname(raw, mode string) (string, bool) {
	host, ok := normalizeDomainEntry(strings.TrimSpace(raw))
	if !ok {
		return "", false
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	return host, validInputHostname(host, mode)
}

func validInputHostname(host, mode string) bool {
	mode = normalizeHostnameMode(mode)
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return false
	}
	if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil || !validRedirectHost(host) {
		return false
	}
	development := strings.EqualFold(mode, "development")
	if development {
		if host == "localhost" || host == "casai" {
			return true
		}
		return strings.Contains(host, ".")
	}
	if host == "localhost" {
		return false
	}
	for _, suffix := range []string{"local", "test", "example", "invalid", "localhost", "lan", "internal", "home", "localdomain", "home.arpa", "intranet", "corp", "private"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return false
		}
	}
	_, icann := publicsuffix.PublicSuffix(host)
	if !icann {
		return false
	}
	_, err := publicsuffix.EffectiveTLDPlusOne(host)
	return err == nil
}

func normalizeHostnameMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "dev", "devel", "development":
		return "development"
	default:
		return "production"
	}
}

func setPublicAddresses(ipv4, ipv6 string) {
	publicAddresses.Lock()
	if ipv4 != "" {
		publicAddresses.ipv4 = ipv4
	}
	if ipv6 != "" {
		publicAddresses.ipv6 = ipv6
	}
	publicAddresses.Unlock()
}

func publicAddressSnapshot() (string, string) {
	publicAddresses.RLock()
	defer publicAddresses.RUnlock()
	return publicAddresses.ipv4, publicAddresses.ipv6
}

// GetURLVars resolves the request scheme, host, and non-default port using
// trusted proxy headers and the configured own-origin set.
func GetURLVars(request *http.Request) (scheme, hostname, port string) {
	activeURLResolver.RLock()
	resolver := activeURLResolver.value
	activeURLResolver.RUnlock()
	if resolver == nil {
		return "http", "", ""
	}
	observeTrustedOriginRequest(request, resolver)
	return resolver.resolve(request)
}

func resolvedFQDN() string {
	_, hostname, _ := GetURLVars(nil)
	return strings.TrimSpace(hostname)
}

// BuildURL creates an absolute URL when a safe origin resolves, otherwise it
// returns the relative path unchanged.
func BuildURL(request *http.Request, requestPath string) string {
	scheme, hostname, port := GetURLVars(request)
	if hostname == "" {
		return requestPath
	}
	host := hostname
	if port != "" {
		host = net.JoinHostPort(strings.Trim(hostname, "[]"), port)
	} else if address, err := netip.ParseAddr(strings.Trim(hostname, "[]")); err == nil && address.Is6() {
		host = "[" + hostname + "]"
	}
	return scheme + "://" + host + joinedURLPath(request, requestPath)
}

// BuildAbsoluteURL returns a URL only when a safe absolute origin resolves.
func BuildAbsoluteURL(request *http.Request, requestPath string) (string, bool) {
	built := BuildURL(request, requestPath)
	parsed, err := url.Parse(built)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", false
	}
	return built, true
}

// BuildStartupURL resolves an absolute URL from configured values only.
func BuildStartupURL(requestPath string) (string, bool) {
	activeURLResolver.RLock()
	resolver := activeURLResolver.value
	activeURLResolver.RUnlock()
	if resolver == nil || resolver.fallback == "" {
		return "", false
	}
	scheme := "http"
	if resolver.https {
		scheme = "https"
	} else if resolver.learnedScheme == "http" || resolver.learnedScheme == "https" {
		scheme = resolver.learnedScheme
	}
	port := resolver.learnedPort
	if port == "" {
		port = listenerPort(resolver.ports, scheme)
	}
	host := resolver.fallback
	if port != "" {
		host = net.JoinHostPort(strings.Trim(host, "[]"), port)
	} else if address, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil && address.Is6() {
		host = "[" + host + "]"
	}
	return scheme + "://" + host + joinedURLPath(nil, requestPath), true
}

func (resolver *urlResolver) resolve(request *http.Request) (string, string, string) {
	scheme, hostname, port := "", "", ""
	forwardedHostPort := ""
	trusted := request != nil && resolver.trustedPeer(request.RemoteAddr)
	if trusted {
		for _, header := range []string{"X-Forwarded-Host", "X-Real-Host", "X-Original-Host"} {
			if candidate, explicitPort, ok := normalizeURLHost(firstHeaderValue(request.Header.Get(header))); ok && validInputHostname(candidate, resolver.mode) {
				hostname, forwardedHostPort = candidate, explicitPort
				break
			}
		}
		if candidate := strings.ToLower(strings.TrimSpace(firstHeaderValue(request.Header.Get("X-Forwarded-Proto")))); candidate == "http" || candidate == "https" {
			scheme = candidate
		}
		if scheme == "" && strings.EqualFold(strings.TrimSpace(request.Header.Get("X-Forwarded-Ssl")), "on") {
			scheme = "https"
		}
		for _, header := range []string{"X-Url-Scheme", "Front-End-Https"} {
			if scheme != "" {
				break
			}
			candidate := strings.ToLower(strings.TrimSpace(firstHeaderValue(request.Header.Get(header))))
			if candidate == "http" || candidate == "https" {
				scheme = candidate
				break
			}
			if header == "Front-End-Https" && strings.EqualFold(candidate, "on") {
				scheme = "https"
				break
			}
		}
	}
	if request != nil && hostname == "" {
		if candidate, explicitPort, ok := normalizeURLHost(request.Host); ok && validInputHostname(candidate, resolver.mode) {
			if _, own := resolver.ownHosts[candidate]; own {
				hostname, port = candidate, explicitPort
			}
		}
	}
	if hostname == "" {
		hostname = resolver.fallback
	}
	if scheme == "" {
		if request != nil && request.TLS != nil {
			scheme = "https"
		} else if request != nil && len(resolver.ports) == 2 {
			_, requestPort, ok := normalizeURLHost(request.Host)
			if ok && requestPort == strconv.Itoa(resolver.ports[0]) {
				scheme = "http"
			} else if ok && requestPort == strconv.Itoa(resolver.ports[1]) {
				scheme = "https"
			}
		}
		if scheme == "" && resolver.https {
			scheme = "https"
		} else if scheme == "" {
			scheme = "http"
		}
	}
	if trusted {
		port = validPort(firstHeaderValue(request.Header.Get("X-Forwarded-Port")))
		if port == "" {
			port = validPort(firstHeaderValue(request.Header.Get("X-Real-Port")))
		}
		if port == "" {
			port = forwardedHostPort
		}
	}
	if port == "" && request != nil {
		_, explicitPort, ok := normalizeURLHost(request.Host)
		if ok {
			if _, own := resolver.ownHosts[hostname]; own && !isLoopbackHostname(hostname) {
				port = explicitPort
			}
		}
	}
	if port == "" {
		port = listenerPort(resolver.ports, scheme)
	}
	if scheme == "http" && port == "80" || scheme == "https" && port == "443" {
		port = ""
	}
	return scheme, hostname, port
}

func (resolver *urlResolver) trustedPeer(remoteAddress string) bool {
	host, _, err := net.SplitHostPort(remoteAddress)
	if err != nil {
		host = remoteAddress
	}
	address, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return false
	}
	address = address.Unmap()
	for _, prefix := range alwaysTrustedProxyPrefixes {
		if prefix.Contains(address) {
			return true
		}
	}
	for _, prefix := range resolver.proxies {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

func trustedProxyPrefixes(value any) []netip.Prefix {
	var entries []string
	switch configured := value.(type) {
	case []string:
		entries = configured
	case []any:
		for _, item := range configured {
			if entry, ok := item.(string); ok {
				entries = append(entries, entry)
			}
		}
	}
	prefixes := make([]netip.Prefix, 0, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if prefix, err := netip.ParsePrefix(entry); err == nil {
			prefixes = append(prefixes, prefix.Masked())
		} else if address, err := netip.ParseAddr(entry); err == nil {
			prefixes = append(prefixes, netip.PrefixFrom(address.Unmap(), address.Unmap().BitLen()))
		}
	}
	return prefixes
}

func normalizeDomainEntry(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "\r\n\t ") {
		return "", false
	}
	if strings.Contains(raw, "://") {
		parsed, err := url.Parse(raw)
		if err != nil || (strings.ToLower(parsed.Scheme) != "http" && strings.ToLower(parsed.Scheme) != "https") || parsed.User != nil || parsed.Host == "" {
			return "", false
		}
		raw = parsed.Hostname()
	} else {
		if strings.Contains(raw, "@") {
			return "", false
		}
		if cut := strings.IndexAny(raw, "/?#"); cut >= 0 {
			raw = raw[:cut]
		}
		if strings.HasPrefix(raw, "[") && strings.Contains(raw, "]:") {
			if hostname, _, err := net.SplitHostPort(raw); err == nil {
				raw = hostname
			}
		} else if strings.Count(raw, ":") == 1 {
			if hostname, _, err := net.SplitHostPort(raw); err == nil {
				raw = hostname
			}
		}
	}
	raw = strings.TrimSuffix(strings.ToLower(raw), ".")
	if raw == "" {
		return "", false
	}
	if address, err := netip.ParseAddr(strings.Trim(raw, "[]")); err == nil {
		return address.String(), true
	}
	if _, _, ok := normalizeURLHost(raw); !ok {
		return "", false
	}
	return raw, true
}

func isLoopbackHostname(hostname string) bool {
	if strings.EqualFold(hostname, "localhost") {
		return true
	}
	address, err := netip.ParseAddr(strings.Trim(hostname, "[]"))
	return err == nil && address.IsLoopback()
}

func normalizeURLHost(raw string) (hostname, port string, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "/\\?#@\r\n\t") {
		return "", "", false
	}
	hostname = raw
	if strings.HasPrefix(raw, "[") && strings.Contains(raw, "]:") {
		parsedHost, parsedPort, err := net.SplitHostPort(raw)
		if err != nil {
			return "", "", false
		}
		hostname, port = parsedHost, validPort(parsedPort)
		if port == "" {
			return "", "", false
		}
	} else if strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]") {
		hostname = strings.Trim(raw, "[]")
	} else if strings.Count(raw, ":") == 1 {
		parsedHost, parsedPort, err := net.SplitHostPort(raw)
		if err == nil {
			hostname, port = parsedHost, validPort(parsedPort)
			if port == "" {
				return "", "", false
			}
		} else if strings.Contains(err.Error(), "missing port in address") {
			return "", "", false
		}
	}
	if address, err := netip.ParseAddr(strings.Trim(hostname, "[]")); err == nil {
		return address.String(), port, true
	}
	if len(hostname) > 253 || strings.HasSuffix(hostname, ".") {
		return "", "", false
	}
	for _, label := range strings.Split(hostname, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", "", false
		}
		for _, character := range label {
			valid := character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '-'
			if !valid {
				return "", "", false
			}
		}
	}
	return strings.ToLower(hostname), port, true
}

func validPort(raw string) string {
	port, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || port < 1 || port > 65535 {
		return ""
	}
	return strconv.Itoa(port)
}

func listenerPort(ports []int, scheme string) string {
	if len(ports) == 2 {
		if scheme == "https" {
			return strconv.Itoa(ports[1])
		}
		return strconv.Itoa(ports[0])
	}
	if len(ports) == 1 {
		return strconv.Itoa(ports[0])
	}
	if scheme == "https" {
		return "443"
	}
	return "80"
}

func firstHeaderValue(value string) string {
	if comma := strings.IndexByte(value, ','); comma >= 0 {
		value = value[:comma]
	}
	return strings.TrimSpace(value)
}

func findHost(hosts []string, candidate string) (string, bool) {
	for _, host := range hosts {
		if strings.EqualFold(host, candidate) {
			return host, true
		}
	}
	return "", false
}

func joinedURLPath(request *http.Request, requestPath string) string {
	if requestPath == "" {
		requestPath = "/"
	}
	if !strings.HasPrefix(requestPath, "/") {
		requestPath = "/" + requestPath
	}
	prefix := ""
	if request != nil {
		activeURLResolver.RLock()
		resolver := activeURLResolver.value
		activeURLResolver.RUnlock()
		if resolver != nil && resolver.trustedPeer(request.RemoteAddr) {
			for _, header := range []string{"X-Forwarded-Prefix", "X-Forwarded-Path", "X-Script-Name"} {
				candidate := firstHeaderValue(request.Header.Get(header))
				if validBasePath(candidate) {
					prefix = strings.TrimRight(candidate, "/")
					break
				}
			}
		}
	}
	if prefix == "" {
		return path.Clean(requestPath)
	}
	return path.Clean(prefix + "/" + strings.TrimLeft(requestPath, "/"))
}

func validBasePath(value string) bool {
	if value == "" || !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") || strings.ContainsAny(value, "\\?#\r\n") {
		return false
	}
	for _, segment := range strings.Split(value, "/") {
		if segment == ".." || segment == "." {
			return false
		}
	}
	return true
}
