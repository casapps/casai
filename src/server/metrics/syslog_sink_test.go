package metrics

import (
	"context"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestNormalizeSyslogAddressDefaultsAndUnixSockets(t *testing.T) {
	for _, test := range []struct {
		address   string
		transport string
		network   string
		want      string
	}{
		{address: "logs.example.test", transport: "udp", network: "udp", want: "logs.example.test:514"},
		{address: "logs.example.test", transport: "tcp", network: "tcp", want: "logs.example.test:514"},
		{address: "logs.example.test", transport: "tls", network: "tcp", want: "logs.example.test:6514"},
		{address: "[::1]:10514", transport: "tcp", network: "tcp", want: "[::1]:10514"},
		{address: "/run/syslog.sock", transport: "udp", network: "unixgram", want: "/run/syslog.sock"},
		{address: "/run/syslog.sock", transport: "tcp", network: "unix", want: "/run/syslog.sock"},
	} {
		network, address, err := normalizeSyslogAddress(test.address, test.transport)
		if err != nil || network != test.network || address != test.want {
			t.Errorf("normalizeSyslogAddress(%q, %q) = %q, %q, %v", test.address, test.transport, network, address, err)
		}
	}
	if _, _, err := normalizeSyslogAddress("/run/syslog.sock", "tls"); err == nil {
		t.Fatal("TLS accepted a Unix socket path")
	}
	if _, _, err := normalizeSyslogAddress("logs.example.test:70000", "tcp"); err == nil {
		t.Fatal("out-of-range syslog port was accepted")
	}
}

func TestFormatRFC5424MapsSeverityAndSanitizesControlCharacters(t *testing.T) {
	message := formatRFC5424(LokiEvent{Timestamp: time.Date(2026, 12, 29, 12, 0, 0, 123, time.UTC), Line: "event\nvalue", Level: "error"}, "casai api", "user")
	if !strings.Contains(message, "<11>1 2026-12-29T12:00:00.000000123Z") || !strings.Contains(message, "casai_api") || !strings.HasSuffix(message, "event value") {
		t.Fatalf("unexpected RFC 5424 message: %q", message)
	}
}

func TestSyslogUDPSinkSendsDatagramAsynchronously(t *testing.T) {
	collector, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := collector.Close(); err != nil {
			t.Errorf("close UDP collector: %v", err)
		}
	}()
	address := collector.LocalAddr().String()
	sink, err := NewSyslogSink(SyslogSinkConfig{Address: address, Transport: "udp", AppName: "casai", Facility: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if !sink.Write(LokiEvent{Timestamp: time.Now(), Level: "info", Line: "queued event"}) {
		t.Fatal("syslog sink rejected event")
	}
	if err := collector.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 2048)
	count, _, err := collector.ReadFrom(buffer)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(buffer[:count]), " queued event") {
		t.Fatalf("syslog datagram did not contain event: %q", buffer[:count])
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := sink.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestSyslogTCPSinkUsesOctetCounting(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil {
			t.Errorf("close TCP listener: %v", err)
		}
	}()
	accepted := make(chan string, 1)
	go func() {
		connection, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		defer func() {
			if err := connection.Close(); err != nil {
				t.Errorf("close TCP connection: %v", err)
			}
		}()
		data, _ := io.ReadAll(connection)
		accepted <- string(data)
	}()
	sink, err := NewSyslogSink(SyslogSinkConfig{Address: listener.Addr().String(), Transport: "tcp", AppName: "casai", Facility: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if !sink.Write(LokiEvent{Timestamp: time.Now(), Level: "warning", Line: "queued event"}) {
		t.Fatal("syslog sink rejected event")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := sink.Close(ctx); err != nil {
		t.Fatal(err)
	}
	frame := <-accepted
	separator := strings.IndexByte(frame, ' ')
	if separator <= 0 || !strings.Contains(frame[separator+1:], "<12>1 ") {
		t.Fatalf("syslog TCP did not use RFC 6587 octet-counting: %q", frame)
	}
	declaredLength := frame[:separator]
	if declaredLength != strconv.Itoa(len(frame[separator+1:])) {
		t.Fatalf("octet count %q does not match message length %d", declaredLength, len(frame[separator+1:]))
	}
}
