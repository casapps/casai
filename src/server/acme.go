package server

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-acme/lego/v5/acme"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/go-acme/lego/v5/certificate"
	"github.com/go-acme/lego/v5/challenge"
	"github.com/go-acme/lego/v5/challenge/tlsalpn01"
	"github.com/go-acme/lego/v5/lego"
	"github.com/go-acme/lego/v5/providers/dns"
	"github.com/go-acme/lego/v5/registration"
)

var dnsProviderEnvironmentMu sync.Mutex
var dnsCredentialVariablePattern = regexp.MustCompile(`\b[A-Z][A-Z0-9]+(?:_[A-Z0-9]+)+\b`)

const letsEncryptStagingDirectoryURL = "https://acme-staging-v02.api.letsencrypt.org/directory"

type acmeSettings struct {
	enabled     bool
	staging     bool
	challenge   string
	email       string
	domains     []string
	dnsProvider string
	dnsCreds    map[string]string
	configDir   string
	fqdn        string
	userAgent   string
}

type acmeUser struct {
	email        string
	key          crypto.Signer
	registration *acme.ExtendedAccount
}

func (user *acmeUser) GetEmail() string { return user.email }

func (user *acmeUser) GetRegistration() *acme.ExtendedAccount { return user.registration }

func (user *acmeUser) GetPrivateKey() crypto.Signer { return user.key }

type acmeManager struct {
	settings         acmeSettings
	settingsMu       sync.RWMutex
	renewalRequired  bool
	settingsVersion  uint64
	mu               sync.RWMutex
	attemptMu        sync.Mutex
	http             map[string]challengeValue
	alpn             map[string]tls.Certificate
	cert             *tls.Certificate
	onDNSIssued      func(time.Time) error
	onAttemptState   func(context.Context, time.Time, *string) error
	onRenewalFailed  func(context.Context, acmeRenewalFailure) error
	onRenewalSuccess func(context.Context, *tls.Certificate)
}

type acmeRenewalFailure struct {
	fqdn      string
	errorCode string
	expiresAt *time.Time
}

type acmeRequestError struct {
	class string
}

func (err acmeRequestError) Error() string {
	return "requesting Let's Encrypt certificate failed"
}

type renewalNoticeLimiter struct {
	mu          sync.Mutex
	lastAttempt time.Time
}

func (limiter *renewalNoticeLimiter) CanSend(now time.Time) bool {
	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	return limiter.lastAttempt.IsZero() || now.Sub(limiter.lastAttempt) >= 24*time.Hour
}

func (limiter *renewalNoticeLimiter) MarkAttempted(now time.Time) {
	limiter.mu.Lock()
	limiter.lastAttempt = now
	limiter.mu.Unlock()
}

func (limiter *renewalNoticeLimiter) Reset() {
	limiter.mu.Lock()
	limiter.lastAttempt = time.Time{}
	limiter.mu.Unlock()
}

type challengeValue struct {
	domain string
	value  string
}

func newACMEManager(settings acmeSettings) (*acmeManager, error) {
	settings, err := normalizeACMESettings(settings)
	if err != nil {
		return nil, err
	}
	if !settings.enabled {
		return nil, nil
	}
	return newACMEManagerState(settings), nil
}

func newDormantACMEManager(settings acmeSettings) (*acmeManager, error) {
	settings.enabled = false
	normalized, err := normalizeACMESettings(settings)
	if err != nil {
		return nil, err
	}
	return newACMEManagerState(normalized), nil
}

func newACMEManagerState(settings acmeSettings) *acmeManager {
	return &acmeManager{settings: settings, http: make(map[string]challengeValue), alpn: make(map[string]tls.Certificate)}
}

func normalizeACMESettings(settings acmeSettings) (acmeSettings, error) {
	settings.domains = append([]string(nil), settings.domains...)
	settings.dnsCreds = cloneStringMap(settings.dnsCreds)
	if !settings.enabled {
		return settings, nil
	}
	settings.challenge = strings.ToLower(strings.TrimSpace(settings.challenge))
	if settings.challenge != "http-01" && settings.challenge != "tls-alpn-01" && settings.challenge != "dns-01" {
		return acmeSettings{}, errors.New("unsupported Let's Encrypt challenge type")
	}
	if len(settings.domains) == 0 {
		return acmeSettings{}, errors.New("let's Encrypt requires at least one configured domain")
	}
	if len(settings.domains) > 100 {
		return acmeSettings{}, errors.New("let's Encrypt accepts at most 100 domains")
	}
	seenDomains := make(map[string]struct{}, len(settings.domains))
	for index, domain := range settings.domains {
		domain = strings.TrimSpace(strings.ToLower(domain))
		if strings.ContainsAny(domain, "/?#@") || strings.Contains(domain, "://") {
			return acmeSettings{}, errors.New("let's Encrypt domain configuration contains an invalid host")
		}
		validationHost := strings.TrimPrefix(domain, "*.")
		validationHost = normalizeFQDN(validationHost)
		if !validRedirectHost(validationHost) || strings.Contains(domain, "*") && !strings.HasPrefix(domain, "*.") {
			return acmeSettings{}, errors.New("let's Encrypt domain configuration contains an invalid host")
		}
		canonical := validationHost
		if strings.HasPrefix(domain, "*.") {
			canonical = "*." + validationHost
		}
		if _, exists := seenDomains[canonical]; exists {
			return acmeSettings{}, errors.New("let's Encrypt domain configuration contains duplicates")
		}
		seenDomains[canonical] = struct{}{}
		settings.domains[index] = canonical
	}
	if settings.challenge == "dns-01" {
		if strings.TrimSpace(settings.dnsProvider) == "" {
			return acmeSettings{}, errors.New("DNS-01 requires ssl.letsencrypt.dns.provider")
		}
		if _, err := newDNSChallengeProvider(settings.dnsProvider, settings.dnsCreds); err != nil {
			return acmeSettings{}, err
		}
	}
	return settings, nil
}

func (manager *acmeManager) Reconfigure(settings acmeSettings) error {
	if manager == nil {
		return nil
	}
	normalized, err := normalizeACMESettings(settings)
	if err != nil {
		return err
	}
	manager.attemptMu.Lock()
	defer manager.attemptMu.Unlock()
	manager.settingsMu.Lock()
	defer manager.settingsMu.Unlock()
	previous := manager.settings
	if reflect.DeepEqual(previous, normalized) {
		return nil
	}
	manager.settings = normalized
	manager.settingsVersion++
	if normalized.enabled && (!previous.enabled || !sameStringSet(previous.domains, normalized.domains)) {
		manager.renewalRequired = true
	}
	return nil
}

func cloneStringMap(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	cloned := make(map[string]string, len(values))
	for key, value := range values {
		cloned[key] = value
	}
	return cloned
}

func cloneACMESettings(settings acmeSettings) acmeSettings {
	settings.domains = append([]string(nil), settings.domains...)
	settings.dnsCreds = cloneStringMap(settings.dnsCreds)
	return settings
}

func sameStringSet(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	leftCopy := append([]string(nil), left...)
	rightCopy := append([]string(nil), right...)
	sort.Strings(leftCopy)
	sort.Strings(rightCopy)
	for index := range leftCopy {
		if leftCopy[index] != rightCopy[index] {
			return false
		}
	}
	return true
}

func newDNSChallengeProvider(name string, credentials map[string]string) (challenge.Provider, error) {
	if strings.EqualFold(strings.TrimSpace(name), "dnsupdate") {
		name = "rfc2136"
	}
	dnsProviderEnvironmentMu.Lock()
	defer dnsProviderEnvironmentMu.Unlock()
	previous := make(map[string]string, len(credentials))
	wasSet := make(map[string]bool, len(credentials))
	for key := range credentials {
		previous[key], wasSet[key] = os.LookupEnv(key)
	}
	defer func() {
		for key := range credentials {
			if wasSet[key] {
				_ = os.Setenv(key, previous[key])
			} else {
				_ = os.Unsetenv(key)
			}
		}
	}()
	for key, value := range credentials {
		if err := os.Setenv(key, value); err != nil {
			return nil, fmt.Errorf("setting DNS provider environment variable %s: %w", key, err)
		}
	}
	provider, err := dns.NewDNSChallengeProviderByName(name)
	if err != nil {
		return nil, dnsProviderConfigurationError(name, err)
	}
	return provider, nil
}

func dnsProviderConfigurationError(name string, cause error) error {
	variables := dnsCredentialVariablePattern.FindAllString(cause.Error(), -1)
	variables = uniqueSorted(variables)
	if len(variables) == 0 {
		return fmt.Errorf("DNS provider %q could not be configured", name)
	}
	return fmt.Errorf("DNS provider %q could not be configured; check variable %s", name, strings.Join(variables, ", "))
}

func uniqueSorted(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	unique := make([]string, 0, len(values))
	for _, value := range values {
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		unique = append(unique, value)
	}
	sort.Strings(unique)
	return unique
}

func (manager *acmeManager) HTTPHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if strings.HasPrefix(request.URL.Path, "/.well-known/acme-challenge/") {
			token := strings.TrimPrefix(request.URL.Path, "/.well-known/acme-challenge/")
			if token != "" && !strings.Contains(token, "/") {
				manager.mu.RLock()
				entry, ok := manager.http[token]
				manager.mu.RUnlock()
				if ok && strings.EqualFold(requestRedirectHost(request.Host, []string{entry.domain}), entry.domain) {
					if request.Method != http.MethodGet && request.Method != http.MethodHead {
						writer.Header().Set("Allow", "GET, HEAD")
						http.Error(writer, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
						return
					}
					writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
					writer.Header().Set("Cache-Control", "no-store")
					writer.Header().Set("Content-Length", strconv.Itoa(len(entry.value)))
					writer.WriteHeader(http.StatusOK)
					if request.Method == http.MethodGet {
						_, _ = writer.Write([]byte(entry.value))
					}
					return
				}
			}
		}
		next.ServeHTTP(writer, request)
	})
}

func (manager *acmeManager) Present(ctx context.Context, domain, token, keyAuth string) error {
	manager.settingsMu.RLock()
	challengeType := manager.settings.challenge
	manager.settingsMu.RUnlock()
	if challengeType == "http-01" {
		manager.mu.Lock()
		manager.http[token] = challengeValue{domain: normalizeFQDN(domain), value: keyAuth}
		manager.mu.Unlock()
		return nil
	}
	if challengeType == "tls-alpn-01" {
		certificate, err := tlsalpn01.ChallengeCert(domain, keyAuth)
		if err != nil {
			return fmt.Errorf("creating TLS-ALPN challenge certificate: %w", err)
		}
		manager.mu.Lock()
		manager.alpn[normalizeFQDN(domain)] = *certificate
		manager.mu.Unlock()
		return nil
	}
	return errors.New("challenge provider is not configured")
}

func (manager *acmeManager) CleanUp(_ context.Context, domain, token, _ string) error {
	manager.settingsMu.RLock()
	challengeType := manager.settings.challenge
	manager.settingsMu.RUnlock()
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if challengeType == "http-01" {
		delete(manager.http, token)
	}
	if challengeType == "tls-alpn-01" {
		delete(manager.alpn, normalizeFQDN(domain))
	}
	return nil
}

func (manager *acmeManager) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	if containsString(hello.SupportedProtos, tlsalpn01.ACMETLS1Protocol) {
		if certificate, ok := manager.alpn[normalizeFQDN(hello.ServerName)]; ok {
			return &certificate, nil
		}
	}
	if manager.cert != nil {
		return manager.cert, nil
	}
	return nil, errors.New("server TLS certificate is not available")
}

func (manager *acmeManager) currentCertificate() *tls.Certificate {
	if manager == nil {
		return nil
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	return manager.cert
}

func (manager *acmeManager) EnsureCertificate(ctx context.Context) error {
	return manager.ensureCertificate(ctx, false)
}

func (manager *acmeManager) RenewCertificate(ctx context.Context) error {
	return manager.ensureCertificate(ctx, true)
}

func (manager *acmeManager) ensureCertificate(ctx context.Context, renewal bool) error {
	if manager == nil {
		return nil
	}
	manager.attemptMu.Lock()
	defer manager.attemptMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	manager.settingsMu.RLock()
	settings := cloneACMESettings(manager.settings)
	forceRenewal := manager.renewalRequired
	settingsVersion := manager.settingsVersion
	manager.settingsMu.RUnlock()
	if !settings.enabled {
		return nil
	}
	manager.mu.RLock()
	if !forceRenewal && manager.cert != nil && manager.cert.Leaf != nil && time.Until(manager.cert.Leaf.NotAfter) > 30*24*time.Hour {
		manager.mu.RUnlock()
		if renewal && manager.onRenewalSuccess != nil {
			manager.onRenewalSuccess(ctx, nil)
		}
		return nil
	}
	manager.mu.RUnlock()
	attemptedAt := time.Now().UTC()
	if manager.onAttemptState != nil {
		if err := manager.onAttemptState(ctx, attemptedAt, nil); err != nil {
			return fmt.Errorf("recording ACME attempt time: %w", err)
		}
	}
	if err := manager.obtainCertificate(ctx, settings); err != nil {
		code := acmeErrorClass(err)
		if manager.onAttemptState != nil {
			if stateErr := manager.onAttemptState(ctx, attemptedAt, &code); stateErr != nil {
				err = errors.Join(err, fmt.Errorf("recording ACME failure state: %w", stateErr))
			}
		}
		if renewal && manager.onRenewalFailed != nil {
			failure := manager.renewalFailure(code, settings)
			if notifyErr := manager.onRenewalFailed(ctx, failure); notifyErr != nil {
				err = errors.Join(err, fmt.Errorf("recording ACME renewal failure event: %w", notifyErr))
			}
		}
		return err
	}
	manager.settingsMu.Lock()
	if manager.settingsVersion == settingsVersion {
		manager.renewalRequired = false
	}
	manager.settingsMu.Unlock()
	if manager.onAttemptState != nil {
		cleared := ""
		if err := manager.onAttemptState(ctx, attemptedAt, &cleared); err != nil {
			return fmt.Errorf("clearing ACME failure state: %w", err)
		}
	}
	if renewal && manager.onRenewalSuccess != nil {
		manager.mu.RLock()
		certificate := manager.cert
		manager.mu.RUnlock()
		manager.onRenewalSuccess(ctx, certificate)
	}
	return nil
}

func (manager *acmeManager) obtainCertificate(ctx context.Context, settings acmeSettings) error {
	user, err := manager.loadUser(ctx, settings)
	if err != nil {
		return err
	}
	configuration := acmeClientConfig(user, settings)
	client, err := lego.NewClient(configuration)
	if err != nil {
		return fmt.Errorf("creating ACME client: %w", err)
	}
	switch settings.challenge {
	case "http-01":
		if err := client.Challenge.SetHTTP01Provider(manager); err != nil {
			return fmt.Errorf("setting HTTP-01 provider: %w", err)
		}
	case "tls-alpn-01":
		if err := client.Challenge.SetTLSALPN01Provider(manager); err != nil {
			return fmt.Errorf("setting TLS-ALPN-01 provider: %w", err)
		}
	case "dns-01":
		provider, err := newDNSChallengeProvider(settings.dnsProvider, settings.dnsCreds)
		if err != nil {
			return err
		}
		if err := client.Challenge.SetDNS01Provider(provider); err != nil {
			return fmt.Errorf("setting DNS-01 provider: %w", err)
		}
	}
	request := certificate.ObtainRequest{Domains: append([]string(nil), settings.domains...), Bundle: true}
	if settings.email != "" {
		request.EmailAddresses = []string{settings.email}
	}
	resource, err := client.Certificate.Obtain(ctx, request)
	if err != nil {
		return acmeRequestError{class: acmeErrorClass(err)}
	}
	if err := manager.saveCertificate(resource, settings); err != nil {
		return err
	}
	if settings.challenge == "dns-01" && manager.onDNSIssued != nil {
		if err := manager.onDNSIssued(time.Now().UTC()); err != nil {
			return fmt.Errorf("recording DNS challenge validation: %w", err)
		}
	}
	return nil
}

func acmeClientConfig(user *acmeUser, settings acmeSettings) *lego.Config {
	configuration := lego.NewConfig(user)
	configuration.UserAgent = settings.userAgent
	if settings.staging {
		configuration.CADirURL = letsEncryptStagingDirectoryURL
	}
	return configuration
}

func (manager *acmeManager) renewalFailure(code string, settings acmeSettings) acmeRenewalFailure {
	failure := acmeRenewalFailure{fqdn: settings.fqdn, errorCode: code}
	manager.mu.RLock()
	if manager.cert != nil && manager.cert.Leaf != nil {
		expiresAt := manager.cert.Leaf.NotAfter.UTC()
		failure.expiresAt = &expiresAt
	}
	manager.mu.RUnlock()
	return failure
}

func acmeErrorClass(err error) string {
	var requestError acmeRequestError
	if errors.As(err, &requestError) && requestError.class != "" {
		return requestError.class
	}
	detail := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, context.DeadlineExceeded), strings.Contains(detail, "timeout"):
		return "timeout"
	case strings.Contains(detail, "rate limit"), strings.Contains(detail, "too many requests"):
		return "rate_limited"
	case strings.Contains(detail, "dns"), strings.Contains(detail, "challenge"):
		return "challenge_failed"
	case strings.Contains(detail, "registration"), strings.Contains(detail, "account"):
		return "account_failed"
	case strings.Contains(detail, "certificate"):
		return "certificate_failed"
	case strings.Contains(detail, "network"), strings.Contains(detail, "connection"):
		return "network_failed"
	default:
		return "issuance_failed"
	}
}

func (manager *acmeManager) loadUser(ctx context.Context, settings acmeSettings) (*acmeUser, error) {
	accountDir := filepath.Join(settings.configDir, "ssl", "letsencrypt")
	if err := os.MkdirAll(accountDir, 0o700); err != nil {
		return nil, fmt.Errorf("creating ACME account directory: %w", err)
	}
	if err := os.Chmod(accountDir, 0o700); err != nil {
		return nil, fmt.Errorf("protecting ACME account directory: %w", err)
	}
	keyPath := filepath.Join(accountDir, "account.key")
	keyInfo, keyStatErr := os.Lstat(keyPath)
	var key crypto.Signer
	if keyStatErr == nil {
		if !keyInfo.Mode().IsRegular() || keyInfo.Mode().Perm() != 0o600 {
			return nil, errors.New("stored ACME account key must be a regular file with mode 0600")
		}
		keyBytes, readErr := os.ReadFile(keyPath)
		if readErr != nil {
			return nil, fmt.Errorf("reading ACME account key: %w", readErr)
		}
		parsedKey, parseErr := certcrypto.ParsePEMPrivateKey(keyBytes)
		if parseErr != nil {
			return nil, errors.New("stored ACME account key is invalid")
		}
		key = parsedKey
	} else if os.IsNotExist(keyStatErr) {
		created, keyErr := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if keyErr != nil {
			return nil, errors.New("generating ACME account key failed")
		}
		encoded, marshalErr := x509.MarshalPKCS8PrivateKey(created)
		if marshalErr != nil {
			return nil, errors.New("encoding ACME account key failed")
		}
		keyBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded})
		if writeErr := writePrivateFile(keyPath, keyBytes); writeErr != nil {
			return nil, writeErr
		}
		key = created
	} else {
		return nil, fmt.Errorf("checking ACME account key: %w", keyStatErr)
	}
	user := &acmeUser{email: settings.email, key: key}
	accountPath := filepath.Join(accountDir, "account.json")
	accountBytes, readErr := os.ReadFile(accountPath)
	if readErr == nil {
		if err := json.Unmarshal(accountBytes, &user.registration); err != nil {
			return nil, errors.New("stored ACME registration is invalid")
		}
		return user, nil
	}
	if !os.IsNotExist(readErr) {
		return nil, fmt.Errorf("reading ACME registration: %w", readErr)
	}
	configuration := acmeClientConfig(user, settings)
	client, err := lego.NewClient(configuration)
	if err != nil {
		return nil, fmt.Errorf("creating ACME registration client: %w", err)
	}
	registration, err := client.Registration.Register(ctx, registration.RegisterOptions{TermsOfServiceAgreed: true})
	if err != nil {
		return nil, errors.New("registering Let's Encrypt account failed")
	}
	user.registration = registration
	encoded, err := json.Marshal(registration)
	if err != nil {
		return nil, errors.New("encoding ACME registration failed")
	}
	if err := writePrivateFile(accountPath, encoded); err != nil {
		return nil, err
	}
	return user, nil
}

func (manager *acmeManager) saveCertificate(resource *certificate.Resource, settings acmeSettings) error {
	validated, err := tls.X509KeyPair(resource.Certificate, resource.PrivateKey)
	if err != nil || len(validated.Certificate) == 0 {
		return errors.New("ACME returned an invalid certificate and key pair")
	}
	leaf, err := x509.ParseCertificate(validated.Certificate[0])
	if err != nil {
		return errors.New("ACME returned an invalid leaf certificate")
	}
	domain := settings.fqdn
	if domain == "" {
		domain = strings.TrimPrefix(settings.domains[0], "*.")
	}
	directory := filepath.Join(settings.configDir, "ssl", "letsencrypt", domain)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("creating certificate directory: %w", err)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return fmt.Errorf("protecting certificate directory: %w", err)
	}
	keyPath := filepath.Join(directory, "privkey.pem")
	certPath := filepath.Join(directory, "fullchain.pem")
	if err := writePrivateFile(keyPath, resource.PrivateKey); err != nil {
		return err
	}
	if err := writePrivateFile(certPath, resource.Certificate); err != nil {
		return err
	}
	loaded, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return fmt.Errorf("loading issued certificate: %w", err)
	}
	loaded.Leaf = leaf
	manager.mu.Lock()
	manager.cert = &loaded
	manager.mu.Unlock()
	return nil
}

func writePrivateFile(path string, contents []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".acme-*")
	if err != nil {
		return fmt.Errorf("creating private ACME file: %w", err)
	}
	defer func() {
		_ = os.Remove(temporary.Name())
	}()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("protecting private ACME file: %w", err)
	}
	if _, err := temporary.Write(contents); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("writing private ACME file: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("syncing private ACME file: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("closing private ACME file: %w", err)
	}
	if err := os.Rename(temporary.Name(), path); err != nil {
		return fmt.Errorf("replacing private ACME file: %w", err)
	}
	return nil
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
