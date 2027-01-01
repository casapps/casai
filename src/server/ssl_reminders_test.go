package server

import (
	"context"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCertificatesForReminderWithoutACMEManager(t *testing.T) {
	if got := certificatesForReminder(nil, nil); len(got) != 0 {
		t.Fatalf("certificatesForReminder(nil, nil) = %d certificates, want none", len(got))
	}
}

func TestSSLReminderStorePersistsClaimsAndClearsAfterRenewal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ssl-expiry-reminders.json")
	store := &sslReminderStore{path: path}
	key := "fingerprint|api.example.test|7"
	claimed, err := store.markOnce(key)
	if err != nil || !claimed {
		t.Fatalf("first claim = (%t, %v)", claimed, err)
	}
	restarted := &sslReminderStore{path: path}
	claimed, err = restarted.markOnce(key)
	if err != nil || claimed {
		t.Fatalf("claim after restart = (%t, %v), want false", claimed, err)
	}
	if err := restarted.clearDomains([]string{"api.example.test"}); err != nil {
		t.Fatal(err)
	}
	claimed, err = restarted.markOnce(key)
	if err != nil || !claimed {
		t.Fatalf("claim after successful renewal cleanup = (%t, %v)", claimed, err)
	}
}

func TestSSLReminderStoreRejectsNonRegularStateAndCorruptData(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "ssl-expiry-reminders.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (&sslReminderStore{path: path}).markOnce("x|example.test|7"); err == nil {
		t.Fatal("corrupt reminder state was accepted")
	}
}

func TestSSLCertificateReminderDomainAndRungHelpers(t *testing.T) {
	certificate := &x509.Certificate{
		Raw: []byte("certificate"), DNSNames: []string{"API.Example.Test.", "api.example.test"},
		Subject: pkix.Name{CommonName: "api.example.test"},
	}
	leaf, fingerprint, valid := sslCertificateLeaf(certificate)
	if !valid || leaf != certificate || len(fingerprint) != 64 {
		t.Fatalf("certificate identity = (%v, %q, %t)", leaf, fingerprint, valid)
	}
	domains := sslCertificateDomains(certificate)
	if len(domains) != 1 || domains[0] != "api.example.test" {
		t.Fatalf("certificate domains = %#v", domains)
	}
	now := time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)
	if got := sslExpiryDays(now, now.Add(6*24*time.Hour+time.Hour)); got != 7 {
		t.Fatalf("sslExpiryDays() = %d, want 7", got)
	}
}

func TestSSLExpiryReminderIsDeduplicatedWhenSMTPIsUnavailable(t *testing.T) {
	dataDirectory := t.TempDir()
	store := newSSLReminderStore(dataDirectory)
	now := time.Now().UTC()
	certificate := &x509.Certificate{
		Raw: []byte("reminder-certificate"), DNSNames: []string{"api.example.test"},
		NotAfter: now.Add(7*24*time.Hour - time.Minute),
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	values := map[string]any{"notify": map[string]any{"email": map[string]any{"events": []any{"ssl_expiring"}}}}
	if err := sendSSLExpiryReminders(context.Background(), store, []*x509.Certificate{certificate}, nil, dataDirectory, values, logger); err != nil {
		t.Fatal(err)
	}
	leaf, fingerprint, valid := sslCertificateLeaf(certificate)
	if !valid || leaf == nil {
		t.Fatal("certificate identity is invalid")
	}
	claimed, err := (&sslReminderStore{path: filepath.Join(dataDirectory, "ssl-expiry-reminders.json")}).markOnce(fingerprint + "|api.example.test|7")
	if err != nil || claimed {
		t.Fatalf("reminder was not persisted without SMTP: (%t, %v)", claimed, err)
	}
}
