package server

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/casapps/casai/src/server/database"
	"golang.org/x/net/publicsuffix"
)

type learnedOriginStore interface {
	SaveLearnedOrigin(context.Context, string, string, time.Time) (bool, error)
	ListLearnedOrigins(context.Context) ([]database.LearnedOrigin, error)
	LatestLearnedOriginScheme(context.Context) (string, error)
	PruneLearnedOrigins(context.Context, time.Time) error
}

type originSample struct {
	seen []time.Time
}

type OriginLearner struct {
	mu        sync.Mutex
	store     learnedOriginStore
	explicit  []string
	threshold int
	window    time.Duration
	enabled   bool
	samples   map[string]originSample
}

func NewOriginLearner(store learnedOriginStore, explicit []string, threshold int, window time.Duration) (*OriginLearner, error) {
	if store == nil || threshold < 1 || window < time.Minute || window > 24*time.Hour {
		return nil, errors.New("URL learning store, threshold, and window are invalid")
	}
	cleaned := make([]string, 0, len(explicit))
	for _, entry := range explicit {
		if host, ok := normalizeLearnedDomainEntry(entry); ok {
			cleaned = append(cleaned, host)
		}
	}
	return &OriginLearner{store: store, explicit: preserveUniqueStrings(cleaned), threshold: threshold, window: window, enabled: true, samples: make(map[string]originSample)}, nil
}

func (learner *OriginLearner) SetEnabled(enabled bool) {
	learner.mu.Lock()
	learner.enabled = enabled
	if !enabled {
		learner.samples = make(map[string]originSample)
	}
	learner.mu.Unlock()
}

func (learner *OriginLearner) Observe(ctx context.Context, trustedProxy bool, host, scheme string, now time.Time) (bool, error) {
	if !trustedProxy {
		return false, nil
	}
	canonical, ok := normalizeLearnedHost(host)
	if !ok || scheme != "" && scheme != "http" && scheme != "https" {
		return false, errors.New("trusted proxy origin is invalid")
	}
	baseHost := hostnameWithoutPort(canonical)
	if len(learner.explicit) > 1 {
		return false, nil
	}
	if len(learner.explicit) == 1 && !isStrictSubdomain(baseHost, learner.explicit[0]) {
		return false, nil
	}
	learner.mu.Lock()
	if !learner.enabled {
		learner.mu.Unlock()
		return false, nil
	}
	sample := learner.samples[canonical]
	cutoff := now.Add(-learner.window)
	kept := sample.seen[:0]
	for _, instant := range sample.seen {
		if !instant.Before(cutoff) && !instant.After(now) {
			kept = append(kept, instant)
		}
	}
	kept = append(kept, now)
	sample.seen = kept
	learner.samples[canonical] = sample
	qualified := len(kept) >= learner.threshold
	if qualified && len(kept) > learner.threshold {
		sample.seen = append([]time.Time(nil), kept[len(kept)-learner.threshold:]...)
		learner.samples[canonical] = sample
	}
	learner.mu.Unlock()
	if !qualified {
		return false, nil
	}
	return learner.store.SaveLearnedOrigin(ctx, canonical, scheme, now)
}

func (learner *OriginLearner) Origins(ctx context.Context) ([]database.LearnedOrigin, error) {
	origins, err := learner.store.ListLearnedOrigins(ctx)
	if err != nil {
		return nil, err
	}
	return origins, nil
}

func (learner *OriginLearner) LatestScheme(ctx context.Context) (string, error) {
	return learner.store.LatestLearnedOriginScheme(ctx)
}

func (learner *OriginLearner) Prune(ctx context.Context, now time.Time) error {
	return learner.store.PruneLearnedOrigins(ctx, now)
}

func (learner *OriginLearner) BaseDomain(ctx context.Context) (string, error) {
	if len(learner.explicit) > 0 {
		return learner.explicit[0], nil
	}
	origins, err := learner.Origins(ctx)
	if err != nil || len(origins) == 0 {
		return "", err
	}
	for _, origin := range origins {
		host := hostnameWithoutPort(origin.Host)
		base, baseErr := publicsuffix.EffectiveTLDPlusOne(host)
		if baseErr == nil && host == base {
			return base, nil
		}
	}
	return publicsuffix.EffectiveTLDPlusOne(hostnameWithoutPort(origins[0].Host))
}

func (learner *OriginLearner) WildcardDomain(ctx context.Context) (string, error) {
	domains := append([]string(nil), learner.explicit...)
	if len(domains) <= 1 {
		origins, err := learner.Origins(ctx)
		if err != nil {
			return "", err
		}
		for _, origin := range origins {
			domains = append(domains, hostnameWithoutPort(origin.Host))
		}
	}
	if len(domains) < 2 {
		return "", nil
	}
	base, err := publicsuffix.EffectiveTLDPlusOne(domains[0])
	if err != nil {
		return "", nil
	}
	strict := false
	seen := make(map[string]struct{}, len(domains))
	for _, domain := range domains {
		host, ok := normalizeLearnedDomainEntry(domain)
		if !ok {
			return "", nil
		}
		etld, etldErr := publicsuffix.EffectiveTLDPlusOne(host)
		if etldErr != nil || etld != base {
			return "", nil
		}
		seen[host] = struct{}{}
		if host != base && strings.HasSuffix(host, "."+base) {
			strict = true
		}
	}
	if len(seen) < 2 || !strict {
		return "", nil
	}
	return "*." + base, nil
}

func normalizeLearnedHost(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "/\\?#@\r\n\t") {
		return "", false
	}
	parsed, err := url.Parse("//" + raw)
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return "", false
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "" || net.ParseIP(host) != nil || strings.HasSuffix(host, ".") || len(host) > 253 {
		return "", false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		for _, character := range label {
			valid := character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '-'
			if !valid {
				return "", false
			}
		}
	}
	port := parsed.Port()
	if port != "" {
		if parsed.Scheme == "" {
			if port == "80" || port == "443" {
				port = ""
			}
		}
		if port != "" {
			return host + ":" + port, true
		}
	}
	return host, true
}

func normalizeLearnedDomainEntry(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(raw), "http://") || strings.HasPrefix(strings.ToLower(raw), "https://") {
		parsed, err := url.Parse(raw)
		if err != nil || parsed.User != nil {
			return "", false
		}
		raw = parsed.Hostname()
	} else {
		if index := strings.IndexAny(raw, "/?#"); index >= 0 {
			raw = raw[:index]
		}
	}
	parsed, err := url.Parse("//" + raw)
	if err != nil || parsed.User != nil || parsed.Hostname() == "" {
		return "", false
	}
	raw = strings.TrimSuffix(parsed.Hostname(), ".")
	return normalizeLearnedHost(raw)
}

func hostnameWithoutPort(host string) string {
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		return strings.Trim(parsed, "[]")
	}
	return strings.Trim(host, "[]")
}

func isStrictSubdomain(host, base string) bool {
	return host != base && strings.HasSuffix(host, "."+base)
}

func preserveUniqueStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	unique := make([]string, 0, len(values))
	for _, value := range values {
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		unique = append(unique, value)
	}
	return unique
}
