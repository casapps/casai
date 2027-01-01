package server

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"
)

var activeOriginLearner struct {
	sync.RWMutex
	value *OriginLearner
}

type originObservedKey struct{}

func setOriginLearner(learner *OriginLearner) {
	activeOriginLearner.Lock()
	activeOriginLearner.value = learner
	activeOriginLearner.Unlock()
}

func currentOriginLearner() *OriginLearner {
	activeOriginLearner.RLock()
	defer activeOriginLearner.RUnlock()
	return activeOriginLearner.value
}

func originLearningSnapshot(ctx context.Context) ([]string, string, string) {
	learner := currentOriginLearner()
	if learner == nil {
		return nil, "", ""
	}
	origins, err := learner.Origins(ctx)
	if err != nil {
		return nil, "", ""
	}
	hosts := make([]string, 0, len(origins))
	learnedPort := ""
	for _, origin := range origins {
		hosts = append(hosts, origin.Host)
		if learnedPort == "" && origin.Scheme != "" {
			_, learnedPort, _ = normalizeURLHost(origin.Host)
		}
	}
	scheme, err := learner.LatestScheme(ctx)
	if err != nil {
		scheme = ""
	}
	return hosts, scheme, learnedPort
}

func observeTrustedOriginRequest(request *http.Request, resolver *urlResolver) {
	if request == nil || resolver == nil || request.Context().Value(originObservedKey{}) != nil || !resolver.trustedPeer(request.RemoteAddr) {
		return
	}
	*request = *request.WithContext(context.WithValue(request.Context(), originObservedKey{}, true))
	learner := currentOriginLearner()
	if learner == nil {
		return
	}
	host := ""
	for _, header := range []string{"X-Forwarded-Host", "X-Real-Host", "X-Original-Host"} {
		if candidate := firstHeaderValue(request.Header.Get(header)); candidate != "" {
			if normalized, _, ok := normalizeURLHost(candidate); ok && validInputHostname(normalized, resolver.mode) {
				host = candidate
				break
			}
		}
	}
	if host == "" {
		return
	}
	if _, port, ok := normalizeURLHost(host); ok && port == "" {
		if forwardedPort := validPort(firstHeaderValue(request.Header.Get("X-Forwarded-Port"))); forwardedPort != "" {
			host += ":" + forwardedPort
		} else if realPort := validPort(firstHeaderValue(request.Header.Get("X-Real-Port"))); realPort != "" {
			host += ":" + realPort
		}
	}
	scheme := ""
	if candidate := strings.ToLower(firstHeaderValue(request.Header.Get("X-Forwarded-Proto"))); candidate == "http" || candidate == "https" {
		scheme = candidate
	} else if strings.EqualFold(firstHeaderValue(request.Header.Get("X-Forwarded-Ssl")), "on") {
		scheme = "https"
	} else if candidate := strings.ToLower(firstHeaderValue(request.Header.Get("X-Url-Scheme"))); candidate == "http" || candidate == "https" {
		scheme = candidate
	} else if strings.EqualFold(firstHeaderValue(request.Header.Get("Front-End-Https")), "on") {
		scheme = "https"
	}
	changed, err := learner.Observe(request.Context(), true, host, scheme, time.Now().UTC())
	if err != nil || !changed {
		return
	}
	normalized, _, ok := normalizeURLHost(host)
	if !ok {
		return
	}
	activeURLResolver.Lock()
	if resolver := activeURLResolver.value; resolver != nil {
		updated := *resolver
		updated.ownHosts = make(map[string]struct{}, len(resolver.ownHosts)+1)
		for existing := range resolver.ownHosts {
			updated.ownHosts[existing] = struct{}{}
		}
		updated.ownHosts[normalized] = struct{}{}
		if scheme != "" {
			updated.learnedScheme = scheme
		}
		if _, port, ok := normalizeURLHost(host); ok && port != "" {
			updated.learnedPort = port
		}
		activeURLResolver.value = &updated
	}
	activeURLResolver.Unlock()
}

// GetBaseDomain returns the primary explicit domain or the learned base domain.
func GetBaseDomain() string {
	learner := currentOriginLearner()
	if learner == nil {
		return ""
	}
	value, err := learner.BaseDomain(context.Background())
	if err != nil {
		return ""
	}
	return value
}

// GetWildcardDomain returns the inferred wildcard domain, when one exists.
func GetWildcardDomain() string {
	learner := currentOriginLearner()
	if learner == nil {
		return ""
	}
	value, err := learner.WildcardDomain(context.Background())
	if err != nil {
		return ""
	}
	return value
}
