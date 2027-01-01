package blocklist

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/casapps/casai/src/server/geoip"
	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

var submittedDomainPattern = regexp.MustCompile(`(?i)(?:https?://)?(?:[a-z0-9-]+\.)+[a-z]{2,63}`)
var submittedIPPattern = regexp.MustCompile(`(?:\d{1,3}\.){3}\d{1,3}|\[[0-9a-fA-F:]+\]|(?:[0-9a-fA-F]{1,4}:){2,}[0-9a-fA-F:]{0,4}`)

const (
	maxCompressedBytes    = 64 << 20
	maxExpandedBytes      = 256 << 20
	maxSourceAge          = 72 * time.Hour
	minimumUpdateInterval = time.Hour
	builtInID             = "firehol_level1"
	builtInURL            = "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/firehol_level1.netset"
)

type retryableRefreshError struct{ err error }

func (err retryableRefreshError) Error() string { return err.err.Error() }
func (err retryableRefreshError) Unwrap() error { return err.err }
func (retryableRefreshError) Retryable() bool   { return true }

type Source struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	URL     string `json:"url"`
	Format  string `json:"format"`
	Enabled bool   `json:"enabled"`
}

type Status struct {
	ID          string
	URL         string
	Format      string
	Enabled     bool
	State       string
	RuleCount   int
	FileSize    int64
	LastUpdated time.Time
	LastError   string
	Skipped     int
}

type sourceData struct {
	source      Source
	prefixes    []netip.Prefix
	domains     []string
	status      Status
	lastAttempt time.Time
}

type Manager struct {
	directory      string
	client         *http.Client
	now            func() time.Time
	mu             sync.RWMutex
	refreshMu      sync.Mutex
	sources        map[string]*sourceData
	fingerprint    string
	blockedMinutes map[int64]int
}

func NewManager(directory string, client *http.Client) (*Manager, error) {
	if strings.TrimSpace(directory) == "" {
		return nil, errors.New("blocklist directory is required")
	}
	if client == nil {
		transport := &http.Transport{Proxy: nil, DialContext: safeBlocklistDialer(&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second})}
		client = &http.Client{Transport: transport, Timeout: 5 * time.Minute, CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) >= 5 || request.URL.Scheme != "https" || request.URL.User != nil || request.URL.Fragment != "" {
				return errors.New("blocklist redirects must remain safe HTTPS URLs")
			}
			return nil
		}}
	}
	return &Manager{directory: directory, client: client, now: time.Now, sources: make(map[string]*sourceData), blockedMinutes: make(map[int64]int)}, nil
}

func (manager *Manager) Configure(sources []Source) error {
	if manager == nil {
		return errors.New("blocklist manager is unavailable")
	}
	configured := make(map[string]Source, len(sources)+1)
	configured[builtInID] = Source{ID: builtInID, Type: "ip", URL: builtInURL, Format: "cidr", Enabled: true}
	for _, source := range sources {
		if err := validateSource(source); err != nil {
			continue
		}
		if source.Format == "" {
			source.Format = "auto"
		}
		if _, exists := configured[source.ID]; exists {
			continue
		}
		configured[source.ID] = source
	}
	ids := make([]string, 0, len(configured))
	for id := range configured {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var fingerprint strings.Builder
	for _, id := range ids {
		source := configured[id]
		fmt.Fprintf(&fingerprint, "%s\x00%s\x00%s\x00%s\x00%t\n", source.ID, source.Type, source.URL, source.Format, source.Enabled)
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if manager.fingerprint == fingerprint.String() {
		return nil
	}
	for id := range manager.sources {
		if _, exists := configured[id]; !exists {
			delete(manager.sources, id)
		}
	}
	for id, source := range configured {
		if current := manager.sources[id]; current != nil {
			current.source = source
			manager.loadSource(current)
			continue
		}
		data := &sourceData{source: source, status: Status{ID: id, State: "degraded"}}
		manager.sources[id] = data
		manager.loadSource(data)
	}
	manager.fingerprint = fingerprint.String()
	return nil
}

func (manager *Manager) loadSource(data *sourceData) {
	content, readErr := os.ReadFile(filepath.Join(manager.directory, data.source.ID+".txt"))
	if readErr != nil {
		data.prefixes = nil
		data.domains = nil
		data.status = Status{ID: data.source.ID, State: "degraded"}
		return
	}
	parsed, skipped, parseErr := parse(data.source.Type, data.source.Format, content)
	if parseErr != nil {
		data.prefixes = nil
		data.domains = nil
		data.status = Status{ID: data.source.ID, State: "degraded", LastError: "corrupt: " + parseErr.Error()}
		return
	}
	data.prefixes = parsed.prefixes
	data.domains = parsed.domains
	data.status = Status{ID: data.source.ID, State: "degraded", RuleCount: len(parsed.prefixes) + len(parsed.domains), FileSize: int64(len(content)), Skipped: skipped}
	marker, markerErr := os.ReadFile(filepath.Join(manager.directory, data.source.ID+".last_updated"))
	if markerErr != nil {
		data.status.LastError = "missing freshness marker"
		return
	}
	updated, parseErr := time.Parse(time.RFC3339, strings.TrimSpace(string(marker)))
	if parseErr != nil || updated.After(manager.now().Add(24*time.Hour)) {
		data.status.LastError = "invalid freshness marker"
		return
	}
	data.status.LastUpdated = updated
	data.status.State = "ok"
}

func validateSource(source Source) error {
	if len(source.ID) == 0 || len(source.ID) > 64 || !isIDStart(source.ID[0]) {
		return fmt.Errorf("invalid blocklist source id %q", source.ID)
	}
	for _, character := range source.ID[1:] {
		if !isIDCharacter(byte(character)) {
			return fmt.Errorf("invalid blocklist source id %q", source.ID)
		}
	}
	if source.ID == builtInID {
		return errors.New("firehol_level1 is reserved")
	}
	if source.Type != "ip" && source.Type != "domain" {
		return fmt.Errorf("invalid blocklist type for %s", source.ID)
	}
	if source.Format == "" {
		source.Format = "auto"
	}
	if source.Format != "auto" && source.Format != "plain" && source.Format != "cidr" && source.Format != "hosts" {
		return fmt.Errorf("invalid blocklist format for %s", source.ID)
	}
	if (source.Format == "hosts" || source.Format == "cidr") && source.Type != "ip" {
		return fmt.Errorf("%s format requires an IP source: %s", source.Format, source.ID)
	}
	parsed, err := url.Parse(source.URL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil {
		return fmt.Errorf("blocklist URL for %s must be an HTTPS URL", source.ID)
	}
	return nil
}

func ValidateSource(source Source) error { return validateSource(source) }

func BuiltInID() string { return builtInID }

func isIDStart(character byte) bool {
	return character >= 'a' && character <= 'z' || character >= '0' && character <= '9'
}

func isIDCharacter(character byte) bool {
	return isIDStart(character) || character == '_' || character == '-'
}

func (manager *Manager) Refresh(ctx context.Context, force bool) error {
	if manager == nil {
		return errors.New("blocklist manager is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	manager.refreshMu.Lock()
	defer manager.refreshMu.Unlock()
	if err := os.MkdirAll(manager.directory, 0o700); err != nil {
		return fmt.Errorf("create blocklist directory: %w", err)
	}
	manager.mu.RLock()
	sources := make([]Source, 0, len(manager.sources))
	for _, data := range manager.sources {
		if data.source.Enabled {
			sources = append(sources, data.source)
		}
	}
	manager.mu.RUnlock()
	var failures []error
	for _, source := range sources {
		manager.mu.RLock()
		configured := manager.sources[source.ID]
		if configured == nil || configured.source != source {
			manager.mu.RUnlock()
			continue
		}
		lastAttempt := configured.lastAttempt
		manager.mu.RUnlock()
		if !force && !lastAttempt.IsZero() && manager.now().Sub(lastAttempt) < minimumUpdateInterval {
			continue
		}
		if err := manager.refreshOne(ctx, source); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", source.ID, err))
		}
	}
	return errors.Join(failures...)
}

func (manager *Manager) RefreshSource(ctx context.Context, id string, force bool) error {
	if manager == nil || id == "" {
		return errors.New("blocklist manager and source ID are required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	manager.refreshMu.Lock()
	defer manager.refreshMu.Unlock()
	manager.mu.RLock()
	data := manager.sources[id]
	if data == nil || !data.source.Enabled {
		manager.mu.RUnlock()
		return errors.New("enabled blocklist source was not found")
	}
	source, lastAttempt := data.source, data.lastAttempt
	manager.mu.RUnlock()
	if !force && !lastAttempt.IsZero() && manager.now().Sub(lastAttempt) < minimumUpdateInterval {
		return errors.New("blocklist source update is throttled")
	}
	return manager.refreshOne(ctx, source)
}

func (manager *Manager) refreshOne(ctx context.Context, source Source) error {
	manager.mu.Lock()
	if data := manager.sources[source.ID]; data != nil {
		data.lastAttempt = manager.now()
	}
	manager.mu.Unlock()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source.URL, nil)
	if err != nil {
		manager.fail(source.ID, "configuration", err)
		return err
	}
	if err := validateRemoteHost(ctx, request.URL.Hostname()); err != nil {
		manager.fail(source.ID, "configuration", err)
		return err
	}
	request.Header.Set("User-Agent", "casai/blocklist")
	response, err := manager.client.Do(request)
	if err != nil {
		manager.fail(source.ID, "transient", err)
		return retryableRefreshError{err: err}
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		failureKind := "transient"
		if response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone || response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusMethodNotAllowed {
			failureKind = "source"
		}
		err := fmt.Errorf("download returned HTTP %d", response.StatusCode)
		manager.fail(source.ID, failureKind, err)
		if failureKind == "transient" && (response.StatusCode == http.StatusRequestTimeout || response.StatusCode == http.StatusTooManyRequests || response.StatusCode == http.StatusBadGateway || response.StatusCode == http.StatusServiceUnavailable || response.StatusCode == http.StatusGatewayTimeout) {
			return retryableRefreshError{err: err}
		}
		return err
	}
	if response.ContentLength > maxCompressedBytes {
		err := errors.New("too_large")
		manager.fail(source.ID, "too_large", err)
		return err
	}
	compressed, err := io.ReadAll(io.LimitReader(response.Body, maxCompressedBytes+1))
	if err != nil || len(compressed) > maxCompressedBytes {
		if err == nil {
			err = errors.New("too_large")
		}
		manager.fail(source.ID, "transient", err)
		return err
	}
	data := compressed
	if bytes.HasPrefix(data, []byte{0x1f, 0x8b}) {
		reader, openErr := gzip.NewReader(bytes.NewReader(data))
		if openErr != nil {
			manager.fail(source.ID, "corrupt", openErr)
			return openErr
		}
		data, err = io.ReadAll(io.LimitReader(reader, maxExpandedBytes+1))
		closeErr := reader.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil || len(data) > maxExpandedBytes {
			if err == nil {
				err = errors.New("too_large")
			}
			manager.fail(source.ID, "too_large", err)
			return err
		}
	}
	parsed, skipped, err := parse(source.Type, source.Format, data)
	if err != nil {
		manager.fail(source.ID, "corrupt", err)
		return err
	}
	path := filepath.Join(manager.directory, source.ID+".txt")
	if err := writeAtomic(path, data); err != nil {
		manager.fail(source.ID, "transient", err)
		return err
	}
	updated := manager.now().UTC()
	if err := writeAtomic(filepath.Join(manager.directory, source.ID+".last_updated"), []byte(updated.Format(time.RFC3339)+"\n")); err != nil {
		manager.fail(source.ID, "transient", err)
		return err
	}
	manager.mu.Lock()
	current := manager.sources[source.ID]
	if current == nil || current.source != source {
		manager.mu.Unlock()
		return errors.New("blocklist source changed during refresh")
	}
	current.prefixes = parsed.prefixes
	current.domains = parsed.domains
	current.status = Status{ID: source.ID, State: "ok", RuleCount: len(parsed.prefixes) + len(parsed.domains), FileSize: int64(len(data)), LastUpdated: updated, Skipped: skipped}
	manager.mu.Unlock()
	return nil
}

func safeBlocklistDialer(dialer *net.Dialer) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		for _, ip := range ips {
			if !publicDestination(ip) {
				return nil, errors.New("blocklist source resolves to a non-public address")
			}
		}
		var lastErr error
		for _, ip := range ips {
			connection, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if dialErr == nil {
				return connection, nil
			}
			lastErr = dialErr
		}
		if lastErr == nil {
			lastErr = errors.New("blocklist source has no public address")
		}
		return nil, lastErr
	}
}

func validateRemoteHost(ctx context.Context, host string) error {
	if address, err := netip.ParseAddr(host); err == nil {
		if !publicDestination(address) {
			return errors.New("blocklist source resolves to a non-public address")
		}
		return nil
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("resolve blocklist source: %w", err)
	}
	if len(ips) == 0 {
		return errors.New("blocklist source has no addresses")
	}
	for _, ip := range ips {
		if !publicDestination(ip) {
			return errors.New("blocklist source resolves to a non-public address")
		}
	}
	return nil
}

func publicDestination(address netip.Addr) bool {
	if !address.IsValid() {
		return false
	}
	address = address.Unmap()
	carrierGradeNAT := address.Is4() && netip.MustParsePrefix("100.64.0.0/10").Contains(address)
	return address.IsGlobalUnicast() && !address.IsPrivate() && !address.IsLoopback() && !address.IsLinkLocalUnicast() && !address.IsLinkLocalMulticast() && !address.IsMulticast() && !address.IsUnspecified() && !carrierGradeNAT
}

type parsedRules struct {
	prefixes []netip.Prefix
	domains  []string
}

func parse(sourceType, format string, content []byte) (parsedRules, int, error) {
	result := parsedRules{}
	skipped := 0
	scanner := bufio.NewScanner(bytes.NewReader(content))
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if format == "hosts" {
			if address, err := netip.ParseAddr(fields[0]); err == nil {
				if !unsafeAddress(address) {
					bits := 128
					if address.Is4() {
						bits = 32
					}
					result.prefixes = append(result.prefixes, netip.PrefixFrom(address.Unmap(), bits))
				} else {
					skipped++
				}
				continue
			}
			skipped++
			continue
		}
		entry := strings.Trim(fields[0], ";#")
		if sourceType == "domain" {
			domain, wildcard, ok := normalizeDomain(entry)
			if !ok || wildcard && publicSuffix(domain) {
				skipped++
				continue
			}
			if wildcard {
				domain = "*." + domain
			}
			result.domains = append(result.domains, domain)
			continue
		}
		prefix, err := parsePrefix(entry)
		if err != nil || overlapsUnsafe(prefix) {
			skipped++
			continue
		}
		result.prefixes = append(result.prefixes, prefix)
	}
	if err := scanner.Err(); err != nil {
		return parsedRules{}, skipped, err
	}
	if len(result.prefixes)+len(result.domains) == 0 {
		return parsedRules{}, skipped, errors.New("blocklist contains no valid rules")
	}
	return result, skipped, nil
}

func parsePrefix(value string) (netip.Prefix, error) {
	if prefix, err := netip.ParsePrefix(value); err == nil {
		return prefix.Masked(), nil
	}
	address, err := netip.ParseAddr(value)
	if err != nil {
		return netip.Prefix{}, err
	}
	bits := 128
	if address.Is4() {
		bits = 32
	}
	return netip.PrefixFrom(address.Unmap(), bits), nil
}

func unsafeAddress(address netip.Addr) bool {
	return !address.IsValid() || address.IsPrivate() || address.IsLoopback() || address.IsLinkLocalUnicast() || address.IsLinkLocalMulticast() || address.IsUnspecified() || address.Is4() && netip.MustParsePrefix("100.64.0.0/10").Contains(address)
}

func overlapsUnsafe(prefix netip.Prefix) bool {
	unsafe := []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16", "::1/128", "fc00::/7", "fe80::/10", "::/128"}
	for _, entry := range unsafe {
		blocked := netip.MustParsePrefix(entry)
		if prefix.Contains(blocked.Addr()) || blocked.Contains(prefix.Addr()) {
			return true
		}
	}
	return false
}

func normalizeDomain(value string) (string, bool, bool) {
	wildcard := strings.HasPrefix(value, "*.")
	if wildcard {
		value = strings.TrimPrefix(value, "*.")
	}
	value = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
	if value == "" || strings.ContainsAny(value, "/:@") {
		return "", wildcard, false
	}
	if address, err := netip.ParseAddr(value); err == nil && address.IsValid() {
		return "", wildcard, false
	}
	value, err := idna.Lookup.ToASCII(value)
	if err != nil {
		return "", wildcard, false
	}
	labels := strings.Split(value, ".")
	if len(labels) < 2 {
		return "", wildcard, false
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", wildcard, false
		}
		for _, character := range label {
			if (character >= 'a' && character <= 'z') || (character >= '0' && character <= '9') || character == '-' {
				continue
			}
			return "", wildcard, false
		}
	}
	return value, wildcard, true
}

func publicSuffix(domain string) bool {
	suffix, _ := publicsuffix.PublicSuffix(domain)
	return suffix == domain
}

func writeAtomic(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".blocklist-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(content); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, path)
}

func (manager *Manager) fail(id, kind string, failure error) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	data := manager.sources[id]
	if data == nil {
		return
	}
	state := "degraded"
	if manager.now().Sub(data.status.LastUpdated) > maxSourceAge || data.status.LastUpdated.IsZero() {
		state = "degraded"
	}
	data.status.State = state
	data.status.LastError = kind
	if failure != nil {
		data.status.LastError = kind + ": " + failure.Error()
	}
}

func (manager *Manager) Statuses() []Status {
	if manager == nil {
		return nil
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	statuses := make([]Status, 0, len(manager.sources))
	for _, data := range manager.sources {
		status := data.status
		status.URL = data.source.URL
		status.Format = data.source.Format
		status.Enabled = data.source.Enabled
		if !status.LastUpdated.IsZero() && manager.now().Sub(status.LastUpdated) > maxSourceAge {
			status.State = "degraded"
		}
		statuses = append(statuses, status)
	}
	sort.Slice(statuses, func(left, right int) bool { return statuses[left].ID < statuses[right].ID })
	return statuses
}

func (manager *Manager) Sources() []Source {
	if manager == nil {
		return nil
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	result := make([]Source, 0, len(manager.sources))
	for _, data := range manager.sources {
		result = append(result, data.source)
	}
	sort.Slice(result, func(left, right int) bool {
		if result[left].ID == builtInID {
			return result[right].ID != builtInID
		}
		if result[right].ID == builtInID {
			return false
		}
		return result[left].ID < result[right].ID
	})
	return result
}

func (manager *Manager) Check(address netip.Addr) ([]string, []string) {
	if manager == nil || !address.IsValid() {
		return nil, nil
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	var ids, ranges []string
	for id, data := range manager.sources {
		if !data.source.Enabled {
			continue
		}
		for _, prefix := range data.prefixes {
			if prefix.Contains(address.Unmap()) {
				ids = append(ids, id)
				ranges = append(ranges, prefix.String())
				break
			}
		}
	}
	order := make([]int, len(ids))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool { return ids[order[i]] < ids[order[j]] })
	sortedIDs, sortedRanges := make([]string, len(order)), make([]string, len(order))
	for i, index := range order {
		sortedIDs[i], sortedRanges[i] = ids[index], ranges[index]
	}
	return sortedIDs, sortedRanges
}

func (manager *Manager) Contains(address netip.Addr) (string, bool) {
	if manager == nil || !address.IsValid() {
		return "", false
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	for id, data := range manager.sources {
		if !data.source.Enabled {
			continue
		}
		for _, prefix := range data.prefixes {
			if prefix.Contains(address.Unmap()) {
				return id, true
			}
		}
	}
	return "", false
}

func (manager *Manager) MatchDomain(host string) (string, bool) {
	if manager == nil {
		return "", false
	}
	value, wildcard, ok := normalizeDomain(host)
	if !ok || wildcard {
		return "", false
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	for id, data := range manager.sources {
		if !data.source.Enabled {
			continue
		}
		for _, rule := range data.domains {
			if strings.HasPrefix(rule, "*.") {
				suffix := strings.TrimPrefix(rule, "*")
				if strings.HasSuffix(value, suffix) && value != strings.TrimPrefix(rule, "*.") {
					return id, true
				}
			} else if value == rule {
				return id, true
			}
		}
	}
	return "", false
}

func (manager *Manager) Middleware(enabled bool, action, rejectMessage string, logBlocked bool, allowlisted func(context.Context) bool, warnf func(string, ...any)) func(http.Handler) http.Handler {
	return manager.MiddlewareFor(func() (bool, string, string, bool) {
		return enabled, action, rejectMessage, logBlocked
	}, allowlisted, warnf)
}

func (manager *Manager) MiddlewareFor(settings func() (bool, string, string, bool), allowlisted func(context.Context) bool, warnf func(string, ...any)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			enabled, action, rejectMessage, logBlocked := false, "reject", "", true
			if settings != nil {
				enabled, action, rejectMessage, logBlocked = settings()
			}
			if !enabled || allowlisted != nil && allowlisted(request.Context()) {
				next.ServeHTTP(writer, request)
				return
			}
			address := geoip.ClientAddress(request)
			if id, matched := manager.Contains(address); matched {
				manager.recordBlocked()
				if logBlocked && warnf != nil {
					warnf("blocklist_ip_blocked", "ip", address.String(), "path", request.URL.Path, "list", id)
				}
				block(writer, request, action, rejectMessage)
				return
			}
			if host, ok := requestDomainTarget(request); ok {
				if id, matched := manager.MatchDomain(host); matched {
					manager.recordBlocked()
					if logBlocked && warnf != nil {
						warnf("blocklist_domain_blocked", "domain", host, "path", request.URL.Path, "list", id)
					}
					block(writer, request, action, rejectMessage)
					return
				}
			}
			hosts, addresses := requestPayloadTargets(request)
			for _, address := range addresses {
				if address.IsValid() {
					if id, matched := manager.Contains(address); matched {
						manager.recordBlocked()
						if logBlocked && warnf != nil {
							warnf("blocklist_ip_blocked", "ip", address.String(), "path", request.URL.Path, "list", id)
						}
						block(writer, request, action, rejectMessage)
						return
					}
				}
			}
			for _, host := range hosts {
				if id, matched := manager.MatchDomain(host); matched {
					manager.recordBlocked()
					if logBlocked && warnf != nil {
						warnf("blocklist_domain_blocked", "domain", host, "path", request.URL.Path, "list", id)
					}
					block(writer, request, action, rejectMessage)
					return
				}
			}
			next.ServeHTTP(writer, request)
		})
	}
}

func (manager *Manager) recordBlocked() {
	if manager == nil {
		return
	}
	currentMinute := manager.now().UTC().Unix() / 60
	manager.mu.Lock()
	manager.blockedMinutes[currentMinute]++
	for minute := range manager.blockedMinutes {
		if minute < currentMinute-1439 {
			delete(manager.blockedMinutes, minute)
		}
	}
	manager.mu.Unlock()
}

func (manager *Manager) BlockedLast24Hours() int {
	if manager == nil {
		return 0
	}
	currentMinute := manager.now().UTC().Unix() / 60
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	total := 0
	for minute, count := range manager.blockedMinutes {
		if minute >= currentMinute-1439 && minute <= currentMinute {
			total += count
		}
	}
	return total
}

const maxInspectableRequestBytes = 1 << 20

func requestPayloadTargets(request *http.Request) ([]string, []netip.Addr) {
	if request == nil || request.Body == nil || request.ContentLength == 0 {
		return nil, nil
	}
	contentType := strings.ToLower(request.Header.Get("Content-Type"))
	if !strings.Contains(contentType, "application/json") && !strings.Contains(contentType, "application/x-www-form-urlencoded") && !strings.Contains(contentType, "text/") {
		return nil, nil
	}
	content, err := io.ReadAll(io.LimitReader(request.Body, maxInspectableRequestBytes+1))
	if err != nil || len(content) > maxInspectableRequestBytes {
		return nil, nil
	}
	request.Body = io.NopCloser(bytes.NewReader(content))
	var hosts []string
	var addresses []netip.Addr
	seenHosts := make(map[string]struct{})
	seenAddresses := make(map[netip.Addr]struct{})
	for _, candidate := range submittedIPPattern.FindAllString(string(content), -1) {
		candidate = strings.Trim(candidate, "[]")
		if address, err := netip.ParseAddr(candidate); err == nil {
			address = address.Unmap()
			if _, exists := seenAddresses[address]; !exists {
				seenAddresses[address] = struct{}{}
				addresses = append(addresses, address)
			}
		}
	}
	for _, candidate := range submittedDomainPattern.FindAllString(string(content), -1) {
		candidate = strings.TrimPrefix(candidate, "https://")
		candidate = strings.TrimPrefix(candidate, "http://")
		candidate = strings.TrimSuffix(candidate, ".")
		if host, _, ok := normalizeDomain(candidate); ok {
			if _, exists := seenHosts[host]; !exists {
				seenHosts[host] = struct{}{}
				hosts = append(hosts, host)
			}
		}
	}
	return hosts, addresses
}

func requestDomainTarget(request *http.Request) (string, bool) {
	for _, header := range []string{"Origin", "Referer"} {
		if raw := request.Header.Get(header); raw != "" {
			parsed, err := url.Parse(raw)
			if err == nil && parsed.Hostname() != "" {
				return parsed.Hostname(), true
			}
		}
	}
	return "", false
}

func block(writer http.ResponseWriter, request *http.Request, action, message string) {
	if action == "drop" {
		if hijacker, ok := writer.(http.Hijacker); ok {
			connection, _, err := hijacker.Hijack()
			if err == nil {
				_ = connection.Close()
			}
			return
		}
		panic(http.ErrAbortHandler)
	}
	if message == "" {
		message = "Forbidden"
	}
	writer.Header().Set("Cache-Control", "no-store")
	http.Error(writer, message, http.StatusForbidden)
}

func (manager *Manager) Close() error { return nil }
