package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

var publicIPServices = []string{
	"https://ifcfg.us",
	"https://ifconfig.co/ip",
	"https://ifconfig.me/ip",
	"https://api.ipify.org",
	"https://icanhazip.com",
	"https://checkip.amazonaws.com",
}

func refreshPublicAddresses(ctx context.Context) error {
	type result struct {
		family int
		value  string
		err    error
	}
	results := make(chan result, 2)
	for _, family := range []int{4, 6} {
		go func(family int) {
			address, err := lookupPublicIP(ctx, family, publicIPServices)
			results <- result{family: family, value: address, err: err}
		}(family)
	}
	var ipv4, ipv6 string
	var failures []error
	for range 2 {
		found := <-results
		if found.err != nil {
			failures = append(failures, found.err)
			continue
		}
		if found.family == 4 {
			ipv4 = found.value
		} else {
			ipv6 = found.value
		}
	}
	if ipv4 != "" || ipv6 != "" {
		setPublicAddresses(ipv4, ipv6)
		return nil
	}
	return errors.Join(failures...)
}

func lookupPublicIP(ctx context.Context, family int, endpoints []string) (string, error) {
	if family != 4 && family != 6 {
		return "", errors.New("public IP family must be 4 or 6")
	}
	network := fmt.Sprintf("tcp%d", family)
	dialer := &net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(dialContext context.Context, _, address string) (net.Conn, error) {
			return dialer.DialContext(dialContext, network, address)
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, endpoint := range endpoints {
		requestContext, cancel := context.WithTimeout(ctx, 3*time.Second)
		request, err := http.NewRequestWithContext(requestContext, http.MethodGet, endpoint, nil)
		if err != nil {
			cancel()
			continue
		}
		request.Header.Set("Accept", "text/plain")
		response, err := client.Do(request)
		if err != nil {
			cancel()
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 129))
		closeErr := response.Body.Close()
		cancel()
		if readErr != nil || closeErr != nil || response.StatusCode != http.StatusOK || len(body) > 128 {
			continue
		}
		candidate := strings.TrimSpace(string(body))
		address, err := netip.ParseAddr(candidate)
		if err != nil || address.Zone() != "" || address.Is4() != (family == 4) || !isPublicAddress(address) {
			continue
		}
		return address.String(), nil
	}
	return "", fmt.Errorf("no public IPv%d address service returned a valid address", family)
}

func isPublicAddress(address netip.Addr) bool {
	return address.IsValid() && address.IsGlobalUnicast() && !address.IsPrivate() && !address.IsLoopback() && !address.IsLinkLocalUnicast() && !address.IsUnspecified() && !address.IsMulticast()
}
