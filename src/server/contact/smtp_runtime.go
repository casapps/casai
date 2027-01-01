package contact

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/mail"
	"net/netip"
	"net/smtp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SMTPRuntime stores the verified transport endpoint for this process.
type SMTPRuntime struct {
	mu        sync.RWMutex
	host      string
	port      string
	mode      string
	handshake func(context.Context, string, string, string, bool) bool
}

// NewSMTPRuntime creates an unavailable SMTP runtime until Probe succeeds.
func NewSMTPRuntime() *SMTPRuntime {
	return &SMTPRuntime{handshake: smtpHandshake}
}

// SMTPDetectionCandidates returns the candidates in PART 16 priority order.
func SMTPDetectionCandidates(fqdn, globalIPv4 string) []string {
	fqdn = strings.TrimSpace(fqdn)
	globalIPv4 = strings.TrimSpace(globalIPv4)
	return []string{"127.0.0.1", "172.17.0.1", defaultGatewayIP(), fqdn, globalIPv4, smtpSubdomain("mail", fqdn), smtpSubdomain("smtp", fqdn)}
}

func smtpSubdomain(prefix, fqdn string) string {
	if fqdn == "" {
		return ""
	}
	return prefix + "." + fqdn
}

// Probe checks an explicit endpoint, or the ordered local candidates when the
// configured host is empty. Discovered values remain in memory only.
func (runtime *SMTPRuntime) Probe(ctx context.Context, settings map[string]any, candidates []string) (string, string, bool) {
	configuredHost := strings.TrimSpace(fmt.Sprint(nestedValue(settings, "notify", "email", "smtp", "host")))
	configuredPort := strings.TrimSpace(fmt.Sprint(nestedValue(settings, "notify", "email", "smtp", "port")))
	mode := smtpTLSMode(settings)
	if configuredPort == "" || configuredPort == "<nil>" {
		configuredPort = "587"
	}
	if configuredHost != "" && configuredHost != "<nil>" {
		if runtime.probe(ctx, configuredHost, configuredPort, mode, true) {
			runtime.set(configuredHost, configuredPort, mode)
			return configuredHost, configuredPort, true
		}
		runtime.set("", "", "")
		return "", "", false
	}
	seen := make(map[string]struct{})
	for _, host := range candidates {
		host = strings.TrimSpace(host)
		if host == "" {
			continue
		}
		if _, duplicate := seen[host]; duplicate {
			continue
		}
		seen[host] = struct{}{}
		for _, port := range []string{"25", "465", "587"} {
			probeContext, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			ok := runtime.probe(probeContext, host, port, mode, false)
			cancel()
			if ok {
				runtime.set(host, port, mode)
				return host, port, true
			}
		}
	}
	runtime.set("", "", "")
	return "", "", false
}

func (runtime *SMTPRuntime) probe(ctx context.Context, host, port, mode string, configured bool) bool {
	if runtime.handshake == nil {
		return false
	}
	return runtime.handshake(ctx, host, port, mode, configured)
}

// Available reports whether a configured or discovered endpoint passed EHLO.
func (runtime *SMTPRuntime) Available() bool {
	runtime.mu.RLock()
	defer runtime.mu.RUnlock()
	return runtime.host != "" && runtime.port != ""
}

// AvailableFor requires the active configuration to match the endpoint whose
// SMTP handshake succeeded.
func (runtime *SMTPRuntime) AvailableFor(settings map[string]any) bool {
	if runtime == nil {
		return false
	}
	host, port := runtime.endpoint(settings)
	runtime.mu.RLock()
	defer runtime.mu.RUnlock()
	return host != "" && port != "" && host == runtime.host && port == runtime.port && smtpTLSMode(settings) == runtime.mode
}

func (runtime *SMTPRuntime) endpoint(settings map[string]any) (string, string) {
	host := strings.TrimSpace(fmt.Sprint(nestedValue(settings, "notify", "email", "smtp", "host")))
	port := strings.TrimSpace(fmt.Sprint(nestedValue(settings, "notify", "email", "smtp", "port")))
	if host != "" && host != "<nil>" {
		if port == "" || port == "<nil>" {
			port = "587"
		}
		return host, port
	}
	runtime.mu.RLock()
	defer runtime.mu.RUnlock()
	return runtime.host, runtime.port
}

func (runtime *SMTPRuntime) set(host, port, mode string) {
	runtime.mu.Lock()
	runtime.host, runtime.port, runtime.mode = host, port, mode
	runtime.mu.Unlock()
}

func smtpTLSMode(settings map[string]any) string {
	mode, _ := nestedValue(settings, "notify", "email", "smtp", "tls", "mode").(string)
	return strings.ToLower(strings.TrimSpace(mode))
}

func smtpHandshake(ctx context.Context, host, port, mode string, configured bool) bool {
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return false
	}
	address := net.JoinHostPort(host, port)
	timeout := 2 * time.Second
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < timeout {
		timeout = time.Until(deadline)
	}
	dialer := &net.Dialer{Timeout: timeout}
	var connection net.Conn
	if mode == "tls" || mode == "auto" && portNumber == 465 {
		connection, err = tls.DialWithDialer(dialer, "tcp", address, smtpTLSConfig(host, configured))
	} else {
		connection, err = dialer.DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return false
	}
	defer func() { _ = connection.Close() }()
	_ = connection.SetDeadline(time.Now().Add(timeout))
	client, err := smtp.NewClient(connection, host)
	if err != nil {
		return false
	}
	defer func() { _ = client.Close() }()
	if mode == "starttls" || mode == "auto" && portNumber != 465 {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if client.StartTLS(smtpTLSConfig(host, configured)) != nil {
				return false
			}
		} else if mode == "starttls" {
			return false
		}
	}
	return true
}

func smtpTLSConfig(host string, configured bool) *tls.Config {
	config := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	address, err := netip.ParseAddr(strings.Trim(host, "[]"))
	cgnat := netip.MustParsePrefix("100.64.0.0/10")
	private := err == nil && (address.IsPrivate() || address.IsLoopback() || address.IsLinkLocalUnicast() || address.Is4() && cgnat.Contains(address))
	if configured && private {
		config.InsecureSkipVerify = true
	}
	return config
}

// SMTPAvailability requires a verified runtime and a valid sender identity.
func (runtime *SMTPRuntime) SMTPAvailability(settings map[string]any) bool {
	if runtime == nil || !runtime.AvailableFor(settings) {
		return false
	}
	from, _ := nestedValue(settings, "notify", "email", "from", "address").(string)
	_, err := mail.ParseAddress(strings.TrimSpace(from))
	return err == nil
}
