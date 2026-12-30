package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseMaintenancePGPCommand(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantAction string
		wantKind   string
		wantPath   string
		wantErr    bool
	}{
		{name: "generate", args: []string{"--maintenance", "pgp", "generate"}, wantAction: "generate"},
		{name: "rotate with startup override", args: []string{"--maintenance", "pgp", "rotate", "--config", "/srv/casai"}, wantAction: "rotate"},
		{name: "public to stdout", args: []string{"--maintenance", "pgp", "export", "public"}, wantAction: "export", wantKind: "public"},
		{name: "private export path", args: []string{"--maintenance", "pgp", "export", "private", "./key.asc"}, wantAction: "export", wantKind: "private", wantPath: "./key.asc"},
		{name: "import path", args: []string{"--maintenance", "pgp", "import", "./pgp.priv.asc"}, wantAction: "import", wantPath: "./pgp.priv.asc"},
		{name: "private export requires path", args: []string{"--maintenance", "pgp", "export", "private"}, wantErr: true},
		{name: "extra generate argument", args: []string{"--maintenance", "pgp", "generate", "extra"}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			command, err := ParseMaintenancePGPCommand(test.args)
			if (err != nil) != test.wantErr {
				t.Fatalf("parse error=%v wantErr=%t", err, test.wantErr)
			}
			if err == nil && (command.Action != test.wantAction || command.Kind != test.wantKind || command.Path != test.wantPath) {
				t.Fatalf("parsed command=%+v", command)
			}
		})
	}
}

func TestIsPGPMaintenanceCommand(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want bool
	}{
		{name: "pgp after config override", args: []string{"--config", "/srv/casai", "--maintenance", "pgp", "generate"}, want: true},
		{name: "pgp after server override", args: []string{"--maintenance", "--server", "system", "pgp", "rotate"}, want: true},
		{name: "backup remains in backup dispatcher", args: []string{"--maintenance", "backup"}},
		{name: "pgp config value is not a command", args: []string{"--maintenance", "--config", "pgp", "backup"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := isPGPMaintenanceCommand(test.args); got != test.want {
				t.Fatalf("isPGPMaintenanceCommand(%q) = %t, want %t", test.args, got, test.want)
			}
		})
	}
}

type fakePGPPublicKeyProvider struct {
	content     []byte
	fingerprint string
	err         error
}

func (provider fakePGPPublicKeyProvider) ExportPublicKey() ([]byte, error) {
	return append([]byte(nil), provider.content...), provider.err
}

func (provider fakePGPPublicKeyProvider) Fingerprint() (string, error) {
	return provider.fingerprint, provider.err
}

type pgpResponseTransport struct {
	responses []*http.Response
	requests  int
}

func (transport *pgpResponseTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.requests++
	if request.Method != http.MethodPost || request.URL.Scheme != "https" {
		return nil, errors.New("unexpected keyserver request")
	}
	if transport.requests > len(transport.responses) {
		return nil, errors.New("unexpected extra keyserver request")
	}
	response := transport.responses[transport.requests-1]
	response.Request = request
	return response, nil
}

func TestPGPKeyserverRetryIsDurableAndBounded(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	transport := &pgpResponseTransport{responses: []*http.Response{
		{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("retry"))},
		{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"key_fpr":"0123456789ABCDEF0123456789ABCDEF01234567","status":"queued"}`))},
	}}
	published := make([]string, 0, 1)
	publisher := &PGPKeyserverPublisher{
		Manager:   fakePGPPublicKeyProvider{content: []byte("armored public key"), fingerprint: "0123456789ABCDEF0123456789ABCDEF01234567"},
		StatePath: filepath.Join(t.TempDir(), "security", "keyservers.state"),
		Client:    &http.Client{Transport: transport},
		Now:       func() time.Time { return now },
		RecordPublished: func(_ context.Context, fingerprint, host string, at time.Time) error {
			published = append(published, fingerprint+"/"+host+"/"+at.UTC().Format(time.RFC3339))
			return nil
		},
	}
	if err := publisher.Publish(context.Background(), []string{"keys.openpgp.org"}); err == nil {
		t.Fatal("HTTP 503 did not report a retryable error")
	}
	if transport.requests != 1 {
		t.Fatalf("first attempt request count=%d", transport.requests)
	}
	if err := publisher.RetryDue(context.Background(), []string{"keys.openpgp.org"}); err != nil {
		t.Fatalf("not-yet-due retry returned an error: %v", err)
	}
	if transport.requests != 1 {
		t.Fatalf("retry ran before its durable deadline: requests=%d", transport.requests)
	}
	now = now.Add(time.Minute)
	if err := publisher.RetryDue(context.Background(), []string{"keys.openpgp.org"}); err != nil {
		t.Fatalf("due retry failed: %v", err)
	}
	if transport.requests != 2 || len(published) != 1 {
		t.Fatalf("requests=%d published=%v", transport.requests, published)
	}
	info, err := os.Stat(publisher.StatePath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("keyserver state info=%v error=%v", info, err)
	}
	if pgpKeyserverBackoff(8) != 128*time.Minute || pgpKeyserverBackoff(20) != 6*time.Hour {
		t.Fatal("keyserver retry schedule did not grow within its bounds")
	}
}

func TestPGPKeyserverBackoffDoublesAfterEachFailure(t *testing.T) {
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}
	for attempt, expected := range want {
		if got := pgpKeyserverBackoff(attempt + 1); got != expected {
			t.Errorf("attempt %d backoff = %s, want %s", attempt+1, got, expected)
		}
	}
}

func TestPGPKeyserverFinalClientErrorIsNotRetried(t *testing.T) {
	transport := &pgpResponseTransport{responses: []*http.Response{{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader("rejected"))}}}
	publisher := &PGPKeyserverPublisher{
		Manager:   fakePGPPublicKeyProvider{content: []byte("armored public key"), fingerprint: "0123456789ABCDEF0123456789ABCDEF01234567"},
		StatePath: filepath.Join(t.TempDir(), "keyservers.state"),
		Client:    &http.Client{Transport: transport},
	}
	if err := publisher.Publish(context.Background(), []string{"keys.openpgp.org"}); err == nil {
		t.Fatal("HTTP 400 did not report a final keyserver error")
	}
	if err := publisher.RetryDue(context.Background(), []string{"keys.openpgp.org"}); err != nil {
		t.Fatalf("final keyserver error was retried: %v", err)
	}
	if transport.requests != 1 {
		t.Fatalf("final keyserver error request count=%d", transport.requests)
	}
}

func TestPGPKeyserverNetworkRetriesStopAfterEightAttempts(t *testing.T) {
	responses := make([]*http.Response, 8)
	for index := range responses {
		responses[index] = &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("retry"))}
	}
	transport := &pgpResponseTransport{responses: responses}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	publisher := &PGPKeyserverPublisher{
		Manager:   fakePGPPublicKeyProvider{content: []byte("armored public key"), fingerprint: "0123456789ABCDEF0123456789ABCDEF01234567"},
		StatePath: filepath.Join(t.TempDir(), "keyservers.state"),
		Client:    &http.Client{Transport: transport},
		Now:       func() time.Time { return now },
	}
	if err := publisher.Publish(context.Background(), []string{"keys.openpgp.org"}); err == nil {
		t.Fatal("first retryable failure was not reported")
	}
	for attempt := 1; attempt < 8; attempt++ {
		now = now.Add(pgpKeyserverBackoff(attempt))
		if err := publisher.RetryDue(context.Background(), []string{"keys.openpgp.org"}); err == nil {
			t.Fatalf("retryable failure %d was not reported", attempt+1)
		}
	}
	if transport.requests != 8 {
		t.Fatalf("requests after eighth failure=%d", transport.requests)
	}
	now = now.Add(24 * time.Hour)
	if err := publisher.RetryDue(context.Background(), []string{"keys.openpgp.org"}); err != nil {
		t.Fatalf("exhausted retry state returned an error: %v", err)
	}
	if transport.requests != 8 {
		t.Fatalf("exhausted keyserver state made another request: %d", transport.requests)
	}
}

func TestPGPKeyserverHostAndTypedConfirmationValidation(t *testing.T) {
	for _, host := range []string{"keys.openpgp.org", "keyserver.ubuntu.com"} {
		if !validPGPKeyserverHost(host) {
			t.Errorf("valid host %q rejected", host)
		}
	}
	for _, host := range []string{"https://keys.openpgp.org", "127.0.0.1", "keys.openpgp.org/pks/add", "bad host"} {
		if validPGPKeyserverHost(host) {
			t.Errorf("unsafe host %q accepted", host)
		}
	}
	if !pgpConfirmationMatches("DELETE PGP KEY", "DELETE PGP KEY") || pgpConfirmationMatches("DELETE PGP KEY", "DELETE PGP KEY ") {
		t.Fatal("typed confirmation accepted an inexact phrase")
	}
}

type fakePGPActionGuard struct {
	typed      string
	reason     string
	freshCalls int
	limit      int
	window     time.Duration
	actions    []string
	limits     []int
	audits     []PGPActionAudit
	allow      bool
}

func (guard *fakePGPActionGuard) Authorize(context.Context, string) (PGPActionActor, error) {
	return PGPActionActor{Type: "root", ID: "uid:0", OSUsername: "root"}, nil
}

func (guard *fakePGPActionGuard) FreshAuthenticate(context.Context, PGPActionActor) error {
	guard.freshCalls++
	return nil
}

func (guard *fakePGPActionGuard) AllowAttempt(_ context.Context, _ PGPActionActor, action string, limit int, window time.Duration) (bool, error) {
	guard.limit = limit
	guard.window = window
	guard.actions = append(guard.actions, action)
	guard.limits = append(guard.limits, limit)
	return guard.allow, nil
}

func (guard *fakePGPActionGuard) Confirm(context.Context, PGPActionActor, string, string) (string, string, error) {
	return guard.typed, guard.reason, nil
}

func (guard *fakePGPActionGuard) ConfirmIdentityMismatch(context.Context, PGPActionActor) (bool, error) {
	return false, nil
}

func (guard *fakePGPActionGuard) Audit(_ context.Context, entry PGPActionAudit) error {
	guard.audits = append(guard.audits, entry)
	return nil
}

func TestPGPSensitiveExportRequiresFreshAuthReasonAndExactConfirmation(t *testing.T) {
	guard := &fakePGPActionGuard{typed: pgpPrivateExportConfirmation, reason: "backup recovery", allow: true}
	runtime := &PGPMaintenanceRuntime{Guard: guard}
	operationRan := false
	actor := PGPActionActor{Type: "server_token", ID: "operator", OSUsername: "operator"}
	err := runtime.runSensitive(context.Background(), actor, "security.private_key_exported", pgpPrivateExportConfirmation, "", func() error {
		operationRan = true
		return nil
	})
	if err != nil || !operationRan || guard.freshCalls != 1 || guard.limit != 1 || guard.window != time.Hour {
		t.Fatalf("sensitive export err=%v operation=%t fresh=%d limit=%d window=%s", err, operationRan, guard.freshCalls, guard.limit, guard.window)
	}
	if len(guard.actions) != 2 || guard.actions[0] != "pgp_sensitive" || guard.limits[0] != 5 || guard.actions[1] != "security.private_key_exported" || guard.limits[1] != 1 {
		t.Fatalf("sensitive export rate limits = actions %v limits %v", guard.actions, guard.limits)
	}
	if len(guard.audits) != 2 || guard.audits[0].Outcome != "authorized" || guard.audits[1].Outcome != "success" || guard.audits[1].Source != "local" || guard.audits[1].Reason != "backup recovery" {
		t.Fatalf("private export audit events = %+v", guard.audits)
	}
	if guard.audits[1].Actor.Type != "operator" || guard.audits[1].Actor.ID != actor.OSUsername {
		t.Fatalf("private export actor did not retain the OS username: %+v", guard.audits[1].Actor)
	}
	guard.typed = "EXPORT PGP PRIVATE KEY extra"
	guard.audits = nil
	operationRan = false
	if err := runtime.runSensitive(context.Background(), actor, "security.private_key_exported", pgpPrivateExportConfirmation, "", func() error {
		operationRan = true
		return nil
	}); err == nil || operationRan || guard.audits[len(guard.audits)-1].Outcome != "rejected" {
		t.Fatalf("mismatched confirmation err=%v operation=%t audit=%+v", err, operationRan, guard.audits)
	}
}
