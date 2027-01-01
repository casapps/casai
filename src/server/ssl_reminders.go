package server

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type sslReminderStore struct {
	mu   sync.Mutex
	path string
}

type sslReminderState struct {
	Sent map[string]bool `json:"sent"`
}

func newSSLReminderStore(dataDirectory string) *sslReminderStore {
	return &sslReminderStore{path: filepath.Join(dataDirectory, "ssl-expiry-reminders.json")}
}

func (store *sslReminderStore) markOnce(key string) (bool, error) {
	return store.updateOnce(key)
}

func (store *sslReminderStore) clearDomains(domains []string) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	state, err := store.read()
	if err != nil {
		return err
	}
	for key := range state.Sent {
		for _, domain := range domains {
			if strings.Contains(key, "|"+strings.ToLower(domain)+"|") {
				delete(state.Sent, key)
				break
			}
		}
	}
	return store.write(state)
}

func (store *sslReminderStore) updateOnce(key string) (bool, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	state, err := store.read()
	if err != nil {
		return false, err
	}
	if state.Sent[key] {
		return false, nil
	}
	state.Sent[key] = true
	if err := store.write(state); err != nil {
		return false, err
	}
	return true, nil
}

func (store *sslReminderStore) read() (sslReminderState, error) {
	state := sslReminderState{Sent: make(map[string]bool)}
	info, err := os.Lstat(store.path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return state, errors.New("SSL reminder state must be a regular file")
		}
		content, readErr := os.ReadFile(store.path)
		if readErr != nil {
			return state, readErr
		}
		if len(content) > 1<<20 {
			return state, errors.New("SSL reminder state exceeds 1 MiB")
		}
		if decodeErr := json.Unmarshal(content, &state); decodeErr != nil {
			return state, fmt.Errorf("decode SSL reminder state: %w", decodeErr)
		}
		if state.Sent == nil {
			state.Sent = make(map[string]bool)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return state, err
	}
	return state, nil
}

func (store *sslReminderStore) write(state sslReminderState) error {
	content, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(store.path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(store.path), ".ssl-expiry-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(content); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, store.path); err != nil {
		return err
	}
	return nil
}

func sslCertificateLeaf(certificate *x509.Certificate) (*x509.Certificate, string, bool) {
	if certificate == nil || len(certificate.Raw) == 0 {
		return nil, "", false
	}
	fingerprint := sha256.Sum256(certificate.Raw)
	return certificate, hex.EncodeToString(fingerprint[:]), true
}

func sslCertificateDomains(certificate *x509.Certificate) []string {
	domains := make([]string, 0, len(certificate.DNSNames)+1)
	seen := make(map[string]bool)
	for _, value := range append(append([]string(nil), certificate.DNSNames...), certificate.Subject.CommonName) {
		domain := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(value, ".")))
		if domain == "" || seen[domain] {
			continue
		}
		seen[domain] = true
		domains = append(domains, domain)
	}
	return domains
}

func sslExpiryDays(now, expiry time.Time) int {
	remaining := expiry.Sub(now)
	if remaining <= 0 {
		return 0
	}
	return int((remaining + 24*time.Hour - 1) / (24 * time.Hour))
}
