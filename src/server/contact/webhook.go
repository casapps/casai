package contact

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/casapps/casai/src/support"
)

const webhookResponseLimit = 64 * 1024

var webhookRetryDelays = [...]time.Duration{
	time.Minute,
	5 * time.Minute,
	15 * time.Minute,
	time.Hour,
	6 * time.Hour,
	24 * time.Hour,
}

var webhookRetrySlots = make(chan struct{}, 128)
var webhookFailureMu sync.Mutex
var webhookFailureLogged = make(map[string]time.Time)

type webhookEvent struct {
	Role       string
	Event      string
	Subject    string
	Severity   string
	TrackingID string
	Component  string
	Timestamp  time.Time
}

type webhookPayload struct {
	Role           string `json:"role"`
	Event          string `json:"event"`
	Subject        string `json:"subject"`
	Body           string `json:"body"`
	Severity       string `json:"severity"`
	Timestamp      string `json:"timestamp"`
	ProjectName    string `json:"project_name"`
	ProjectVersion string `json:"project_version"`
	AppURL         string `json:"app_url"`
	TrackingID     string `json:"tracking_id,omitempty"`
}

type webhookRetry struct {
	endpoint  string
	secret    []byte
	transport string
	event     webhookEvent
	settings  map[string]any
	delivery  string
	client    *http.Client
}

type webhookDeliveryFailure struct {
	status     int
	retryAfter time.Duration
	retryable  bool
	err        error
}

func (failure *webhookDeliveryFailure) Error() string {
	if failure.err != nil {
		return failure.err.Error()
	}
	return fmt.Sprintf("webhook returned HTTP %d", failure.status)
}

func (failure *webhookDeliveryFailure) Unwrap() error { return failure.err }

func sendConfiguredWebhooks(ctx context.Context, settings map[string]any, event webhookEvent) error {
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}
	if event.Severity != "info" && event.Severity != "warning" && event.Severity != "critical" {
		return errors.New("webhook severity is invalid")
	}
	urls := resolveWebhookURLs(settings, event.Role)
	var failures []error
	for _, transport := range []string{"telegram", "discord", "slack", "generic"} {
		endpoint := urls[transport]
		if endpoint == "" {
			continue
		}
		secret := resolveWebhookSecret(settings, event.Role, transport)
		if len(secret) == 0 {
			failures = append(failures, fmt.Errorf("%s.%s webhook signing secret is unavailable", event.Role, transport))
			continue
		}
		deliveryID, err := newWebhookUUIDv7(time.Now().UTC())
		if err != nil {
			failures = append(failures, fmt.Errorf("%s.%s webhook delivery id could not be created", event.Role, transport))
			continue
		}
		if err := sendWebhookWithID(ctx, endpoint, secret, transport, event, settings, nil, deliveryID); err != nil {
			failure, retryable := err.(*webhookDeliveryFailure)
			if retryable && failure.retryable {
				retry := webhookRetry{endpoint: endpoint, secret: append([]byte(nil), secret...), transport: transport, event: event, settings: webhookMetadata(settings), delivery: deliveryID}
				if queueWebhookRetry(retry, failure.retryAfter) {
					continue
				}
				logWebhookFailure(event.Role, transport, failure.status, "retry queue is full")
			} else {
				status := 0
				if retryable {
					status = failure.status
				}
				logWebhookFailure(event.Role, transport, status, "delivery failed permanently")
			}
			failures = append(failures, fmt.Errorf("%s.%s webhook delivery failed", event.Role, transport))
		}
	}
	return errors.Join(failures...)
}

func resolveWebhookURLs(settings map[string]any, role string) map[string]string {
	roles := []string{role}
	switch role {
	case "security":
		roles = append(roles, "admin")
	case "abuse", "dpo":
		roles = append(roles, "general", "admin")
	case "general":
		roles = append(roles, "admin")
	}
	resolved := make(map[string]string, 4)
	for _, transport := range []string{"telegram", "discord", "slack", "generic"} {
		for _, candidate := range roles {
			value, _ := nestedValue(settings, "contact", candidate, "webhooks", transport).(string)
			if value = strings.TrimSpace(value); value != "" {
				resolved[transport] = value
				break
			}
		}
	}
	return resolved
}

func resolveWebhookSecret(settings map[string]any, role, transport string) []byte {
	roles := []string{role}
	switch role {
	case "security":
		roles = append(roles, "admin")
	case "abuse", "dpo":
		roles = append(roles, "general", "admin")
	case "general":
		roles = append(roles, "admin")
	}
	for _, candidate := range roles {
		value, _ := nestedValue(settings, "contact", candidate, "webhooks", transport+"_secret").(string)
		if value = strings.TrimSpace(value); value != "" {
			return []byte(value)
		}
	}
	return nil
}

func sendWebhookWithID(ctx context.Context, endpoint string, secret []byte, transport string, event webhookEvent, settings map[string]any, client *http.Client, deliveryID string) error {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed == nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" {
		return errors.New("webhook URL must be an HTTPS URL without user information or a fragment")
	}
	requestURL, body, contentType, err := webhookRequest(transport, parsed, event, settings)
	if err != nil {
		return err
	}
	if client == nil {
		client, err = safeWebhookClient(ctx, parsed)
		if err != nil {
			return err
		}
		defer client.CloseIdleConnections()
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(body)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, bytes.NewReader(body))
	if err != nil {
		return errors.New("webhook request could not be created")
	}
	request.Header.Set("Content-Type", contentType)
	request.Header.Set("User-Agent", "casai/"+support.Version)
	request.Header.Set("X-Webhook-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	request.Header.Set("X-Webhook-Timestamp", strconv.FormatInt(time.Now().UTC().Unix(), 10))
	request.Header.Set("X-Webhook-ID", deliveryID)
	request.Header.Set("X-Webhook-Event", event.Event)
	response, err := client.Do(request)
	if err != nil {
		return &webhookDeliveryFailure{retryable: true, err: errors.New("webhook request failed")}
	}
	defer func() { _ = response.Body.Close() }()
	_, readErr := io.Copy(io.Discard, io.LimitReader(response.Body, webhookResponseLimit+1))
	if readErr != nil {
		return &webhookDeliveryFailure{status: response.StatusCode, retryable: true, err: errors.New("webhook response could not be read")}
	}
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return nil
	}
	retryable := response.StatusCode == http.StatusRequestTimeout || response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500
	return &webhookDeliveryFailure{status: response.StatusCode, retryable: retryable, retryAfter: parseRetryAfter(response.Header.Get("Retry-After"), time.Now().UTC()), err: fmt.Errorf("webhook returned HTTP %d", response.StatusCode)}
}

func queueWebhookRetry(delivery webhookRetry, retryAfter time.Duration) bool {
	select {
	case webhookRetrySlots <- struct{}{}:
		go func() {
			defer func() { <-webhookRetrySlots }()
			runWebhookRetries(delivery, retryAfter)
		}()
		return true
	default:
		return false
	}
}

func runWebhookRetries(delivery webhookRetry, retryAfter time.Duration) {
	for attempt := range webhookRetryDelays {
		delay := webhookRetryDelay(attempt, retryAfter)
		timer := time.NewTimer(delay)
		<-timer.C
		err := sendWebhookWithID(context.Background(), delivery.endpoint, delivery.secret, delivery.transport, delivery.event, delivery.settings, delivery.client, delivery.delivery)
		if err == nil {
			return
		}
		failure, ok := err.(*webhookDeliveryFailure)
		if !ok || !failure.retryable {
			status := 0
			if ok {
				status = failure.status
			}
			logWebhookFailure(delivery.event.Role, delivery.transport, status, "delivery failed permanently")
			return
		}
		retryAfter = failure.retryAfter
	}
	logWebhookFailure(delivery.event.Role, delivery.transport, 0, "retry schedule exhausted")
}

func webhookRetryDelay(attempt int, retryAfter time.Duration) time.Duration {
	if attempt < 0 || attempt >= len(webhookRetryDelays) {
		return 0
	}
	if retryAfter > webhookRetryDelays[attempt] {
		return retryAfter
	}
	return webhookRetryDelays[attempt]
}

func webhookMetadata(settings map[string]any) map[string]any {
	metadata := make(map[string]any, 2)
	if value := nestedValue(settings, "server", "url"); value != nil {
		metadata["server"] = map[string]any{"url": value}
	}
	if value := nestedValue(settings, "branding", "title"); value != nil {
		metadata["branding"] = map[string]any{"title": value}
	}
	return metadata
}

func logWebhookFailure(role, transport string, status int, reason string) {
	key := role + "." + transport
	now := time.Now()
	webhookFailureMu.Lock()
	last := webhookFailureLogged[key]
	if now.Sub(last) < time.Minute {
		webhookFailureMu.Unlock()
		return
	}
	webhookFailureLogged[key] = now
	webhookFailureMu.Unlock()
	if status == 0 {
		slog.Error("notify.webhook_failed", "role", role, "transport", transport, "reason", reason)
		return
	}
	slog.Error("notify.webhook_failed", "role", role, "transport", transport, "status", status, "reason", reason)
}

func webhookRequest(transport string, endpoint *url.URL, event webhookEvent, settings map[string]any) (string, []byte, string, error) {
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}
	appURL, _ := nestedValue(settings, "server", "url").(string)
	appName, _ := nestedValue(settings, "branding", "title").(string)
	if appName == "" {
		appName = "casai"
	}
	summary := webhookSummary(event)
	message := event.Subject
	if summary != "" {
		message += "\n" + summary
	}
	switch transport {
	case "telegram":
		chatID := endpoint.Query().Get("chat_id")
		if chatID == "" {
			return "", nil, "", errors.New("telegram webhook URL requires a chat_id query parameter")
		}
		requestEndpoint := *endpoint
		requestEndpoint.RawQuery = ""
		body, err := json.Marshal(struct {
			ChatID string `json:"chat_id"`
			Text   string `json:"text"`
		}{chatID, message})
		return requestEndpoint.String(), body, "application/json", err
	case "discord":
		body, err := json.Marshal(struct {
			Content  string `json:"content"`
			Username string `json:"username"`
		}{message, appName})
		return endpoint.String(), body, "application/json", err
	case "slack":
		body, err := json.Marshal(struct {
			Text string `json:"text"`
		}{message})
		return endpoint.String(), body, "application/json", err
	case "generic":
		body, err := json.Marshal(webhookPayload{
			Role: event.Role, Event: event.Event, Subject: event.Subject, Body: summary,
			Severity: event.Severity, Timestamp: event.Timestamp.UTC().Format("2006-01-02T15:04:05Z"),
			ProjectName: "casai", ProjectVersion: support.Version, AppURL: appURL, TrackingID: event.TrackingID,
		})
		return endpoint.String(), body, "application/json", err
	default:
		return "", nil, "", fmt.Errorf("unsupported webhook transport %q", transport)
	}
}

func webhookSummary(event webhookEvent) string {
	parts := []string{"Severity: " + event.Severity}
	if event.TrackingID != "" {
		parts = append(parts, "Tracking ID: "+event.TrackingID, "Read the report with casai --maintenance security export "+event.TrackingID+" --output FILE")
	}
	if event.Component != "" {
		parts = append(parts, "Component: "+event.Component)
	}
	return strings.Join(parts, "\n")
}

func webhookNoticeSeverity(message string) string {
	message = strings.ToLower(message)
	if strings.Contains(message, "critical") || strings.Contains(message, "panic") || strings.Contains(message, "error") || strings.Contains(message, "failed") || strings.Contains(message, "failure") {
		return "critical"
	}
	if strings.Contains(message, "warn") || strings.Contains(message, "degraded") {
		return "warning"
	}
	return "info"
}

func safeWebhookClient(ctx context.Context, endpoint *url.URL) (*http.Client, error) {
	host := endpoint.Hostname()
	port := endpoint.Port()
	if port == "" {
		port = "443"
	}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(dialCtx context.Context, network, _ string) (net.Conn, error) {
			addresses, err := net.DefaultResolver.LookupIPAddr(dialCtx, host)
			if err != nil || len(addresses) == 0 {
				return nil, errors.New("webhook host could not be resolved")
			}
			if !webhookAddressesAllowed(addresses) {
				return nil, errors.New("webhook host resolves to a disallowed address")
			}
			dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
			var lastErr error
			for _, address := range addresses {
				connection, dialErr := dialer.DialContext(dialCtx, network, net.JoinHostPort(address.IP.String(), port))
				if dialErr == nil {
					return connection, nil
				}
				lastErr = dialErr
			}
			return nil, lastErr
		},
	}
	return &http.Client{
		Transport: transport,
		Timeout:   15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

func webhookAddressesAllowed(addresses []net.IPAddr) bool {
	if len(addresses) == 0 {
		return false
	}
	for _, address := range addresses {
		ip, ok := netipParse(address.IP)
		if !ok || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
			return false
		}
	}
	return true
}

func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil && date.After(now) {
		return date.Sub(now)
	}
	return 0
}

func newWebhookUUIDv7(now time.Time) (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	milliseconds := uint64(now.UnixMilli())
	value[0] = byte(milliseconds >> 40)
	value[1] = byte(milliseconds >> 32)
	value[2] = byte(milliseconds >> 24)
	value[3] = byte(milliseconds >> 16)
	value[4] = byte(milliseconds >> 8)
	value[5] = byte(milliseconds)
	value[6] = (value[6] & 0x0f) | 0x70
	value[8] = (value[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", value[0:4], value[4:6], value[6:8], value[8:10], value[10:16]), nil
}

func netipParse(ip net.IP) (netip.Addr, bool) {
	address, ok := netip.AddrFromSlice(ip)
	if ok {
		return address.Unmap(), true
	}
	return netip.Addr{}, false
}
