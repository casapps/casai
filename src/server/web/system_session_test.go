package web

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/auth"
)

const systemSessionTestCSRF = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type systemSessionTestStore struct {
	records    map[string]SystemSessionRecord
	fail       error
	flushCount int
}

func (store *systemSessionTestStore) CreateSystemSession(_ context.Context, record SystemSessionRecord) error {
	if store.fail != nil {
		return store.fail
	}
	key := string(record.SessionHash)
	if _, exists := store.records[key]; exists {
		return errors.New("duplicate session")
	}
	store.records[key] = record
	return nil
}

func (store *systemSessionTestStore) FindSystemSession(_ context.Context, hash []byte) (SystemSessionRecord, bool, error) {
	if store.fail != nil {
		return SystemSessionRecord{}, false, store.fail
	}
	record, found := store.records[string(hash)]
	return record, found, nil
}

func (store *systemSessionTestStore) ReplaceSystemSessionIdentity(_ context.Context, hash []byte, oldIdentity, newIdentity SystemSessionIdentity) (bool, error) {
	if store.fail != nil {
		return false, store.fail
	}
	record, found := store.records[string(hash)]
	if !found || identityFromSystemSession(record) != oldIdentity {
		return false, nil
	}
	record.Username = newIdentity.Username
	record.UID = newIdentity.UID
	record.TokenGeneration = newIdentity.TokenGeneration
	record.RelayID = newIdentity.RelayID
	store.records[string(hash)] = record
	return true, nil
}

func (store *systemSessionTestStore) FlushSystemSessionActivities(_ context.Context, activities []SystemSessionActivity) error {
	if store.fail != nil {
		return store.fail
	}
	store.flushCount++
	for _, activity := range activities {
		record, found := store.records[string(activity.SessionHash)]
		if found && activity.LastActivityAt.Sub(record.LastActivityAt) >= time.Minute {
			record.LastActivityAt = activity.LastActivityAt
			store.records[string(activity.SessionHash)] = record
		}
	}
	return nil
}

func (store *systemSessionTestStore) DeleteSystemSession(_ context.Context, hash []byte) error {
	if store.fail != nil {
		return store.fail
	}
	delete(store.records, string(hash))
	return nil
}

type systemSessionTestResolver struct {
	tokenHash []byte
	identity  SystemSessionIdentity
	valid     bool
	closed    int
}

func (resolver *systemSessionTestResolver) ResolveSystemToken(_ context.Context, hash []byte) (SystemSessionIdentity, bool, error) {
	if !resolver.valid || !bytes.Equal(hash, resolver.tokenHash) {
		return SystemSessionIdentity{}, false, nil
	}
	return resolver.identity, true, nil
}

func (resolver *systemSessionTestResolver) ValidateSystemSession(_ context.Context, identity SystemSessionIdentity) (bool, error) {
	return resolver.valid && identity == resolver.identity, nil
}

func (resolver *systemSessionTestResolver) CloseSystemSession(_ context.Context, identity SystemSessionIdentity) error {
	if identity != resolver.identity {
		return ErrSystemSessionInvalid
	}
	resolver.closed++
	return nil
}

func TestSystemSessionsLoginPersistsOpaqueCookieAndResolvesIdentity(t *testing.T) {
	token, err := auth.Generate(auth.KindSystem)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.December, 29, 12, 0, 0, 0, time.UTC)
	store := &systemSessionTestStore{records: make(map[string]SystemSessionRecord)}
	resolver := &systemSessionTestResolver{
		tokenHash: auth.Hash(token),
		identity:  SystemSessionIdentity{Username: "alice", UID: "1001", TokenGeneration: 3, RelayID: "relay-a"},
		valid:     true,
	}
	sessions, err := NewSystemSessions(SystemSessionOptions{
		Store:           store,
		Resolver:        resolver,
		IdleTimeout:     time.Hour,
		AbsoluteTimeout: 24 * time.Hour,
		Now:             func() time.Time { return now },
		Random:          bytes.NewReader(bytes.Repeat([]byte{0x42}, systemSessionSecretSize)),
	})
	if err != nil {
		t.Fatal(err)
	}
	request := systemSessionLoginRequest(token, "")
	response := httptest.NewRecorder()
	sessions.LoginHandler().ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/" {
		t.Fatalf("login response = %d %q, want 303 /", response.Code, response.Header().Get("Location"))
	}
	cookie := response.Result().Cookies()
	if len(cookie) != 1 || cookie[0].Name != systemSessionCookieName || cookie[0].Value == token || !cookie[0].HttpOnly || !cookie[0].Secure || cookie[0].SameSite != http.SameSiteStrictMode || cookie[0].MaxAge <= 0 {
		t.Fatalf("login cookie posture is invalid: %+v", cookie)
	}
	if len(store.records) != 1 {
		t.Fatalf("stored session count = %d, want 1", len(store.records))
	}
	for _, record := range store.records {
		if bytes.Equal(record.SessionHash, []byte(cookie[0].Value)) || !bytes.Equal(record.TokenHash, auth.Hash(token)) || record.Username != "alice" || record.UID != "1001" || record.TokenGeneration != 3 || record.RelayID != "relay-a" {
			t.Fatalf("stored session contains the wrong identity or credential data: %+v", record)
		}
	}
	identity, ok := sessions.Identity(systemSessionRequest(cookie[0]))
	if !ok || identity != resolver.identity {
		t.Fatalf("Identity() = %+v, %t; want %+v, true", identity, ok, resolver.identity)
	}
}

func TestSystemSessionsRebindsStoredTokenHashAfterBrokerRestart(t *testing.T) {
	token, err := auth.Generate(auth.KindSystem)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.December, 29, 12, 0, 0, 0, time.UTC)
	store := &systemSessionTestStore{records: make(map[string]SystemSessionRecord)}
	resolver := &systemSessionTestResolver{
		tokenHash: auth.Hash(token),
		identity:  SystemSessionIdentity{Username: "alice", UID: "1001", TokenGeneration: 3, RelayID: "relay-before-restart"},
		valid:     true,
	}
	sessions, err := NewSystemSessions(SystemSessionOptions{
		Store:           store,
		Resolver:        resolver,
		IdleTimeout:     time.Hour,
		AbsoluteTimeout: 24 * time.Hour,
		Now:             func() time.Time { return now },
		Random:          bytes.NewReader(bytes.Repeat([]byte{0x43}, systemSessionSecretSize)),
	})
	if err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRecorder()
	sessions.LoginHandler().ServeHTTP(login, systemSessionLoginRequest(token, ""))
	cookie := login.Result().Cookies()[0]
	resolver.identity.RelayID = "relay-after-restart"
	identity, ok := sessions.Identity(systemSessionRequest(cookie))
	if !ok || identity.RelayID != "relay-after-restart" {
		t.Fatalf("rebound identity = %+v, %t", identity, ok)
	}
	for _, record := range store.records {
		if record.RelayID != "relay-after-restart" || !bytes.Equal(record.TokenHash, auth.Hash(token)) {
			t.Fatalf("session did not atomically retain the token hash and replace its relay: %+v", record)
		}
	}
}

func TestSystemSessionsBatchesActivityAndRetainsFailedFlush(t *testing.T) {
	token, err := auth.Generate(auth.KindSystem)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.December, 29, 12, 0, 0, 0, time.UTC)
	store := &systemSessionTestStore{records: make(map[string]SystemSessionRecord)}
	resolver := &systemSessionTestResolver{
		tokenHash: auth.Hash(token),
		identity:  SystemSessionIdentity{Username: "alice", UID: "1001", TokenGeneration: 1, RelayID: "relay-a"},
		valid:     true,
	}
	sessions, err := NewSystemSessions(SystemSessionOptions{
		Store:           store,
		Resolver:        resolver,
		IdleTimeout:     time.Hour,
		AbsoluteTimeout: 24 * time.Hour,
		Now:             func() time.Time { return now },
		Random:          bytes.NewReader(bytes.Repeat([]byte{0x44}, systemSessionSecretSize)),
	})
	if err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRecorder()
	sessions.LoginHandler().ServeHTTP(login, systemSessionLoginRequest(token, ""))
	cookie := login.Result().Cookies()[0]
	now = now.Add(59 * time.Second)
	if _, ok := sessions.Identity(systemSessionRequest(cookie)); !ok || len(sessions.pendingActivity) != 0 {
		t.Fatal("session activity was queued before its persisted timestamp became 60 seconds old")
	}
	now = now.Add(time.Second)
	if _, ok := sessions.Identity(systemSessionRequest(cookie)); !ok || len(sessions.pendingActivity) != 1 {
		t.Fatal("session activity was not queued at the 60-second boundary")
	}
	store.fail = errors.New("database unavailable")
	if err := sessions.FlushActivities(context.Background()); err == nil || len(sessions.pendingActivity) != 1 {
		t.Fatal("failed activity flush did not retain its pending row")
	}
	store.fail = nil
	now = now.Add(10 * time.Second)
	if _, ok := sessions.Identity(systemSessionRequest(cookie)); !ok {
		t.Fatal("active session became invalid before activity flush")
	}
	if err := sessions.FlushActivities(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(sessions.pendingActivity) != 0 || store.flushCount != 1 {
		t.Fatalf("successful flush: queued=%d flushes=%d, want 0 and 1", len(sessions.pendingActivity), store.flushCount)
	}
	for _, record := range store.records {
		if !record.LastActivityAt.Equal(now) {
			t.Fatalf("flushed last activity = %s, want %s", record.LastActivityAt, now)
		}
	}
	if err := sessions.FlushActivities(context.Background()); err != nil || store.flushCount != 1 {
		t.Fatalf("empty flush wrote again: error=%v flushes=%d", err, store.flushCount)
	}
}

func TestSystemSessionsRejectsInvalidTokensWithoutIdentityHints(t *testing.T) {
	store := &systemSessionTestStore{records: make(map[string]SystemSessionRecord)}
	resolver := &systemSessionTestResolver{identity: SystemSessionIdentity{Username: "alice", UID: "1001", TokenGeneration: 1, RelayID: "relay-a"}}
	sessions, err := NewSystemSessions(SystemSessionOptions{Store: store, Resolver: resolver})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	sessions.LoginHandler().ServeHTTP(response, systemSessionLoginRequest("sys_00000000000000000000000000000000", ""))
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/server/auth/login?error=invalid" {
		t.Fatalf("invalid-token response = %d %q", response.Code, response.Header().Get("Location"))
	}
	if len(store.records) != 0 || strings.Contains(response.Body.String(), "alice") {
		t.Fatalf("invalid login disclosed identity or created session: %q", response.Body.String())
	}
}

func TestSystemSessionsRequiresCSRFAndExpiresRevokedSession(t *testing.T) {
	token, err := auth.Generate(auth.KindSystem)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.December, 29, 12, 0, 0, 0, time.UTC)
	store := &systemSessionTestStore{records: make(map[string]SystemSessionRecord)}
	resolver := &systemSessionTestResolver{
		tokenHash: auth.Hash(token),
		identity:  SystemSessionIdentity{Username: "alice", UID: "1001", TokenGeneration: 3, RelayID: "relay-a"},
		valid:     true,
	}
	sessions, err := NewSystemSessions(SystemSessionOptions{
		Store:           store,
		Resolver:        resolver,
		IdleTimeout:     time.Hour,
		AbsoluteTimeout: 24 * time.Hour,
		Now:             func() time.Time { return now },
		Random:          bytes.NewReader(bytes.Repeat([]byte{0x11}, systemSessionSecretSize)),
	})
	if err != nil {
		t.Fatal(err)
	}
	badCSRF := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/server/auth/login", strings.NewReader("csrf_token=wrong&token="+url.QueryEscape(token)))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: systemSessionTestCSRF})
	sessions.LoginHandler().ServeHTTP(badCSRF, request)
	if badCSRF.Code != http.StatusForbidden || len(store.records) != 0 {
		t.Fatalf("bad CSRF response = %d, stored sessions = %d", badCSRF.Code, len(store.records))
	}

	login := httptest.NewRecorder()
	sessions.LoginHandler().ServeHTTP(login, systemSessionLoginRequest(token, ""))
	cookie := login.Result().Cookies()[0]
	resolver.valid = false
	if _, ok := sessions.Identity(systemSessionRequest(cookie)); ok {
		t.Fatal("revoked system token kept its browser session active")
	}
	if len(store.records) != 0 || resolver.closed != 1 {
		t.Fatalf("revoked session cleanup: stored=%d closed=%d, want 0 and 1", len(store.records), resolver.closed)
	}
}

func TestSystemSessionsLogoutRequiresCSRFAndClosesRelay(t *testing.T) {
	token, err := auth.Generate(auth.KindSystem)
	if err != nil {
		t.Fatal(err)
	}
	store := &systemSessionTestStore{records: make(map[string]SystemSessionRecord)}
	resolver := &systemSessionTestResolver{
		tokenHash: auth.Hash(token),
		identity:  SystemSessionIdentity{Username: "alice", UID: "1001", TokenGeneration: 1, RelayID: "relay-a"},
		valid:     true,
	}
	sessions, err := NewSystemSessions(SystemSessionOptions{
		Store:           store,
		Resolver:        resolver,
		IdleTimeout:     time.Hour,
		AbsoluteTimeout: 24 * time.Hour,
		Random:          bytes.NewReader(bytes.Repeat([]byte{0x22}, systemSessionSecretSize)),
	})
	if err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRecorder()
	sessions.LoginHandler().ServeHTTP(login, systemSessionLoginRequest(token, ""))
	cookie := login.Result().Cookies()[0]
	logout := httptest.NewRequest(http.MethodPost, "/server/auth/logout", strings.NewReader("csrf_token="+systemSessionTestCSRF))
	logout.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	logout.AddCookie(&http.Cookie{Name: "csrf_token", Value: systemSessionTestCSRF})
	logout.AddCookie(cookie)
	response := httptest.NewRecorder()
	sessions.LogoutHandler().ServeHTTP(response, logout)
	if response.Code != http.StatusSeeOther || len(store.records) != 0 || resolver.closed != 1 {
		t.Fatalf("logout: status=%d stored=%d closed=%d", response.Code, len(store.records), resolver.closed)
	}
	if expired := response.Result().Cookies(); len(expired) != 1 || expired[0].Name != systemSessionCookieName || expired[0].MaxAge >= 0 || !expired[0].HttpOnly {
		t.Fatalf("logout cookie was not expired safely: %+v", expired)
	}
}

func TestSystemSessionLogoutIsMountedOnTheRequiredFrontendPath(t *testing.T) {
	store := &systemSessionTestStore{records: make(map[string]SystemSessionRecord)}
	resolver := &systemSessionTestResolver{}
	sessions, err := NewSystemSessions(SystemSessionOptions{Store: store, Resolver: resolver})
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(Options{AuthLogoutSubmit: sessions.LogoutHandler()})
	request := httptest.NewRequest(http.MethodPost, "/server/auth/logout", strings.NewReader("csrf_token="+systemSessionTestCSRF))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: systemSessionTestCSRF})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/" {
		t.Fatalf("logout route response = %d %q, want 303 /", response.Code, response.Header().Get("Location"))
	}
}

func systemSessionLoginRequest(token, returnTo string) *http.Request {
	values := url.Values{"csrf_token": {systemSessionTestCSRF}, "token": {token}}
	if returnTo != "" {
		values.Set("return_to", returnTo)
	}
	request := httptest.NewRequest(http.MethodPost, "/server/auth/login", strings.NewReader(values.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.TLS = &tls.ConnectionState{}
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: systemSessionTestCSRF})
	return request
}

func systemSessionRequest(cookie *http.Cookie) *http.Request {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(cookie)
	return request
}
