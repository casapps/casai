package contact

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

type webhookRoundTripper func(*http.Request) (*http.Response, error)

func (roundTrip webhookRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func TestResolveWebhookURLsUsesCanonicalKeysAndRoleFallback(t *testing.T) {
	settings := map[string]any{
		"contact": map[string]any{
			"admin":    map[string]any{"webhooks": map[string]any{"telegram": "https://admin.example/hook", "generic": "https://generic.example/hook"}},
			"security": map[string]any{"webhooks": map[string]any{"telegram": "https://security.example/hook"}},
			"abuse":    map[string]any{"webhooks": map[string]any{}},
			"general":  map[string]any{"webhooks": map[string]any{"slack": "https://general.example/hook"}},
		},
	}
	got := resolveWebhookURLs(settings, "security")
	if got["telegram"] != "https://security.example/hook" || got["generic"] != "https://generic.example/hook" {
		t.Fatalf("security webhook resolution = %#v", got)
	}
	got = resolveWebhookURLs(settings, "abuse")
	if got["telegram"] != "https://admin.example/hook" || got["slack"] != "https://general.example/hook" {
		t.Fatalf("abuse webhook resolution = %#v", got)
	}
	legacy := map[string]any{"contact": map[string]any{"admin": map[string]any{"webhooks_telegram": "https://legacy.example/hook"}}}
	if got := resolveWebhookURLs(legacy, "admin"); len(got) != 0 {
		t.Fatalf("legacy webhook key was accepted: %#v", got)
	}
}

func TestResolveWebhookSecretUsesRoleFallback(t *testing.T) {
	settings := map[string]any{"contact": map[string]any{
		"admin":    map[string]any{"webhooks": map[string]any{"generic_secret": "admin-secret"}},
		"security": map[string]any{"webhooks": map[string]any{}},
	}}
	if got := string(resolveWebhookSecret(settings, "security", "generic")); got != "admin-secret" {
		t.Fatalf("fallback secret = %q, want admin-secret", got)
	}
	if got := resolveWebhookSecret(settings, "unknown", "generic"); len(got) != 0 {
		t.Fatalf("unknown role secret = %q, want empty", got)
	}
}

func TestWebhookRequestPayloadContainsOnlySummary(t *testing.T) {
	endpoint, err := url.Parse("https://hooks.example.test/path")
	if err != nil {
		t.Fatal(err)
	}
	event := webhookEvent{Role: "security", Event: "security.report_received", Subject: "Report received", Severity: "critical", TrackingID: "sec_1234567890abcdef", Component: "agent", Timestamp: time.Date(2026, 12, 31, 12, 30, 0, 0, time.UTC)}
	_, body, _, err := webhookRequest("generic", endpoint, event, map[string]any{"branding": map[string]any{"title": "casai"}})
	if err != nil {
		t.Fatal(err)
	}
	var payload webhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Role != event.Role || payload.Event != event.Event || payload.TrackingID != event.TrackingID || payload.Severity != "critical" || !strings.Contains(payload.Body, "casai --maintenance security export") {
		t.Fatalf("unexpected summary payload: %#v", payload)
	}
	for _, forbidden := range []string{"report body", "researcher@example.test", "https://private.example"} {
		if strings.Contains(string(body), forbidden) {
			t.Fatalf("webhook payload included private content %q: %s", forbidden, body)
		}
	}
}

func TestWebhookRequestAdaptersAndSeverity(t *testing.T) {
	endpoint, err := url.Parse("https://hooks.example.test/path?chat_id=123")
	if err != nil {
		t.Fatal(err)
	}
	event := webhookEvent{Role: "admin", Event: "backup.failed", Subject: "Backup failed", Severity: "critical", Timestamp: time.Date(2026, 12, 31, 12, 30, 0, 0, time.UTC)}
	for transport, expectedType := range map[string]string{"telegram": "application/json", "discord": "application/json", "slack": "application/json", "generic": "application/json"} {
		requestURL, body, contentType, err := webhookRequest(transport, endpoint, event, nil)
		if err != nil || contentType != expectedType {
			t.Errorf("%s adapter: content type %q, error %v", transport, contentType, err)
		}
		if transport == "telegram" {
			parsedRequest, parseErr := url.Parse(requestURL)
			var telegram struct {
				ChatID string `json:"chat_id"`
				Text   string `json:"text"`
			}
			if parseErr != nil || parsedRequest.RawQuery != "" {
				t.Errorf("Telegram request URL retained its query: %q, error %v", requestURL, parseErr)
			}
			if err := json.Unmarshal(body, &telegram); err != nil || telegram.ChatID != "123" || !strings.Contains(telegram.Text, event.Subject) {
				t.Errorf("Telegram request body = %s, error %v", body, err)
			}
		}
		if len(body) == 0 {
			t.Errorf("%s adapter returned an empty body", transport)
		}
	}
	if _, _, _, err := webhookRequest("unsupported", endpoint, event, nil); err == nil {
		t.Fatal("unsupported transport was accepted")
	}
	for message, want := range map[string]string{"backup failed": "critical", "warning: degraded": "warning", "started": "info"} {
		if got := webhookNoticeSeverity(message); got != want {
			t.Errorf("severity for %q = %q, want %q", message, got, want)
		}
	}
}

func TestTelegramWebhookSignsTheAdaptedRequestBody(t *testing.T) {
	secret := []byte("telegram signing secret")
	var gotBody []byte
	var gotSignature string
	client := &http.Client{Transport: webhookRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.RawQuery != "" || request.Header.Get("Content-Type") != "application/json" {
			t.Errorf("Telegram request URL or content type = %q, %q", request.URL, request.Header.Get("Content-Type"))
		}
		gotBody, _ = io.ReadAll(request.Body)
		gotSignature = request.Header.Get("X-Webhook-Signature")
		return &http.Response{StatusCode: http.StatusNoContent, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	event := webhookEvent{Role: "admin", Event: "backup.failed", Subject: "Backup failed", Severity: "critical"}
	if err := sendWebhookWithID(context.Background(), "https://api.telegram.example.test/bot/path?chat_id=123", secret, "telegram", event, nil, client, "018cc251-f400-7abc-8def-0123456789ab"); err != nil {
		t.Fatal(err)
	}
	var payload struct {
		ChatID string `json:"chat_id"`
		Text   string `json:"text"`
	}
	if err := json.Unmarshal(gotBody, &payload); err != nil || payload.ChatID != "123" || !strings.Contains(payload.Text, event.Subject) {
		t.Fatalf("Telegram signed body = %s, error %v", gotBody, err)
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(gotBody)
	if want := "sha256=" + hex.EncodeToString(mac.Sum(nil)); gotSignature != want {
		t.Fatalf("signature = %q, want %q", gotSignature, want)
	}
}

func TestAdminNotifierPreservesEventIdentityForWebhookDelivery(t *testing.T) {
	settings := map[string]any{"contact": map[string]any{"admin": map[string]any{"webhooks": map[string]any{"generic": "https://hooks.example.test/path"}}}}
	for _, eventID := range []string{"backup.failed", "update.staged", "server.maintenance_entered"} {
		t.Run(eventID, func(t *testing.T) {
			var gotEvent string
			notifier := &AdminNotifier{
				currentValues: func() map[string]any { return settings },
				sendWebhooks: func(_ context.Context, _ map[string]any, event webhookEvent) error {
					gotEvent = event.Event
					return nil
				},
			}
			if err := notifier.SendAdminEvent(context.Background(), eventID, "Notice", "Body"); err != nil {
				t.Fatal(err)
			}
			if gotEvent != eventID {
				t.Fatalf("webhook event = %q, want %q", gotEvent, eventID)
			}
		})
	}
}

func TestSendWebhookSignsRequestAndClassifiesRetryableFailure(t *testing.T) {
	secret := []byte("signing secret")
	var gotSignature string
	var gotBody []byte
	client := &http.Client{Transport: webhookRoundTripper(func(request *http.Request) (*http.Response, error) {
		gotSignature = request.Header.Get("X-Webhook-Signature")
		gotBody, _ = io.ReadAll(request.Body)
		if request.Header.Get("X-Webhook-ID") != "018cc251-f400-7abc-8def-0123456789ab" || request.Header.Get("X-Webhook-Timestamp") == "" || request.Header.Get("X-Webhook-Event") != "backup.failed" || request.Header.Get("User-Agent") != "casai/devel" {
			t.Errorf("missing webhook headers: %#v", request.Header)
		}
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Retry-After": []string{"120"}}, Body: io.NopCloser(strings.NewReader("failure body"))}, nil
	})}
	event := webhookEvent{Role: "admin", Event: "backup.failed", Subject: "Backup failed", Severity: "critical", Timestamp: time.Now().UTC()}
	err := sendWebhookWithID(context.Background(), "https://hooks.example.test/path", secret, "generic", event, nil, client, "018cc251-f400-7abc-8def-0123456789ab")
	if err == nil {
		t.Fatal("503 webhook response succeeded")
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(gotBody)
	if want := "sha256=" + hex.EncodeToString(mac.Sum(nil)); gotSignature != want {
		t.Fatalf("signature = %q, want %q", gotSignature, want)
	}
	failure, ok := err.(*webhookDeliveryFailure)
	if !ok || !failure.retryable || failure.status != http.StatusServiceUnavailable || failure.retryAfter != 2*time.Minute {
		t.Fatalf("failure classification = %#v", err)
	}
}

func TestWebhookRetryDelaysAndRetryAfter(t *testing.T) {
	want := []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour}
	for attempt, delay := range want {
		if got := webhookRetryDelay(attempt, 0); got != delay {
			t.Errorf("retry delay %d = %s, want %s", attempt, got, delay)
		}
	}
	if got := webhookRetryDelay(0, 2*time.Minute); got != 2*time.Minute {
		t.Fatalf("Retry-After delay = %s, want 2m", got)
	}
	if got := webhookRetryDelay(2, time.Minute); got != 15*time.Minute {
		t.Fatalf("short Retry-After delay = %s, want 15m", got)
	}
}

func TestRunWebhookRetriesReusesDeliveryIDAndStopsOnSuccess(t *testing.T) {
	previous := webhookRetryDelays
	webhookRetryDelays = [...]time.Duration{time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { webhookRetryDelays = previous })
	var deliveryIDs []string
	attempt := 0
	client := &http.Client{Transport: webhookRoundTripper(func(request *http.Request) (*http.Response, error) {
		attempt++
		deliveryIDs = append(deliveryIDs, request.Header.Get("X-Webhook-ID"))
		status := http.StatusServiceUnavailable
		if attempt == 2 {
			status = http.StatusNoContent
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: http.NoBody}, nil
	})}
	delivery := webhookRetry{
		endpoint:  "https://hooks.example.test/path",
		secret:    []byte("secret"),
		transport: "generic",
		event:     webhookEvent{Role: "admin", Event: "backup.failed", Subject: "Backup failed", Severity: "critical"},
		delivery:  "018cc251-f400-7abc-8def-0123456789ab",
		client:    client,
	}
	runWebhookRetries(delivery, 0)
	if attempt != 2 || len(deliveryIDs) != 2 || deliveryIDs[0] != delivery.delivery || deliveryIDs[1] != delivery.delivery {
		t.Fatalf("retry attempts = %d, delivery IDs = %#v", attempt, deliveryIDs)
	}
}

func TestQueueWebhookRetryAndRejectsWhenFull(t *testing.T) {
	delivery := webhookRetry{
		endpoint:  "https://hooks.example.test/path",
		secret:    []byte("secret"),
		transport: "generic",
		event:     webhookEvent{Role: "admin", Event: "backup.failed", Subject: "Backup failed", Severity: "critical"},
		delivery:  "018cc251-f400-7abc-8def-0123456789ab",
	}
	completed := make(chan struct{})
	delivery.client = &http.Client{Transport: webhookRoundTripper(func(*http.Request) (*http.Response, error) {
		close(completed)
		return &http.Response{StatusCode: http.StatusNoContent, Header: make(http.Header), Body: http.NoBody}, nil
	})}
	previous := webhookRetryDelays
	webhookRetryDelays = [...]time.Duration{time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { webhookRetryDelays = previous })
	if !queueWebhookRetry(delivery, 0) {
		t.Fatal("retry queue rejected an available slot")
	}
	select {
	case <-completed:
	case <-time.After(time.Second):
		t.Fatal("queued webhook retry did not run")
	}
	deadline := time.Now().Add(time.Second)
	for len(webhookRetrySlots) != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(webhookRetrySlots) != 0 {
		t.Fatal("retry queue slot was not released")
	}
	for range cap(webhookRetrySlots) {
		webhookRetrySlots <- struct{}{}
	}
	if queueWebhookRetry(delivery, 0) {
		t.Fatal("retry queue accepted a delivery while full")
	}
	for range cap(webhookRetrySlots) {
		<-webhookRetrySlots
	}
}

func TestWebhookClientRejectsPrivateDNSResults(t *testing.T) {
	private, _ := netip.ParseAddr("127.0.0.1")
	addresses := []net.IPAddr{{IP: net.IP(private.AsSlice())}}
	if webhookAddressesAllowed(addresses) {
		t.Fatal("private webhook address was accepted")
	}
	public, _ := netip.ParseAddr("8.8.8.8")
	addresses = []net.IPAddr{{IP: net.IP(public.AsSlice())}}
	if !webhookAddressesAllowed(addresses) {
		t.Fatal("public webhook address was rejected")
	}
}

func TestSafeWebhookClientRejectsLoopbackAndUUIDv7(t *testing.T) {
	endpoint, err := url.Parse("https://127.0.0.1/hook")
	if err != nil {
		t.Fatal(err)
	}
	client, err := safeWebhookClient(context.Background(), endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	request, err := http.NewRequest(http.MethodPost, endpoint.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Do(request); err == nil {
		t.Fatal("loopback webhook request succeeded")
	}
	id, err := newWebhookUUIDv7(time.Date(2026, 12, 31, 12, 30, 0, 0, time.UTC))
	if err != nil || len(id) != 36 || id[14] != '7' {
		t.Fatalf("UUID v7 = %q, error %v", id, err)
	}
}

func TestSendConfiguredWebhooksRejectsMissingSecretAndLogsPermanentFailure(t *testing.T) {
	settings := map[string]any{"contact": map[string]any{"admin": map[string]any{"webhooks": map[string]any{"generic": "https://hooks.example.test/path"}}}}
	if err := sendConfiguredWebhooks(context.Background(), settings, webhookEvent{Role: "admin", Event: "server.notice", Subject: "Notice", Severity: "info"}); err == nil {
		t.Fatal("webhook without signing secret was accepted")
	}
	settings["contact"].(map[string]any)["admin"].(map[string]any)["webhooks"].(map[string]any)["generic"] = "http://hooks.example.test/path"
	settings["contact"].(map[string]any)["admin"].(map[string]any)["webhooks"].(map[string]any)["generic_secret"] = "secret"
	if err := sendConfiguredWebhooks(context.Background(), settings, webhookEvent{Role: "admin", Event: "server.notice", Subject: "Notice", Severity: "info"}); err == nil {
		t.Fatal("insecure webhook URL was accepted")
	}
}

func TestWebhookFailureLoggingIsRateLimited(t *testing.T) {
	var output bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	logWebhookFailure("coverage", "generic", http.StatusBadRequest, "delivery failed permanently")
	logWebhookFailure("coverage", "generic", http.StatusBadRequest, "delivery failed permanently")
	if count := strings.Count(output.String(), "notify.webhook_failed"); count != 1 {
		t.Fatalf("failure log count = %d, want 1", count)
	}
}
