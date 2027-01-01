package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"time"
)

// Authenticator validates Bearer credentials. Browser sessions are resolved by
// the session subsystem and must not be passed to AuthenticateBearer.
type staticCredential struct {
	subject string
	scope   Scope
	digest  [sha256.Size]byte
}

// StaticCredential describes a configured secret token such as a metrics token.
// Raw is retained only long enough to hash it in NewAuthenticator.
type StaticCredential struct {
	Kind    Kind
	Subject string
	Scope   Scope
	Raw     string
}

type Authenticator struct {
	static        map[Kind][]staticCredential
	operatorHash  [sha256.Size]byte
	operatorValid bool
	store         Store
	now           func() time.Time
}

// NewAuthenticator caches only the operator-token digest. An invalid non-empty
// configured value remains invalid and fails closed; an empty value is an
// integration error because startup must generate and persist it first.
func NewAuthenticator(operatorToken string, store Store, configured ...StaticCredential) *Authenticator {
	a := &Authenticator{store: store, now: time.Now, static: make(map[Kind][]staticCredential)}
	kind, _, err := ParseToken(operatorToken)
	if err == nil && kind == KindOperator {
		copy(a.operatorHash[:], Hash(operatorToken))
		a.operatorValid = true
	}
	for _, token := range configured {
		if token.Kind != KindMetrics || token.Subject == "" || token.Scope != ScopeRead {
			continue
		}
		kind, _, parseErr := ParseToken(token.Raw)
		if parseErr != nil || kind != KindMetrics {
			continue
		}
		var digest [sha256.Size]byte
		copy(digest[:], Hash(token.Raw))
		a.static[KindMetrics] = append(a.static[KindMetrics], staticCredential{
			subject: token.Subject,
			scope:   token.Scope,
			digest:  digest,
		})
	}
	return a
}

// AuthenticateBearer validates a raw Authorization header value. All failures
// return ErrInvalidCredential so HTTP handlers can send one stable 401 body.
func (a *Authenticator) AuthenticateBearer(header string) (Actor, error) {
	credential, err := ParseBearer(header)
	if err != nil {
		return Actor{}, ErrInvalidCredential
	}
	if credential.Kind == KindOperator {
		if !a.operatorValid {
			return Actor{}, ErrInvalidCredential
		}
		actual := Hash(credential.Raw)
		if subtle.ConstantTimeCompare(actual, a.operatorHash[:]) != 1 {
			return Actor{}, ErrInvalidCredential
		}
		return Actor{Kind: KindOperator, Subject: "operator", OwnerID: "system", Scope: ScopeGlobal, Primary: true}, nil
	}
	if credential.Kind == KindMetrics {
		actual := Hash(credential.Raw)
		matched := 0
		var selected staticCredential
		for _, candidate := range a.static[KindMetrics] {
			result := subtle.ConstantTimeCompare(actual, candidate.digest[:])
			if result == 1 {
				selected = candidate
			}
			matched |= result
		}
		if matched != 1 {
			return Actor{}, ErrInvalidCredential
		}
		return Actor{Kind: KindMetrics, Subject: selected.subject, Scope: selected.scope}, nil
	}
	if a.store == nil {
		return Actor{}, ErrInvalidCredential
	}
	record, err := a.store.FindTokenByHash(Hash(credential.Raw))
	if err != nil || !VerifyHash(credential.Raw, record.TokenHash) || !recordIsValid(record, credential.Kind, a.now()) {
		return Actor{}, ErrInvalidCredential
	}
	return Actor{
		Kind:      record.Kind,
		Subject:   record.Subject,
		OwnerID:   record.OwnerID,
		Scope:     record.Scope,
		TokenID:   record.ID,
		Primary:   record.Primary,
		ExpiresAt: expiry(record.ExpiresAt),
	}, nil
}

func recordIsValid(record TokenRecord, kind Kind, now time.Time) bool {
	if record.Kind != kind || record.Revoked || record.ID == "" || record.Subject == "" {
		return false
	}
	if record.ExpiresAt != nil && !now.Before(*record.ExpiresAt) {
		return false
	}
	switch record.Kind {
	case KindOwner:
		return record.OwnerID != "" && (record.Scope == ScopeRead || record.Scope == ScopeReadWrite)
	case KindSystem:
		return record.OwnerID == "" && record.Scope == ScopeReadWrite
	case KindMetrics:
		return record.OwnerID == "" && record.Scope == ScopeRead
	default:
		return false
	}
}

func expiry(value *time.Time) time.Time {
	if value == nil {
		return time.Time{}
	}
	return *value
}

// SessionActor is intentionally distinct from a bearer Credential. The session
// subsystem may supply an Actor after validating its opaque cookie server-side.
type SessionActor struct{ Actor Actor }

// Resource describes the ownership metadata used by authorization decisions.
type Resource struct{ OwnerID string }

type Action string

const (
	ActionRead   Action = "read"
	ActionWrite  Action = "write"
	ActionDelete Action = "delete"
	ActionManage Action = "manage"
)

// Authorize checks global, system-user, owner, and scoped access rules.
// Resource ownership is relevant only to owner credentials; route-level
// operator-only checks should use RequireOperator.
func Authorize(actor Actor, action Action, resource *Resource) error {
	if actor.Subject == "" {
		return ErrInvalidCredential
	}
	if actor.Kind == KindOperator && actor.Scope == ScopeGlobal {
		return nil
	}
	if actor.Kind == KindMetrics {
		if action == ActionRead && actor.Scope == ScopeRead {
			return nil
		}
		return ErrInsufficientScope
	}
	if actor.Kind == KindSystem {
		if action == ActionManage || actor.Scope != ScopeReadWrite {
			return ErrInsufficientScope
		}
		return nil
	}
	if actor.Kind != KindOwner || actor.OwnerID == "" || resource == nil {
		return ErrInsufficientScope
	}
	if actor.OwnerID != "system" && resource.OwnerID != actor.OwnerID {
		return ErrInsufficientScope
	}
	if action == ActionRead && (actor.Scope == ScopeRead || actor.Scope == ScopeReadWrite) {
		return nil
	}
	if (action == ActionWrite || action == ActionDelete) && actor.Scope == ScopeReadWrite {
		return nil
	}
	return ErrInsufficientScope
}

// AuthorizeMetrics restricts a metrics token to the service named by its record.
func AuthorizeMetrics(actor Actor, service string) error {
	if actor.Kind != KindMetrics || actor.Scope != ScopeRead || actor.Subject != service {
		return ErrInsufficientScope
	}
	return nil
}

// RequirePrimaryOwner gates token restoration and primary-token management.
func RequirePrimaryOwner(actor Actor) error {
	if actor.Kind == KindOperator {
		return RequireOperator(actor)
	}
	if actor.Kind == KindOwner && actor.Primary {
		return nil
	}
	return ErrInsufficientScope
}

// RequireOperator gates endpoints that require the global operator token.
func RequireOperator(actor Actor) error {
	if actor.Kind == KindOperator && actor.Scope == ScopeGlobal && actor.Subject == "operator" {
		return nil
	}
	return ErrInsufficientScope
}

// IsAuthenticationFailure reports whether an error should map to a generic 401.
func IsAuthenticationFailure(err error) bool { return errors.Is(err, ErrInvalidCredential) }
