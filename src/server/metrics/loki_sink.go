package metrics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math/rand"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	lokiBatchSize   = 1000
	lokiQueueSize   = 10000
	lokiFlushPeriod = time.Second
)

// LokiEvent is one already-formatted log event offered to the remote sink.
type LokiEvent struct {
	Timestamp time.Time
	Line      string
	Level     string
	Stream    string
	Debug     bool
}

// LokiSinkConfig contains the operator-controlled Loki connection settings.
type LokiSinkConfig struct {
	URL          string
	BearerToken  string
	Username     string
	Password     string
	Tenant       string
	Environment  string
	ForwardDebug bool
	Secrets      []string
	OnStatus     func(LokiStatus)
	OnDrop       func()
}

type lokiValue [2]string

type lokiStream struct {
	Stream map[string]string `json:"stream"`
	Values []lokiValue       `json:"values"`
}

type lokiRequest struct {
	Streams []lokiStream `json:"streams"`
}

// LokiSink asynchronously batches log events and sends them to a Loki push API.
type LokiSink struct {
	config    LokiSinkConfig
	client    *http.Client
	url       string
	queue     chan LokiEvent
	done      chan struct{}
	closed    chan struct{}
	close     sync.Once
	mu        sync.RWMutex
	status    LokiStatus
	accepting bool
}

// NewLokiSink creates a running sink. An empty URL creates a disabled sink.
func NewLokiSink(config LokiSinkConfig) (*LokiSink, error) {
	config.Secrets = append([]string(nil), config.Secrets...)
	sink := &LokiSink{
		config:    config,
		queue:     make(chan LokiEvent, lokiQueueSize),
		done:      make(chan struct{}),
		closed:    make(chan struct{}),
		status:    LokiStatus{Enabled: config.URL != "", State: "disabled"},
		accepting: config.URL != "",
	}
	if config.URL == "" {
		close(sink.closed)
		return sink, nil
	}
	parsed, err := url.Parse(config.URL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || !strings.HasSuffix(parsed.Path, "/loki/api/v1/push") {
		return nil, errors.New("invalid Loki push URL")
	}
	if (config.Username == "") != (config.Password == "") {
		return nil, errors.New("loki Basic authentication requires a username and password")
	}
	sink.url = parsed.String()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = lokiPinnedDialer(parsed.Scheme)
	sink.client = &http.Client{Transport: transport, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	sink.status.State = "idle"
	sink.publishStatus()
	go sink.run()
	return sink, nil
}

func lokiPinnedDialer(scheme string) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, errors.New("invalid Loki network address")
		}
		var candidates []net.IP
		if ip := net.ParseIP(host); ip != nil {
			candidates = []net.IP{ip}
		} else {
			resolved, resolveErr := net.DefaultResolver.LookupIPAddr(ctx, host)
			if resolveErr != nil {
				return nil, errors.New("loki host resolution failed")
			}
			for _, item := range resolved {
				candidates = append(candidates, item.IP)
			}
		}
		for _, candidate := range candidates {
			if candidate.IsUnspecified() || candidate.IsMulticast() || candidate.IsLinkLocalUnicast() {
				continue
			}
			if scheme == "http" && !lokiPrivateAddress(candidate) {
				continue
			}
			dialer := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
			return dialer.DialContext(ctx, network, net.JoinHostPort(candidate.String(), port))
		}
		return nil, errors.New("loki host resolved outside the allowed network")
	}
}

func lokiPrivateAddress(ip net.IP) bool {
	address, err := netip.ParseAddr(ip.String())
	if err != nil {
		return false
	}
	sharedCarrierRange := netip.MustParsePrefix("100.64.0.0/10")
	return address.IsLoopback() || address.IsPrivate() || sharedCarrierRange.Contains(address)
}

// Write queues an event without blocking. Events from the debug stream are
// ignored unless ForwardDebug is enabled. When full, the newest event drops.
func (sink *LokiSink) Write(event LokiEvent) bool {
	if sink == nil || !sink.status.Enabled || (event.Debug && !sink.config.ForwardDebug) {
		return false
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now()
	}
	event.Line = sink.redact(event.Line)
	if event.Level == "" {
		event.Level = "info"
	}
	event.Stream = safeLokiStream(event.Stream, event.Level, event.Debug)
	sink.mu.Lock()
	if !sink.accepting {
		sink.mu.Unlock()
		return false
	}
	select {
	case sink.queue <- event:
		sink.mu.Unlock()
		sink.updateQueueDepth()
		return true
	default:
		sink.mu.Unlock()
		if sink.config.OnDrop != nil {
			sink.config.OnDrop()
		}
		sink.updateStatus("error", "queue_full")
		return false
	}
}

// Status returns the latest local delivery state without contacting Loki.
func (sink *LokiSink) Status() LokiStatus {
	sink.mu.RLock()
	defer sink.mu.RUnlock()
	status := sink.status
	status.QueueDepth = len(sink.queue)
	if status.LastSuccessAt != nil {
		when := *status.LastSuccessAt
		status.LastSuccessAt = &when
	}
	if status.LastFailureCode != nil {
		code := *status.LastFailureCode
		status.LastFailureCode = &code
	}
	return status
}

// Close stops accepting events, flushes queued events, then returns.
func (sink *LokiSink) Close(ctx context.Context) error {
	if sink == nil || !sink.status.Enabled {
		return nil
	}
	sink.close.Do(func() {
		sink.mu.Lock()
		sink.accepting = false
		close(sink.done)
		sink.mu.Unlock()
	})
	select {
	case <-sink.closed:
		status := sink.Status()
		if status.State == "error" {
			return errors.New("loki delivery failed")
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (sink *LokiSink) run() {
	defer close(sink.closed)
	ticker := time.NewTicker(lokiFlushPeriod)
	defer ticker.Stop()
	batch := make([]LokiEvent, 0, lokiBatchSize)
	for {
		select {
		case event := <-sink.queue:
			batch = append(batch, event)
			if len(batch) == lokiBatchSize {
				sink.deliver(batch)
				batch = batch[:0]
			}
		case <-ticker.C:
			if len(batch) > 0 {
				sink.deliver(batch)
				batch = batch[:0]
			}
		case <-sink.done:
			for {
				select {
				case event := <-sink.queue:
					batch = append(batch, event)
					if len(batch) == lokiBatchSize {
						sink.deliver(batch)
						batch = batch[:0]
					}
				default:
					if len(batch) > 0 {
						sink.deliver(batch)
					}
					return
				}
			}
		}
	}
}

func (sink *LokiSink) deliver(events []LokiEvent) {
	sink.updateStatus("sending", "")
	callTimeout := sink.client.Timeout
	if callTimeout <= 0 {
		callTimeout = 10 * time.Second
	}
	callContext, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	streams := make(map[string]*lokiStream)
	for _, event := range events {
		labels := map[string]string{"service": "casai", "level": safeLokiLevel(event.Level), "stream": event.Stream}
		if sink.config.Environment != "" {
			labels["environment"] = sink.config.Environment
		}
		key := labels["level"] + "\x00" + labels["stream"] + "\x00" + labels["environment"]
		stream := streams[key]
		if stream == nil {
			stream = &lokiStream{Stream: labels}
			streams[key] = stream
		}
		stream.Values = append(stream.Values, lokiValue{strconv.FormatInt(event.Timestamp.UnixNano(), 10), event.Line})
	}
	requestBody := lokiRequest{Streams: make([]lokiStream, 0, len(streams))}
	for _, stream := range streams {
		requestBody.Streams = append(requestBody.Streams, *stream)
	}
	body, err := json.Marshal(requestBody)
	if err != nil {
		sink.updateStatus("error", "encode")
		return
	}
	var response *http.Response
	for attempt := 0; attempt < 4; attempt++ {
		request, requestErr := http.NewRequestWithContext(callContext, http.MethodPost, sink.url, bytes.NewReader(body))
		if requestErr != nil {
			sink.updateStatus("error", "request")
			return
		}
		request.Header.Set("Content-Type", "application/json")
		if sink.config.Tenant != "" {
			request.Header.Set("X-Scope-OrgID", sink.config.Tenant)
		}
		if sink.config.BearerToken != "" {
			request.Header.Set("Authorization", "Bearer "+sink.config.BearerToken)
		} else if sink.config.Username != "" || sink.config.Password != "" {
			request.SetBasicAuth(sink.config.Username, sink.config.Password)
		}
		response, err = sink.client.Do(request)
		if err == nil && response.StatusCode >= 200 && response.StatusCode < 300 {
			_ = response.Body.Close()
			sink.mu.Lock()
			now := time.Now().UTC()
			sink.status.LastSuccessAt = &now
			sink.status.LastFailureCode = nil
			sink.status.State = "idle"
			sink.status.QueueDepth = len(sink.queue)
			sink.mu.Unlock()
			sink.publishStatus()
			return
		}
		retryable := retryableLokiPostError(err)
		if response != nil {
			_ = response.Body.Close()
		}
		if !retryable || attempt == 3 {
			code := "http_4xx"
			if err != nil {
				code = "transport"
			} else if response.StatusCode >= 500 {
				code = "http_5xx"
			} else if response.StatusCode >= 300 && response.StatusCode < 400 {
				code = "http_3xx"
			}
			sink.updateStatus("error", code)
			return
		}
		wait := time.Second << attempt
		if wait > 30*time.Second {
			wait = 30 * time.Second
		}
		wait = wait/2 + time.Duration(rand.Int63n(int64(wait/2)+1))
		timer := time.NewTimer(wait)
		select {
		case <-callContext.Done():
			timer.Stop()
			sink.updateStatus("error", "transport")
			return
		case <-timer.C:
		}
	}
}

func retryableLokiPostError(err error) bool {
	if err == nil {
		return false
	}
	var requestError *url.Error
	if !errors.As(err, &requestError) {
		return false
	}
	var networkError *net.OpError
	return errors.As(requestError.Err, &networkError) && networkError.Op == "dial"
}

func safeLokiStream(stream, level string, debug bool) string {
	if debug {
		return "debug"
	}
	switch stream {
	case "access", "server", "error", "audit", "security":
		return stream
	}
	if safeLokiLevel(level) == "error" {
		return "error"
	}
	return "server"
}

func (sink *LokiSink) redact(line string) string {
	secrets := make([]string, 0, len(sink.config.Secrets)+3)
	secrets = append(secrets, sink.config.Secrets...)
	secrets = append(secrets, sink.config.BearerToken, sink.config.Username, sink.config.Password)
	for _, secret := range secrets {
		if secret != "" {
			line = strings.ReplaceAll(line, secret, "xxxxx")
		}
	}
	return line
}

func safeLokiLevel(level string) string {
	switch strings.ToLower(level) {
	case "debug", "trace":
		return "debug"
	case "info", "notice":
		return "info"
	case "warn", "warning":
		return "warn"
	case "error", "fatal", "critical":
		return "error"
	default:
		return "other"
	}
}

func (sink *LokiSink) updateStatus(state, failureCode string) {
	sink.mu.Lock()
	sink.status.State = state
	sink.status.QueueDepth = len(sink.queue)
	if failureCode != "" {
		code := failureCode
		sink.status.LastFailureCode = &code
	}
	sink.mu.Unlock()
	sink.publishStatus()
}

func (sink *LokiSink) updateQueueDepth() {
	sink.mu.Lock()
	sink.status.QueueDepth = len(sink.queue)
	sink.mu.Unlock()
	sink.publishStatus()
}

func (sink *LokiSink) publishStatus() {
	if sink.config.OnStatus != nil {
		sink.config.OnStatus(sink.Status())
	}
}
