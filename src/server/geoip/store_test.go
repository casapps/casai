package geoip

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (roundTrip roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func TestRefreshFailurePreservesLastGoodDatabaseStatusMetadata(t *testing.T) {
	manager, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	updatedAt := time.Date(2026, time.December, 29, 12, 0, 0, 0, time.UTC)
	manager.statuses["country"] = DatabaseStatus{ID: "country", File: "user-country.mmdb", DatabaseType: "Country (compat=GeoLite2-Country)", BuildEpoch: 123, Size: 456, UpdatedAt: updatedAt, Status: "ok"}
	manager.setStatus("country", "degraded", errors.New("temporary source failure"))
	status := manager.Statuses()[1]
	if status.Status != "degraded" || status.File != "user-country.mmdb" || status.DatabaseType != "Country (compat=GeoLite2-Country)" || status.BuildEpoch != 123 || status.Size != 456 || !status.UpdatedAt.Equal(updatedAt) || status.Error == nil {
		t.Fatalf("refresh failure status = %#v; last-good metadata was not preserved", status)
	}
}

func TestManagerRequiresDirectoryAndStartsDegradedWithoutDatabases(t *testing.T) {
	if _, err := NewManager("  ", nil); err == nil {
		t.Fatal("empty GeoIP directory was accepted")
	}
	manager, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	statuses := manager.Statuses()
	if len(statuses) != 4 {
		t.Fatalf("database status count = %d, want four", len(statuses))
	}
	for _, status := range statuses {
		if status.Status != "degraded" {
			t.Errorf("database %s status = %s, want degraded", status.ID, status.Status)
		}
	}
}

func TestParseFreshnessMarkerUsesTheTwentyOneDayBoundary(t *testing.T) {
	now := time.Date(2026, time.December, 31, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name      string
		updatedAt time.Time
		wantState string
		wantError bool
	}{
		{name: "fresh", updatedAt: now.Add(-staleAfter + time.Second), wantState: "ok"},
		{name: "exactly twenty one days", updatedAt: now.Add(-staleAfter), wantState: "ok"},
		{name: "older than twenty one days", updatedAt: now.Add(-staleAfter - time.Second), wantState: "degraded"},
		{name: "future timestamp", updatedAt: now.Add(25 * time.Hour), wantState: "degraded", wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			gotUpdatedAt, gotState, err := parseFreshnessMarker([]byte(test.updatedAt.Format(time.RFC3339)), now)
			if (err != nil) != test.wantError || gotState != test.wantState {
				t.Fatalf("parseFreshnessMarker() = (%v, %q, %v), want state %q and error %t", gotUpdatedAt, gotState, err, test.wantState, test.wantError)
			}
			if !test.wantError && !gotUpdatedAt.Equal(test.updatedAt) {
				t.Fatalf("freshness timestamp = %s, want %s", gotUpdatedAt, test.updatedAt)
			}
		})
	}
}

func TestReplaceDatabaseAndMarkerRestoresPreviousDatabaseOnMarkerFailure(t *testing.T) {
	directory := t.TempDir()
	finalPath := filepath.Join(directory, "country.mmdb")
	stagedPath := filepath.Join(directory, "country.new")
	markerPath := filepath.Join(directory, "country.last_updated")
	if err := os.WriteFile(finalPath, []byte("previous"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stagedPath, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(markerPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := replaceDatabaseAndMarker(stagedPath, finalPath, markerPath, time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)); err == nil {
		t.Fatal("replaceDatabaseAndMarker() succeeded with an obstructed marker path")
	}
	data, err := os.ReadFile(finalPath)
	if err != nil || string(data) != "previous" {
		t.Fatalf("database after marker failure = %q, %v; want previous contents", data, err)
	}
	if info, err := os.Stat(markerPath); err != nil || !info.IsDir() {
		t.Fatalf("marker obstruction changed after failed update: info=%v err=%v", info, err)
	}
}

func TestReplaceDatabaseAndMarkerRemovesUncommittedDatabaseWithoutPreviousCopy(t *testing.T) {
	directory := t.TempDir()
	finalPath := filepath.Join(directory, "country.mmdb")
	stagedPath := filepath.Join(directory, "country.new")
	markerPath := filepath.Join(directory, "country.last_updated")
	if err := os.WriteFile(stagedPath, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(markerPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := replaceDatabaseAndMarker(stagedPath, finalPath, markerPath, time.Now().UTC()); err == nil {
		t.Fatal("replaceDatabaseAndMarker() succeeded with an obstructed marker path")
	}
	if _, err := os.Stat(finalPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("uncommitted database remains after marker failure: %v", err)
	}
}

func TestReplaceDatabaseAndMarkerKeepsSnapshotWhenRollbackFails(t *testing.T) {
	directory := t.TempDir()
	finalPath := filepath.Join(directory, "country.mmdb")
	stagedPath := filepath.Join(directory, "country.new")
	markerPath := filepath.Join(directory, "country.last_updated")
	if err := os.WriteFile(finalPath, []byte("previous"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stagedPath, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(markerPath, 0o700); err != nil {
		t.Fatal(err)
	}
	renameCalls := 0
	rename := func(source, destination string) error {
		renameCalls++
		if renameCalls == 2 {
			return errors.New("rollback rename failed")
		}
		return os.Rename(source, destination)
	}
	if err := replaceDatabaseAndMarkerWithRename(stagedPath, finalPath, markerPath, time.Now().UTC(), rename); err == nil {
		t.Fatal("replaceDatabaseAndMarkerWithRename() succeeded despite marker and rollback failures")
	}
	backups, err := filepath.Glob(filepath.Join(directory, ".geoip-previous-*"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("rollback snapshot paths = %v, %v; want one preserved snapshot", backups, err)
	}
	data, err := os.ReadFile(backups[0])
	if err != nil || string(data) != "previous" {
		t.Fatalf("preserved rollback snapshot = %q, %v; want previous contents", data, err)
	}
}

func TestManagerRefreshMarksGoneSourcesAsErrorsAndKeepsUnavailable(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Header.Get("User-Agent") != "casai/1.2.3" || request.URL.Scheme != "https" {
			t.Errorf("unexpected GeoIP request: %s %q", request.URL, request.Header.Get("User-Agent"))
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody, Header: make(http.Header), Request: request}, nil
	})}
	manager, err := NewManager(t.TempDir(), client, "casai/1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	if err := manager.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("Refresh() error = %v", err)
	}
	for _, status := range manager.Statuses() {
		if status.Status != "error" || status.Error == nil {
			t.Errorf("gone source %s status = %#v", status.ID, status)
		}
	}
	if _, found, err := manager.Country([]byte{8, 8, 8, 8}); found || err == nil {
		t.Fatalf("missing country database lookup = (found=%t, err=%v)", found, err)
	}
}

func TestManagerRefreshPreservesTransientFailureAsDegraded(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("network unavailable")
	})}
	manager, err := NewManager(t.TempDir(), client)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	if err := manager.Refresh(context.Background()); err == nil {
		t.Fatal("Refresh() succeeded despite failed downloads")
	}
	for _, status := range manager.Statuses() {
		if status.Status != "degraded" {
			t.Errorf("transient source %s status = %s, want degraded", status.ID, status.Status)
		}
	}
}

func TestManagerRefreshMarksSourceConfigurationFailuresAsErrors(t *testing.T) {
	for _, statusCode := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusMethodNotAllowed} {
		t.Run(http.StatusText(statusCode), func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: statusCode, Body: http.NoBody, Header: make(http.Header), Request: request}, nil
			})}
			manager, err := NewManager(t.TempDir(), client)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = manager.Close() }()
			if err := manager.Refresh(context.Background()); err == nil {
				t.Fatalf("Refresh() succeeded for HTTP %d", statusCode)
			}
			for _, status := range manager.Statuses() {
				if status.Status != "error" || status.Error == nil {
					t.Errorf("configuration failure source %s status = %#v, want error", status.ID, status)
				}
			}
		})
	}
}

func TestManagerRefreshClassifiesOnlyGoneAndConfigurationFailuresAsPermanent(t *testing.T) {
	for _, test := range []struct {
		status    int
		permanent bool
	}{
		{http.StatusNotFound, true},
		{http.StatusGone, true},
		{http.StatusUnauthorized, true},
		{http.StatusForbidden, true},
		{http.StatusMethodNotAllowed, true},
		{http.StatusBadRequest, false},
		{http.StatusInternalServerError, false},
		{http.StatusNotImplemented, false},
		{http.StatusTooManyRequests, false},
	} {
		t.Run(http.StatusText(test.status), func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: test.status, Body: http.NoBody, Header: make(http.Header), Request: request}, nil
			})}
			manager, err := NewManager(t.TempDir(), client)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = manager.Close() }()
			err = manager.Refresh(context.Background())
			if err == nil {
				t.Fatal("Refresh() succeeded for a failed source")
			}
			var retryable interface{ Retryable() bool }
			gotRetryable := errors.As(err, &retryable) && retryable.Retryable()
			if gotRetryable == test.permanent {
				t.Fatalf("HTTP %d retryable = %t, want %t", test.status, gotRetryable, !test.permanent)
			}
		})
	}
}

func TestSourceFailureWarningIsRateLimitedPerSourceForOneDay(t *testing.T) {
	var output bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	manager := &Manager{now: func() time.Time { return now }, sourceWarned: make(map[string]time.Time)}
	source := databaseSources[0]
	manager.warnSourceFailure(source, http.StatusNotFound, true)
	manager.warnSourceFailure(source, http.StatusNotFound, true)
	if strings.Count(output.String(), "Data source asn is gone") != 1 {
		t.Fatalf("warning count before one day = %d, output %q", strings.Count(output.String(), "Data source asn is gone"), output.String())
	}
	now = now.Add(24 * time.Hour)
	manager.warnSourceFailure(source, http.StatusNotFound, true)
	if strings.Count(output.String(), "Data source asn is gone") != 2 {
		t.Fatalf("warning count after one day = %d, output %q", strings.Count(output.String(), "Data source asn is gone"), output.String())
	}
}

func TestUnavailableLookupWarningIsRateLimitedToOncePerMinute(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	manager := &Manager{now: func() time.Time { return now }}
	warnings := 0
	warn := func(message string, _ ...any) {
		if message != "geoip_unavailable" {
			t.Errorf("warning message = %q, want geoip_unavailable", message)
		}
		warnings++
	}
	manager.warnUnavailable(warn)
	manager.warnUnavailable(warn)
	if warnings != 1 {
		t.Fatalf("warnings in first minute = %d, want 1", warnings)
	}
	now = now.Add(time.Minute)
	manager.warnUnavailable(warn)
	if warnings != 2 {
		t.Fatalf("warnings after one minute = %d, want 2", warnings)
	}
}
