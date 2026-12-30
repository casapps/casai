package server

import (
	"context"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/database"
)

type memoryOriginStore struct {
	origins map[string]database.LearnedOrigin
}

func newMemoryOriginStore() *memoryOriginStore {
	return &memoryOriginStore{origins: make(map[string]database.LearnedOrigin)}
}

func (store *memoryOriginStore) SaveLearnedOrigin(_ context.Context, host, scheme string, now time.Time) (bool, error) {
	origin, exists := store.origins[host]
	if exists && now.Unix() < origin.ObservedAt+60 {
		return false, nil
	}
	if !exists {
		origin.FirstSeen = now.Unix()
	}
	origin.Host = host
	if scheme != "" {
		origin.Scheme = scheme
	}
	origin.ObservedAt = now.Unix()
	store.origins[host] = origin
	return true, nil
}

func (store *memoryOriginStore) ListLearnedOrigins(context.Context) ([]database.LearnedOrigin, error) {
	origins := make([]database.LearnedOrigin, 0, len(store.origins))
	for _, origin := range store.origins {
		origins = append(origins, origin)
	}
	return origins, nil
}

func (store *memoryOriginStore) LatestLearnedOriginScheme(context.Context) (string, error) {
	var latest database.LearnedOrigin
	for _, origin := range store.origins {
		if origin.Scheme != "" && origin.ObservedAt > latest.ObservedAt {
			latest = origin
		}
	}
	return latest.Scheme, nil
}

func (store *memoryOriginStore) PruneLearnedOrigins(context.Context, time.Time) error { return nil }

func TestOriginLearnerRequiresTrustedProxyAndThreshold(t *testing.T) {
	store := newMemoryOriginStore()
	learner, err := NewOriginLearner(store, nil, 3, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	if stored, err := learner.Observe(context.Background(), false, "app.example.test", "https", now); err != nil || stored {
		t.Fatalf("untrusted observation = (%t, %v), want (false, nil)", stored, err)
	}
	for index := 0; index < 2; index++ {
		stored, err := learner.Observe(context.Background(), true, "app.example.test", "https", now.Add(time.Duration(index)*time.Second))
		if err != nil || stored {
			t.Fatalf("sample %d = (%t, %v), want (false, nil)", index+1, stored, err)
		}
	}
	stored, err := learner.Observe(context.Background(), true, "app.example.test", "https", now.Add(2*time.Second))
	if err != nil || !stored {
		t.Fatalf("threshold sample = (%t, %v), want (true, nil)", stored, err)
	}
	if len(store.origins) != 1 {
		t.Fatalf("persisted origin count = %d, want 1", len(store.origins))
	}
}

func TestOriginLearnerExpiresOldSamplesAndHonorsExplicitDomain(t *testing.T) {
	store := newMemoryOriginStore()
	learner, err := NewOriginLearner(store, []string{"https://example.test:443/path"}, 2, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	for _, sample := range []time.Time{now, now.Add(2 * time.Minute)} {
		if stored, err := learner.Observe(context.Background(), true, "other.example.org", "https", sample); err != nil || stored {
			t.Fatalf("unrelated host observation = (%t, %v), want (false, nil)", stored, err)
		}
	}
	if stored, err := learner.Observe(context.Background(), true, "api.example.test", "https", now); err != nil || stored {
		t.Fatalf("first qualifying sample = (%t, %v), want (false, nil)", stored, err)
	}
	if stored, err := learner.Observe(context.Background(), true, "api.example.test", "https", now.Add(2*time.Minute)); err != nil || stored {
		t.Fatalf("expired sample = (%t, %v), want (false, nil)", stored, err)
	}
	if stored, err := learner.Observe(context.Background(), true, "api.example.test", "https", now.Add(2*time.Minute+time.Second)); err != nil || !stored {
		t.Fatalf("fresh threshold sample = (%t, %v), want (true, nil)", stored, err)
	}
	if base, err := learner.BaseDomain(context.Background()); err != nil || base != "example.test" {
		t.Fatalf("BaseDomain() = (%q, %v), want (example.test, nil)", base, err)
	}
	if wildcard, err := learner.WildcardDomain(context.Background()); err != nil || wildcard != "*.example.test" {
		t.Fatalf("WildcardDomain() = (%q, %v), want (*.example.test, nil)", wildcard, err)
	}
}

func TestOriginLearnerSkipsLearningForMultipleExplicitDomains(t *testing.T) {
	store := newMemoryOriginStore()
	learner, err := NewOriginLearner(store, []string{"primary.example.test", "www.example.test"}, 1, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if stored, err := learner.Observe(context.Background(), true, "api.example.test", "https", time.Now()); err != nil || stored {
		t.Fatalf("multi-domain observation = (%t, %v), want (false, nil)", stored, err)
	}
	if wildcard, err := learner.WildcardDomain(context.Background()); err != nil || wildcard != "*.example.test" {
		t.Fatalf("explicit wildcard = (%q, %v), want (*.example.test, nil)", wildcard, err)
	}
}
