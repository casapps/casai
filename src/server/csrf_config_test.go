package server

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCSRFCookieSecureSetting(t *testing.T) {
	httpRequest := httptest.NewRequest("GET", "http://example.test/server", nil)
	httpsRequest := httptest.NewRequest("GET", "https://example.test/server", nil)
	httpsRequest.TLS = &tls.ConnectionState{}
	for _, test := range []struct {
		name       string
		request    *http.Request
		configured any
		want       bool
	}{
		{name: "true boolean", request: httpRequest, configured: true, want: true},
		{name: "false boolean", request: httpsRequest, configured: false, want: false},
		{name: "true string", request: httpRequest, configured: "true", want: true},
		{name: "false string", request: httpsRequest, configured: "false", want: false},
		{name: "auto https", request: httpsRequest, configured: "auto", want: true},
		{name: "auto http", request: httpRequest, configured: "auto", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := csrfCookieSecureFromSettings(test.request, test.configured); got != test.want {
				t.Fatalf("secure = %t, want %t", got, test.want)
			}
		})
	}
}
