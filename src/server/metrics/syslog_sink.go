package metrics

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const syslogQueueSize = 10000

type SyslogSinkConfig struct {
	Address      string
	Transport    string
	AppName      string
	Facility     string
	ForwardDebug bool
	Secrets      []string
	TLSConfig    *tls.Config
	OnDrop       func()
}

type SyslogSink struct {
	config    SyslogSinkConfig
	network   string
	address   string
	queue     chan LokiEvent
	done      chan struct{}
	closed    chan struct{}
	mu        sync.Mutex
	accepting bool
	closeOnce sync.Once
}

func NewSyslogSink(config SyslogSinkConfig) (*SyslogSink, error) {
	if config.Address == "" {
		return nil, errors.New("syslog address is required")
	}
	transport := strings.ToLower(config.Transport)
	if transport == "" {
		transport = "udp"
	}
	if transport != "udp" && transport != "tcp" && transport != "tls" {
		return nil, errors.New("syslog transport must be udp, tcp, or tls")
	}
	if config.AppName == "" {
		config.AppName = "casai"
	}
	if config.Facility == "" {
		config.Facility = "user"
	}
	config.Secrets = append([]string(nil), config.Secrets...)
	if _, ok := syslogFacilities[config.Facility]; !ok {
		return nil, errors.New("invalid syslog facility")
	}
	network, address, err := normalizeSyslogAddress(config.Address, transport)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(config.Address, "/") && transport == "tls" {
		return nil, errors.New("syslog TLS does not support Unix sockets")
	}
	if transport == "tls" && config.TLSConfig == nil {
		config.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	if config.TLSConfig != nil {
		config.TLSConfig = config.TLSConfig.Clone()
		if config.TLSConfig.MinVersion < tls.VersionTLS12 {
			config.TLSConfig.MinVersion = tls.VersionTLS12
		}
	}
	sink := &SyslogSink{config: config, network: network, address: address, queue: make(chan LokiEvent, syslogQueueSize), done: make(chan struct{}), closed: make(chan struct{}), accepting: true}
	go sink.run()
	return sink, nil
}

func normalizeSyslogAddress(address, transport string) (string, string, error) {
	if strings.HasPrefix(address, "/") {
		if transport == "tls" {
			return "", "", errors.New("syslog TLS does not support Unix sockets")
		}
		if strings.TrimSpace(address) != address || strings.ContainsAny(address, "\r\n\x00") {
			return "", "", errors.New("invalid syslog Unix socket path")
		}
		if transport == "udp" {
			return "unixgram", address, nil
		}
		return "unix", address, nil
	}
	defaultPort := "514"
	if transport == "tls" {
		defaultPort = "6514"
	}
	host := address
	port := defaultPort
	if parsedHost, parsedPort, err := net.SplitHostPort(address); err == nil {
		host, port = parsedHost, parsedPort
	} else if ip := net.ParseIP(strings.Trim(address, "[]")); ip != nil {
		host = ip.String()
	} else if strings.Contains(address, ":") {
		return "", "", errors.New("invalid syslog host and port")
	}
	portNumber, err := strconv.Atoi(port)
	if host == "" || err != nil || portNumber < 1 || portNumber > 65535 || strings.ContainsAny(host, "\r\n\x00") {
		return "", "", errors.New("invalid syslog host or port")
	}
	network := transport
	if transport == "tls" {
		network = "tcp"
	}
	return network, net.JoinHostPort(host, port), nil
}

func (sink *SyslogSink) Write(event LokiEvent) bool {
	if sink == nil || event.Debug && !sink.config.ForwardDebug {
		return false
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}
	for _, secret := range sink.config.Secrets {
		if secret != "" {
			event.Line = strings.ReplaceAll(event.Line, secret, "xxxxx")
		}
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if !sink.accepting {
		return false
	}
	select {
	case sink.queue <- event:
		return true
	default:
		if sink.config.OnDrop != nil {
			sink.config.OnDrop()
		}
		return false
	}
}

func (sink *SyslogSink) Close(ctx context.Context) error {
	if sink == nil {
		return nil
	}
	sink.closeOnce.Do(func() {
		sink.mu.Lock()
		sink.accepting = false
		close(sink.done)
		sink.mu.Unlock()
	})
	select {
	case <-sink.closed:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (sink *SyslogSink) run() {
	defer close(sink.closed)
	for {
		select {
		case event := <-sink.queue:
			sink.send(event)
		case <-sink.done:
			for {
				select {
				case event := <-sink.queue:
					sink.send(event)
				default:
					return
				}
			}
		}
	}
}

func (sink *SyslogSink) send(event LokiEvent) {
	message := formatRFC5424(event, sink.config.AppName, sink.config.Facility)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	var connection net.Conn
	var err error
	if sink.config.Transport == "tls" {
		connection, err = tls.DialWithDialer(dialer, "tcp", sink.address, sink.config.TLSConfig)
	} else {
		connection, err = dialer.DialContext(ctx, sink.network, sink.address)
	}
	if err != nil {
		return
	}
	defer func() { _ = connection.Close() }()
	if sink.network == "udp" || sink.network == "unixgram" {
		_, _ = connection.Write([]byte(message))
		return
	}
	frame := strconv.Itoa(len(message)) + " " + message
	_, _ = fmt.Fprint(connection, frame)
}

func formatRFC5424(event LokiEvent, appName, facility string) string {
	severity := 6
	switch strings.ToLower(event.Level) {
	case "error", "fatal", "critical":
		severity = 3
	case "warn", "warning":
		severity = 4
	case "debug", "trace":
		severity = 7
	}
	priority := syslogFacilities[facility]*8 + severity
	timestamp := event.Timestamp.UTC().Format(time.RFC3339Nano)
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		hostname = "-"
	}
	appName = syslogToken(appName, 48)
	if appName == "" {
		appName = "casai"
	}
	message := strings.Map(func(character rune) rune {
		if character < 0x20 || character == 0x7f {
			return ' '
		}
		return character
	}, event.Line)
	return fmt.Sprintf("<%d>1 %s %s %s %d casai - %s", priority, timestamp, syslogToken(hostname, 255), appName, os.Getpid(), message)
}

func syslogToken(value string, limit int) string {
	value = strings.Map(func(character rune) rune {
		if character < 33 || character > 126 || character == '"' || character == ']' || character == '[' || character == '\\' {
			return '_'
		}
		return character
	}, value)
	if len(value) > limit {
		value = value[:limit]
	}
	return strings.Trim(value, "_")
}

var syslogFacilities = map[string]int{
	"kern": 0, "user": 1, "mail": 2, "daemon": 3, "auth": 4, "syslog": 5,
	"lpr": 6, "news": 7, "uucp": 8, "cron": 9, "authpriv": 10, "ftp": 11,
	"local0": 16, "local1": 17, "local2": 18, "local3": 19,
	"local4": 20, "local5": 21, "local6": 22, "local7": 23,
}
