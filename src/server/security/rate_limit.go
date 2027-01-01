package security

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/casapps/casai/src/server/api"
	"github.com/casapps/casai/src/server/auth"
	servercache "github.com/casapps/casai/src/server/cache"
	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/geoip"
	servermetrics "github.com/casapps/casai/src/server/metrics"
)

type Limits struct {
	ReadRequests       int
	ReadWindow         time.Duration
	WriteRequests      int
	WriteWindow        time.Duration
	HealthRequests     int
	HealthWindow       time.Duration
	StrictRequests     int
	StrictWindow       time.Duration
	FileUploadRequests int
	FileUploadWindow   time.Duration
	GlobalBurst        int
	AuthFailureLimit   int
	AuthFailureWindow  time.Duration
	AuthPrefixLimit    int
	AuthGlobalLimit    int
	IPBlockDuration    time.Duration
	IPBlockEnabled     bool
	IPBlockEscalation  bool
	IPBlockMaxDuration time.Duration
}

type SecurityAlertFunc func(context.Context, string, string, string)

func DefaultLimits() Limits {
	return Limits{
		ReadRequests: 120, ReadWindow: time.Minute,
		WriteRequests: 10, WriteWindow: time.Minute,
		HealthRequests: 120, HealthWindow: time.Minute,
		StrictRequests: 10, StrictWindow: 15 * time.Minute,
		FileUploadRequests: 10, FileUploadWindow: time.Hour,
		GlobalBurst: 240, AuthFailureLimit: 5, AuthFailureWindow: 15 * time.Minute,
		AuthPrefixLimit: 20, AuthGlobalLimit: 1000, IPBlockDuration: time.Hour,
		IPBlockEnabled: true, IPBlockEscalation: true, IPBlockMaxDuration: 7 * 24 * time.Hour,
	}
}

type bearerAuthenticator interface {
	AuthenticateBearer(string) (auth.Actor, error)
}

type memoryWindow struct {
	Count, Previous int64
	Started         time.Time
	Updated         time.Time
}

type RateLimiter struct {
	store         *database.Store
	cache         servercache.Store
	counter       servercache.CounterStore
	now           func() time.Time
	mu            sync.Mutex
	warnMu        sync.Mutex
	warnedBackend bool
	counts        map[string]memoryWindow
	loaded        map[string]bool
	apiAbuseMu    sync.Mutex
	apiThrottled  map[string]time.Time
	metrics       *servermetrics.Metrics
	securityAlert SecurityAlertFunc
}

func NewRateLimiter(store *database.Store, caches ...servercache.Store) *RateLimiter {
	limiter := &RateLimiter{store: store, now: time.Now, counts: make(map[string]memoryWindow), loaded: make(map[string]bool), apiThrottled: make(map[string]time.Time)}
	if len(caches) > 0 && caches[0] != nil {
		limiter.cache = caches[0]
		limiter.counter, _ = caches[0].(servercache.CounterStore)
	}
	return limiter
}

func (limiter *RateLimiter) SetMetrics(metrics *servermetrics.Metrics) {
	if limiter != nil {
		limiter.metrics = metrics
	}
}

func (limiter *RateLimiter) SetSecurityAlert(alert SecurityAlertFunc) {
	if limiter != nil {
		limiter.securityAlert = alert
	}
}

func (limiter *RateLimiter) SetCache(cache servercache.Store) {
	if limiter == nil {
		return
	}
	limiter.cache = cache
	limiter.counter, _ = cache.(servercache.CounterStore)
}

func (limiter *RateLimiter) Middleware(authenticator bearerAuthenticator, limits func() Limits, isAllowlisted func(context.Context) bool, warnf func(string, ...any)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			if isAllowlisted != nil && isAllowlisted(request.Context()) {
				next.ServeHTTP(writer, request)
				return
			}
			current := DefaultLimits()
			if limits != nil {
				current = normalizeLimits(limits())
			}
			identity := "ip:" + geoip.ClientAddress(request).String()
			clientIP := geoip.ClientAddress(request)
			if identity == "ip:invalid IP" {
				identity = "ip:unknown"
			}
			if blocked, err := limiter.store.IsIPBlocked(request.Context(), clientIP, limiter.now()); err != nil {
				limiter.warnBackend(warnf, err)
			} else if blocked {
				_ = api.WriteError(writer, http.StatusForbidden, "IP_BLOCKED", "Access from this IP address is temporarily blocked", nil)
				return
			}
			owner := ""
			var actor auth.Actor
			authenticated := false
			if authenticator != nil {
				if resolved, err := authenticator.AuthenticateBearer(request.Header.Get("Authorization")); err == nil {
					actor = resolved
					authenticated = true
					identity = actorRateKey(actor)
					owner = actor.OwnerID
				}
			}
			class, maximum, window := rateClass(request, current, owner)
			metricLimit := "per_ip"
			if owner != "" {
				metricLimit = "per_user"
			} else if class != "read" && class != "health" {
				metricLimit = "per_endpoint"
			}
			metricBlocked := false
			defer func() {
				if limiter.metrics != nil {
					limiter.metrics.RecordRateLimit(metricLimit, metricBlocked)
				}
			}()
			flooded, floodClass := false, ""
			if clientIP.IsValid() {
				flooded, floodClass = limiter.requestFlood(request.Context(), clientIP, class, maximum, window, current)
			}
			if authenticated {
				credential, parseErr := auth.ParseBearer(request.Header.Get("Authorization"))
				if parseErr == nil {
					digest := sha256.Sum256([]byte(credential.Raw))
					tokenHash := hex.EncodeToString(digest[:])
					throttleKey := "abuse:token:" + tokenHash
					if retry, err := limiter.apiThrottleRemaining(request.Context(), throttleKey); err != nil {
						limiter.warnBackend(warnf, err)
					} else if retry > 0 {
						metricBlocked = true
						writeRateLimited(writer, retry)
						return
					}
					className := abuseClassName(class)
					threshold := abuseClassThreshold(className, maximum, window, current)
					count, _, err := limiter.consume(request.Context(), throttleKey+":"+className, threshold, time.Minute)
					if err != nil {
						limiter.warnBackend(warnf, err)
					} else if count > int64(threshold) {
						if err := limiter.setAPIThrottle(request.Context(), throttleKey, limiter.now().Add(15*time.Minute)); err != nil {
							limiter.warnBackend(warnf, err)
						}
						if limiter.store != nil {
							logged, logErr := limiter.store.RecordAPIAbuse(request.Context(), tokenHash, clientIP.String(), limiter.now())
							if logErr != nil {
								limiter.warnBackend(warnf, logErr)
							} else if logged {
								if warnf != nil {
									warnf("abuse.api_abuse", "client_ip", clientIP.String())
								}
								if limiter.securityAlert != nil {
									limiter.securityAlert(request.Context(), "API abuse", clientIP.String(), "An API token exceeded its abuse threshold and was throttled for 15 minutes.")
								}
							}
						}
						writeRateLimited(writer, 15*60)
						metricBlocked = true
						return
					}
				}
			}
			if flooded {
				metricBlocked = true
				logged, logErr := limiter.store.RecordRequestFlood(request.Context(), clientIP.Unmap().String(), limiter.now())
				if logErr != nil {
					limiter.warnBackend(warnf, logErr)
				} else if logged && limiter.securityAlert != nil {
					limiter.securityAlert(request.Context(), "Request flood", clientIP.Unmap().String(), "A request flood exceeded the fixed abuse threshold for the "+floodClass+" request class.")
				}
				if current.IPBlockEnabled {
					offenses, offenseErr := limiter.store.NextIPBlockOffense(request.Context(), clientIP.Unmap().String(), limiter.now())
					if offenseErr != nil {
						limiter.warnBackend(warnf, offenseErr)
					}
					duration := escalatedIPBlockDuration(current.IPBlockDuration, current.IPBlockMaxDuration, offenses, current.IPBlockEscalation)
					if err := limiter.store.AddTemporaryIPBlock(request.Context(), clientIP, "request flood: "+floodClass, limiter.now(), duration); err != nil {
						limiter.warnBackend(warnf, err)
					}
					_ = api.WriteError(writer, http.StatusForbidden, "IP_BLOCKED", "Access from this IP address is temporarily blocked", nil)
					return
				}
			}
			counterIdentity := identity
			if class == "strict" && owner != "" {
				counterIdentity = "owner:" + owner
			}
			if class == "upload" {
				counterIdentity = identity + ":upload:" + geoip.ClientAddress(request).String()
			}
			globalCount, globalRetry, err := limiter.consume(request.Context(), identity+":global", current.GlobalBurst, time.Minute)
			if err != nil {
				limiter.warnBackend(warnf, err)
			}
			if globalCount > int64(current.GlobalBurst) {
				metricLimit = "global"
				metricBlocked = true
				writeRateLimited(writer, globalRetry)
				return
			}
			if count, retry, err := limiter.consume(request.Context(), counterIdentity+":"+class, maximum, window); count > int64(maximum) {
				metricBlocked = true
				writeRateLimited(writer, retry)
				return
			} else if err != nil && warnf != nil {
				limiter.warnBackend(warnf, err)
			}
			next.ServeHTTP(writer, request)
		})
	}
}

func escalatedIPBlockDuration(first, maximum time.Duration, offenses int64, escalation bool) time.Duration {
	if first <= 0 {
		return time.Hour
	}
	if maximum < first {
		maximum = first
	}
	if !escalation || offenses <= 1 {
		return first
	}
	duration := first
	for count := int64(1); count < offenses && duration < maximum; count++ {
		if duration > maximum/2 {
			duration = maximum
		} else {
			duration *= 2
		}
	}
	return duration
}

func (limiter *RateLimiter) requestFlood(ctx context.Context, ip netip.Addr, class string, maximum int, window time.Duration, limits Limits) (bool, string) {
	if limiter == nil || limiter.store == nil || !ip.IsValid() {
		return false, ""
	}
	address := ip.Unmap().String()
	class = abuseClassName(class)
	classThreshold := abuseClassThreshold(class, maximum, window, limits)
	classCount, _, classErr := limiter.consume(ctx, "abuse:ip:"+address+":"+class, classThreshold, time.Minute)
	totalThreshold := limits.GlobalBurst * 10
	if totalThreshold < 1 {
		totalThreshold = 1
	}
	totalCount, _, totalErr := limiter.consume(ctx, "abuse:ip:"+address+":total", totalThreshold, time.Minute)
	if classErr == nil && classCount > int64(classThreshold) {
		return true, class
	}
	if totalErr == nil && totalCount > int64(totalThreshold) {
		return true, "total"
	}
	return false, ""
}

func abuseClassName(class string) string {
	if class == "strict" || class == "upload" {
		return "write"
	}
	return class
}

func abuseClassThreshold(class string, maximum int, window time.Duration, limits Limits) int {
	switch class {
	case "read":
		maximum, window = limits.ReadRequests, limits.ReadWindow
	case "write":
		maximum, window = limits.WriteRequests, limits.WriteWindow
	case "health":
		maximum, window = limits.HealthRequests, limits.HealthWindow
	}
	if maximum < 1 {
		maximum = 1
	}
	if window <= 0 {
		window = time.Minute
	}
	threshold := int(math.Ceil(float64(maximum)*float64(time.Minute)/float64(window)) * 10)
	if threshold < 1 {
		return 1
	}
	return threshold
}

func (limiter *RateLimiter) apiThrottleRemaining(ctx context.Context, key string) (int, error) {
	now := limiter.now()
	if limiter.store != nil {
		count, _, started, err := limiter.store.RateLimitValue(ctx, key)
		if err != nil {
			return 0, err
		}
		if count > 0 {
			remaining := time.Unix(started, 0).Add(15 * time.Minute).Sub(now)
			if remaining > 0 {
				return int(math.Ceil(remaining.Seconds())), nil
			}
		}
	}
	limiter.apiAbuseMu.Lock()
	defer limiter.apiAbuseMu.Unlock()
	until := limiter.apiThrottled[key]
	if remaining := until.Sub(now); remaining > 0 {
		return int(math.Ceil(remaining.Seconds())), nil
	}
	delete(limiter.apiThrottled, key)
	return 0, nil
}

func (limiter *RateLimiter) setAPIThrottle(ctx context.Context, key string, until time.Time) error {
	if limiter.store != nil {
		if err := limiter.store.SetRateLimitValue(ctx, key, 1, limiter.now()); err != nil {
			limiter.apiAbuseMu.Lock()
			limiter.apiThrottled[key] = until
			limiter.apiAbuseMu.Unlock()
			return err
		}
		return nil
	}
	limiter.apiAbuseMu.Lock()
	limiter.apiThrottled[key] = until
	limiter.apiAbuseMu.Unlock()
	return nil
}

func actorRateKey(actor auth.Actor) string {
	if actor.TokenID != "" {
		return "key:" + actor.TokenID
	}
	if actor.Kind == auth.KindOperator {
		return "key:operator"
	}
	return "key:" + string(actor.Kind) + ":" + actor.Subject
}

func rateClass(request *http.Request, limits Limits, owner string) (string, int, time.Duration) {
	path := strings.ToLower(request.URL.Path)
	if strings.HasSuffix(path, "/healthz") || path == "/healthz" {
		return "health", limits.HealthRequests, limits.HealthWindow
	}
	if strings.Contains(strings.ToLower(request.Header.Get("Content-Type")), "multipart/form-data") || strings.Contains(path, "/upload") {
		return "upload", limits.FileUploadRequests, limits.FileUploadWindow
	}
	if strings.Contains(path, "/token") && (request.Method == http.MethodPost || request.Method == http.MethodPut || request.Method == http.MethodPatch || request.Method == http.MethodDelete) {
		return "strict", limits.StrictRequests, limits.StrictWindow
	}
	if request.Method == http.MethodGet || request.Method == http.MethodHead {
		return "read", limits.ReadRequests, limits.ReadWindow
	}
	return "write", limits.WriteRequests, limits.WriteWindow
}

func (limiter *RateLimiter) consume(ctx context.Context, key string, maximum int, window time.Duration) (int64, int, error) {
	if limiter == nil {
		return 0, 1, errors.New("rate limiter is unavailable")
	}
	if maximum < 1 {
		maximum = 1
	}
	if window <= 0 {
		window = time.Minute
	}
	now := limiter.now().UTC()
	limiter.loadCounter(ctx, key)
	localCount, localPrevious, localStarted := limiter.consumeMemory(key, window, now)
	localEffective := weightedCount(localCount, localPrevious, now.Sub(localStarted), window)
	cacheEffective := float64(0)
	var cacheErr error
	if limiter.cache != nil && limiter.counter != nil {
		cacheEffective, cacheErr = limiter.consumeCache(ctx, key, window, now)
	}
	effective := localEffective
	if cacheErr == nil && limiter.cache != nil && limiter.counter != nil && !cacheUsingFallback(limiter.cache) {
		effective = cacheEffective
	}
	retry := int(math.Ceil(window.Seconds() - float64(now.Unix()%int64(window/time.Second))))
	if retry < 1 {
		retry = 1
	}
	fallbackErr := cacheErr
	if effective <= float64(maximum) {
		return int64(math.Ceil(effective)), retry, fallbackErr
	}
	return int64(math.Ceil(effective)), retry, fallbackErr
}

func cacheUsingFallback(store servercache.Store) bool {
	fallback, ok := store.(interface{ UsingFallback() bool })
	return ok && fallback.UsingFallback()
}

func (limiter *RateLimiter) loadCounter(ctx context.Context, key string) {
	if limiter == nil {
		return
	}
	limiter.mu.Lock()
	if limiter.loaded[key] {
		limiter.mu.Unlock()
		return
	}
	limiter.loaded[key] = true
	limiter.mu.Unlock()
	if limiter.store == nil {
		return
	}
	count, previous, started, err := limiter.store.RateLimitValue(ctx, key)
	if err != nil || started == 0 {
		return
	}
	limiter.mu.Lock()
	if _, exists := limiter.counts[key]; !exists {
		entry := memoryWindow{Count: count, Previous: previous, Started: time.Unix(started, 0).UTC(), Updated: limiter.now().UTC()}
		limiter.counts[key] = entry
	}
	limiter.mu.Unlock()
}

func (limiter *RateLimiter) Flush(ctx context.Context) error {
	if limiter == nil || limiter.store == nil {
		return nil
	}
	limiter.mu.Lock()
	counters := make([]database.RateLimitCounter, 0, len(limiter.counts))
	for key, value := range limiter.counts {
		if value.Started.IsZero() {
			continue
		}
		counters = append(counters, database.RateLimitCounter{Key: key, Count: value.Count, Previous: value.Previous, Started: value.Started.Unix(), Updated: value.Updated.Unix()})
	}
	limiter.mu.Unlock()
	return limiter.store.FlushRateLimitCounters(ctx, counters)
}

func weightedCount(count, previous int64, elapsed, window time.Duration) float64 {
	if window <= 0 {
		return float64(count)
	}
	weight := 1 - float64(elapsed)/float64(window)
	if weight < 0 {
		weight = 0
	}
	return float64(count) + float64(previous)*weight
}

func (limiter *RateLimiter) consumeCache(ctx context.Context, key string, window time.Duration, now time.Time) (float64, error) {
	seconds := int64(window / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	started := now.Unix() / seconds * seconds
	currentKey := key + ":window:" + fmt.Sprint(started)
	count, err := limiter.counter.Increment(ctx, currentKey, 2*window)
	if err != nil {
		return 0, err
	}
	previous := int64(0)
	previousKey := key + ":window:" + fmt.Sprint(started-seconds)
	value, err := limiter.cache.Get(ctx, previousKey)
	if err == nil {
		previous, err = strconv.ParseInt(string(value), 10, 64)
		if err != nil {
			return 0, errors.New("cached rate counter is malformed")
		}
	} else if !errors.Is(err, servercache.ErrMiss) {
		return 0, err
	}
	return weightedCount(count, previous, time.Duration(now.Unix()-started)*time.Second, window), nil
}

func (limiter *RateLimiter) warnBackend(warnf func(string, ...any), err error) {
	if limiter == nil || warnf == nil || err == nil {
		return
	}
	limiter.warnMu.Lock()
	if limiter.warnedBackend {
		limiter.warnMu.Unlock()
		return
	}
	limiter.warnedBackend = true
	limiter.warnMu.Unlock()
	warnf("rate_limit_counter_fallback", "error", err.Error())
}

func (limiter *RateLimiter) AuthenticationAttempt(request *http.Request, failed bool, limits Limits) (bool, int) {
	return limiter.authenticationAttempt(request, failed, limits, "")
}

func (limiter *RateLimiter) AuthenticationAttemptWithPrefixHash(request *http.Request, failed bool, limits Limits, prefixHash string) (bool, int) {
	if len(prefixHash) != 8 {
		prefixHash = ""
	} else if _, err := hex.DecodeString(prefixHash); err != nil {
		prefixHash = ""
	}
	return limiter.authenticationAttempt(request, failed, limits, prefixHash)
}

func (limiter *RateLimiter) authenticationAttempt(request *http.Request, failed bool, limits Limits, prefixHash string) (bool, int) {
	if limiter == nil || request == nil || geoip.IsAllowlisted(request.Context()) {
		return false, 0
	}
	limits = normalizeLimits(limits)
	ip := geoip.ClientAddress(request).String()
	if ip == "invalid IP" {
		ip = "unknown"
	}
	ipKey := "auth:ip:" + ip
	if !failed {
		return limiter.exceeded(request.Context(), ipKey, limits.AuthFailureLimit, limits.AuthFailureWindow)
	}
	count, retry, err := limiter.consume(request.Context(), ipKey, limits.AuthFailureLimit, limits.AuthFailureWindow)
	if count >= int64(limits.AuthFailureLimit) {
		return true, retry
	}
	if err != nil {
		return false, retry
	}
	if prefixHash != "" {
		if prefixCount, prefixRetry, _ := limiter.consume(request.Context(), "auth:prefix:"+prefixHash, limits.AuthPrefixLimit, limits.AuthFailureWindow); prefixCount > int64(limits.AuthPrefixLimit) {
			return true, prefixRetry
		}
	} else if credential, credentialErr := auth.ParseBearer(request.Header.Get("Authorization")); credentialErr == nil {
		if _, _, parseErr := auth.ParseToken(credential.Raw); parseErr == nil && len(credential.Raw) >= 8 {
			prefix := credential.Raw[:8]
			known, lookupErr := limiter.store.HasStoredTokenPrefix(request.Context(), prefix)
			if lookupErr != nil {
				limiter.warnBackend(nil, lookupErr)
			} else if known {
				digest := sha256.Sum256([]byte(prefix))
				key := "auth:prefix:" + hex.EncodeToString(digest[:])[:8]
				if prefixCount, prefixRetry, _ := limiter.consume(request.Context(), key, limits.AuthPrefixLimit, limits.AuthFailureWindow); prefixCount > int64(limits.AuthPrefixLimit) {
					return true, prefixRetry
				}
			}
		}
	}
	globalCount, globalRetry, _ := limiter.consume(request.Context(), "auth:global", limits.AuthGlobalLimit, limits.AuthFailureWindow)
	if globalCount > int64(limits.AuthGlobalLimit) {
		return true, globalRetry
	}
	return false, retry
}

func (limiter *RateLimiter) exceeded(ctx context.Context, key string, maximum int, window time.Duration) (bool, int) {
	var count, previous int64
	var started time.Time
	var err error
	if limiter.store != nil {
		var unixStart int64
		count, previous, unixStart, err = limiter.store.RateLimitValue(ctx, key)
		started = time.Unix(unixStart, 0).UTC()
	}
	if err != nil || limiter.store == nil {
		limiter.mu.Lock()
		entry := limiter.counts[key]
		limiter.mu.Unlock()
		count, previous, started = entry.Count, entry.Previous, entry.Started
	}
	if started.IsZero() {
		return false, int(math.Ceil(window.Seconds()))
	}
	elapsed := limiter.now().Sub(started)
	weight := 1 - float64(elapsed)/float64(window)
	if weight < 0 {
		weight = 0
	}
	effective := float64(count) + float64(previous)*weight
	retry := int(math.Ceil(window.Seconds() - elapsed.Seconds()))
	if retry < 1 {
		retry = 1
	}
	return effective >= float64(maximum), retry
}

func (limiter *RateLimiter) consumeMemory(key string, window time.Duration, now time.Time) (int64, int64, time.Time) {
	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	entry := limiter.counts[key]
	if entry.Started.IsZero() || now.Sub(entry.Started) >= window || now.Before(entry.Started) {
		previous := entry.Count
		if !entry.Started.IsZero() && now.Sub(entry.Started) >= window*2 {
			previous = 0
		}
		entry = memoryWindow{Count: 1, Previous: previous, Started: now}
	} else {
		entry.Count++
	}
	entry.Updated = now
	limiter.counts[key] = entry
	if len(limiter.counts) > 100000 {
		cutoff := now.Add(-24 * time.Hour)
		for candidate, value := range limiter.counts {
			if value.Updated.Before(cutoff) {
				delete(limiter.counts, candidate)
			}
		}
	}
	return entry.Count, entry.Previous, entry.Started
}

func normalizeLimits(limits Limits) Limits {
	defaults := DefaultLimits()
	if limits.ReadRequests < 1 {
		limits.ReadRequests = defaults.ReadRequests
	}
	if limits.ReadWindow <= 0 {
		limits.ReadWindow = defaults.ReadWindow
	}
	if limits.WriteRequests < 1 {
		limits.WriteRequests = defaults.WriteRequests
	}
	if limits.WriteWindow <= 0 {
		limits.WriteWindow = defaults.WriteWindow
	}
	if limits.HealthRequests < 1 {
		limits.HealthRequests = defaults.HealthRequests
	}
	if limits.HealthWindow <= 0 {
		limits.HealthWindow = defaults.HealthWindow
	}
	if limits.StrictRequests < 1 {
		limits.StrictRequests = defaults.StrictRequests
	}
	if limits.StrictWindow <= 0 {
		limits.StrictWindow = defaults.StrictWindow
	}
	if limits.FileUploadRequests < 1 {
		limits.FileUploadRequests = defaults.FileUploadRequests
	}
	if limits.FileUploadWindow <= 0 {
		limits.FileUploadWindow = defaults.FileUploadWindow
	}
	if limits.GlobalBurst < 1 {
		limits.GlobalBurst = defaults.GlobalBurst
	}
	if limits.AuthFailureLimit < 1 {
		limits.AuthFailureLimit = defaults.AuthFailureLimit
	}
	if limits.AuthFailureWindow <= 0 {
		limits.AuthFailureWindow = defaults.AuthFailureWindow
	}
	if limits.AuthPrefixLimit < 1 {
		limits.AuthPrefixLimit = defaults.AuthPrefixLimit
	}
	if limits.AuthGlobalLimit < 1 {
		limits.AuthGlobalLimit = defaults.AuthGlobalLimit
	}
	if limits.IPBlockDuration <= 0 {
		limits.IPBlockDuration = defaults.IPBlockDuration
	}
	if limits.IPBlockMaxDuration <= 0 {
		limits.IPBlockMaxDuration = 7 * 24 * time.Hour
	}
	if limits.IPBlockMaxDuration < limits.IPBlockDuration {
		limits.IPBlockMaxDuration = limits.IPBlockDuration
	}
	return limits
}

func writeRateLimited(writer http.ResponseWriter, retry int) {
	if retry < 1 {
		retry = 1
	}
	writer.Header().Set("Retry-After", fmt.Sprint(retry))
	_ = api.WriteError(writer, http.StatusTooManyRequests, "RATE_LIMITED", "Too many requests", nil)
}
