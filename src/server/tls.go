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
	"gopkg.in/yaml.v3"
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
	files, err := serverConfigFiles(configDir)
	if err != nil {
		return settings, err
	}
	for _, file := range files {
		if err := config.EnforceConfigPermissions(file, false, startupPermissionWarning); err != nil {
			return tlsSettings{}, err
		}
		contents, err := os.ReadFile(file)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return tlsSettings{}, fmt.Errorf("reading server configuration %q: %w", file, err)
		}
		var layer struct {
			SSL struct {
				Enabled    any `yaml:"enabled"`
				Cert       any `yaml:"cert"`
				Key        any `yaml:"key"`
				MinVersion any `yaml:"min_version"`
			} `yaml:"ssl"`
			Web struct {
				HSTS struct {
					Enabled           any `yaml:"enabled"`
					MaxAgeSeconds     any `yaml:"max_age_seconds"`
					IncludeSubdomains any `yaml:"include_subdomains"`
					Preload           any `yaml:"preload"`
				} `yaml:"hsts"`
			} `yaml:"web"`
		}
		if err := yaml.Unmarshal(contents, &layer); err != nil {
			fmt.Fprintf(os.Stderr, "warning: ignoring malformed configuration file %q: %v\n", file, err)
			continue
		}
		if layer.SSL.Enabled != nil {
			value, ok := layer.SSL.Enabled.(bool)
			if ok {
				settings.enabled = value
			} else if text, textOK := layer.SSL.Enabled.(string); textOK {
				if strings.TrimSpace(text) == "" {
					ok = true
				} else if parsed, parseErr := config.ParseBool(text); parseErr == nil {
					settings.enabled = parsed
					ok = true
				}
			}
			if !ok {
				fmt.Fprintf(os.Stderr, "warning: ignoring invalid ssl.enabled in %q\n", file)
			}
		}
		if layer.SSL.Cert != nil {
			if value, ok := layer.SSL.Cert.(string); ok {
				if strings.TrimSpace(value) != "" {
					settings.certPath = resolveConfigPath(configDir, value)
				}
			} else {
				fmt.Fprintf(os.Stderr, "warning: ignoring invalid ssl.cert in %q\n", file)
			}
		}
		if layer.SSL.Key != nil {
			if value, ok := layer.SSL.Key.(string); ok {
				if strings.TrimSpace(value) != "" {
					settings.keyPath = resolveConfigPath(configDir, value)
				}
			} else {
				fmt.Fprintf(os.Stderr, "warning: ignoring invalid ssl.key in %q\n", file)
			}
		}
		if layer.SSL.MinVersion != nil {
			if value, ok := layer.SSL.MinVersion.(string); ok {
				if strings.TrimSpace(value) != "" {
					parsed, parseErr := tlsMinVersion(value)
					if parseErr == nil {
						settings.minVersion = parsed
					} else {
						fmt.Fprintf(os.Stderr, "warning: ignoring invalid ssl.min_version in %q\n", file)
					}
				}
			} else {
				fmt.Fprintf(os.Stderr, "warning: ignoring invalid ssl.min_version in %q\n", file)
			}
		}
		if value, ok := parseTLSBool(layer.Web.HSTS.Enabled); ok {
			settings.hstsEnabled = value
		} else if layer.Web.HSTS.Enabled != nil {
			fmt.Fprintf(os.Stderr, "warning: ignoring invalid web.hsts.enabled in %q\n", file)
		}
		if value, ok := parseTLSInt(layer.Web.HSTS.MaxAgeSeconds); ok && value >= 0 {
			settings.hstsMaxAgeSeconds = value
		} else if layer.Web.HSTS.MaxAgeSeconds != nil {
			fmt.Fprintf(os.Stderr, "warning: ignoring invalid web.hsts.max_age_seconds in %q\n", file)
		}
		if value, ok := parseTLSBool(layer.Web.HSTS.IncludeSubdomains); ok {
			settings.hstsIncludeSubdomains = value
		} else if layer.Web.HSTS.IncludeSubdomains != nil {
			fmt.Fprintf(os.Stderr, "warning: ignoring invalid web.hsts.include_subdomains in %q\n", file)
		}
		if value, ok := parseTLSBool(layer.Web.HSTS.Preload); ok {
			settings.hstsPreload = value
		} else if layer.Web.HSTS.Preload != nil {
			fmt.Fprintf(os.Stderr, "warning: ignoring invalid web.hsts.preload in %q\n", file)
		}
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

func (settings tlsSettings) configForListeners(ports []int) *tls.Config {
	active := settings.enabled || (len(ports) == 1 && ports[0] == 443) || len(ports) == 2
	if !active {
		return nil
	}
	certificate, err := settings.findCertificate(time.Now())
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: HTTPS is unavailable for this run: %v\n", err)
		return nil
	}
	minVersion := settings.minVersion
	if minVersion == 0 {
		minVersion = tls.VersionTLS12
	}
	return &tls.Config{MinVersion: minVersion, Certificates: []tls.Certificate{certificate}}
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
