package cache

import (
	"container/list"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

var ErrMiss = errors.New("cache entry not found")

const defaultMaxMemoryEntries = 10000

type Store interface {
	Get(context.Context, string) ([]byte, error)
	Set(context.Context, string, []byte, time.Duration) error
	Delete(context.Context, string) error
	Ping(context.Context) error
	Close() error
}

type CounterStore interface {
	Increment(context.Context, string, time.Duration) (int64, error)
}

type Resettable interface {
	Reset(context.Context) error
}

type Config struct {
	Type, URL, Host, Username, Password, Prefix string
	Port, Database, PoolSize, MinIdle           int
	Timeout, TTL                                time.Duration
	TLS, TLSSkipVerify                          bool
	TLSMode                                     string
	TLSCA, TLSCert, TLSKey                      string
	MaxMemoryEntries                            int
}

func Open(ctx context.Context, cfg Config) (Store, error) {
	if cfg.TTL <= 0 {
		cfg.TTL = time.Hour
	}
	if cfg.Prefix != "" && strings.ContainsAny(cfg.Prefix, " \t\r\n") {
		return nil, errors.New("cache prefix contains whitespace")
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Type)) {
	case "", "memory":
		return NewMemory(cfg.Prefix, cfg.MaxMemoryEntries, cfg.TTL), nil
	case "none":
		return noStore{}, nil
	case "valkey", "redis":
		client, err := newRedisClient(cfg)
		if err != nil {
			return nil, err
		}
		return &redisStore{client: client, prefix: cfg.Prefix, ttl: cfg.TTL}, nil
	default:
		return nil, fmt.Errorf("unsupported cache type %q", cfg.Type)
	}
}

type memoryEntry struct {
	key       string
	value     []byte
	expiresAt time.Time
}

type Memory struct {
	mu         sync.Mutex
	prefix     string
	max        int
	defaultTTL time.Duration
	entries    map[string]*list.Element
	lru        *list.List
	evictions  uint64
}

func NewMemory(prefix string, maximum int, ttl time.Duration) *Memory {
	if maximum <= 0 {
		maximum = defaultMaxMemoryEntries
	}
	if ttl <= 0 {
		ttl = time.Hour
	}
	return &Memory{prefix: prefix, max: maximum, defaultTTL: ttl, entries: make(map[string]*list.Element), lru: list.New()}
}

func (store *Memory) Get(ctx context.Context, key string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	element, ok := store.entries[store.prefixed(key)]
	if !ok {
		return nil, ErrMiss
	}
	entry := element.Value.(*memoryEntry)
	if !entry.expiresAt.IsZero() && !time.Now().Before(entry.expiresAt) {
		store.remove(element)
		return nil, ErrMiss
	}
	store.lru.MoveToFront(element)
	return append([]byte(nil), entry.value...), nil
}

func (store *Memory) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ttl <= 0 {
		ttl = store.defaultTTL
	}
	prefixed := store.prefixed(key)
	store.mu.Lock()
	defer store.mu.Unlock()
	store.removeExpired(time.Now())
	if element, ok := store.entries[prefixed]; ok {
		entry := element.Value.(*memoryEntry)
		entry.value = append(entry.value[:0], value...)
		entry.expiresAt = time.Now().Add(ttl)
		store.lru.MoveToFront(element)
		return nil
	}
	entry := &memoryEntry{key: prefixed, value: append([]byte(nil), value...), expiresAt: time.Now().Add(ttl)}
	store.entries[prefixed] = store.lru.PushFront(entry)
	for store.lru.Len() > store.max {
		store.evictions++
		store.remove(store.lru.Back())
	}
	return nil
}

func (store *Memory) Stats() (items, bytes int64) {
	store.mu.Lock()
	defer store.mu.Unlock()
	items = int64(len(store.entries))
	for _, element := range store.entries {
		entry := element.Value.(*memoryEntry)
		bytes += int64(len(entry.key) + len(entry.value))
	}
	return items, bytes
}

func (store *Memory) Evictions() uint64 {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.evictions
}

func (store *Memory) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if element, ok := store.entries[store.prefixed(key)]; ok {
		store.remove(element)
	}
	return nil
}

func (store *Memory) Reset(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	store.entries = make(map[string]*list.Element)
	store.lru.Init()
	return nil
}

func (store *Memory) Increment(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if ttl <= 0 {
		ttl = store.defaultTTL
	}
	prefixed := store.prefixed(key)
	now := time.Now()
	store.mu.Lock()
	defer store.mu.Unlock()
	store.removeExpired(now)
	if element, ok := store.entries[prefixed]; ok {
		entry := element.Value.(*memoryEntry)
		current, err := strconv.ParseInt(string(entry.value), 10, 64)
		if err != nil {
			return 0, errors.New("cache counter is malformed")
		}
		current++
		entry.value = []byte(strconv.FormatInt(current, 10))
		store.lru.MoveToFront(element)
		return current, nil
	}
	entry := &memoryEntry{key: prefixed, value: []byte("1"), expiresAt: now.Add(ttl)}
	store.entries[prefixed] = store.lru.PushFront(entry)
	for store.lru.Len() > store.max {
		store.evictions++
		store.remove(store.lru.Back())
	}
	return 1, nil
}

func (store *Memory) Ping(ctx context.Context) error { return ctx.Err() }
func (store *Memory) Close() error                   { return nil }
func (store *Memory) Len() int {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.removeExpired(time.Now())
	return store.lru.Len()
}

func (store *Memory) prefixed(key string) string { return store.prefix + key }
func (store *Memory) remove(element *list.Element) {
	if element == nil {
		return
	}
	delete(store.entries, element.Value.(*memoryEntry).key)
	store.lru.Remove(element)
}
func (store *Memory) removeExpired(now time.Time) {
	for element := store.lru.Back(); element != nil; {
		previous := element.Prev()
		entry := element.Value.(*memoryEntry)
		if !entry.expiresAt.IsZero() && !now.Before(entry.expiresAt) {
			store.remove(element)
		}
		element = previous
	}
}

type noStore struct{}

func (noStore) Get(ctx context.Context, _ string) ([]byte, error) {
	return nil, errors.Join(ErrMiss, ctx.Err())
}
func (noStore) Set(ctx context.Context, _ string, _ []byte, _ time.Duration) error { return ctx.Err() }
func (noStore) Delete(ctx context.Context, _ string) error                         { return ctx.Err() }
func (noStore) Reset(ctx context.Context) error                                    { return ctx.Err() }
func (noStore) Ping(ctx context.Context) error                                     { return ctx.Err() }
func (noStore) Close() error                                                       { return nil }

type redisStore struct {
	client *redis.Client
	prefix string
	ttl    time.Duration
}

type Failover struct {
	primary   Store
	fallback  Store
	active    atomic.Bool
	onFailure func()
}

func NewFailover(primary, fallback Store, onFailure func()) *Failover {
	return &Failover{primary: primary, fallback: fallback, onFailure: onFailure}
}

func (store *Failover) Get(ctx context.Context, key string) ([]byte, error) {
	value, err := store.primary.Get(ctx, key)
	if errors.Is(err, ErrMiss) {
		return nil, err
	}
	if err == nil {
		store.active.Store(false)
		return value, nil
	}
	store.activateFallback()
	return store.fallback.Get(ctx, key)
}

func (store *Failover) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if err := store.primary.Set(ctx, key, value, ttl); err == nil {
		store.active.Store(false)
		return nil
	} else {
		store.activateFallback()
		return store.fallback.Set(ctx, key, value, ttl)
	}
}

func (store *Failover) Delete(ctx context.Context, key string) error {
	if err := store.primary.Delete(ctx, key); err == nil {
		store.active.Store(false)
		return nil
	} else {
		store.activateFallback()
		return store.fallback.Delete(ctx, key)
	}
}

func (store *Failover) Reset(ctx context.Context) error {
	primary, primaryOK := store.primary.(Resettable)
	fallback, fallbackOK := store.fallback.(Resettable)
	if !primaryOK || !fallbackOK {
		return errors.New("cache store does not support application reset")
	}
	primaryErr := primary.Reset(ctx)
	fallbackErr := fallback.Reset(ctx)
	if primaryErr != nil {
		store.activateFallback()
	} else {
		store.active.Store(false)
	}
	return errors.Join(primaryErr, fallbackErr)
}

func (store *Failover) Increment(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	primary, primaryOK := store.primary.(CounterStore)
	if primaryOK {
		value, err := primary.Increment(ctx, key, ttl)
		if err == nil {
			store.active.Store(false)
			return value, nil
		}
		store.activateFallback()
		fallback, fallbackOK := store.fallback.(CounterStore)
		if fallbackOK {
			return fallback.Increment(ctx, key, ttl)
		}
		return 0, err
	}
	store.activateFallback()
	fallback, fallbackOK := store.fallback.(CounterStore)
	if !fallbackOK {
		return 0, errors.New("cache fallback does not support counters")
	}
	return fallback.Increment(ctx, key, ttl)
}

func (store *Failover) Ping(ctx context.Context) error {
	if err := store.primary.Ping(ctx); err != nil {
		store.activateFallback()
		return err
	}
	store.active.Store(false)
	return nil
}

func (store *Failover) Close() error {
	primaryErr := store.primary.Close()
	fallbackErr := store.fallback.Close()
	return errors.Join(primaryErr, fallbackErr)
}

func (store *Failover) UsingFallback() bool { return store.active.Load() }

func (store *Failover) activateFallback() {
	if store.active.CompareAndSwap(false, true) && store.onFailure != nil {
		store.onFailure()
	}
}

func (store *redisStore) Get(ctx context.Context, key string) ([]byte, error) {
	value, err := store.client.Get(ctx, store.prefix+key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, ErrMiss
	}
	return value, err
}
func (store *redisStore) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = store.ttl
	}
	return store.client.Set(ctx, store.prefix+key, value, ttl).Err()
}
func (store *redisStore) Delete(ctx context.Context, key string) error {
	return store.client.Del(ctx, store.prefix+key).Err()
}
func (store *redisStore) Reset(ctx context.Context) error {
	if store.prefix == "" {
		return errors.New("cache reset requires a non-empty application key prefix")
	}
	var cursor uint64
	for {
		keys, next, err := store.client.Scan(ctx, cursor, store.prefix+"*", 250).Result()
		if err != nil {
			return err
		}
		if len(keys) > 0 {
			if err := store.client.Del(ctx, keys...).Err(); err != nil {
				return err
			}
		}
		cursor = next
		if cursor == 0 {
			return nil
		}
	}
}
func (store *redisStore) Increment(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	value, err := store.client.Incr(ctx, store.prefix+key).Result()
	if err != nil {
		return 0, err
	}
	if value == 1 && ttl > 0 {
		if err := store.client.Expire(ctx, store.prefix+key, ttl).Err(); err != nil {
			return 0, err
		}
	}
	return value, nil
}
func (store *redisStore) Ping(ctx context.Context) error { return store.client.Ping(ctx).Err() }
func (store *redisStore) Close() error                   { return store.client.Close() }

func newRedisClient(cfg Config) (*redis.Client, error) {
	tlsMode := strings.ToLower(strings.TrimSpace(cfg.TLSMode))
	if tlsMode != "" && tlsMode != "off" && tlsMode != "require" && tlsMode != "verify-ca" && tlsMode != "verify-full" {
		return nil, errors.New("invalid cache TLS mode")
	}
	options := &redis.Options{Network: "tcp", Addr: net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)), Username: cfg.Username, Password: cfg.Password, DB: cfg.Database, PoolSize: cfg.PoolSize, MinIdleConns: cfg.MinIdle, DialTimeout: cfg.Timeout, ReadTimeout: cfg.Timeout, WriteTimeout: cfg.Timeout}
	if cfg.Port <= 0 {
		options.Addr = net.JoinHostPort(cfg.Host, "6379")
	}
	if cfg.URL != "" {
		parsed, err := url.Parse(cfg.URL)
		if err != nil || parsed.Scheme == "" {
			return nil, errors.New("invalid cache connection URL")
		}
		if parsed.Scheme == "unix" {
			if parsed.Path == "" || parsed.Host != "" {
				return nil, errors.New("invalid cache Unix socket URL")
			}
			options.Network = "unix"
			options.Addr = parsed.Path
			options.Username = cfg.Username
			options.Password = cfg.Password
		} else {
			if parsed.Scheme == "valkey" {
				parsed.Scheme = "redis"
			}
			if parsed.Scheme == "valkeys" {
				parsed.Scheme = "rediss"
			}
			parsedURL, parseErr := redis.ParseURL(parsed.String())
			if parseErr != nil {
				return nil, errors.New("invalid cache connection URL")
			}
			options = parsedURL
		}
	}
	if cfg.Timeout > 0 {
		options.DialTimeout, options.ReadTimeout, options.WriteTimeout = cfg.Timeout, cfg.Timeout, cfg.Timeout
	}
	if cfg.PoolSize > 0 {
		options.PoolSize = cfg.PoolSize
	}
	if cfg.MinIdle > 0 {
		options.MinIdleConns = cfg.MinIdle
	}
	if tlsMode == "off" {
		options.TLSConfig = nil
	}
	if tlsMode == "" && options.TLSConfig != nil {
		tlsMode = "require"
	}
	if cfg.TLS && tlsMode == "" {
		tlsMode = "require"
	}
	if tlsMode != "off" && (tlsMode != "" || options.TLSConfig != nil) {
		verifyFull := tlsMode == "verify-full" || tlsMode == ""
		verifyCA := tlsMode == "verify-ca"
		verifyPeer := tlsMode == "verify-ca" || tlsMode == "verify-full" || tlsMode == ""
		tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: !verifyFull || cfg.TLSSkipVerify}
		if options.TLSConfig != nil {
			tlsConfig = options.TLSConfig.Clone()
			tlsConfig.InsecureSkipVerify = !verifyFull || cfg.TLSSkipVerify
		}
		if cfg.TLSCA != "" {
			contents, err := os.ReadFile(cfg.TLSCA)
			if err != nil {
				return nil, errors.New("cannot read cache TLS CA file")
			}
			roots := tlsConfig.RootCAs
			if roots == nil {
				roots, err = x509.SystemCertPool()
				if err != nil || roots == nil {
					roots = x509.NewCertPool()
				}
			}
			if !roots.AppendCertsFromPEM(contents) {
				return nil, errors.New("cache TLS CA file contains no valid certificates")
			}
			tlsConfig.RootCAs = roots
		}
		if verifyCA && verifyPeer {
			tlsConfig.VerifyConnection = func(state tls.ConnectionState) error {
				if len(state.PeerCertificates) == 0 {
					return errors.New("cache TLS peer sent no certificate")
				}
				intermediates := x509.NewCertPool()
				for _, certificate := range state.PeerCertificates[1:] {
					intermediates.AddCert(certificate)
				}
				_, err := state.PeerCertificates[0].Verify(x509.VerifyOptions{Roots: tlsConfig.RootCAs, Intermediates: intermediates, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
				return err
			}
		}
		if cfg.TLSCert != "" || cfg.TLSKey != "" {
			if cfg.TLSCert == "" || cfg.TLSKey == "" {
				return nil, errors.New("cache TLS client certificate requires both certificate and key")
			}
			certificate, err := tls.LoadX509KeyPair(cfg.TLSCert, cfg.TLSKey)
			if err != nil {
				return nil, errors.New("cannot load cache TLS client certificate")
			}
			tlsConfig.Certificates = []tls.Certificate{certificate}
		}
		options.TLSConfig = tlsConfig
	}
	return redis.NewClient(options), nil
}
