package cache

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestMemoryCacheCopiesValuesAndAppliesPrefix(t *testing.T) {
	store := NewMemory("casai:", 10, time.Minute)
	input := []byte("value")
	if err := store.Set(context.Background(), "key", input, time.Minute); err != nil {
		t.Fatal(err)
	}
	input[0] = 'X'
	got, err := store.Get(context.Background(), "key")
	if err != nil || !reflect.DeepEqual(got, []byte("value")) {
		t.Fatalf("Get() = %q, %v; want copied value", got, err)
	}
	if _, err := store.Get(context.Background(), "casai:key"); !errors.Is(err, ErrMiss) {
		t.Fatalf("Get() accepted a caller-supplied prefix: %v", err)
	}
}

func TestMemoryCacheResetRemovesAllApplicationEntries(t *testing.T) {
	store := NewMemory("casai:", 10, time.Minute)
	for _, key := range []string{"rate:one", "api:two"} {
		if err := store.Set(context.Background(), key, []byte(key), time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Reset(context.Background()); err != nil {
		t.Fatal(err)
	}
	if items, _ := store.Stats(); items != 0 {
		t.Fatalf("cache item count after reset = %d, want 0", items)
	}
	if _, err := store.Get(context.Background(), "rate:one"); !errors.Is(err, ErrMiss) {
		t.Fatalf("cache read after reset error = %v, want cache miss", err)
	}
}

func TestMemoryCacheExpiresEntries(t *testing.T) {
	store := NewMemory("", 10, time.Minute)
	if err := store.Set(context.Background(), "key", []byte("value"), 5*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if _, err := store.Get(context.Background(), "key"); !errors.Is(err, ErrMiss) {
		t.Fatalf("expired Get() error = %v, want cache miss", err)
	}
}

func TestMemoryCacheEvictsLeastRecentlyUsedEntry(t *testing.T) {
	store := NewMemory("", 2, time.Minute)
	for _, key := range []string{"a", "b"} {
		if err := store.Set(context.Background(), key, []byte(key), time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Get(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(context.Background(), "c", []byte("c"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(context.Background(), "b"); !errors.Is(err, ErrMiss) {
		t.Fatalf("least recently used entry was not evicted: %v", err)
	}
	if _, err := store.Get(context.Background(), "a"); err != nil {
		t.Fatalf("recently used entry was evicted: %v", err)
	}
}

func TestNoStoreNeverRetainsEntries(t *testing.T) {
	store := noStore{}
	if err := store.Set(context.Background(), "key", []byte("value"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(context.Background(), "key"); !errors.Is(err, ErrMiss) {
		t.Fatalf("none cache Get() error = %v, want cache miss", err)
	}
}

func TestFailoverUsesMemoryAndSignalsOnlyFirstOutage(t *testing.T) {
	primary := &testStore{err: errors.New("unavailable")}
	fallback := NewMemory("", 10, time.Minute)
	notifications := 0
	store := NewFailover(primary, fallback, func() { notifications++ })
	if err := store.Ping(context.Background()); err == nil || !store.UsingFallback() {
		t.Fatalf("Ping() = %v, fallback = %t; want outage and fallback", err, store.UsingFallback())
	}
	if err := store.Set(context.Background(), "key", []byte("value"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if notifications != 1 {
		t.Fatalf("outage notifications = %d, want one", notifications)
	}
	primary.err = nil
	if err := store.Ping(context.Background()); err != nil || store.UsingFallback() {
		t.Fatalf("recovery Ping() = %v, fallback = %t", err, store.UsingFallback())
	}
}

func TestRedisClientParsesValkeyAndUnixSocketURLs(t *testing.T) {
	for _, test := range []struct {
		name, rawURL, network, address string
		wantTLS                        bool
	}{
		{name: "valkey", rawURL: "valkey://user:secret@cache.example:6380/2", network: "tcp", address: "cache.example:6380"},
		{name: "valkeys", rawURL: "valkeys://cache.example:6380/2", network: "tcp", address: "cache.example:6380", wantTLS: true},
		{name: "unix", rawURL: "unix:///run/valkey/valkey.sock", network: "unix", address: "/run/valkey/valkey.sock"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, err := newRedisClient(Config{Type: "valkey", URL: test.rawURL, TLSSkipVerify: true})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.Close() }()
			options := client.Options()
			if options.Network != test.network || options.Addr != test.address {
				t.Fatalf("network/address = %q/%q, want %q/%q", options.Network, options.Addr, test.network, test.address)
			}
			if (options.TLSConfig != nil) != test.wantTLS {
				t.Fatalf("TLS configured = %t, want %t", options.TLSConfig != nil, test.wantTLS)
			}
		})
	}
}

func TestRedisClientTLSModesFollowCanonicalConfiguration(t *testing.T) {
	for _, test := range []struct {
		mode string
		want bool
	}{
		{mode: "off", want: false},
		{mode: "require", want: true},
		{mode: "verify-ca", want: true},
		{mode: "verify-full", want: true},
	} {
		t.Run(test.mode, func(t *testing.T) {
			client, err := newRedisClient(Config{Type: "valkey", Host: "cache.example.test", TLSMode: test.mode})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.Close() }()
			got := client.Options().TLSConfig != nil
			if got != test.want {
				t.Fatalf("TLS configured = %t, want %t", got, test.want)
			}
		})
	}
}

type testStore struct{ err error }

func (store *testStore) Get(context.Context, string) ([]byte, error)              { return nil, store.err }
func (store *testStore) Set(context.Context, string, []byte, time.Duration) error { return store.err }
func (store *testStore) Delete(context.Context, string) error                     { return store.err }
func (store *testStore) Ping(context.Context) error                               { return store.err }
func (store *testStore) Close() error                                             { return nil }
