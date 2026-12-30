package security

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/auth"
	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/geoip"
)

type testBearer struct{}

func (testBearer) AuthenticateBearer(header string) (auth.Actor, error) {
	if header == "Bearer valid-one" {
		return auth.Actor{Kind: auth.KindOwner, TokenID: "one", OwnerID: "owner"}, nil
	}
	if header == "Bearer valid-two" {
		return auth.Actor{Kind: auth.KindOwner, TokenID: "two", OwnerID: "owner"}, nil
	}
	return auth.Actor{}, auth.ErrInvalidCredential
}

type testCanonicalBearer struct{}

func (testCanonicalBearer) AuthenticateBearer(header string) (auth.Actor, error) {
	credential, err := auth.ParseBearer(header)
	if err != nil {
		return auth.Actor{}, err
	}
	return auth.Actor{Kind: credential.Kind, TokenID: credential.Raw, OwnerID: "owner"}, nil
}

func TestRateLimitHotCountersFlushAndResumeFromDatabase(t *testing.T) {
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	limiter := NewRateLimiter(store)
	if count, _, err := limiter.consume(context.Background(), "ip:192.0.2.2:read", 10, time.Minute); err != nil || count != 1 {
		t.Fatalf("first hot increment count=%d err=%v", count, err)
	}
	if count, _, _, err := store.RateLimitValue(context.Background(), "ip:192.0.2.2:read"); err != nil || count != 0 {
		t.Fatalf("counter reached database before flush: count=%d err=%v", count, err)
	}
	if err := limiter.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	resumed := NewRateLimiter(store)
	if count, _, err := resumed.consume(context.Background(), "ip:192.0.2.2:read", 10, time.Minute); err != nil || count != 2 {
		t.Fatalf("resumed hot increment count=%d err=%v", count, err)
	}
}

func TestRateLimiterUsesTokenIdentityAndAllowlistBypass(t *testing.T) {
	limits := DefaultLimits()
	limits.ReadRequests = 1
	limits.GlobalBurst = 20
	limiter := NewRateLimiter(nil)
	handler := geoip.AllowlistMiddleware([]netip.Prefix{netip.MustParsePrefix("198.51.100.5/32")}, limiter.Middleware(testBearer{}, func() Limits { return limits }, geoip.IsAllowlisted, nil)(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	})))
	request := func(token, remote string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/v1/example", nil)
		request.RemoteAddr = remote
		if token != "" {
			request.Header.Set("Authorization", token)
		}
		handler.ServeHTTP(recorder, request)
		return recorder
	}
	if response := request("Bearer valid-one", "203.0.113.8:5000"); response.Code != http.StatusNoContent {
		t.Fatalf("first token request status = %d", response.Code)
	}
	if response := request("Bearer valid-one", "203.0.113.8:5000"); response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") == "" {
		t.Fatalf("limited token request = %d, retry=%q", response.Code, response.Header().Get("Retry-After"))
	}
	if response := request("Bearer valid-two", "203.0.113.8:5000"); response.Code != http.StatusNoContent {
		t.Fatalf("second token identity status = %d", response.Code)
	}
	if response := request("", "198.51.100.5:5000"); response.Code != http.StatusNoContent {
		t.Fatalf("allowlisted request status = %d", response.Code)
	}
}

func TestRateLimiterPersistsAndEnforcesRequestFloodBlocks(t *testing.T) {
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	limiter := NewRateLimiter(store)
	limiter.now = func() time.Time { return now }
	limits := DefaultLimits()
	limits.ReadRequests = 1
	limits.GlobalBurst = 100
	handler := limiter.Middleware(nil, func() Limits { return limits }, nil, nil)(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	request := func() *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/example", nil)
		req.RemoteAddr = "203.0.113.42:5000"
		handler.ServeHTTP(response, req)
		return response
	}
	for index := 0; index < 10; index++ {
		_ = request()
	}
	if response := request(); response.Code != http.StatusForbidden {
		t.Fatalf("flood-triggering request status = %d, want %d", response.Code, http.StatusForbidden)
	}
	if response := request(); response.Code != http.StatusForbidden {
		t.Fatalf("persisted block status = %d, want %d", response.Code, http.StatusForbidden)
	}
}

func TestRequestFloodSettingsControlBlockAndEscalation(t *testing.T) {
	first := time.Hour
	maximum := 7 * 24 * time.Hour
	for _, test := range []struct {
		offenses int64
		want     time.Duration
	}{
		{offenses: 1, want: time.Hour},
		{offenses: 2, want: 2 * time.Hour},
		{offenses: 4, want: 8 * time.Hour},
		{offenses: 10, want: maximum},
	} {
		if got := escalatedIPBlockDuration(first, maximum, test.offenses, true); got != test.want {
			t.Errorf("escalated duration for offense %d = %s, want %s", test.offenses, got, test.want)
		}
		if got := escalatedIPBlockDuration(first, maximum, test.offenses, false); got != first {
			t.Errorf("non-escalating duration for offense %d = %s, want %s", test.offenses, got, first)
		}
	}
}

func TestRequestFloodStillAuditsAndAlertsWhenAutomaticBlocksAreDisabled(t *testing.T) {
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	limiter := NewRateLimiter(store)
	limiter.now = func() time.Time { return now }
	limits := DefaultLimits()
	limits.ReadRequests = 1
	limits.GlobalBurst = 100
	limits.IPBlockEnabled = false
	alerts := 0
	limiter.SetSecurityAlert(func(_ context.Context, event, ip, _ string) {
		if event != "Request flood" || ip != "203.0.113.42" {
			t.Errorf("unexpected flood alert event=%q ip=%q", event, ip)
		}
		alerts++
	})
	handler := limiter.Middleware(nil, func() Limits { return limits }, nil, nil)(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	var response *httptest.ResponseRecorder
	for index := 0; index < 11; index++ {
		response = httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/v1/example", nil)
		request.RemoteAddr = "203.0.113.42:5000"
		handler.ServeHTTP(response, request)
	}
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("request flood without automatic block status=%d, want 429", response.Code)
	}
	blocked, err := store.IsIPBlocked(context.Background(), netip.MustParseAddr("203.0.113.42"), now)
	if err != nil || blocked {
		t.Fatalf("disabled automatic block active=%t err=%v", blocked, err)
	}
	if alerts != 1 {
		t.Fatalf("request flood alerts=%d, want one", alerts)
	}
	if err := store.Read(context.Background(), func(query database.ReadQuerier) error {
		var count int
		if err := query.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM audit_log WHERE category = ? AND action = ? AND actor_ip = ?", "abuse", "request_flood", "203.0.113.42").Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Errorf("request flood audit count=%d, want 1", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRateLimiterThrottlesOnlyAbusiveTokenAcrossRestart(t *testing.T) {
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	limits := DefaultLimits()
	limits.ReadRequests = 1
	limits.GlobalBurst = 1000
	firstToken := "own_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	secondToken := "own_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	newHandler := func() http.Handler {
		limiter := NewRateLimiter(store)
		limiter.now = func() time.Time { return now }
		return limiter.Middleware(testCanonicalBearer{}, func() Limits { return limits }, nil, nil)(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			writer.WriteHeader(http.StatusNoContent)
		}))
	}
	handler := newHandler()
	request := func(active http.Handler, token, remote string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/example", nil)
		req.RemoteAddr = remote
		req.Header.Set("Authorization", token)
		active.ServeHTTP(response, req)
		return response
	}
	for index := 0; index < 10; index++ {
		_ = request(handler, "Bearer "+firstToken, "203.0.113.10:5000")
	}
	if response := request(handler, "Bearer "+firstToken, "203.0.113.10:5000"); response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") != "900" {
		t.Fatalf("token flood status=%d retry=%q", response.Code, response.Header().Get("Retry-After"))
	}
	resumed := newHandler()
	if response := request(resumed, "Bearer "+firstToken, "203.0.113.11:5000"); response.Code != http.StatusTooManyRequests {
		t.Fatalf("throttle did not survive limiter restart: status=%d", response.Code)
	}
	if response := request(resumed, "Bearer "+secondToken, "203.0.113.12:5000"); response.Code != http.StatusNoContent {
		t.Fatalf("different token was affected by throttle: status=%d", response.Code)
	}
	if err := store.Read(context.Background(), func(query database.ReadQuerier) error {
		var count int
		if err := query.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM audit_log WHERE category = ? AND action = ?", "abuse", "api_abuse").Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Errorf("API abuse audit count = %d, want 1", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAuthenticationFailuresLockOutIPEvenWithValidCredential(t *testing.T) {
	limiter := NewRateLimiter(nil)
	limits := DefaultLimits()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/tokens", nil)
	request.RemoteAddr = "203.0.113.21:5000"
	request.Header.Set("Authorization", "Bearer invalid")
	for attempt := 1; attempt <= limits.AuthFailureLimit; attempt++ {
		limited, _ := limiter.AuthenticationAttempt(request, true, limits)
		if limited != (attempt == limits.AuthFailureLimit) {
			t.Fatalf("failure %d limited = %t", attempt, limited)
		}
	}
	request.Header.Set("Authorization", "Bearer valid-one")
	limited, retry := limiter.AuthenticationAttempt(request, false, limits)
	if !limited || retry < 1 {
		t.Fatalf("valid credential after lockout limited=%t retry=%d", limited, retry)
	}
}
