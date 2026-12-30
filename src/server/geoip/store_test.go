package geoip

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (roundTrip roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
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
