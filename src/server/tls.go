package server

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/casapps/casai/src/config"
	"github.com/go-acme/lego/v5/challenge/tlsalpn01"
)

type tlsSettings struct {
	enabled               bool
	certPath              string
	keyPath               string
	minVersion            uint16
	fqdn                  string
	ownHosts              []string
	hstsEnabled           bool
	hstsMaxAgeSeconds     int64
	hstsIncludeSubdomains bool
	hstsPreload           bool
	configDir             string
	letsEncrypt           acmeSettings
	acme                  *acmeManager
}

func readTLSSettings(configDir string) (tlsSettings, error) {
	settings := tlsSettings{
		minVersion:            tls.VersionTLS12,
		hstsEnabled:           true,
		hstsMaxAgeSeconds:     63072000,
		hstsIncludeSubdomains: true,
		hstsPreload:           true,
		configDir:             configDir,
	}
	values, err := config.LoadFiles(configDir, config.DefaultValues(), config.ExplicitEmptyKeys(), startupPermissionWarning)
	if err != nil {
		return settings, err
	}
	dnsCredentials, err := config.LoadDNSCredentials(configDir, startupPermissionWarning)
	if err != nil {
		return settings, err
	}
	if imported, importErr := config.ImportRFC2136KeyFile(configDir, dnsCredentials, startupPermissionWarning); importErr != nil {
		fmt.Fprintf(os.Stderr, "ERROR DNSUPDATE_TSIG_FILE %s: %s\n", dnsCredentials["DNSUPDATE_TSIG_FILE"], importErr)
	} else if len(imported) > 0 {
		for name, value := range imported {
			dnsCredentials[name] = value
		}
	}
	delete(dnsCredentials, "DNSUPDATE_TSIG_FILE")
	ssl, _ := values["ssl"].(map[string]any)
	settings.enabled, _ = ssl["enabled"].(bool)
	letsencrypt, _ := ssl["letsencrypt"].(map[string]any)
	settings.letsEncrypt = acmeSettings{
		enabled:     configBoolean(letsencrypt["enabled"]),
		staging:     configBoolean(letsencrypt["staging"]),
		challenge:   configString(letsencrypt["challenge"], "http-01"),
		email:       configString(letsencrypt["email"], ""),
		domains:     configStrings(letsencrypt["domains"]),
		dnsProvider: configString(letsencrypt["dns_provider"], ""),
		dnsCreds:    dnsCredentials,
		configDir:   configDir,
		userAgent:   "casai/devel",
	}
	if settings.letsEncrypt.enabled && strings.EqualFold(settings.letsEncrypt.challenge, "dns-01") {
		if strings.TrimSpace(settings.letsEncrypt.dnsProvider) == "" {
			return settings, errors.New("DNS-01 requires ssl.letsencrypt.dns_provider")
		}
		if _, err := newDNSChallengeProvider(settings.letsEncrypt.dnsProvider, settings.letsEncrypt.dnsCreds); err != nil {
			return settings, err
		}
	}
	if value, ok := ssl["cert"].(string); ok && strings.TrimSpace(value) != "" {
		settings.certPath = resolveConfigPath(configDir, value)
	}
	if value, ok := ssl["key"].(string); ok && strings.TrimSpace(value) != "" {
		settings.keyPath = resolveConfigPath(configDir, value)
	}
	if value, ok := ssl["min_version"].(string); ok {
		parsed, parseErr := tlsMinVersion(value)
		if parseErr == nil {
			settings.minVersion = parsed
		}
	}
	web, _ := values["web"].(map[string]any)
	hsts, _ := web["hsts"].(map[string]any)
	if value, ok := parseTLSBool(hsts["enabled"]); ok {
		settings.hstsEnabled = value
	}
	if value, ok := parseTLSInt(hsts["max_age_seconds"]); ok && value >= 0 {
		settings.hstsMaxAgeSeconds = value
	}
	if value, ok := parseTLSBool(hsts["include_subdomains"]); ok {
		settings.hstsIncludeSubdomains = value
	}
	if value, ok := parseTLSBool(hsts["preload"]); ok {
		settings.hstsPreload = value
	}
	if domain := strings.TrimSpace(os.Getenv("DOMAIN")); domain != "" {
		for _, candidate := range strings.Split(domain, ",") {
			host := normalizeFQDN(candidate)
			if host != "" && validRedirectHost(host) {
				settings.ownHosts = append(settings.ownHosts, host)
			}
		}
		if len(settings.ownHosts) > 0 {
			settings.fqdn = settings.ownHosts[0]
		}
	}
	if settings.fqdn == "" {
		host, _ := os.Hostname()
		if host == "" {
			host = os.Getenv("HOSTNAME")
		}
		settings.fqdn = normalizeFQDN(host)
		if settings.fqdn != "" && validRedirectHost(settings.fqdn) {
			settings.ownHosts = append(settings.ownHosts, settings.fqdn)
		}
	}
	settings.letsEncrypt.fqdn = settings.fqdn
	return settings, nil
}

func parseTLSBool(value any) (bool, bool) {
	switch typed := value.(type) {
	case bool:
		return typed, true
	case string:
		parsed, err := config.ParseBool(typed)
		return parsed, err == nil
	default:
		return false, false
	}
}

func parseTLSInt(value any) (int64, bool) {
	switch typed := value.(type) {
	case int:
		return int64(typed), true
	case int64:
		return typed, true
	default:
		return 0, false
	}
}

func resolveConfigPath(configDir, value string) string {
	path := filepath.Clean(strings.TrimSpace(value))
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(configDir, path)
}

func (settings *tlsSettings) configForListeners(ports []int) (*tls.Config, error) {
	active := settings.enabled || (len(ports) == 1 && ports[0] == 443) || len(ports) == 2
	if !active {
		return nil, nil
	}
	if settings.letsEncrypt.enabled && settings.letsEncrypt.challenge == "http-01" && len(ports) != 2 {
		return nil, errors.New("HTTP-01 requires a separate HTTP listener in the dual-port configuration")
	}
	certificate, certErr := settings.findCertificate(time.Now())
	if settings.letsEncrypt.enabled && (certErr != nil || strings.Contains(certificateLeafPath(settings), "/letsencrypt/")) {
		settings.letsEncrypt.configDir = settings.configDir
		settings.letsEncrypt.domains = append([]string(nil), settings.letsEncrypt.domains...)
		if len(settings.letsEncrypt.domains) == 0 && settings.fqdn != "" {
			settings.letsEncrypt.domains = append([]string(nil), settings.ownHosts...)
			if len(settings.letsEncrypt.domains) == 0 {
				settings.letsEncrypt.domains = []string{settings.fqdn}
			}
		}
		manager, managerErr := newACMEManager(settings.letsEncrypt)
		if managerErr != nil {
			return nil, managerErr
		}
		settings.acme = manager
		if certErr == nil {
			manager.cert = &certificate
		}
		minVersion := settings.minVersion
		if minVersion == 0 {
			minVersion = tls.VersionTLS12
		}
		return &tls.Config{MinVersion: minVersion, NextProtos: []string{"h2", "http/1.1", tlsalpn01.ACMETLS1Protocol}, GetCertificate: manager.GetCertificate}, nil
	}
	if certErr != nil {
		return nil, fmt.Errorf("HTTPS listener cannot start because no valid certificate was found: %w", certErr)
	}
	minVersion := settings.minVersion
	if minVersion == 0 {
		minVersion = tls.VersionTLS12
	}
	return &tls.Config{MinVersion: minVersion, Certificates: []tls.Certificate{certificate}}, nil
}

func certificateLeafPath(settings *tlsSettings) string {
	if settings.certPath != "" {
		return settings.certPath
	}
	if settings.fqdn == "" {
		return ""
	}
	return filepath.Join(settings.configDir, "ssl", "letsencrypt", settings.fqdn, "fullchain.pem")
}

func configString(value any, fallback string) string {
	if typed, ok := value.(string); ok {
		return strings.TrimSpace(typed)
	}
	return fallback
}

func configBoolean(value any) bool {
	parsed, ok := parseTLSBool(value)
	return ok && parsed
}

func configStrings(value any) []string {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
			result = append(result, strings.TrimSpace(text))
		}
	}
	return result
}

func (settings tlsSettings) findCertificate(now time.Time) (tls.Certificate, error) {
	if settings.certPath != "" {
		keyPath := settings.keyPath
		if keyPath == "" {
			keyPath = settings.certPath
		}
		if certificate, err := readCertificate(settings.certPath, keyPath, settings.fqdn, now); err == nil {
			return certificate, nil
		} else {
			fmt.Fprintf(os.Stderr, "warning: ignoring unusable manual TLS certificate %q: %v\n", settings.certPath, err)
		}
	} else if settings.keyPath != "" {
		fmt.Fprintln(os.Stderr, "warning: ignoring ssl.key because ssl.cert is empty")
	}
	if settings.fqdn == "" {
		return tls.Certificate{}, errors.New("no certificate hostname is available")
	}
	candidates := []struct{ cert, key string }{
		{cert: "/etc/letsencrypt/live/domain/fullchain.pem", key: "/etc/letsencrypt/live/domain/privkey.pem"},
		{cert: filepath.Join("/etc/letsencrypt/live", settings.fqdn, "fullchain.pem"), key: filepath.Join("/etc/letsencrypt/live", settings.fqdn, "privkey.pem")},
		{cert: filepath.Join(settings.configDir, "ssl", "letsencrypt", settings.fqdn, "fullchain.pem"), key: filepath.Join(settings.configDir, "ssl", "letsencrypt", settings.fqdn, "privkey.pem")},
		{cert: filepath.Join(settings.configDir, "ssl", "local", settings.fqdn, "cert.pem"), key: filepath.Join(settings.configDir, "ssl", "local", settings.fqdn, "key.pem")},
	}
	for _, candidate := range candidates {
		certificate, err := readCertificate(candidate.cert, candidate.key, settings.fqdn, now)
		if err == nil {
			return certificate, nil
		}
	}
	return tls.Certificate{}, fmt.Errorf("no readable, unexpired certificate matches %q", settings.fqdn)
}

func readCertificate(certPath, keyPath, hostname string, now time.Time) (tls.Certificate, error) {
	if hostname == "" {
		return tls.Certificate{}, errors.New("certificate hostname is unavailable")
	}
	certificate, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return tls.Certificate{}, err
	}
	if len(certificate.Certificate) == 0 {
		return tls.Certificate{}, errors.New("certificate chain is empty")
	}
	leaf, err := x509.ParseCertificate(certificate.Certificate[0])
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("parsing leaf certificate: %w", err)
	}
	if now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
		return tls.Certificate{}, errors.New("certificate is not currently valid")
	}
	if hostname != "" {
		if err := leaf.VerifyHostname(hostname); err != nil {
			return tls.Certificate{}, fmt.Errorf("certificate does not match %q: %w", hostname, err)
		}
	}
	certificate.Leaf = leaf
	return certificate, nil
}

func tlsMinVersion(value string) (uint16, error) {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "TLS1.2", "TLS1.2+", "1.2":
		return tls.VersionTLS12, nil
	case "TLS1.3", "1.3":
		return tls.VersionTLS13, nil
	default:
		return 0, fmt.Errorf("unsupported TLS minimum version %q", value)
	}
}

func normalizeFQDN(value string) string {
	value = strings.TrimSpace(strings.TrimSuffix(value, "."))
	if parsed, err := url.Parse(value); err == nil && parsed.Host != "" {
		value = parsed.Hostname()
	}
	return strings.ToLower(value)
}

func dualPortRedirectHandler(next http.Handler, fqdn string, ownHosts []string, httpsPort int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/.well-known/acme-challenge/") || isLoopbackPeer(r.RemoteAddr) || isOverlayHost(r.Host) {
			next.ServeHTTP(w, r)
			return
		}
		host := requestRedirectHost(r.Host, ownHosts)
		if host == "" {
			host = normalizeFQDN(fqdn)
		}
		if host == "" || !validRedirectHost(host) {
			http.Error(w, "HTTPS redirect host is unavailable", http.StatusServiceUnavailable)
			return
		}
		host = formatRedirectAuthority(host, httpsPort)
		location := "https://" + host + r.URL.RequestURI()
		http.Redirect(w, r, location, http.StatusPermanentRedirect)
	})
}

func requestRedirectHost(rawHost string, ownHosts []string) string {
	if strings.ContainsAny(rawHost, "@/\\\r\n\x00") {
		return ""
	}
	host := rawHost
	if strings.HasPrefix(host, "[") {
		end := strings.IndexByte(host, ']')
		if end < 0 {
			return ""
		}
		address := host[1:end]
		if net.ParseIP(address) == nil {
			return ""
		}
		if end+1 < len(host) {
			if !strings.HasPrefix(host[end+1:], ":") || !validPortText(host[end+2:]) {
				return ""
			}
		}
		host = address
	} else if strings.Count(host, ":") == 1 {
		name, port, err := net.SplitHostPort(host)
		if err != nil || !validPortText(port) {
			return ""
		}
		host = name
	} else if strings.Contains(host, ":") {
		return ""
	}
	host = normalizeFQDN(host)
	if !validRedirectHost(host) {
		return ""
	}
	for _, ownHost := range ownHosts {
		if host == normalizeFQDN(ownHost) {
			return host
		}
	}
	return ""
}

func validPortText(value string) bool {
	port, err := strconv.Atoi(value)
	return err == nil && port >= 1 && port <= 65535
}

func formatRedirectAuthority(host string, port int) string {
	if net.ParseIP(host) != nil {
		if port == 443 {
			return "[" + host + "]"
		}
		return net.JoinHostPort(host, strconv.Itoa(port))
	}
	if port == 443 {
		return host
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func validRedirectHost(host string) bool {
	if strings.ContainsAny(host, "@/\\\r\n\x00") {
		return false
	}
	if net.ParseIP(host) != nil {
		return true
	}
	if len(host) > 253 || host == "" {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, char := range label {
			if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' {
				return false
			}
		}
	}
	return true
}

func isLoopbackPeer(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return false
	}
	address := net.ParseIP(host)
	return address != nil && address.IsLoopback()
}

func isOverlayHost(host string) bool {
	name := normalizeFQDN(host)
	name, _, _ = strings.Cut(name, ":")
	return strings.HasSuffix(name, ".onion") || strings.HasSuffix(name, ".i2p")
}

func hstsHandler(next http.Handler, settings tlsSettings) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if settings.hstsEnabled && settings.hstsMaxAgeSeconds > 0 {
			value := fmt.Sprintf("max-age=%d", settings.hstsMaxAgeSeconds)
			if settings.hstsIncludeSubdomains {
				value += "; includeSubDomains"
			}
			if settings.hstsPreload && settings.hstsMaxAgeSeconds >= 31536000 {
				value += "; preload"
			}
			w.Header().Set("Strict-Transport-Security", value)
		}
		next.ServeHTTP(w, r)
	})
}
