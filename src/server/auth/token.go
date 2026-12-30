package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Kind identifies the identity represented by a bearer credential.
type Kind string

const (
	KindOperator Kind = "adm"
	KindOwner    Kind = "own"
	KindSystem   Kind = "sys"
	KindMetrics  Kind = "mtr"
)

// Scope is a permission tier. Global is reserved for the configured operator.
type Scope string

const (
	ScopeRead      Scope = "read"
	ScopeReadWrite Scope = "read-write"
	ScopeGlobal    Scope = "global"
)

var (
	ErrInvalidCredential = errors.New("invalid credentials")
	ErrInsufficientScope = errors.New("insufficient scope")
	ErrInvalidToken      = errors.New("invalid token format")
)

const tokenRandomLength = 32
const tokenAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// Credential is parsed token material. Do not include it in logs or responses.
type Credential struct {
	Kind Kind
	Raw  string
}

// Actor is an opaque authenticated identity. It contains no credential material.
type Actor struct {
	Kind      Kind
	Subject   string
	OwnerID   string
	Scope     Scope
	TokenID   string
	Primary   bool
	ExpiresAt time.Time
}

// TokenRecord is the persisted metadata for a non-operator token.
// TokenHash must be SHA-256(token); raw tokens are never persisted here.
type TokenRecord struct {
	ID        string
	Kind      Kind
	Subject   string
	OwnerID   string
	Scope     Scope
	TokenHash []byte
	ExpiresAt *time.Time
	Revoked   bool
	Primary   bool
}

// Store resolves a token hash to active metadata. Implementations must query by
// the supplied digest and return one row or ErrInvalidCredential, never raw token.
type Store interface {
	FindTokenByHash(hash []byte) (TokenRecord, error)
}

// ParseBearer accepts only the value of the Authorization header.
// Callers must not supply cookies, query parameters, or alternate auth headers.
func ParseBearer(header string) (Credential, error) {
	parts := strings.Fields(header)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return Credential{}, ErrInvalidCredential
	}
	kind, _, err := ParseToken(parts[1])
	if err != nil {
		return Credential{}, ErrInvalidCredential
	}
	return Credential{Kind: kind, Raw: parts[1]}, nil
}

// ParseToken validates the canonical {prefix}_{32 base62 chars} representation.
func ParseToken(raw string) (Kind, []byte, error) {
	if len(raw) != 4+tokenRandomLength || raw[3] != '_' {
		return "", nil, ErrInvalidToken
	}
	kind := Kind(raw[:3])
	switch kind {
	case KindOperator, KindOwner, KindSystem, KindMetrics:
	default:
		return "", nil, ErrInvalidToken
	}
	for _, c := range raw[4:] {
		if !strings.ContainsRune(tokenAlphabet, c) {
			return "", nil, ErrInvalidToken
		}
	}
	return kind, []byte(raw), nil
}

// Generate creates a canonical bearer token using cryptographic randomness.
func Generate(kind Kind) (string, error) {
	switch kind {
	case KindOperator, KindOwner, KindSystem, KindMetrics:
	default:
		return "", ErrInvalidToken
	}
	var out [tokenRandomLength]byte
	var buf [1]byte
	for i := range out {
		for {
			if _, err := rand.Read(buf[:]); err != nil {
				return "", err
			}
			// Reject values outside the largest multiple of 62 to avoid bias.
			if buf[0] >= 248 {
				continue
			}
			out[i] = tokenAlphabet[int(buf[0])%len(tokenAlphabet)]
			break
		}
	}
	return fmt.Sprintf("%s_%s", kind, string(out[:])), nil
}

// Hash returns the SHA-256 lookup digest required by persisted token records.
func Hash(raw string) []byte {
	digest := sha256.Sum256([]byte(raw))
	return append([]byte(nil), digest[:]...)
}

// VerifyHash compares token digests in constant time, including malformed sizes.
func VerifyHash(raw string, expected []byte) bool {
	actual := Hash(raw)
	if len(expected) != len(actual) {
		var padded [sha256.Size]byte
		copy(padded[:], expected)
		_ = subtle.ConstantTimeCompare(actual, padded[:])
		return false
	}
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

// TokenHashForStorage is an explicit alias for persistence adapters.
func TokenHashForStorage(raw string) []byte { return Hash(raw) }
