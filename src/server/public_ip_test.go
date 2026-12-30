package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestLookupPublicIPSkipsInvalidSourcesAndRequiresBareAddress(t *testing.T) {
	invalid := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusForbidden)
	}))
	defer invalid.Close()
	valid := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte("8.8.8.8\n"))
	}))
	defer valid.Close()
	got, err := lookupPublicIP(context.Background(), 4, []string{invalid.URL, valid.URL})
	if err != nil {
		t.Fatal(err)
	}
	if got != "8.8.8.8" {
		t.Fatalf("lookupPublicIP() = %q, want 8.8.8.8", got)
	}
}

func TestIsPublicAddressMatchesConfiguredAddressScope(t *testing.T) {
	for _, test := range []struct {
		address string
		want    bool
	}{
		{"8.8.8.8", true},
		{"2001:4860:4860::8888", true},
		{"127.0.0.1", false},
		{"10.0.0.1", false},
		{"169.254.1.1", false},
		{"fc00::1", false},
	} {
		address, err := netip.ParseAddr(test.address)
		if err != nil {
			t.Fatal(err)
		}
		if got := isPublicAddress(address); got != test.want {
			t.Errorf("isPublicAddress(%s) = %t, want %t", address, got, test.want)
		}
	}
}
