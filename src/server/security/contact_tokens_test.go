package security

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestContactFormTokenIsSingleUseAndAgeBounded(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tokens, err := NewContactTokens([]byte("installation secret"), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	issued, err := tokens.IssueForm()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(issued, ".") || tokens.VerifyForm(issued, 3*time.Second, 12*time.Hour) == nil {
		t.Fatal("form token passed before the minimum fill time")
	}
	now = now.Add(3 * time.Second)
	if err := tokens.VerifyForm(issued, 3*time.Second, 12*time.Hour); err != nil {
		t.Fatalf("valid form token was rejected: %v", err)
	}
	if err := tokens.VerifyForm(issued, 3*time.Second, 12*time.Hour); !errors.Is(err, ErrContactToken) {
		t.Fatalf("replayed form token error = %v", err)
	}
}

func TestContactReviewTokenBindsFieldsAndHoneypotFlag(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tokens, err := NewContactTokens([]byte("installation secret"), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	issued, err := tokens.IssueReview("normalized fields", "d")
	if err != nil {
		t.Fatal(err)
	}
	if err := tokens.VerifyReview(issued, "normalized fields", "", 2*time.Second, 900*time.Second); err == nil {
		t.Fatal("review token accepted a changed honeypot flag")
	}
	now = now.Add(2 * time.Second)
	if err := tokens.VerifyReview(issued, "changed fields", "d", 2*time.Second, 900*time.Second); err == nil {
		t.Fatal("review token accepted changed fields")
	}
	if err := tokens.VerifyReview(issued, "normalized fields", "d", 2*time.Second, 900*time.Second); err != nil {
		t.Fatalf("valid review token was rejected: %v", err)
	}
	if _, err := tokens.IssueReview("normalized fields", "unexpected"); !errors.Is(err, ErrContactToken) {
		t.Fatalf("unexpected review flags error = %v", err)
	}
}
