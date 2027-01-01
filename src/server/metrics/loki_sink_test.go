package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type failingLokiRoundTripper struct {
	attempts int
}

func (transport *failingLokiRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	transport.attempts++
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
}

func TestLokiSinkRequestAndRedaction(t *testing.T) {
	requestSeen := make(chan *http.Request, 1)
	bodySeen := make(chan lokiRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requestSeen <- request.Clone(request.Context())
		var payload lokiRequest
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Errorf("decode Loki payload: %v", err)
		}
		bodySeen <- payload
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	sink, err := NewLokiSink(LokiSinkConfig{
		URL: server.URL + "/loki/api/v1/push", BearerToken: "push-secret", Tenant: "team-a",
		Environment: "production", Secrets: []string{"private-value"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !sink.Write(LokiEvent{Timestamp: time.Unix(12, 34), Line: "credential=private-value token=push-secret", Level: "warning"}) {
		t.Fatal("sink rejected event")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := sink.Close(ctx); err != nil {
		t.Fatalf("close sink: %v", err)
	}
	request := <-requestSeen
	if request.Header.Get("Content-Type") != "application/json" || request.Header.Get("X-Scope-OrgID") != "team-a" || request.Header.Get("Authorization") != "Bearer push-secret" {
		t.Fatalf("unexpected request headers: %#v", request.Header)
	}
	payload := <-bodySeen
	if len(payload.Streams) != 1 || len(payload.Streams[0].Values) != 1 {
		t.Fatalf("unexpected Loki streams: %#v", payload.Streams)
	}
	stream := payload.Streams[0]
	if stream.Stream["service"] != "casai" || stream.Stream["environment"] != "production" || stream.Stream["level"] != "warn" || stream.Stream["stream"] != "server" {
		t.Fatalf("unexpected labels: %#v", stream.Stream)
	}
	if stream.Values[0][0] != "12000000034" || stream.Values[0][1] != "credential=xxxxx token=xxxxx" {
		t.Fatalf("unexpected Loki value: %#v", stream.Values[0])
	}
}

func TestLokiSinkBasicAuthAndDebugFilter(t *testing.T) {
	requests := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests <- request.Header.Get("Authorization")
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	sink, err := NewLokiSink(LokiSinkConfig{URL: server.URL + "/loki/api/v1/push", Username: "operator", Password: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	if sink.Write(LokiEvent{Debug: true, Line: "hidden"}) {
		t.Fatal("debug event was forwarded while disabled")
	}
	if !sink.Write(LokiEvent{Line: "visible"}) {
		t.Fatal("regular event rejected")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := sink.Close(ctx); err != nil {
		t.Fatalf("close sink: %v", err)
	}
	if got := <-requests; !strings.HasPrefix(got, "Basic ") {
		t.Fatalf("authorization = %q, want Basic", got)
	}
}

func TestLokiSinkBatchesAtFixedLimit(t *testing.T) {
	counts := make(chan int, 2)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var payload lokiRequest
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Errorf("decode Loki payload: %v", err)
			return
		}
		count := 0
		for _, stream := range payload.Streams {
			count += len(stream.Values)
		}
		counts <- count
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	sink, err := NewLokiSink(LokiSinkConfig{URL: server.URL + "/loki/api/v1/push"})
	if err != nil {
		t.Fatal(err)
	}
	for index := 0; index < lokiBatchSize+1; index++ {
		if !sink.Write(LokiEvent{Line: "line"}) {
			t.Fatalf("write %d rejected", index)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sink.Close(ctx); err != nil {
		t.Fatalf("close sink: %v", err)
	}
	first, second := <-counts, <-counts
	if (first != lokiBatchSize || second != 1) && (second != lokiBatchSize || first != 1) {
		t.Fatalf("batch sizes = %d and %d", first, second)
	}
}

func TestLokiSinkBoundedQueueAndStatus(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		startOnce.Do(func() { close(started) })
		<-release
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	dropped := 0
	var dropMu sync.Mutex
	sink, err := NewLokiSink(LokiSinkConfig{URL: server.URL + "/loki/api/v1/push", OnDrop: func() {
		dropMu.Lock()
		dropped++
		dropMu.Unlock()
	}})
	if err != nil {
		t.Fatal(err)
	}
	sink.Write(LokiEvent{Line: "first"})
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("Loki request did not start")
	}
	for index := 0; index < lokiQueueSize; index++ {
		if !sink.Write(LokiEvent{Line: "queued"}) {
			t.Fatalf("queue filled early at %d", index)
		}
	}
	if sink.Write(LokiEvent{Line: "overflow"}) {
		t.Fatal("full queue accepted newest event")
	}
	if status := sink.Status(); status.QueueDepth != lokiQueueSize || status.LastFailureCode == nil || *status.LastFailureCode != "queue_full" {
		t.Fatalf("unexpected full queue status: %#v", status)
	}
	dropMu.Lock()
	if dropped != 1 {
		t.Fatalf("drop callback count = %d", dropped)
	}
	dropMu.Unlock()
	close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := sink.Close(ctx); err != nil {
		t.Fatalf("close sink: %v", err)
	}
}

func TestLokiSinkTransportFailureIsSanitized(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.Error(writer, "token=do-not-leak", http.StatusBadGateway)
	}))
	serverURL := server.URL
	server.Close()
	sink, err := NewLokiSink(LokiSinkConfig{URL: serverURL + "/loki/api/v1/push", BearerToken: "private-token"})
	if err != nil {
		t.Fatal(err)
	}
	sink.Write(LokiEvent{Line: "event"})
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	err = sink.Close(ctx)
	if err == nil || strings.Contains(err.Error(), "private-token") || strings.Contains(err.Error(), "do-not-leak") {
		t.Fatalf("unexpected close error: %v", err)
	}
	status := sink.Status()
	if status.State != "error" || status.LastFailureCode == nil || *status.LastFailureCode != "transport" {
		t.Fatalf("unexpected sanitized failure status: %#v", status)
	}
}

func TestLokiSinkDoesNotRetryHTTPFailureAfterPost(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests++
		writer.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	sink := &LokiSink{client: server.Client(), url: server.URL + "/loki/api/v1/push"}
	sink.deliver([]LokiEvent{{Timestamp: time.Unix(1, 0), Line: "event", Level: "info", Stream: "server"}})
	if requests != 1 {
		t.Fatalf("HTTP 503 POST attempts = %d, want 1", requests)
	}
	if status := sink.Status(); status.State != "error" || status.LastFailureCode == nil || *status.LastFailureCode != "http_5xx" {
		t.Fatalf("unexpected failed delivery status: %#v", status)
	}
}

func TestRetryableLokiPostErrorRequiresConnectionEstablishmentFailure(t *testing.T) {
	dialFailure := &url.Error{Op: http.MethodPost, URL: "https://loki.example.test", Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}}
	writeFailure := &url.Error{Op: http.MethodPost, URL: "https://loki.example.test", Err: &net.OpError{Op: "write", Net: "tcp", Err: errors.New("connection reset")}}
	if !retryableLokiPostError(dialFailure) {
		t.Fatal("connection establishment failure was not retryable")
	}
	for _, err := range []error{writeFailure, context.Canceled, errors.New("local failure")} {
		if retryableLokiPostError(err) {
			t.Errorf("ambiguous or local failure %v was retryable", err)
		}
	}
}

func TestLokiRetryWaitHonorsCallDeadline(t *testing.T) {
	transport := &failingLokiRoundTripper{}
	sink := &LokiSink{client: &http.Client{Transport: transport, Timeout: 10 * time.Millisecond}, url: "https://loki.example.test/loki/api/v1/push"}
	sink.deliver([]LokiEvent{{Timestamp: time.Unix(1, 0), Line: "event", Level: "info", Stream: "server"}})
	if transport.attempts != 1 {
		t.Fatalf("requests after call deadline = %d, want 1", transport.attempts)
	}
	if status := sink.Status(); status.State != "error" || status.LastFailureCode == nil || *status.LastFailureCode != "transport" {
		t.Fatalf("unexpected deadline failure status: %#v", status)
	}
}

func TestLokiHTTPAllowsOnlyLoopbackPrivateAndCarrierGradeNAT(t *testing.T) {
	for _, test := range []struct {
		address string
		allowed bool
	}{
		{address: "127.0.0.1", allowed: true},
		{address: "10.1.2.3", allowed: true},
		{address: "100.64.1.2", allowed: true},
		{address: "192.0.2.10", allowed: false},
		{address: "8.8.8.8", allowed: false},
	} {
		if got := lokiPrivateAddress(net.ParseIP(test.address)); got != test.allowed {
			t.Errorf("lokiPrivateAddress(%q)=%t, want %t", test.address, got, test.allowed)
		}
	}
}
