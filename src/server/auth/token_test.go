package auth

import (
	"crypto/subtle"
	"errors"
	"testing"
	"time"
)

type memoryStore struct{ record TokenRecord }

func (s memoryStore) FindTokenByHash(hash []byte) (TokenRecord, error) {
	if !VerifyHashBytes(hash, s.record.TokenHash) {
		return TokenRecord{}, ErrInvalidCredential
	}
	return s.record, nil
}

func VerifyHashBytes(left, right []byte) bool {
	if len(left) != len(right) {
		return false
	}
	return subtle.ConstantTimeCompare(left, right) == 1
}

func TestGenerateAndParseToken(t *testing.T) {
	token, err := Generate(KindSystem)
	if err != nil {
		t.Fatal(err)
	}
	kind, _, err := ParseToken(token)
	if err != nil || kind != KindSystem {
		t.Fatalf("ParseToken(%q) = %q, %v", token, kind, err)
	}
	if len(token) != 36 {
		t.Fatalf("token length = %d, want 36", len(token))
	}
}

func TestParseBearerAcceptsOnlyCanonicalBearer(t *testing.T) {
	good := "Bearer own_0123456789ABCDEFGHIJKLMNOPQRSTUV"
	credential, err := ParseBearer(good)
	if err != nil || credential.Kind != KindOwner {
		t.Fatalf("ParseBearer() = %#v, %v", credential, err)
	}
	for _, value := range []string{
		"", "Basic own_0123456789ABCDEFGHIJKLMNOPQRSTUV",
		"Bearer own_0123456789ABCDE-FGHIJKLMNOPQRSTUVWXYZ",
		"Bearer own_0123456789ABCDEFGHIJKLMNOPQRSTUV extra",
	} {
		if _, err := ParseBearer(value); !errors.Is(err, ErrInvalidCredential) {
			t.Errorf("ParseBearer(%q) error = %v, want generic failure", value, err)
		}
	}
}

func TestAuthenticateBearerSeparatesOperatorAndPersistedTokens(t *testing.T) {
	operator := "adm_0123456789ABCDEFGHIJKLMNOPQRSTUV"
	user := "sys_0123456789ABCDEFGHIJKLMNOPQRSTUV"
	store := memoryStore{record: TokenRecord{
		ID: "opaque-token-id", Kind: KindSystem, Subject: "unix-user-opaque",
		Scope: ScopeReadWrite, TokenHash: Hash(user),
	}}
	authenticator := NewAuthenticator(operator, store)
	actor, err := authenticator.AuthenticateBearer("Bearer " + operator)
	if err != nil || actor.Kind != KindOperator || actor.OwnerID != "system" {
		t.Fatalf("operator auth = %#v, %v", actor, err)
	}
	actor, err = authenticator.AuthenticateBearer("Bearer " + user)
	if err != nil || actor.Kind != KindSystem || actor.Subject != "unix-user-opaque" {
		t.Fatalf("system auth = %#v, %v", actor, err)
	}
	if actor.TokenID != "opaque-token-id" {
		t.Fatalf("token identity = %q", actor.TokenID)
	}
}

func TestAuthenticateBearerRejectsInvalidExpiredRevokedAndKindMismatch(t *testing.T) {
	token := "own_0123456789ABCDEFGHIJKLMNOPQRSTUV"
	past := time.Now().Add(-time.Minute)
	cases := []TokenRecord{
		{ID: "x", Kind: KindOwner, Subject: "owner", OwnerID: "owner", Scope: ScopeReadWrite, TokenHash: Hash(token), Revoked: true},
		{ID: "x", Kind: KindOwner, Subject: "owner", OwnerID: "owner", Scope: ScopeReadWrite, TokenHash: Hash(token), ExpiresAt: &past},
		{ID: "x", Kind: KindSystem, Subject: "owner", Scope: ScopeReadWrite, TokenHash: Hash(token)},
	}
	for _, record := range cases {
		if _, err := NewAuthenticator("", memoryStore{record: record}).AuthenticateBearer("Bearer " + token); !errors.Is(err, ErrInvalidCredential) {
			t.Errorf("record %#v error = %v", record, err)
		}
	}
}

func TestOperatorInvalidConfigurationFailsClosed(t *testing.T) {
	authenticator := NewAuthenticator("malformed-config-kept-as-is", nil)
	if _, err := authenticator.AuthenticateBearer("Bearer adm_0123456789ABCDEFGHIJKLMNOPQRSTUV"); !errors.Is(err, ErrInvalidCredential) {
		t.Fatalf("error = %v, want generic auth failure", err)
	}
}

func TestAuthorizeOwnerScopeAndOperator(t *testing.T) {
	resource := &Resource{OwnerID: "owner-a"}
	read := Actor{Kind: KindOwner, Subject: "owner-a", OwnerID: "owner-a", Scope: ScopeRead}
	if err := Authorize(read, ActionRead, resource); err != nil {
		t.Fatalf("read access: %v", err)
	}
	if err := Authorize(read, ActionWrite, resource); !errors.Is(err, ErrInsufficientScope) {
		t.Fatalf("write access error = %v", err)
	}
	write := read
	write.Scope = ScopeReadWrite
	if err := Authorize(write, ActionDelete, resource); err != nil {
		t.Fatalf("delete access: %v", err)
	}
	if err := Authorize(write, ActionRead, &Resource{OwnerID: "owner-b"}); !errors.Is(err, ErrInsufficientScope) {
		t.Fatalf("cross-owner error = %v", err)
	}
	operator := Actor{Kind: KindOperator, Subject: "operator", Scope: ScopeGlobal}
	if err := Authorize(operator, ActionDelete, &Resource{OwnerID: "owner-b"}); err != nil {
		t.Fatalf("operator access: %v", err)
	}
	if err := RequireOperator(write); !errors.Is(err, ErrInsufficientScope) {
		t.Fatalf("non-operator management access = %v", err)
	}
}

func TestSystemOwnerLinkedTokenHasScopedResourceAuthority(t *testing.T) {
	actor := Actor{Kind: KindOwner, Subject: "opaque-linked-token", OwnerID: "system", Scope: ScopeRead}
	if err := Authorize(actor, ActionRead, &Resource{OwnerID: "other-owner"}); err != nil {
		t.Fatalf("system owner read access: %v", err)
	}
	if err := Authorize(actor, ActionWrite, &Resource{OwnerID: "other-owner"}); !errors.Is(err, ErrInsufficientScope) {
		t.Fatalf("system owner write error = %v", err)
	}
	if err := RequireOperator(actor); !errors.Is(err, ErrInsufficientScope) {
		t.Fatalf("system linked token management access = %v", err)
	}
}

func TestMetricAuthorizationAndPrimaryRequirement(t *testing.T) {
	metrics := Actor{Kind: KindMetrics, Subject: "prometheus", Scope: ScopeRead}
	if err := AuthorizeMetrics(metrics, "prometheus"); err != nil {
		t.Fatalf("matching metrics service: %v", err)
	}
	if err := AuthorizeMetrics(metrics, "loki"); !errors.Is(err, ErrInsufficientScope) {
		t.Fatalf("other metrics service error = %v", err)
	}
	owner := Actor{Kind: KindOwner, Subject: "owner", OwnerID: "owner", Scope: ScopeReadWrite}
	if err := RequirePrimaryOwner(owner); !errors.Is(err, ErrInsufficientScope) {
		t.Fatalf("linked-token primary operation error = %v", err)
	}
	if err := RequirePrimaryOwner(Actor{Kind: KindOwner, Subject: "owner", OwnerID: "owner", Scope: ScopeReadWrite, Primary: true}); err != nil {
		t.Fatalf("primary-token operation: %v", err)
	}
}

func TestConfiguredMetricsCredentialIsServiceScoped(t *testing.T) {
	metricsToken := "mtr_0123456789ABCDEFGHIJKLMNOPQRSTUV"
	authenticator := NewAuthenticator("", nil, StaticCredential{
		Kind: KindMetrics, Subject: "prometheus", Scope: ScopeRead, Raw: metricsToken,
	})
	actor, err := authenticator.AuthenticateBearer("Bearer " + metricsToken)
	if err != nil || actor.Kind != KindMetrics || actor.Subject != "prometheus" {
		t.Fatalf("metrics auth = %#v, %v", actor, err)
	}
	if err := AuthorizeMetrics(actor, "loki"); !errors.Is(err, ErrInsufficientScope) {
		t.Fatalf("unmatched service error = %v", err)
	}
}
