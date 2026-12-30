package security

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"
)

const contactTokenCapacity = 50000

var ErrContactToken = errors.New("invalid contact token")

type ContactTokens struct {
	secret []byte
	now    func() time.Time
	mu     sync.Mutex
	used   map[string]int64
}

func NewContactTokens(secret []byte, now func() time.Time) (*ContactTokens, error) {
	if len(secret) == 0 {
		return nil, errors.New("contact token secret is required")
	}
	if now == nil {
		now = time.Now
	}
	return &ContactTokens{secret: append([]byte(nil), secret...), now: now, used: make(map[string]int64)}, nil
}

func (tokens *ContactTokens) IssueForm() (string, error) {
	return tokens.issue("contact-form", "")
}

func (tokens *ContactTokens) VerifyForm(token string, minAge, maxAge time.Duration) error {
	return tokens.verify("contact-form", token, "", minAge, maxAge)
}

func (tokens *ContactTokens) IssueReview(fields, flags string) (string, error) {
	if flags != "" && flags != "d" {
		return "", ErrContactToken
	}
	return tokens.issue("contact-review", reviewDigest(fields, flags))
}

func (tokens *ContactTokens) VerifyReview(token, fields, flags string, minAge, maxAge time.Duration) error {
	return tokens.verify("contact-review", token, reviewDigest(fields, flags), minAge, maxAge)
}

func (tokens *ContactTokens) issue(purpose, digest string) (string, error) {
	if tokens == nil || len(tokens.secret) == 0 {
		return "", errors.New("contact token service unavailable")
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	issued := tokens.now().Unix()
	encodedNonce := hex.EncodeToString(nonce)
	issuedText := strconv.FormatInt(issued, 10)
	if purpose == "contact-form" {
		payload := purpose + "|" + issuedText + "|" + encodedNonce
		return issuedText + "." + encodedNonce + "." + tokens.sign(payload), nil
	}
	separator := strings.IndexByte(digest, '|')
	if separator < 0 {
		return "", ErrContactToken
	}
	flags := digest[:separator]
	fieldHash := digest[separator+1:]
	payload := purpose + "|" + issuedText + "|" + encodedNonce + "|" + flags + "|" + fieldHash
	return issuedText + "." + encodedNonce + "." + flags + "." + tokens.sign(payload), nil
}

func (tokens *ContactTokens) verify(purpose, token, digest string, minAge, maxAge time.Duration) error {
	if tokens == nil || minAge < 0 || maxAge <= 0 || minAge > maxAge {
		return ErrContactToken
	}
	parts := strings.Split(token, ".")
	expectedParts := 3
	if purpose == "contact-review" {
		expectedParts = 4
	}
	if len(parts) != expectedParts || len(parts[1]) != 32 || len(parts[len(parts)-1]) != 64 {
		return ErrContactToken
	}
	issued, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || issued < 0 {
		return ErrContactToken
	}
	payload := purpose + "|" + parts[0] + "|" + parts[1]
	if purpose == "contact-review" {
		separator := strings.IndexByte(digest, '|')
		if separator < 0 || parts[2] != digest[:separator] || (parts[2] != "" && parts[2] != "d") || len(digest[separator+1:]) != 64 {
			return ErrContactToken
		}
		payload += "|" + parts[2] + "|" + digest[separator+1:]
	}
	if subtle.ConstantTimeCompare([]byte(parts[len(parts)-1]), []byte(tokens.sign(payload))) != 1 {
		return ErrContactToken
	}
	now := tokens.now().Unix()
	age := now - issued
	if age < int64(minAge/time.Second) || age > int64(maxAge/time.Second) {
		return ErrContactToken
	}
	tokens.mu.Lock()
	defer tokens.mu.Unlock()
	tokens.prune(now)
	if _, exists := tokens.used[parts[1]]; exists || len(tokens.used) >= contactTokenCapacity {
		return ErrContactToken
	}
	tokens.used[parts[1]] = issued + int64(maxAge/time.Second)
	return nil
}

func (tokens *ContactTokens) sign(payload string) string {
	mac := hmac.New(sha256.New, tokens.secret)
	_, _ = mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func (tokens *ContactTokens) prune(now int64) {
	for nonce, expires := range tokens.used {
		if expires < now {
			delete(tokens.used, nonce)
		}
	}
}

func reviewDigest(fields, flags string) string {
	fieldsHash := sha256.Sum256([]byte(fields))
	return flags + "|" + hex.EncodeToString(fieldsHash[:])
}
