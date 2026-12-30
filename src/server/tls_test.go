package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTLSSettingsUseManualCertificateForHTTPSListeners(t *testing.T) {
	configDir := t.TempDir()
	certPath, keyPath := writeTestCertificate(t, configDir, "app.example.test")
	settings := tlsSettings{
		certPath: certPath,
		keyPath:  keyPath,
		fqdn:     "app.example.test",
	}
	if config, err := settings.configForListeners([]int{8080}); err != nil || config != nil {
		t.Fatal("single HTTP listener unexpectedly enabled TLS")
	}
	if config, err := settings.configForListeners([]int{8080, 8443}); err != nil || config == nil {
		t.Fatal("dual-port listeners did not enable TLS")
	} else if config.MinVersion == 0 {
		t.Fatal("TLS minimum version was not set")
	}
}

func TestReadTLSSettingsAppliesOrderedDropIns(t *testing.T) {
	t.Setenv("DOMAIN", "configured.example.test")
	configDir := t.TempDir()
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "server:\n  fqdn: configured.example.test\nssl:\n  enabled: true\n  cert: cert.pem\n  key: key.pem\n  min_version: TLS1.3\n")
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeServerConfig(t, filepath.Join(dropInDir, "20-tls.yml"), "ssl:\n  enabled: false\n  min_version: TLS1.2\n")
	settings, err := readTLSSettings(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if settings.enabled {
		t.Fatal("later drop-in did not disable ssl.enabled")
	}
	if settings.certPath != filepath.Join(configDir, "cert.pem") || settings.keyPath != filepath.Join(configDir, "key.pem") {
		t.Fatalf("certificate paths = %q, %q; want config-relative paths", settings.certPath, settings.keyPath)
	}
	if settings.minVersion != 0x0303 {
		t.Fatalf("minimum TLS version = %d, want TLS 1.2", settings.minVersion)
	}
	if settings.fqdn != "configured.example.test" {
		t.Fatalf("FQDN = %q, want configured.example.test", settings.fqdn)
	}
}

func TestReadTLSSettingsLoadsHSTSAndOwnDomainList(t *testing.T) {
	t.Setenv("DOMAIN", "primary.example.test,alias.example.test")
	configDir := t.TempDir()
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "server:\n  fqdn: informational.example.test\nweb:\n  hsts:\n    enabled: false\n    max_age_seconds: 31536000\n    include_subdomains: false\n    preload: false\n")
	settings, err := readTLSSettings(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if settings.fqdn != "primary.example.test" || len(settings.ownHosts) != 2 || settings.ownHosts[1] != "alias.example.test" {
		t.Fatalf("resolved hosts = %q, %#v; want DOMAIN hosts", settings.fqdn, settings.ownHosts)
	}
	if settings.hstsEnabled || settings.hstsMaxAgeSeconds != 31536000 || settings.hstsIncludeSubdomains || settings.hstsPreload {
		t.Fatalf("HSTS settings = %#v, want configured values", settings)
	}
}

func TestReadTLSSettingsRecognizesBooleanEnabled(t *testing.T) {
	t.Setenv("DOMAIN", "")
	configDir := t.TempDir()
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "ssl:\n  enabled: true\n")
	settings, err := readTLSSettings(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.enabled {
		t.Fatal("readTLSSettings() ignored boolean ssl.enabled: true")
	}
}

func TestReadCertificateRejectsHostnameMismatch(t *testing.T) {
	certPath, keyPath := writeTestCertificate(t, t.TempDir(), "app.example.test")
	if _, err := readCertificate(certPath, keyPath, "other.example.test", time.Now()); err == nil {
		t.Fatal("readCertificate accepted a hostname mismatch")
	}
}

func TestReadCertificateRequiresHostname(t *testing.T) {
	certPath, keyPath := writeTestCertificate(t, t.TempDir(), "app.example.test")
	if _, err := readCertificate(certPath, keyPath, "", time.Now()); err == nil {
		t.Fatal("readCertificate accepted a certificate without a hostname")
	}
}

func TestDualPortRedirectUsesConfiguredHostAndPreservesRequest(t *testing.T) {
	handler := dualPortRedirectHandler(http.NotFoundHandler(), "app.example.test", []string{"app.example.test"}, 8443)
	req := httptest.NewRequest(http.MethodPost, "http://attacker.example/route?q=one", strings.NewReader("payload"))
	req.RemoteAddr = "198.51.100.2:4000"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusPermanentRedirect {
		t.Fatalf("status = %d, want 308", response.Code)
	}
	if got := response.Header().Get("Location"); got != "https://app.example.test:8443/route?q=one" {
		t.Fatalf("Location = %q, want configured HTTPS host and original request target", got)
	}
}

func TestDualPortRedirectUsesOwnRequestHost(t *testing.T) {
	handler := dualPortRedirectHandler(http.NotFoundHandler(), "app.example.test", []string{"app.example.test", "alias.example.test"}, 8443)
	req := httptest.NewRequest(http.MethodGet, "http://alias.example.test:80/route", nil)
	req.RemoteAddr = "198.51.100.2:4000"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if got := response.Header().Get("Location"); got != "https://alias.example.test:8443/route" {
		t.Fatalf("Location = %q, want redirect to the validated own request host", got)
	}
}

func TestDualPortRedirectKeepsLocalAndOverlayRequestsOnHTTP(t *testing.T) {
	handler := dualPortRedirectHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), "app.example.test", []string{"app.example.test"}, 443)
	for _, test := range []struct {
		name       string
		remoteAddr string
		host       string
	}{
		{name: "loopback", remoteAddr: "127.0.0.1:4000", host: "app.example.test"},
		{name: "onion", remoteAddr: "198.51.100.2:4000", host: "service.onion"},
		{name: "i2p", remoteAddr: "198.51.100.2:4000", host: "service.i2p"},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://"+test.host+"/server/healthz", nil)
			req.RemoteAddr = test.remoteAddr
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want plain HTTP handler result", response.Code)
			}
		})
	}
}

func TestDualPortRedirectBracketsIPv6Host(t *testing.T) {
	handler := dualPortRedirectHandler(http.NotFoundHandler(), "2001:db8::1", []string{"2001:db8::1"}, 8443)
	req := httptest.NewRequest(http.MethodGet, "http://attacker.example/", nil)
	req.RemoteAddr = "198.51.100.2:4000"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if got := response.Header().Get("Location"); got != "https://[2001:db8::1]:8443/" {
		t.Fatalf("Location = %q, want bracketed IPv6 HTTPS address", got)
	}
}

func TestHSTSUsesConfiguredSettings(t *testing.T) {
	tests := []struct {
		name     string
		settings tlsSettings
		want     string
	}{
		{
			name: "default",
			settings: tlsSettings{
				hstsEnabled:           true,
				hstsMaxAgeSeconds:     63072000,
				hstsIncludeSubdomains: true,
				hstsPreload:           true,
			},
			want: "max-age=63072000; includeSubDomains; preload",
		},
		{
			name: "disabled",
			settings: tlsSettings{
				hstsEnabled:       false,
				hstsMaxAgeSeconds: 63072000,
			},
		},
		{
			name: "below preload threshold",
			settings: tlsSettings{
				hstsEnabled:       true,
				hstsMaxAgeSeconds: 31535999,
				hstsPreload:       true,
			},
			want: "max-age=31535999",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			hstsHandler(http.NotFoundHandler(), test.settings).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "https://app.example.test/", nil))
			if got := response.Header().Get("Strict-Transport-Security"); got != test.want {
				t.Fatalf("HSTS = %q, want %q", got, test.want)
			}
		})
	}
}

func TestTLSMinVersionAcceptsOnlySupportedVersions(t *testing.T) {
	for _, test := range []struct {
		value string
		want  uint16
	}{
		{value: "TLS1.2", want: 0x0303},
		{value: "TLS1.3", want: 0x0304},
	} {
		got, err := tlsMinVersion(test.value)
		if err != nil || got != test.want {
			t.Fatalf("tlsMinVersion(%q) = %d, %v; want %d, nil", test.value, got, err, test.want)
		}
	}
	if _, err := tlsMinVersion("TLS1.1"); err == nil {
		t.Fatal("tlsMinVersion accepted TLS1.1")
	}
}

func writeTestCertificate(t *testing.T, directory, hostname string) (string, string) {
	t.Helper()
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: hostname},
		DNSNames:     []string{hostname},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &privateKey.PublicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	certPath := filepath.Join(directory, "cert.pem")
	keyPath := filepath.Join(directory, "key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}
