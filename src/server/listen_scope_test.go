package server

import (
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
)

func TestListenScopePrivateAndExplicitRanges(t *testing.T) {
	private, err := parseListenScope("private")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		address string
		allowed bool
	}{
		{"127.0.0.1", true},
		{"10.24.0.4", true},
		{"169.254.4.2", true},
		{"fc00::1", true},
		{"fe80::1", true},
		{"8.8.8.8", false},
		{"2001:4860:4860::8888", false},
	} {
		if got := private.allows(netip.MustParseAddr(test.address)); got != test.allowed {
			t.Errorf("private scope allows %s = %t, want %t", test.address, got, test.allowed)
		}
	}

	explicit, err := parseListenScope("192.0.2.0/24,2001:db8::1")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		address string
		allowed bool
	}{
		{"192.0.2.50", true},
		{"192.0.3.1", false},
		{"2001:db8::1", true},
		{"2001:db8::2", false},
	} {
		if got := explicit.allows(netip.MustParseAddr(test.address)); got != test.allowed {
			t.Errorf("explicit scope allows %s = %t, want %t", test.address, got, test.allowed)
		}
	}
}

func TestListenScopeWildcardFamilyRules(t *testing.T) {
	ipv4, err := parseListenScope("0.0.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if !ipv4.ipv4WildcardOnly || !ipv4.allows(netip.MustParseAddr("203.0.113.4")) || ipv4.allows(netip.MustParseAddr("2001:db8::1")) {
		t.Fatal("explicit 0.0.0.0 must be IPv4-only")
	}
	dualStack, err := parseListenScope("::")
	if err != nil {
		t.Fatal(err)
	}
	if dualStack.ipv4WildcardOnly || !dualStack.allows(netip.MustParseAddr("203.0.113.4")) || !dualStack.allows(netip.MustParseAddr("2001:db8::1")) {
		t.Fatal("explicit :: must admit both address families")
	}
}

func TestIPv6UnavailableDetection(t *testing.T) {
	for _, message := range []string{"address family not supported by protocol", "protocol family not supported", "protocol not supported"} {
		if !ipv6Unavailable(errors.New(message)) {
			t.Errorf("ipv6Unavailable(%q) = false", message)
		}
	}
	if ipv6Unavailable(errors.New("address already in use")) {
		t.Fatal("ordinary bind failure was classified as missing IPv6 support")
	}
}

type localAddressConn struct {
	net.Conn
	local net.Addr
}

func (connection localAddressConn) LocalAddr() net.Addr { return connection.local }

type connectionSequenceListener struct {
	connections []net.Conn
}

func (listener *connectionSequenceListener) Accept() (net.Conn, error) {
	if len(listener.connections) == 0 {
		return nil, io.EOF
	}
	connection := listener.connections[0]
	listener.connections = listener.connections[1:]
	return connection, nil
}

func (*connectionSequenceListener) Close() error   { return nil }
func (*connectionSequenceListener) Addr() net.Addr { return &net.TCPAddr{} }

func TestScopedListenerRejectsOutOfScopeConnections(t *testing.T) {
	blockedServer, blockedPeer := net.Pipe()
	allowedServer, allowedPeer := net.Pipe()
	t.Cleanup(func() {
		_ = blockedPeer.Close()
		_ = allowedPeer.Close()
		_ = allowedServer.Close()
	})
	inner := &connectionSequenceListener{connections: []net.Conn{
		localAddressConn{Conn: blockedServer, local: &net.TCPAddr{IP: net.ParseIP("8.8.8.8"), Port: 64000}},
		localAddressConn{Conn: allowedServer, local: &net.TCPAddr{IP: net.ParseIP("192.168.1.8"), Port: 64000}},
	}}
	scope, err := parseListenScope("private")
	if err != nil {
		t.Fatal(err)
	}
	listener := scopedListener{Listener: inner, scope: scope}
	accepted, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if accepted.LocalAddr().String() != "192.168.1.8:64000" {
		t.Fatalf("accepted connection destination = %s, want private destination", accepted.LocalAddr())
	}
}

func TestScopedListenerExposesItsBoundSocketForChildHandoff(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	})
	scope, err := parseListenScope("private")
	if err != nil {
		t.Fatal(err)
	}
	file, err := (scopedListener{Listener: listener, scope: scope}).File()
	if err != nil {
		t.Fatal(err)
	}
	if file == nil {
		t.Fatal("scoped listener returned a nil socket file")
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}
