package server

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
)

type listenScope struct {
	prefixes         []netip.Prefix
	ipv4WildcardOnly bool
}

var privateListenPrefixes = []string{
	"127.0.0.0/8", "::1/128", "10.0.0.0/8", "172.16.0.0/12",
	"192.168.0.0/16", "169.254.0.0/16", "fc00::/7", "fe80::/10",
}

func parseListenScope(value string) (listenScope, error) {
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsAny(value, "\x00\r\n") {
		return listenScope{}, errors.New("listen scope is empty or contains control characters")
	}
	scope := listenScope{ipv4WildcardOnly: value == "0.0.0.0"}
	for _, raw := range strings.Split(value, ",") {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			return listenScope{}, errors.New("listen scope contains an empty entry")
		}
		if strings.EqualFold(entry, "private") {
			for _, item := range privateListenPrefixes {
				prefix, _ := netip.ParsePrefix(item)
				scope.prefixes = append(scope.prefixes, prefix)
			}
			continue
		}
		if entry == "0.0.0.0" {
			scope.prefixes = append(scope.prefixes, netip.MustParsePrefix("0.0.0.0/0"))
			continue
		}
		if entry == "::" || entry == "[::]" {
			scope.prefixes = append(scope.prefixes, netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0"))
			continue
		}
		if prefix, err := netip.ParsePrefix(strings.Trim(entry, "[]")); err == nil {
			scope.prefixes = append(scope.prefixes, prefix.Masked())
			continue
		}
		address, err := netip.ParseAddr(strings.Trim(entry, "[]"))
		if err != nil || address.Zone() != "" {
			return listenScope{}, fmt.Errorf("listen scope entry %q must be private, an IP address, or a CIDR range", entry)
		}
		address = address.Unmap()
		bits := 128
		if address.Is4() {
			bits = 32
		}
		scope.prefixes = append(scope.prefixes, netip.PrefixFrom(address, bits))
	}
	if len(scope.prefixes) == 0 {
		return listenScope{}, errors.New("listen scope contains no addresses")
	}
	return scope, nil
}

func normalizeListenScope(value string) (string, error) {
	if _, err := parseListenScope(value); err != nil {
		return "", err
	}
	parts := strings.Split(value, ",")
	for index := range parts {
		parts[index] = strings.TrimSpace(parts[index])
		if prefix, err := netip.ParsePrefix(strings.Trim(parts[index], "[]")); err == nil {
			parts[index] = prefix.Masked().String()
			continue
		}
		if address, err := netip.ParseAddr(strings.Trim(parts[index], "[]")); err == nil {
			parts[index] = address.Unmap().String()
		} else {
			parts[index] = strings.ToLower(parts[index])
		}
	}
	return strings.Join(parts, ","), nil
}

func (scope listenScope) allows(address netip.Addr) bool {
	address = address.Unmap()
	for _, prefix := range scope.prefixes {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

type scopedListener struct {
	net.Listener
	scope listenScope
}

func (listener scopedListener) Accept() (net.Conn, error) {
	for {
		connection, err := listener.Listener.Accept()
		if err != nil {
			return nil, err
		}
		local, ok := connection.LocalAddr().(*net.TCPAddr)
		if ok {
			address, valid := netip.AddrFromSlice(local.IP)
			if valid && listener.scope.allows(address) {
				return connection, nil
			}
		}
		_ = connection.Close()
	}
}

func (listener scopedListener) File() (*os.File, error) {
	fileListener, ok := listener.Listener.(interface{ File() (*os.File, error) })
	if !ok {
		return nil, errors.New("listener does not expose an inheritable file")
	}
	return fileListener.File()
}
